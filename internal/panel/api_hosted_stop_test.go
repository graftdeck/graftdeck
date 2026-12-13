package panel

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/store"
)

// stoppableFake hosts a system that can be shut down (xnulinux's vmapple guest).
type stoppableFake struct {
	*fake
	stops int
}

func (h *stoppableFake) Name() string { return "mac" }
func (h *stoppableFake) StopGuest(context.Context) error {
	h.stops++
	return nil
}

func TestHostedStopIsForAdminsAndWaitsForOpenSessions(t *testing.T) {
	e := newEnv(t)
	mac := &stoppableFake{fake: &fake{}}
	e.m.Backends["mac"] = mac
	dev := e.member(t, "dev@example.com", identity.Developer)
	if code, _, _ := e.send(t, dev, "POST", "/api/backends/mac/hosted/stop", nil); code != http.StatusForbidden {
		t.Fatalf("a developer stopped the hosted system: %d", code)
	}
	if err := e.m.Store.Create(&store.Session{ID: "open1", Org: e.org, Backend: "mac", State: store.Ready}); err != nil {
		t.Fatal(err)
	}
	if code, b, _ := e.send(t, e.owner, "POST", "/api/backends/mac/hosted/stop", nil); code != http.StatusBadRequest ||
		!strings.Contains(string(b), "close the 1 open mac session(s) first") || mac.stops != 0 {
		t.Fatalf("stop with an open session: %d %s (stops %d)", code, b, mac.stops)
	}
	open, _ := e.m.Store.Get("open1")
	open.State = store.Closed
	if err := e.m.Store.Save(open); err != nil {
		t.Fatal(err)
	}
	if code, b, _ := e.send(t, e.owner, "POST", "/api/backends/mac/hosted/stop", nil); code != http.StatusOK || mac.stops != 1 {
		t.Fatalf("stop: %d %s (stops %d)", code, b, mac.stops)
	}
	if code, _, _ := e.send(t, e.owner, "POST", "/api/backends/fake/hosted/stop", nil); code != http.StatusNotImplemented {
		t.Fatalf("stop of an engine that hosts nothing: %d", code)
	}
}

// blockingStopFake's guest stops when the test lets it.
type blockingStopFake struct {
	*fake
	entered, release chan struct{}
}

func (h *blockingStopFake) Name() string { return "mac" }
func (h *blockingStopFake) StopGuest(context.Context) error {
	close(h.entered)
	<-h.release
	return nil
}

// From the open-session count until the guest has stopped, no session of the engine is admitted (it would create its
// simulator in a guest about to shut down), and a second stop is refused; other engines open sessions as before.
func TestHostedStopHoldsAdmissionUntilTheGuestStopped(t *testing.T) {
	e := newEnv(t)
	mac := &blockingStopFake{fake: &fake{}, entered: make(chan struct{}), release: make(chan struct{})}
	e.m.Backends["mac"] = mac
	var once sync.Once
	letGo := func() { once.Do(func() { close(mac.release) }) }
	t.Cleanup(letGo) // before the panel's server closes: a failed check must not leave the stop waiting
	done := make(chan int, 1)
	go func() {
		resp, err := http.DefaultClient.Do(func() *http.Request {
			req, _ := http.NewRequest("POST", e.srv.URL+"/api/backends/mac/hosted/stop", nil)
			req.AddCookie(e.owner)
			req.Header.Set("Origin", e.srv.URL)
			return req
		}())
		if err != nil {
			done <- 0
			return
		}
		resp.Body.Close()
		done <- resp.StatusCode
	}()
	select {
	case <-mac.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the stop never reached the guest")
	}
	who := store.Actor{Kind: "user", Name: "Owner", Org: e.org, Owner: "user:owner"}
	var stopping store.HostedStoppingError
	if _, err := e.m.Prepare(who, "mac", backend.Target{}, ""); !errors.As(err, &stopping) {
		t.Fatalf("a session admitted while the guest stops: %v", err)
	}
	if code, b, _ := e.send(t, e.owner, "POST", "/api/sessions", map[string]any{"backend": "mac"}); code != http.StatusConflict || !strings.Contains(string(b), "being stopped") {
		t.Fatalf("the panel's new session while the guest stops: %d %s", code, b)
	}
	if code, b, _ := e.send(t, e.owner, "POST", "/api/backends/mac/hosted/stop", nil); code != http.StatusConflict {
		t.Fatalf("a second stop: %d %s", code, b)
	}
	if _, err := e.m.Prepare(who, "fake", backend.Target{}, ""); err != nil {
		t.Fatalf("another engine's session: %v", err)
	}
	letGo()
	if code := <-done; code != http.StatusOK {
		t.Fatalf("stop: %d", code)
	}
	if _, err := e.m.Prepare(who, "mac", backend.Target{}, ""); err != nil {
		t.Fatalf("a session after the stop: %v", err)
	}
}
