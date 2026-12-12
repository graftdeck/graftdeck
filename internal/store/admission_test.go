package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestReserveCountsSessionsThatStillHoldDevices(t *testing.T) {
	st := newTestStore(t)
	for _, record := range []Session{
		{ID: "archived", State: Closed},
		{ID: "failed", State: Failed},
		{ID: "pending", State: Releasing},
	} {
		createTestSession(t, st, record)
	}
	next := &Session{ID: "new", State: Preparing}
	err := st.Reserve(next, 1, nil)
	var limit LimitError
	if !errors.As(err, &limit) || limit.Error() != "installation limit of 1 live sessions reached" {
		t.Fatalf("reserve at capacity = %v", err)
	}
	if _, err := os.Stat(st.Dir(next.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rejected reservation left a session directory: %v", err)
	}

	if _, err := st.Update("pending", func(s *Session) error { s.State = Closed; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := st.Reserve(next, 1, nil); err != nil {
		t.Fatalf("archive should free a slot: %v", err)
	}
	live, err := st.LiveForAdmission()
	if err != nil || len(live) != 1 || live[0].ID != next.ID {
		t.Fatalf("live admission records = %v, %v", sessionIDs(live), err)
	}
}

func TestReserveAppliesActorAdmissionWithoutInstallationLimit(t *testing.T) {
	st := newTestStore(t)
	allowed := Actor{Org: "team", Owner: "user:member"}
	denied := errors.New("actor lacks access to this team")
	admit := func(actor Actor) error {
		if actor != allowed {
			return denied
		}
		return nil
	}
	outsider := &Session{ID: "outsider", State: Preparing, Actor: Actor{Org: "team", Owner: "user:outsider"}}
	if err := st.Reserve(outsider, 0, admit); !errors.Is(err, denied) {
		t.Fatalf("reserve as outsider = %v, want admission error", err)
	}
	for _, id := range []string{"one", "two"} {
		if err := st.Reserve(&Session{ID: id, State: Preparing, Actor: allowed}, 0, admit); err != nil {
			t.Fatalf("reserve %s with no installation limit: %v", id, err)
		}
	}
	live, err := st.LiveForAdmission()
	ids := sessionIDs(live)
	slices.Sort(ids)
	if err != nil || !slices.Equal(ids, []string{"one", "two"}) {
		t.Fatalf("live admission records = %v, %v", ids, err)
	}
}

func TestReserveFailsClosedWhenItCannotReadARecord(t *testing.T) {
	st := newTestStore(t)
	createTestSession(t, st, Session{ID: "unreadable", State: Ready})
	if err := os.WriteFile(filepath.Join(st.Dir("unreadable"), "session.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	next := &Session{ID: "new", State: Preparing}
	err := st.Reserve(next, 2, nil)
	var syntaxErr *json.SyntaxError
	if !errors.As(err, &syntaxErr) {
		t.Fatalf("reserve with corrupt record = %v, want a JSON syntax error", err)
	}
	if got, err := st.List(true); err != nil || len(got) != 0 {
		t.Fatalf("ordinary listing with corrupt record = %v, %v", sessionIDs(got), err)
	}
	if _, err := os.Stat(st.Dir(next.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("reservation with corrupt record left a session directory: %v", err)
	}
	if err := st.Save(&Session{ID: "unreadable", State: Ready}); err != nil {
		t.Fatal(err)
	}
	if err := st.Reserve(next, 2, nil); err != nil {
		t.Fatalf("reserve after repairing the unreadable record: %v", err)
	}
}

func TestConcurrentReservationsRespectInstallationLimit(t *testing.T) {
	st := newTestStore(t)
	const attempts, capacity = 8, 3
	start := make(chan struct{})
	results := make(chan error, attempts)
	for i := range attempts {
		client, err := New(st.Root)
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			<-start
			results <- client.Reserve(&Session{ID: fmt.Sprintf("session-%d", i), State: Preparing}, capacity, nil)
		}()
	}
	close(start)
	accepted := 0
	for range attempts {
		err := <-results
		var limit LimitError
		switch {
		case err == nil:
			accepted++
		case !errors.As(err, &limit):
			t.Errorf("unexpected reservation error: %v", err)
		}
	}
	live, err := st.LiveForAdmission()
	if err != nil || accepted != capacity || len(live) != capacity {
		t.Fatalf("accepted %d, stored %d (%v), want exactly %d", accepted, len(live), err, capacity)
	}
}
