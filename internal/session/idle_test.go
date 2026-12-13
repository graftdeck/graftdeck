package session

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/store"
)

// A ready session nobody used for idle_timeout is closed and its device released (an agent whose process ended left
// it); one used recently, one with an operation still running and every one while idle closing is off stay open.
// max_lifetime closes an old session even when it was used a moment ago.
func TestReapClosesUnusedReadySessions(t *testing.T) {
	fb := &fakeBackend{}
	m := newTestManager(t, fb)
	age := func(s *store.Session, created, used time.Duration) {
		t.Helper()
		if _, err := m.Store.Update(s.ID, func(x *store.Session) error {
			x.Created, x.LastActive = time.Now().Add(-created).UTC(), time.Now().Add(-used).UTC()
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	state := func(s *store.Session) (store.State, string) {
		t.Helper()
		x, err := m.Store.Get(s.ID)
		if err != nil {
			t.Fatal(err)
		}
		return x.State, x.Reason
	}
	unused, used, busy := up(t, m), up(t, m), up(t, m)
	age(unused, 3*time.Hour, 3*time.Hour)
	age(used, 3*time.Hour, time.Minute)
	age(busy, 3*time.Hour, 3*time.Hour)

	if n, err := m.Reap(context.Background(), time.Hour); n != 0 || err != nil {
		t.Fatalf("idle closing off: %d, %v", n, err)
	}
	m.IdleTimeout = 2 * time.Hour
	unlock, err := m.Store.Begin(busy.ID, "test run")
	if err != nil {
		t.Fatal(err)
	}
	if n, err := m.Reap(context.Background(), time.Hour); n != 1 || err != nil {
		t.Fatalf("reap: %d, %v", n, err)
	}
	if st, why := state(unused); st == store.Ready || !strings.Contains(why, "session.idle_timeout") {
		t.Fatalf("unused session: %s %q", st, why)
	}
	if !strings.Contains(strings.Join(fb.got(), ","), "release") {
		t.Fatalf("the unused session's device was not released: %v", fb.got())
	}
	for _, s := range []*store.Session{used, busy} {
		if st, _ := state(s); st != store.Ready {
			t.Fatalf("%s closed: %s", s.ID, st)
		}
	}
	unlock()
	if n, _ := m.Reap(context.Background(), time.Hour); n != 1 {
		t.Fatalf("after its operation ended the idle session stayed open: %d", n)
	}
	m.MaxLifetime = 2 * time.Hour
	if n, _ := m.Reap(context.Background(), time.Hour); n != 1 {
		t.Fatalf("max_lifetime: %d", n)
	}
	if st, why := state(used); st == store.Ready || !strings.Contains(why, "session.max_lifetime") {
		t.Fatalf("old session: %s %q", st, why)
	}
}

// Opening or renewing a live screen counts as using the session.
func TestLiveLinkCountsAsUse(t *testing.T) {
	b := &viewerLinksBackend{active: map[string]viewerLink{}}
	m := newTestManager(t, b)
	s := up(t, m)
	if _, err := m.Store.Update(s.ID, func(x *store.Session) error { x.LastActive = time.Now().Add(-3 * time.Hour).UTC(); return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := m.LiveLink(context.Background(), agent, s.ID, "viewer", true); err != nil {
		t.Fatal(err)
	}
	m.IdleTimeout = 2 * time.Hour
	if n, err := m.Reap(context.Background(), time.Hour); n != 0 || err != nil {
		t.Fatalf("a session with a live screen just opened was closed: %d, %v", n, err)
	}
}
