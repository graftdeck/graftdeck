package session

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/store"
)

var (
	sam = store.Actor{Kind: "human", Name: "sam@example.com", Owner: "user:sam"}
	kim = store.Actor{Kind: "human", Name: "kim@example.com", Owner: "user:kim"}
)

// heldFake answers device tools at once, except "slow", which acts until its context ends, and "wait", which looks
// until looked closes.
type heldFake struct {
	*toolFake
	started chan struct{}
	looked  chan struct{}
}

func (f *heldFake) CallDeviceTool(ctx context.Context, d backend.Device, name string, args map[string]any) (json.RawMessage, error) {
	switch name {
	case "slow":
		close(f.started)
		<-ctx.Done()
		return nil, ctx.Err()
	case "slow_batch": // as Android's batch: a result that says what had run
		close(f.started)
		<-ctx.Done()
		return json.RawMessage(`{"content":[{"type":"text","text":"1 tap: Input sent\n2 tap: not run"}],"isError":true}`), nil
	case "wait":
		close(f.started)
		select {
		case <-f.looked:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return f.toolFake.CallDeviceTool(ctx, d, name, args)
}

func newHeldManager(t *testing.T) (*Manager, *heldFake, string) {
	t.Helper()
	f := &heldFake{toolFake: &toolFake{fakeBackend: &fakeBackend{}, answers: map[string]string{}, failing: map[string]bool{}}, started: make(chan struct{}), looked: make(chan struct{})}
	m := newTestManager(t, f)
	m.WatchTools = []string{"snapshot", "screenshot", "app_logs", "wait"}
	return m, f, up(t, m).ID
}

func isHeld(err error) bool { return errors.As(err, new(ErrHeld)) }

// While a person has the device every way an agent acts on it is refused with who and until when; looking works, and
// so does everything the people in the browser do. After the hand-back the agent acts again.
func TestTakeOverStopsAgentsFromActing(t *testing.T) {
	m, _, id := newHeldManager(t)
	ctx := t.Context()
	if _, err := m.TakeOver(ctx, agent, id); !errors.Is(err, ErrPersonOnly) {
		t.Fatalf("an agent took the device over: %v", err)
	}
	s, err := m.TakeOver(ctx, sam, id)
	if err != nil || s.Held(time.Now()) == nil || s.Control.By != "user:sam" {
		t.Fatalf("take over: %+v, %v", s, err)
	}
	if left := time.Until(s.Control.Until); left < 29*time.Minute || left > 30*time.Minute {
		t.Fatalf("held for %s, want the default 30m", left)
	}

	acts := map[string]func(store.Actor) error{
		"tap": func(a store.Actor) error { _, err := m.CallDeviceTool(ctx, a, id, "tap", map[string]any{}); return err },
		"batch": func(a store.Actor) error {
			_, err := m.CallDeviceTool(ctx, a, id, "batch", map[string]any{})
			return err
		},
		"relaunching logs": func(a store.Actor) error {
			_, err := m.CallDeviceTool(ctx, a, id, "app_logs", map[string]any{"relaunch": true})
			return err
		},
		"app action": func(a store.Actor) error { return m.AppAction(ctx, a, id, "terminate", "lab.x") },
		"WebDriver": func(a store.Actor) error {
			done, err := m.BeginWebDriverCommand(ctx, a, id, false)
			if err == nil {
				done()
			}
			return err
		},
		"attach":    func(a store.Actor) error { return m.StillFree(id, a, "WebDriver session") },
		"live link": func(a store.Actor) error { return m.refuseHeldLink(id, a, true) },
	}
	for name, act := range acts {
		if err := act(agent); !isHeld(err) || !strings.Contains(err.Error(), "sam@example.com") {
			t.Errorf("%s by an agent on a held device: %v", name, err)
		}
		if err := act(kim); isHeld(err) {
			t.Errorf("%s by a person was refused: %v", name, err)
		}
	}
	if _, err := m.Run(ctx, agent, id, "", nil); !isHeld(err) {
		t.Errorf("run: %v", err)
	}
	if err := m.Down(ctx, agent, id, "done"); !isHeld(err) {
		t.Errorf("an agent closed a held session: %v", err)
	}
	for _, tool := range []string{"snapshot", "screenshot", "app_logs"} {
		if _, err := m.CallDeviceTool(ctx, agent, id, tool, map[string]any{}); err != nil {
			t.Errorf("%s only looks: %v", tool, err)
		}
	}
	if done, err := m.BeginWebDriverCommand(ctx, agent, id, true); err != nil {
		t.Errorf("a WebDriver command that looks: %v", err)
	} else {
		done()
	}
	if err := m.refuseHeldLink(id, agent, false); err != nil {
		t.Errorf("a watch-only link: %v", err)
	}
	if log := eventsText(t, m, id); !strings.Contains(log, "control.take") || !strings.Contains(log, "control.refused") {
		t.Errorf("the timeline misses the hold or the refusals: %s", log)
	}

	if _, err := m.HandBack(ctx, agent, id); !errors.Is(err, ErrPersonOnly) {
		t.Fatalf("an agent ended the hold: %v", err)
	}
	if s, err := m.HandBack(ctx, sam, id); err != nil || s.Control != nil {
		t.Fatalf("hand back: %+v, %v", s, err)
	}
	if _, err := m.CallDeviceTool(ctx, agent, id, "tap", map[string]any{}); err != nil {
		t.Fatalf("after the hand-back: %v", err)
	}
	if err := m.Down(ctx, agent, id, "done"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.TakeOver(ctx, sam, id); err == nil {
		t.Fatal("took over a closed session")
	}
}

// A call already under way stops when a person takes the device over, and its error says why, also when the engine
// answers a failed result instead of an error.
func TestTakeOverStopsACallUnderWay(t *testing.T) {
	for _, tool := range []string{"slow", "slow_batch"} {
		m, f, id := newHeldManager(t)
		failed := make(chan error, 1)
		go func() {
			_, err := m.CallDeviceTool(context.Background(), agent, id, tool, map[string]any{})
			failed <- err
		}()
		<-f.started
		if _, err := m.TakeOver(t.Context(), sam, id); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-failed:
			if !isHeld(err) {
				t.Fatalf("%s: the stopped call says %v", tool, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: the agent's call went on after the take-over", tool)
		}
		if m.ops.agents[id] != nil {
			t.Fatalf("%s: the stopped call is still registered", tool)
		}
	}
}

// A call that only looks goes on through the take-over.
func TestTakeOverLeavesACallThatLooks(t *testing.T) {
	m, f, id := newHeldManager(t)
	ended := make(chan error, 1)
	go func() {
		_, err := m.CallDeviceTool(context.Background(), agent, id, "wait", map[string]any{})
		ended <- err
	}()
	<-f.started
	if _, err := m.TakeOver(t.Context(), sam, id); err != nil {
		t.Fatal(err)
	}
	close(f.looked)
	if err := <-ended; err != nil {
		t.Fatalf("a call that looks ended with %v", err)
	}
}

// A person extends their own hold; another person has to hand it back first; it ends by itself.
func TestHoldBelongsToOnePersonAndEnds(t *testing.T) {
	m, _, id := newHeldManager(t)
	m.HoldTTL = time.Hour
	ctx := t.Context()
	first, err := m.TakeOver(ctx, sam, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.TakeOver(ctx, kim, id); !isHeld(err) {
		t.Fatalf("a second person took a held device: %v", err)
	}
	again, err := m.TakeOver(ctx, sam, id)
	if err != nil || !again.Control.Since.Equal(first.Control.Since) || again.Control.Until.Before(first.Control.Until) {
		t.Fatalf("extending: %+v, %v", again.Control, err)
	}
	if _, err := m.HandBack(ctx, kim, id); err != nil {
		t.Fatalf("a person who may drive the session hands it back: %v", err)
	}
	if _, err := m.TakeOver(ctx, kim, id); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Store.Update(id, func(x *store.Session) error { x.Control.Until = time.Now().Add(-time.Second); return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := m.CallDeviceTool(ctx, agent, id, "tap", map[string]any{}); err != nil {
		t.Fatalf("an expired hold still refuses: %v", err)
	}
}

// Idle closing leaves a held device alone; max_lifetime still ends it.
func TestIdleClosingSparesAHeldDevice(t *testing.T) {
	m, _, id := newHeldManager(t)
	if _, err := m.TakeOver(t.Context(), sam, id); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Store.Update(id, func(x *store.Session) error {
		x.Created, x.LastActive = time.Now().Add(-3*time.Hour), time.Now().Add(-3*time.Hour)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	m.IdleTimeout = time.Hour
	if n, err := m.Reap(t.Context(), time.Hour); n != 0 || err != nil {
		t.Fatalf("closed %d held sessions, %v", n, err)
	}
	m.MaxLifetime = 2 * time.Hour
	if n, err := m.Reap(t.Context(), time.Hour); n != 1 || err != nil {
		t.Fatalf("max_lifetime closed %d, %v", n, err)
	}
}
