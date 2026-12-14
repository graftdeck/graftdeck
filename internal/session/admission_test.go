package session

import (
	"context"
	"errors"
	"github.com/graftdeck/graftdeck/internal/config"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/projects"
	"github.com/graftdeck/graftdeck/internal/store"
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
	for _, e := range events(t, m, s.ID) {
		if e.Event == "session.closed" && e.Fields["reason"] == "closed" {
			return
		}
	}
	t.Fatal("retried close left no session.closed event")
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

// The installation sets no session cap of its own by default (session.max_concurrent 0): many agents open sessions at
// once and only the engines' room and the organizations' limits hold them (it was 2, whatever the machine).
func TestNoInstallationCapByDefault(t *testing.T) {
	m := newTestManager(t, &fakeBackend{})
	m.MaxConcurrent = config.Default().Session.MaxConcurrent
	if m.MaxConcurrent != 0 {
		t.Fatalf("default session.max_concurrent %d, want 0 (no cap)", m.MaxConcurrent)
	}
	for range 5 {
		up(t, m)
	}
	live := 0
	all, err := m.Store.List(true)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range all {
		if s.State == store.Ready {
			live++
		}
	}
	if live != 5 {
		t.Fatalf("%d of 5 sessions live without a cap", live)
	}
}

func TestAdmissionBeforeClone(t *testing.T) {
	m := newTestManager(t, &fakeBackend{})
	m.MaxConcurrent = 1
	up(t, m)
	called := false
	_, _, err := m.PrepareSource(agent, "", backend.Target{}, func(reserve func() error) (string, *projects.Unpacked, error) {
		if err := reserve(); err != nil {
			return "", nil, err
		}
		called = true
		return "", nil, errors.New("clone")
	})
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

type blockingRelease struct {
	fakeBackend
	entered, proceed chan struct{}
	calls            atomic.Int32
	ui               string
	revocations      int
}

func (b *blockingRelease) DeviceUI() string                     { return b.ui }
func (b *blockingRelease) EnsureDeviceUI(context.Context) error { return nil }
func (b *blockingRelease) LiveLink(context.Context, backend.Device, string, time.Duration, bool) (backend.LiveLink, error) {
	return backend.LiveLink{}, nil
}
func (b *blockingRelease) RevokeLinks(ctx context.Context, _ backend.Device, _ string) error {
	b.revocations++
	<-ctx.Done()
	return ctx.Err()
}
func (b *blockingRelease) Release(ctx context.Context, _ backend.Device) error {
	if b.calls.Add(1) > 1 {
		return errors.New("duplicate release")
	}
	close(b.entered)
	select {
	case <-b.proceed:
		return ctx.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestReleaseDoesNotLockRecord(t *testing.T) {
	b := &blockingRelease{entered: make(chan struct{}), proceed: make(chan struct{})}
	m := newTestManager(t, b)
	m.Timeouts.Release = 2 * time.Second
	s := up(t, m)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- m.Down(ctx, agent, s.ID, "test") }()
	select {
	case <-b.entered:
	case <-ctx.Done():
		t.Fatal("no release")
	}
	updated := make(chan error, 1)
	go func() { updated <- m.SetStat(s.ID, "concurrent", true) }()
	select {
	case err := <-updated:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("release held record lock")
	}
	if err := m.releasePending(ctx, s.ID); err == nil {
		t.Error("duplicate release")
	}
	close(b.proceed)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	got, err := m.Store.Get(s.ID)
	if err != nil || got.State != store.Closed || got.Stats["concurrent"] != true || b.calls.Load() != 1 {
		t.Fatal(got, err)
	}
}

func TestIndependentReleaseDeadline(t *testing.T) {
	b := &blockingRelease{entered: make(chan struct{}), proceed: make(chan struct{})}
	m := newTestManager(t, b)
	m.Timeouts.Release = 50 * time.Millisecond
	s := up(t, m)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := m.RevokeViewer(ctx, "viewer", func(string) bool { return true }); err != nil || b.revocations != 0 {
		t.Error("called unconfigured relay", err)
	}
	b.ui = "configured"
	close(b.proceed)
	if err := m.Down(ctx, agent, s.ID, "test"); err != nil || b.revocations != 1 {
		t.Fatal("release lost its deadline", err)
	}
}

func TestReapContinuesAfterBrokenBackend(t *testing.T) {
	m := newTestManager(t, &fakeBackend{})
	for i, name := range []string{"fake", "missing", "disabled"} {
		s := &store.Session{ID: name, Created: time.Unix(int64(i), 0), State: store.Preparing, Backend: name, Endpoints: map[string]string{"device": "test"}}
		if err := m.Store.Create(s); err != nil {
			t.Fatal(err)
		}
	}
	n, err := m.Reap(t.Context(), time.Hour)
	if n != 1 || err == nil || !strings.Contains(err.Error(), "missing") || !strings.Contains(err.Error(), "disabled") {
		t.Fatal(n, err)
	}
	if x, _ := m.Store.Get("fake"); x.State != store.Closed {
		t.Fatal(x)
	}
	if x, _ := m.Store.Get("missing"); x.State != store.Releasing {
		t.Fatal("freed unconfirmed device")
	}
}

type reportingLeaseBackend struct {
	fakeBackend
	renewed []string
	lost    string
}

func (b *reportingLeaseBackend) Capacity(context.Context) (backend.Capacity, error) {
	none := 0
	return backend.Capacity{CanStart: false, RoomFor: &none, Reasons: []string{"no memory for another boot"}}, nil
}

func (b *reportingLeaseBackend) RenewLease(_ context.Context, d backend.Device) error {
	b.renewed = append(b.renewed, d.ID)
	if d.ID == b.lost {
		return backend.ErrDeviceLeaseLost
	}
	return nil
}

func TestDeviceChecksRenewOpenLeasesWithoutColdBootAdmission(t *testing.T) {
	b := &reportingLeaseBackend{}
	m := newTestManager(t, b)
	ready := up(t, m)
	dev := ready.Endpoints["device"]
	b.devices = []backend.DeviceState{{ID: dev, Running: true}}
	preparing, err := m.Prepare(agent, "", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	closing := up(t, m)
	for id, state := range map[string]store.State{preparing.ID: store.Preparing, closing.ID: store.Releasing} {
		if _, err := m.Store.Update(id, func(s *store.Session) error {
			s.State = state
			s.Endpoints["device"] = "dev-" + id
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	b.lost = dev
	for range 2 {
		if _, err := m.CheckDevices(t.Context()); err != nil {
			t.Fatal(err)
		}
		s, err := m.Store.Get(ready.ID)
		if err != nil || s.State != store.Lost {
			t.Fatalf("an expired lease followed a reused phone: %+v, %v", s, err)
		}
	}
	count := map[string]int{}
	for _, id := range b.renewed {
		count[id]++
	}
	if len(count) != 2 || count[dev] != 2 || count["dev-"+preparing.ID] != 2 {
		t.Fatalf("renewals = %v", b.renewed)
	}
	m.LostClose = 10 * time.Minute
	if _, err := m.Store.Update(ready.ID, func(s *store.Session) error {
		stamp, _ := s.Stats[statLostSince].(string)
		if _, err := time.Parse(time.RFC3339Nano, stamp); err != nil {
			return err
		}
		s.Stats[statLostSince] = time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.CheckDevices(t.Context()); err != nil {
		t.Fatal(err)
	}
	s, err := m.Store.Get(ready.ID)
	if err != nil || s.State != store.Closed || s.Stats[StatReleased] != true {
		t.Fatalf("expired lease kept its session: %+v, %v", s, err)
	}
}

type reusedAuditBackend struct{ fakeBackend }

func (*reusedAuditBackend) ReusesDeviceName(string) bool { return true }

func TestTimelineDoesNotJoinAuditOnReusedDeviceName(t *testing.T) {
	b := &reusedAuditBackend{}
	m := newTestManager(t, b)
	s := up(t, m)
	b.audit = []backend.AuditEntry{{Time: time.Now().UTC(), Device: s.Endpoints["device"], Tool: "snapshot", Who: "another session"}}
	timeline, err := m.Timeline(t.Context(), s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(timeline) == 0 {
		t.Fatal("session timeline lost its own events")
	}
	for _, e := range timeline {
		if e.Event == "mcp.snapshot" {
			t.Fatalf("device audit was attached to the wrong lease: %+v", e)
		}
	}
}
