package panel

import (
	"context"
	"net/http"
	"strings"
	"testing"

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
