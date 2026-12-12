package session

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/store"
)

type savingBackend struct {
	*fakeBackend
	backend.StateSaver
	started chan struct{}
	resume  chan struct{}
}

func (b *savingBackend) SaveState(ctx context.Context, _ backend.Device, _, _, _ string) (backend.SavedState, error) {
	close(b.started)
	select {
	case <-ctx.Done():
		return backend.SavedState{}, ctx.Err()
	case <-b.resume:
		return backend.SavedState{ID: "saved"}, nil
	}
}

func TestSaveStateHoldsDeviceUntilCopyAndRestartFinish(t *testing.T) {
	f := &savingBackend{fakeBackend: &fakeBackend{}, started: make(chan struct{}), resume: make(chan struct{})}
	m := newTestManager(t, f)
	actor := store.Actor{Kind: "human", Name: "Dev", Org: "team"}
	s, err := m.Up(t.Context(), actor, "", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	saved := make(chan error, 1)
	go func() {
		_, err := m.SaveState(ctx, actor, s.ID, "Ready", "")
		saved <- err
	}()
	select {
	case <-f.started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	// The engine sees the temporary stop, but the session still owns its phone.
	f.mu.Lock()
	f.devices = []backend.DeviceState{{ID: s.Endpoints["device"], State: "off"}}
	f.mu.Unlock()
	if changes, err := m.CheckDevices(ctx); err != nil || len(changes) != 0 {
		t.Fatalf("device check published the temporary stop: %q, %v", changes, err)
	}
	var busy store.ErrBusy
	if err := m.Down(ctx, actor, s.ID, "close"); !errors.As(err, &busy) {
		t.Fatalf("close should queue release while the save owns the device: %v", err)
	}
	for _, call := range f.got() {
		if call == "release" {
			t.Fatal("device released before save and restart finished")
		}
	}
	close(f.resume)
	select {
	case err := <-saved:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := m.releasePending(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := m.Store.Get(s.ID); err != nil || got.State != store.Closed {
		t.Fatalf("releasing queued close: %+v, %v", got, err)
	}
}
