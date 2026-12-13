package store

import (
	"errors"
	"testing"
)

// A hosted stop and the admission of its engine's sessions exclude each other, also through a second Store on the
// same folder (another Graftdeck process: its own open files, so its own flock): no session of the engine is
// reserved while the stop holds its lock, a second stop is refused, other engines are not touched, and a session
// reserved before the stop is in the count the stop checks.
func TestHostedStopExcludesAdmission(t *testing.T) {
	st := newTestStore(t)
	other := &Store{Root: st.Root}
	release, err := st.BeginHostedStop("mac", func(live []*Session) error {
		if len(live) != 0 {
			t.Fatalf("live sessions of mac: %v", sessionIDs(live))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var stopping HostedStoppingError
	if err := other.Reserve(&Session{ID: "mac1", Backend: "mac", State: Preparing}, 0, nil); !errors.As(err, &stopping) || stopping.Backend != "mac" {
		t.Fatalf("a session of the stopping engine: %v", err)
	}
	if _, err := other.Get("mac1"); err == nil {
		t.Fatal("a refused session was recorded")
	}
	if _, err := other.BeginHostedStop("mac", func([]*Session) error { return nil }); !errors.As(err, &stopping) {
		t.Fatalf("a second stop: %v", err)
	}
	if err := other.Reserve(&Session{ID: "sim1", Backend: "x86sim", State: Preparing}, 0, nil); err != nil {
		t.Fatalf("another engine's session: %v", err)
	}
	release()

	if err := other.Reserve(&Session{ID: "mac1", Backend: "mac", State: Preparing}, 0, nil); err != nil {
		t.Fatalf("after the stop: %v", err)
	}
	open := errors.New("open")
	if _, err := st.BeginHostedStop("mac", func(live []*Session) error {
		if len(live) != 1 || live[0].ID != "mac1" {
			t.Fatalf("live sessions of mac: %v", sessionIDs(live))
		}
		return open
	}); !errors.Is(err, open) {
		t.Fatalf("a stop with an open session: %v", err)
	}
	// a refused stop holds nothing
	if err := other.Reserve(&Session{ID: "mac2", Backend: "mac", State: Preparing}, 0, nil); err != nil {
		t.Fatalf("after a refused stop: %v", err)
	}
}
