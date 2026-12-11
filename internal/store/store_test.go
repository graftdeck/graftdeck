package store

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func TestSaveGetNormalizesMaps(t *testing.T) {
	st, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	x := &Session{ID: NewID(), State: Ready, Created: time.Now(), LastActive: time.Now()}
	if err := st.Create(x); err != nil {
		t.Fatal(err)
	}
	got, err := st.Get(x.ID)
	if err != nil {
		t.Fatal(err)
	}
	// a loaded session must be writable without nil-map panics (omitempty drops empty maps)
	got.Stats["builds"] = 1
	got.Endpoints["device"] = "X"
	if err := st.Save(got); err != nil {
		t.Fatal(err)
	}
}

func TestStaleAndPrune(t *testing.T) {
	st, _ := New(t.TempDir())
	old := time.Now().Add(-2 * time.Hour)
	stuck := &Session{ID: "a", State: Preparing, Created: old, LastActive: old}
	fresh := &Session{ID: "b", State: Preparing, Created: time.Now(), LastActive: time.Now()}
	closedAt := time.Now().Add(-48 * time.Hour)
	done := &Session{ID: "c", State: Closed, Created: old, LastActive: old, Closed: &closedAt}
	for _, x := range []*Session{stuck, fresh, done} {
		if err := st.Create(x); err != nil {
			t.Fatal(err)
		}
	}
	stale, err := st.Stale(time.Hour)
	if err != nil || len(stale) != 1 || stale[0].ID != "a" {
		t.Fatalf("stale = %v %v, want only a", stale, err)
	}
	n, err := st.Prune(24 * time.Hour)
	if err != nil || n != 1 {
		t.Fatalf("prune removed %d (%v), want 1", n, err)
	}
	if _, err := st.Get("c"); err == nil {
		t.Fatal("c should be pruned")
	}
}

// One operation per session across processes: a second Begin fails at once and names the running operation.
func TestBeginIsExclusiveAndNamesTheHolder(t *testing.T) {
	st, _ := New(t.TempDir())
	s := &Session{ID: NewID(), State: Ready}
	if err := st.Create(s); err != nil {
		t.Fatal(err)
	}
	done, err := st.Begin(s.ID, "run")
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.Begin(s.ID, "screenshot")
	var busy ErrBusy
	if !errors.As(err, &busy) || !strings.HasPrefix(busy.Holder, "run (pid ") {
		t.Fatalf("second Begin: %v", err)
	}
	done()
	again, err := st.Begin(s.ID, "screenshot")
	if err != nil {
		t.Fatalf("after release: %v", err)
	}
	again()
}

// Update re-reads the record: a change made by someone else in between is kept.
func TestUpdateKeepsOtherWriters(t *testing.T) {
	st, _ := New(t.TempDir())
	s := &Session{ID: NewID(), State: Ready, Stats: map[string]any{}}
	st.Create(s)
	if _, err := st.Update(s.ID, func(x *Session) error { x.State = Closed; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Update(s.ID, func(x *Session) error { x.Stats["n"] = 1; return nil }); err != nil {
		t.Fatal(err)
	}
	got, _ := st.Get(s.ID)
	if got.State != Closed || got.Stats["n"] != float64(1) {
		t.Fatalf("%+v", got)
	}
}

// A session opening in a process that died is stale at once, not after idle_timeout.
func TestStaleFindsDeadWorkers(t *testing.T) {
	st, _ := New(t.TempDir())
	host, _ := os.Hostname()
	dead := &Session{ID: NewID(), State: Preparing, LastActive: time.Now(), Worker: fmt.Sprintf("%s:%d", host, 1<<22-3)}
	alive := &Session{ID: NewID(), State: Preparing, LastActive: time.Now(), Worker: ThisWorker()}
	remote := &Session{ID: NewID(), State: Preparing, LastActive: time.Now(), Worker: "elsewhere:1"}
	for _, s := range []*Session{dead, alive, remote} {
		st.Create(s)
	}
	l, err := st.Stale(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(l) != 1 || l[0].ID != dead.ID {
		t.Fatalf("stale %d sessions, want only the dead worker's", len(l))
	}
}
