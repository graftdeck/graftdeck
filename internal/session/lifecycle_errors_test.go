package session

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/projects"
	"github.com/graftdeck/graftdeck/internal/store"
)

func TestStartCannotLeaseASecondDeviceForReadyOrClosedSession(t *testing.T) {
	b := &fakeBackend{}
	m := newTestManager(t, b)
	s := up(t, m)
	if _, err := m.Start(t.Context(), agent, s.ID); err == nil || !strings.Contains(err.Error(), "ready, not preparing") {
		t.Fatalf("second start of ready session: %v", err)
	}
	if err := m.Down(t.Context(), agent, s.ID, "finished"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Start(t.Context(), agent, s.ID); err == nil || !strings.Contains(err.Error(), "closed, not preparing") {
		t.Fatalf("restart of archived session: %v", err)
	}
	if err := m.Down(t.Context(), agent, s.ID, "again"); err == nil || !strings.Contains(err.Error(), "already closed") {
		t.Fatalf("second close of archived session: %v", err)
	}
	if got := b.got(); !slices.Equal(got, []string{"create", "boot", "sync", "release"}) {
		t.Fatalf("duplicate lifecycle request touched a device: %v", got)
	}
}

func TestFailedSourceResolutionReleasesReservedCapacity(t *testing.T) {
	b := &fakeBackend{}
	m := newTestManager(t, b)
	m.MaxConcurrent = 1
	checkoutErr := errors.New("checkout could not be read")
	resolve := func(reserve func() error) (string, *projects.Unpacked, error) {
		if err := reserve(); err != nil {
			return "", nil, err
		}
		return "", nil, checkoutErr
	}
	if _, _, err := m.PrepareSource(agent, "", backend.Target{}, resolve); !errors.Is(err, checkoutErr) {
		t.Fatalf("source error = %v", err)
	}
	all, err := m.Store.List(false)
	if err != nil || len(all) != 1 || all[0].State != store.Failed || all[0].Closed == nil || all[0].Reason != checkoutErr.Error() {
		t.Fatalf("failed preparation was not archived: %+v, %v", all, err)
	}
	if len(b.got()) != 0 {
		t.Fatalf("source failure touched the backend: %v", b.got())
	}
	next, err := m.Prepare(agent, "", backend.Target{}, "")
	if err != nil {
		t.Fatalf("failed preparation kept the only slot: %v", err)
	}
	if _, err := m.Prepare(agent, "", backend.Target{}, ""); err == nil {
		t.Fatal("second preparation exceeded the limit")
	} else {
		var admission AdmissionError
		if !errors.As(err, &admission) || errors.Unwrap(admission) == nil || admission.Error() == "" {
			t.Fatalf("capacity error lost its admission context: %v", err)
		}
	}
	if err := m.Down(t.Context(), agent, next.ID, "cancelled"); err != nil {
		t.Fatal(err)
	}
}

func TestConfirmReleasedRequiresTheExactPendingDevice(t *testing.T) {
	b := &delayedDevice{fails: true}
	m := newTestManager(t, b)
	m.MaxConcurrent = 1
	s := up(t, m)
	id, device := s.ID, s.Endpoints["device"]
	if err := m.ConfirmReleased(id, device); err == nil {
		t.Fatal("confirmed release while the session was ready")
	}
	if err := m.Down(t.Context(), agent, id, "finished"); err == nil || !strings.Contains(err.Error(), "offline") {
		t.Fatalf("close with unreachable backend: %v", err)
	}
	for _, supplied := range []string{"", "other-device"} {
		if err := m.ConfirmReleased(id, supplied); err == nil {
			t.Fatalf("confirmed release with %q", supplied)
		}
	}
	pending, err := m.Store.Get(id)
	if err != nil || pending.State != store.Releasing || pending.PendingDevice != device || pending.Closed != nil {
		t.Fatalf("invalid confirmation changed the pending release: %+v, %v", pending, err)
	}
	if err := m.ConfirmReleased(id, device); err != nil {
		t.Fatal(err)
	}
	closed, err := m.Store.Get(id)
	if err != nil || closed.State != store.Closed || closed.PendingDevice != "" || closed.Closed == nil ||
		closed.Stats[StatReleased] != true || closed.Stats["release_confirmed_locally"] != true {
		t.Fatalf("confirmed release did not archive the session: %+v, %v", closed, err)
	}
	if n, err := m.Reap(t.Context(), time.Hour); n != 0 || err != nil || !slices.Equal(b.got(), []string{"boot", "sync", "release"}) {
		t.Fatalf("reap retried a confirmed release: %d, %v, %v", n, err, b.got())
	}
	if _, err := m.Prepare(agent, "", backend.Target{}, ""); err != nil {
		t.Fatalf("confirmed release did not free capacity: %v", err)
	}
}

func TestReapArchivesOnlyStalePreparationsWithoutDevices(t *testing.T) {
	b := &fakeBackend{}
	m := newTestManager(t, b)
	stale, err := m.Prepare(agent, "", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := m.Prepare(agent, "", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	ready := up(t, m)
	for _, id := range []string{stale.ID, ready.ID} {
		if _, err := m.Store.Update(id, func(x *store.Session) error {
			x.LastActive = time.Now().Add(-2 * time.Hour)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := m.Reap(t.Context(), time.Hour); n != 1 || err != nil {
		t.Fatalf("reap = %d, %v", n, err)
	}
	for id, want := range map[string]store.State{stale.ID: store.Closed, fresh.ID: store.Preparing, ready.ID: store.Ready} {
		got, err := m.Store.Get(id)
		if err != nil || got.State != want {
			t.Fatalf("%s: want %s, got %+v, %v", id, want, got, err)
		}
		if id == stale.ID && (got.Closed == nil || !strings.Contains(got.Reason, "reaped: stuck in preparing")) {
			t.Fatalf("missing stale preparation reason: %+v", got)
		}
	}
	if slices.Contains(b.got(), "release") {
		t.Fatalf("reaper released a device while removing a reservation: %v", b.got())
	}
}
