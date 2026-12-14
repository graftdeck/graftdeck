package session

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/store"
)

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
		t := time.NewTicker(store.RoomPoll)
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
	timer := time.NewTimer(store.RoomPoll)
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
		x, err := m.Store.Promote(ctx, x.ID, m.MaxConcurrent, m.Admit)
		if err != nil && (ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) && !time.Now().Before(deadline)) {
			break
		}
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
		if other.Backend == x.Backend && other.State == store.Preparing && !other.AdmissionPending &&
			other.DeviceQueued != nil && other.ArrivedBefore(x) && !store.WorkerGone(other.Worker) {
			ahead++
		}
	}
	return ahead, nil
}

func (m *Manager) createAndroid(parent context.Context, b backend.Backend, x *store.Session, target backend.Target, since time.Time) (backend.Device, error) {
	const resource = "android device"
	ctx, attempt := parent, parent
	wait := x.RoomWait > 0
	deadline := since.Add(x.RoomWait)
	if wait {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(parent, deadline)
		defer cancel()
		attempt = backend.WithDeviceLockDeadline(parent, deadline)
	}
	roomErr := func(err error, reason string) error {
		if parent.Err() != nil {
			return parent.Err()
		}
		if wait && errors.Is(err, context.DeadlineExceeded) && !time.Now().Before(deadline) {
			return roomTimeout(resource, reason, since)
		}
		return err
	}
	x, err := m.Store.EnqueueDevice(ctx, x.ID)
	if err != nil {
		return backend.Device{}, roomErr(err, "session records are busy")
	}
	var waiting *store.RoomWaiting
	for ctx.Err() == nil {
		ahead, err := m.androidAhead(x)
		if err != nil {
			return backend.Device{}, err
		}
		reason := backend.RoomError("earlier sessions are waiting for an Android device")
		if ahead == 0 {
			d, err := b.Create(attempt, x.ID, target)
			if !errors.As(err, &reason) || d.ID != "" {
				return d, err
			}
		}
		if !wait {
			return backend.Device{}, reason
		}
		if ctx.Err() != nil {
			return backend.Device{}, roomErr(ctx.Err(), reason.Error())
		}
		if waiting == nil || waiting.Reason != reason.Error() || *waiting.Ahead != ahead {
			waiting = &store.RoomWaiting{For: resource, Ahead: &ahead, Since: since, Reason: reason.Error()}
			if err := m.setWaitingContext(ctx, x.ID, waiting); err != nil {
				return backend.Device{}, roomErr(err, waiting.Reason)
			}
		}
		_ = pauseForRoom(ctx)
	}
	if waiting != nil {
		return backend.Device{}, roomErr(ctx.Err(), waiting.Reason)
	}
	return backend.Device{}, roomErr(ctx.Err(), "the Android device queue is busy")
}

func (m *Manager) setWaiting(id string, waiting *store.RoomWaiting) error {
	return m.setWaitingContext(context.Background(), id, waiting)
}

func (m *Manager) setWaitingContext(ctx context.Context, id string, waiting *store.RoomWaiting) error {
	_, err := m.Store.UpdateContext(ctx, id, func(x *store.Session) error {
		if x.State != store.Preparing {
			return fmt.Errorf("session no longer preparing")
		}
		x.Waiting = waiting
		return nil
	})
	return err
}

// roomBooter is an engine that boots through its own admission queue and reports the wait (x86sim).
type roomBooter interface {
	BootWithRoom(ctx context.Context, d backend.Device, deadline time.Time, report func(*store.RoomWaiting)) error
}

func (m *Manager) bootWithRoom(ctx context.Context, b backend.Backend, x *store.Session, d backend.Device, deadline time.Time) error {
	ios, ok := b.(roomBooter)
	if !ok || x.RoomWait <= 0 {
		return b.Boot(ctx, d)
	}
	report := func(waiting *store.RoomWaiting) { _ = m.setWaiting(x.ID, waiting) }
	since := time.Now().UTC()
	var waiting *store.RoomWaiting
	for {
		err := ios.BootWithRoom(ctx, d, deadline, report)
		var room backend.RoomError
		// Host memory shared with Android cold starts can be short for a moment: wait for it like any other room,
		// within the same deadline, and show why.
		if !errors.As(err, &room) || ctx.Err() != nil {
			return err
		}
		if !time.Now().Before(deadline) {
			return roomTimeout("iphone", room.Error(), since)
		}
		if waiting == nil || waiting.Reason != room.Error() {
			ahead := 0
			waiting = &store.RoomWaiting{For: "iphone", Ahead: &ahead, Since: since, Reason: room.Error()}
			report(waiting)
		}
		wait, cancel := context.WithDeadline(ctx, deadline)
		_ = pauseForRoom(wait)
		cancel()
	}
}
