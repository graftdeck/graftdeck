package panel

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/store"
)

type frontEngine struct {
	fake
	app backend.ForegroundApp
}

func (b *frontEngine) ForegroundApp(context.Context, backend.Device) (backend.ForegroundApp, error) {
	return b.app, nil
}

func (b *frontEngine) AppLog(ctx context.Context, _ backend.Device, bundle string, lines int, follow bool, w io.Writer) error {
	fmt.Fprintf(w, "%s says hi (%d lines, follow %t)\n", bundle, lines, follow)
	<-ctx.Done()
	return ctx.Err()
}

// A viewer sees which app is in front and follows its log without naming it: the Logs pane's default.
func TestForegroundAppAndItsLogStream(t *testing.T) {
	f := fixture(t)
	_, cred := f.member(t, identity.Viewer)
	f.Manager.Backends["fake"] = &frontEngine{app: backend.ForegroundApp{ID: "lab.front", PID: 42, Name: "Front"}}
	s, err := f.Manager.Up(t.Context(), store.Actor{Org: f.org}, "", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	base := "/api/sessions/" + s.ID
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, f.req("GET", base+"/foreground", cred, ""))
	var got struct{ App backend.ForegroundApp }
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.App != (backend.ForegroundApp{ID: "lab.front", PID: 42, Name: "Front"}) {
		t.Fatalf("foreground: %d %s", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	f.h.ServeHTTP(w, f.req("GET", base, cred, ""))
	if !strings.Contains(w.Body.String(), `"foreground":true`) {
		t.Fatalf("caps do not offer the app in front: %s", w.Body)
	}
	w = httptest.NewRecorder()
	f.h.ServeHTTP(w, f.req("GET", base+"/applog", cred, ""))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("applog with neither a bundle nor foreground: %d", w.Code)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	w = httptest.NewRecorder()
	f.h.ServeHTTP(w, f.req("GET", base+"/applog?foreground=1&lines=400", cred, "").WithContext(ctx))
	body := w.Body.String()
	for _, want := range []string{`data: "── lab.front in front (pid 42) ──"`, `data: "lab.front says hi (400 lines, follow true)"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("stream lacks %q:\n%s", want, body)
		}
	}
}

// An engine that cannot tell the app in front says so instead of streaming nothing.
func TestForegroundAppOnAnEngineWithoutIt(t *testing.T) {
	f := fixture(t)
	_, cred := f.member(t, identity.Viewer)
	s, err := f.Manager.Up(t.Context(), store.Actor{Org: f.org}, "", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, f.req("GET", "/api/sessions/"+s.ID+"/foreground", cred, ""))
	if w.Code < 400 || !strings.Contains(w.Body.String(), "the app in front") {
		t.Fatalf("foreground on the fake engine: %d %s", w.Code, w.Body)
	}
}
