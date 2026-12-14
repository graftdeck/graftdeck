package session

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/store"
)

const roomPoll = 250 * time.Millisecond

func (m *Manager) openingContext(parent context.Context, id string) (context.Context, func()) {
	ctx, cancel := context.WithCancel(parent)
	m.starting.Store(id, cancel)
	stillPreparing := func() bool {
		x, err := m.Store.Get(id)
		return err == nil && x.State == store.Preparing
	}
	if !stillPreparing() {
		cancel()
	}
	// A close from another process updates the same record but cannot reach this process's cancel function.
	go func() {
		t := time.NewTicker(roomPoll)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if !stillPreparing() {
					cancel()
					return
				}
			}
		}
	}()
	return ctx, func() { cancel(); m.starting.Delete(id) }
}

func roomTimeout(resource, reason string, since time.Time) error {
	return fmt.Errorf("timed out waiting %s for %s: %s", time.Since(since).Round(time.Millisecond), resource, reason)
}

func pauseForRoom(ctx context.Context) error {
	timer := time.NewTimer(roomPoll)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return ctx.Err()
	}
}

func (m *Manager) waitForAdmission(parent context.Context, x *store.Session, deadline time.Time) error {
	ctx, cancel := context.WithDeadline(parent, deadline)
	defer cancel()
	waiting := x.Waiting
	for ctx.Err() == nil {
		x, err := m.Store.Promote(x.ID, m.MaxConcurrent, m.Admit)
		var limit store.LimitError
		if !errors.As(err, &limit) {
			return err
		}
		waiting = x.Waiting
		_ = pauseForRoom(ctx)
	}
	if parent.Err() != nil {
		return parent.Err()
	}
	return roomTimeout(waiting.For, waiting.Reason, waiting.Since)
}

func (m *Manager) androidAhead(x *store.Session) (int, error) {
	all, err := m.Store.List(true)
	if err != nil {
		return 0, err
	}
	ahead := 0
	for _, other := range all {
		if other.Backend == x.Backend && other.State == store.Preparing && other.DeviceQueued != nil &&
			other.DeviceQueued.Before(*x.DeviceQueued) && !store.WorkerGone(other.Worker) {
			ahead++
		}
	}
	return ahead, nil
}

func (m *Manager) createAndroid(parent context.Context, b backend.Backend, x *store.Session, target backend.Target, budget time.Duration) (backend.Device, error) {
	x, err := m.Store.EnqueueDevice(x.ID)
	if err != nil {
		return backend.Device{}, err
	}
	ctx, cancel := context.WithTimeout(parent, budget)
	defer cancel()
	var waiting *store.RoomWaiting
	for parent.Err() == nil {
		ahead, err := m.androidAhead(x)
		if err != nil {
			return backend.Device{}, err
		}
		reason := backend.RoomError("earlier sessions are waiting for an Android device")
		if ahead == 0 {
			attempt := parent
			if waiting != nil {
				attempt = ctx
			}
			d, err := b.Create(attempt, x.ID, target)
			if !errors.As(err, &reason) || d.ID != "" {
				if waiting != nil && parent.Err() == nil && ctx.Err() != nil && errors.Is(err, context.DeadlineExceeded) {
					return d, roomTimeout(waiting.For, waiting.Reason, waiting.Since)
				}
				return d, err
			}
		}
		if budget == 0 {
			return backend.Device{}, reason
		}
		if waiting == nil || waiting.Reason != reason.Error() || *waiting.Ahead != ahead {
			waiting = &store.RoomWaiting{For: "android device", Ahead: &ahead, Since: *x.DeviceQueued, Reason: reason.Error()}
			if err := m.setWaiting(x.ID, waiting); err != nil {
				return backend.Device{}, err
			}
		}
		if pauseForRoom(ctx) != nil {
			if parent.Err() != nil {
				return backend.Device{}, parent.Err()
			}
			return backend.Device{}, roomTimeout(waiting.For, waiting.Reason, waiting.Since)
		}
	}
	return backend.Device{}, parent.Err()
}

func (m *Manager) setWaiting(id string, waiting *store.RoomWaiting) error {
	_, err := m.Store.Update(id, func(x *store.Session) error {
		if x.State != store.Preparing {
			return fmt.Errorf("session no longer preparing")
		}
		x.Waiting = waiting
		return nil
	})
	return err
}

func (m *Manager) bootWithRoom(ctx context.Context, b backend.Backend, x *store.Session, d backend.Device, deadline time.Time) error {
	if ios, ok := b.(*backend.X86Sim); ok && x.RoomWait > 0 {
		return ios.BootWithRoom(ctx, d, deadline, func(waiting *store.RoomWaiting) {
			_ = m.setWaiting(x.ID, waiting)
		})
	}
	return b.Boot(ctx, d)
}
