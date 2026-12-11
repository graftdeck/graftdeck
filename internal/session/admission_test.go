package session

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"graftdeck/internal/backend"
	"graftdeck/internal/projects"
	"graftdeck/internal/store"
)

type delayedDevice struct {
	fakeBackend
	close func()
	fails bool
}

func (f *delayedDevice) Create(context.Context, string, backend.Target) (backend.Device, error) {
	if f.close != nil {
		f.close()
	}
	return backend.Device{ID: "late"}, nil
}

func (f *delayedDevice) Release(context.Context, backend.Device) error {
	f.add("release")
	if f.fails {
		return errors.New("offline")
	}
	return nil
}

func TestCloseDuringCreate(t *testing.T) {
	f := &delayedDevice{fails: true}
	m := newTestManager(t, f)
	s, err := m.Prepare(agent, "", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	f.close = func() {
		if err := m.Down(t.Context(), agent, s.ID, "closed"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m.Start(t.Context(), agent, s.ID); err == nil {
		t.Error("started after close")
	}
	if got := f.got(); len(got) != 1 || got[0] != "release" {
		t.Fatalf("unexpected calls %v", got)
	}
	checkRetry(t, m, f, s)
}

func TestDownRetriesRelease(t *testing.T) {
	f := &delayedDevice{fails: true}
	m := newTestManager(t, f)
	s := up(t, m)
	_ = m.Down(t.Context(), agent, s.ID, "closed")
	checkRetry(t, m, f, s)
}

func checkRetry(t *testing.T, m *Manager, f *delayedDevice, s *store.Session) {
	t.Helper()
	if x, _ := m.Store.Get(s.ID); !x.State.Live() {
		t.Fatal("unreleased device no longer counted")
	}
	before := len(f.got())
	f.fails = false
	for range 2 {
		if _, err := m.Reap(t.Context(), time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	if x, _ := m.Store.Get(s.ID); x.State.Live() || len(f.got()) != before+1 {
		t.Fatalf("state %s calls %v", x.State, f.got())
	}
}

func TestAdmissionSerialized(t *testing.T) {
	m := newTestManager(t, &fakeBackend{})
	var active atomic.Int32
	m.Admit = func(a store.Actor) error {
		if active.Add(1) > 1 {
			t.Error("concurrent admissions")
		}
		defer active.Add(-1)
		live, err := m.Store.List(true)
		if err != nil {
			return err
		}
		time.Sleep(10 * time.Millisecond)
		if len(live) > 0 {
			return errors.New("org limit")
		}
		return nil
	}
	done := make(chan error, 5)
	for range 5 {
		go func() { _, err := m.Prepare(agent, "", backend.Target{}, ""); done <- err }()
	}
	accepted := 0
	for range 5 {
		if <-done == nil {
			accepted++
		}
	}
	if accepted != 1 {
		t.Fatalf("accepted %d", accepted)
	}
}

func TestAdmissionBeforeClone(t *testing.T) {
	m := newTestManager(t, &fakeBackend{})
	m.MaxConcurrent = 1
	up(t, m)
	called := false
	_, _, err := m.PrepareSource(agent, "", backend.Target{}, true, func() (string, *projects.Unpacked, error) { called = true; return "", nil, errors.New("clone") })
	if called || err == nil {
		t.Fatal("clone attempted when full")
	}
	m.MaxConcurrent = 3
	if err := os.Mkdir(m.Store.Dir("broken"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Prepare(agent, "", backend.Target{}, ""); err == nil {
		t.Fatal("admitted with unreadable session")
	}
}
