package session

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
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

type closeRecorder struct{ closed int }

func (c *closeRecorder) Close() error { c.closed++; return nil }

// A session's open adb tunnels are closed before its device is released, and no tunnel is registered for a session
// that is no longer ready.
func TestReleaseClosesADBTunnels(t *testing.T) {
	fb := &fakeBackend{}
	m := newTestManager(t, fb)
	s := up(t, m)
	tunnel := &closeRecorder{}
	if _, err := m.TrackADBTunnel(s.ID, tunnel); err != nil {
		t.Fatal(err)
	}
	gone := &closeRecorder{}
	untrack, err := m.TrackADBTunnel(s.ID, gone)
	if err != nil {
		t.Fatal(err)
	}
	untrack() // a tunnel that ended on its own is not closed again
	if err := m.Down(context.Background(), agent, s.ID, "done"); err != nil {
		t.Fatal(err)
	}
	if tunnel.closed != 1 || gone.closed != 0 {
		t.Fatalf("closed %d and %d times", tunnel.closed, gone.closed)
	}
	if _, err := m.TrackADBTunnel(s.ID, &closeRecorder{}); err == nil {
		t.Fatal("a tunnel was registered for a closed session")
	}
}

// A session used after the idle check listed it (a tool call between the list and the close) stays open.
func TestIdleCloseDecidesAgainUnderTheLock(t *testing.T) {
	fb := &fakeBackend{}
	m := newTestManager(t, fb)
	s := up(t, m)
	if _, err := m.Store.Update(s.ID, func(x *store.Session) error { x.LastActive = time.Now().Add(-3 * time.Hour).UTC(); return nil }); err != nil {
		t.Fatal(err)
	}
	m.IdleTimeout = 2 * time.Hour
	idleListed = func() { m.touch(s.ID, nil) }
	t.Cleanup(func() { idleListed = func() {} })
	if n, err := m.Reap(context.Background(), time.Hour); n != 0 || err != nil {
		t.Fatalf("a session used after the list was closed: %d, %v", n, err)
	}
	if x, _ := m.Store.Get(s.ID); x.State != store.Ready {
		t.Fatalf("state %s", x.State)
	}
}

type movingADB struct {
	fakeBackend
	addrs []string
}

func (b *movingADB) ADBEndpoint(context.Context, backend.Device) (string, error) {
	addr := b.addrs[0]
	if len(b.addrs) > 1 {
		b.addrs = b.addrs[1:]
	}
	return addr, nil
}

// The lease is asked again once the panel connected: a device that moved meanwhile is not reached.
func TestConfirmADBEndpointNoticesAMove(t *testing.T) {
	b := &movingADB{addrs: []string{"127.0.0.1:6520", "127.0.0.1:6520", "127.0.0.1:6521"}}
	m := newTestManager(t, b)
	s := up(t, m)
	addr, err := m.ADBEndpoint(context.Background(), agent, s.ID)
	if err != nil || m.ConfirmADBEndpoint(context.Background(), s.ID, addr) != nil {
		t.Fatalf("same device: %q, %v", addr, err)
	}
	if err := m.ConfirmADBEndpoint(context.Background(), s.ID, addr); err == nil || !strings.Contains(err.Error(), "moved") {
		t.Fatalf("moved device: %v", err)
	}
}

// Closing a session stops its running test run before the device is released (a Maestro flow addresses the device
// by its adb serial, which answers again for the next session).
func TestReleaseStopsARunningTest(t *testing.T) {
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	runner := &fakeTestRunner{started: make(chan backend.TestRequest, 1), release: make(chan struct{})}
	m := &Manager{Store: st, Backends: map[string]backend.Backend{"fake": runner}, Default: "fake", InspectBytes: 2048, Timeouts: Timeouts{Build: time.Minute}}
	s, err := m.Up(t.Context(), store.Actor{}, "", backend.Target{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := m.Test(context.Background(), store.Actor{}, s.ID, TestOptions{}, nil)
		done <- err
	}()
	<-runner.started
	if err := m.Down(context.Background(), agent, s.ID, "closed while testing"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "the session was closed while the test ran") {
			t.Fatalf("stopped run says: %v", err)
		}
	case <-time.After(5 * time.Second):
		close(runner.release)
		t.Fatal("the test run went on after its session was released")
	}
}

// A session a developer's adb is connected to is not closed as unused.
func TestIdleCloseKeepsASessionWithAnADBTunnel(t *testing.T) {
	fb := &fakeBackend{}
	m := newTestManager(t, fb)
	s := up(t, m)
	if _, err := m.Store.Update(s.ID, func(x *store.Session) error { x.LastActive = time.Now().Add(-3 * time.Hour).UTC(); return nil }); err != nil {
		t.Fatal(err)
	}
	untrack, err := m.TrackADBTunnel(s.ID, &closeRecorder{})
	if err != nil {
		t.Fatal(err)
	}
	m.IdleTimeout = 2 * time.Hour
	if n, _ := m.Reap(context.Background(), time.Hour); n != 0 {
		t.Fatal("a session with an open adb tunnel was closed as unused")
	}
	untrack()
	if n, _ := m.Reap(context.Background(), time.Hour); n != 1 {
		t.Fatal("the session stayed open after its tunnel ended")
	}
}
