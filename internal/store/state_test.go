package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func createTestSession(t *testing.T, st *Store, record Session) {
	t.Helper()
	if err := st.Create(&record); err != nil {
		t.Fatal(err)
	}
}

func sessionIDs(records []*Session) []string {
	ids := make([]string, 0, len(records))
	for _, record := range records {
		ids = append(ids, record.ID)
	}
	return ids
}

func TestListOrdersByCreationAndFiltersArchivedSessions(t *testing.T) {
	st := newTestStore(t)
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	for _, record := range []Session{
		{ID: "a-oldest", State: Lost, Created: base},
		{ID: "b-archived", State: Closed, Created: base.Add(3 * time.Minute)},
		{ID: "c-pending", State: Releasing, Created: base.Add(2 * time.Minute)},
		{ID: "d-failed", State: Failed, Created: base.Add(time.Minute)},
	} {
		createTestSession(t, st, record)
	}
	for _, tc := range []struct {
		name string
		live bool
		want []string
	}{
		{"all", false, []string{"b-archived", "c-pending", "d-failed", "a-oldest"}},
		{"live", true, []string{"c-pending", "a-oldest"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := st.List(tc.live)
			if ids := sessionIDs(got); err != nil || !slices.Equal(ids, tc.want) {
				t.Fatalf("list = %v, %v; want %v", ids, err, tc.want)
			}
		})
	}
}

func TestListSkipsRecordsStoredUnderTheWrongID(t *testing.T) {
	st := newTestStore(t)
	createTestSession(t, st, Session{ID: "one", State: Ready})
	createTestSession(t, st, Session{ID: "two", State: Ready})
	if err := os.Rename(st.Dir("two"), st.Dir("different")); err != nil {
		t.Fatal(err)
	}
	if got, err := st.Get("different"); err == nil || got != nil {
		t.Fatalf("Get returned the record for a different directory: %+v, %v", got, err)
	}
	all, err := st.List(false)
	if ids := sessionIDs(all); err != nil || !slices.Equal(ids, []string{"one"}) {
		t.Fatalf("list = %v, %v, want only the correctly named record", ids, err)
	}
}

func TestUpdateDiscardsRejectedStateChange(t *testing.T) {
	st := newTestStore(t)
	const id = "session"
	createTestSession(t, st, Session{ID: id, State: Preparing})
	rejected := errors.New("device failed readiness check")
	if _, err := st.Update(id, func(s *Session) error {
		s.State = Ready
		s.Endpoints["device"] = "unready-phone"
		return rejected
	}); !errors.Is(err, rejected) {
		t.Fatalf("update = %v, want readiness error", err)
	}
	got, err := st.Get(id)
	if err != nil || got.State != Preparing || got.Endpoints["device"] != "" {
		t.Fatalf("rejected update persisted: %+v, %v", got, err)
	}
	if _, err := st.Update(id, func(s *Session) error {
		s.State = Ready
		s.Endpoints["device"] = "ready-phone"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got, err = st.Get(id)
	if err != nil || got.State != Ready || got.Endpoints["device"] != "ready-phone" {
		t.Fatalf("accepted update did not persist: %+v, %v", got, err)
	}
}

func TestConcurrentUpdatesPreserveEveryWritersChange(t *testing.T) {
	st := newTestStore(t)
	const id = "session"
	createTestSession(t, st, Session{ID: id, State: Ready})
	const writers = 8
	start := make(chan struct{})
	results := make(chan error, writers)
	for i := range writers {
		go func() {
			<-start
			_, err := st.Update(id, func(s *Session) error {
				s.Endpoints[fmt.Sprintf("worker-%d", i)] = "ready"
				return nil
			})
			results <- err
		}()
	}
	close(start)
	for range writers {
		if err := <-results; err != nil {
			t.Errorf("update returned %v", err)
		}
	}
	got, err := st.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	for i := range writers {
		key := fmt.Sprintf("worker-%d", i)
		if got.Endpoints[key] != "ready" {
			t.Errorf("lost update from %s: %v", key, got.Endpoints)
		}
	}
}

func TestStaleIncludesOldClosuresButLeavesIdleReadySessions(t *testing.T) {
	st := newTestStore(t)
	now := time.Now()
	old := now.Add(-2 * time.Hour)
	for _, record := range []Session{
		{ID: "closing", State: Closing, LastActive: old},
		{ID: "ready", State: Ready, LastActive: old},
		{ID: "releasing", State: Releasing, LastActive: old},
		{ID: "fresh-close", State: Closing, LastActive: now},
	} {
		createTestSession(t, st, record)
	}
	got, err := st.Stale(time.Hour)
	if ids := sessionIDs(got); err != nil || !slices.Equal(ids, []string{"closing"}) {
		t.Fatalf("stale sessions = %v, %v, want only the interrupted close", ids, err)
	}
}

func TestStaleLetsAQueuedSessionUseItsRoomDeadline(t *testing.T) {
	st := newTestStore(t)
	since := time.Now().Add(-2 * time.Minute)
	for _, record := range []Session{
		{ID: "waiting", State: Preparing, Worker: ThisWorker(), LastActive: since, RoomWait: 10 * time.Minute, Waiting: &RoomWaiting{Since: since}},
		{ID: "past-deadline", State: Preparing, Worker: ThisWorker(), LastActive: since, RoomWait: time.Minute, Waiting: &RoomWaiting{Since: since}},
	} {
		createTestSession(t, st, record)
	}
	got, err := st.Stale(time.Minute)
	if ids := sessionIDs(got); err != nil || !slices.Equal(ids, []string{"past-deadline"}) {
		t.Fatalf("stale sessions = %v, %v", ids, err)
	}
}

// A queued session whose process died before it recorded itself (killed between Prepare and Start) leaves the queue
// once its own room deadline is past: housekeeping reaps it and later opens do not count it ahead of them. It held the
// head until the idle timeout, two hours by default.
func TestAQueuedSessionWithoutAWorkerLeavesAfterItsDeadline(t *testing.T) {
	st := newTestStore(t)
	long := time.Now().Add(-5 * time.Minute)
	createTestSession(t, st, Session{ID: "orphan", State: Preparing, AdmissionPending: true, LastActive: long,
		RoomWait: time.Minute, Waiting: &RoomWaiting{Since: long}})
	recent := time.Now().Add(-10 * time.Second)
	createTestSession(t, st, Session{ID: "early", State: Preparing, AdmissionPending: true, LastActive: recent,
		RoomWait: 10 * time.Minute, Waiting: &RoomWaiting{Since: recent}})
	got, err := st.Stale(2 * time.Hour)
	if ids := sessionIDs(got); err != nil || !slices.Equal(ids, []string{"orphan"}) {
		t.Fatalf("stale sessions = %v, %v", ids, err)
	}
	now := time.Now()
	late := &Session{ID: "late", State: Preparing, AdmissionPending: true, RoomWait: 10 * time.Minute, Waiting: &RoomWaiting{Since: now}}
	if _, ahead, err := st.admissionRoom(late, 1, nil); err != nil || ahead != 1 {
		t.Fatalf("ahead of a new open: %d (%v), want 1: the orphan past its deadline does not count, the early one does", ahead, err)
	}
}

func TestReleaseLockIsSeparateFromOperationsAndRecordUpdates(t *testing.T) {
	st := newTestStore(t)
	const id = "session"
	createTestSession(t, st, Session{ID: id, State: Releasing})
	createTestSession(t, st, Session{ID: "other", State: Releasing})

	stopOp, err := st.Begin(id, "build")
	if err != nil {
		t.Fatal(err)
	}
	defer stopOp()

	otherClient, err := New(st.Root)
	if err != nil {
		t.Fatal(err)
	}
	assertReleaseExcludesAnother := func() {
		t.Helper()
		release, err := otherClient.BeginRelease(id)
		if err != nil {
			t.Fatalf("an ongoing build blocked release: %v", err)
		}
		defer release()
		unexpected, err := st.BeginRelease(id)
		if unexpected != nil {
			unexpected()
		}
		var busy ErrBusy
		if !errors.As(err, &busy) || busy.ID != id || busy.Holder != "release" {
			t.Fatalf("second release = %v, want ErrBusy from the release lock for %q", err, id)
		}
		otherRelease, err := st.BeginRelease("other")
		if err != nil {
			t.Fatalf("release of a different session: %v", err)
		}
		defer otherRelease()
		if _, err := st.Update(id, func(s *Session) error { s.State = Closed; return nil }); err != nil {
			t.Fatalf("record update while releasing: %v", err)
		}
	}
	assertReleaseExcludesAnother()
	again, err := st.BeginRelease(id)
	if err != nil {
		t.Fatalf("release lock was not freed: %v", err)
	}
	again()
	got, err := st.Get(id)
	if err != nil || got.State != Closed {
		t.Fatalf("record update while releasing did not persist: %+v, %v", got, err)
	}
}

func TestTryLockFileReportsBusyAndCanBeReacquired(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.lock")
	unlock, busy, err := TryLockFile(path)
	if err != nil || busy || unlock == nil {
		t.Fatalf("initial acquisition: busy=%v, error=%v", busy, err)
	}
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()
	second, busy, err := TryLockFile(path)
	if err != nil || !busy || second != nil {
		t.Fatalf("contended acquisition: busy=%v, error=%v", busy, err)
	}
	unlock()
	unlock = nil
	again, busy, err := TryLockFile(path)
	if err != nil || busy || again == nil {
		t.Fatalf("reacquisition: busy=%v, error=%v", busy, err)
	}
	again()
}

func holdRecordLock(t *testing.T, dir string) func() {
	t.Helper()
	unlock, busy, err := TryLockFile(filepath.Join(dir, ".record.lock"))
	if err != nil || busy {
		t.Fatalf("could not hold record lock: %v, busy=%v", err, busy)
	}
	unlock = sync.OnceFunc(unlock)
	t.Cleanup(unlock)
	return unlock
}

func TestRoomOperationsStopWaitingForRecordLocksAtDeadline(t *testing.T) {
	for _, operation := range []string{"reserve", "promote", "enqueue"} {
		for _, perSession := range []bool{false, true} {
			if perSession && operation == "reserve" {
				continue
			}
			name := operation + "/store lock"
			if perSession {
				name = operation + "/session lock"
			}
			t.Run(name, func(t *testing.T) {
				st := newTestStore(t)
				now := time.Now()
				x := &Session{ID: "waiting", State: Preparing, Backend: "android", Created: now}
				if operation == "promote" {
					x.AdmissionPending, x.Waiting = true, &RoomWaiting{Since: now}
				}
				if operation != "reserve" {
					createTestSession(t, st, *x)
				}
				dir := st.Root
				if perSession {
					dir = st.Dir(x.ID)
				}
				unlock := holdRecordLock(t, dir)
				ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
				defer cancel()
				result := make(chan error, 1)
				go func() {
					var err error
					switch operation {
					case "reserve":
						err = st.ReserveWaiting(ctx, x, 1, nil, true)
					case "promote":
						_, err = st.Promote(ctx, x.ID, 1, nil)
					case "enqueue":
						_, err = st.EnqueueDevice(ctx, x.ID)
					}
					result <- err
				}()
				select {
				case err := <-result:
					if !errors.Is(err, context.DeadlineExceeded) {
						t.Fatalf("contended operation returned %v", err)
					}
				case <-time.After(700 * time.Millisecond):
					unlock()
					select {
					case <-result:
					case <-time.After(time.Second):
						t.Fatal("operation did not finish after unlocking")
					}
					t.Fatal("operation waited for the lock after its deadline")
				}
				live, err := st.List(true)
				if err != nil {
					t.Fatal(err)
				}
				if operation == "reserve" {
					if len(live) != 0 {
						t.Fatalf("reservation published after timeout: %v", sessionIDs(live))
					}
				} else if len(live) != 1 || live[0].AdmissionPending != x.AdmissionPending || live[0].DeviceQueued != nil {
					t.Fatalf("operation changed session after timeout: %+v", live)
				}
			})
		}
	}
}

func TestPromoteAdmitsWhenRecordLockIsFreedBeforeDeadline(t *testing.T) {
	st := newTestStore(t)
	now := time.Now()
	createTestSession(t, st, Session{ID: "waiting", State: Preparing, Created: now, AdmissionPending: true, Waiting: &RoomWaiting{Since: now}})
	unlock := holdRecordLock(t, st.Root)
	timer := time.AfterFunc(50*time.Millisecond, unlock)
	defer timer.Stop()
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if _, err := st.Promote(ctx, "waiting", 1, nil); err != nil {
		t.Fatal(err)
	}
	x, err := st.Get("waiting")
	if err != nil || x.AdmissionPending || x.Waiting != nil {
		t.Fatalf("promotion did not claim the slot: %+v, %v", x, err)
	}
}

func TestPromoteDoesNotCommitWhenAdmissionCheckOutlastsDeadline(t *testing.T) {
	st := newTestStore(t)
	now := time.Now()
	createTestSession(t, st, Session{ID: "waiting", State: Preparing, Created: now, AdmissionPending: true, Waiting: &RoomWaiting{Since: now}})
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	_, err := st.Promote(ctx, "waiting", 1, func(Actor) error {
		<-ctx.Done()
		return nil
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("promotion returned %v", err)
	}
	x, err := st.Get("waiting")
	if err != nil || !x.AdmissionPending || x.Waiting == nil {
		t.Fatalf("promotion granted an expired session a slot: %+v, %v", x, err)
	}
}
