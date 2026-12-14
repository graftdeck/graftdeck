package panel

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
)

// hostedFake is an engine that hosts a system: it remembers the input it was given and serves a fixed picture.
type hostedFake struct {
	*fake
	got  []backend.InputEvent
	fail error
	q    int
}

func (h *hostedFake) Name() string { return "mac" }
func (h *hostedFake) HostedInput(_ context.Context, ev []backend.InputEvent) error {
	if h.fail != nil {
		return h.fail
	}
	h.got = append(h.got, ev...)
	return nil
}
func (h *hostedFake) HostedFrame(_ context.Context, w io.Writer, quality int) error {
	h.q = quality
	_, err := w.Write([]byte("\xff\xd8jpeg"))
	return err
}

func TestHostedInputAndFrameAreForAdminsAndPassEventsOn(t *testing.T) {
	e := newEnv(t)
	mac := &hostedFake{fake: &fake{}}
	e.m.Backends["mac"] = mac
	dev := e.member(t, "dev@example.com", identity.Developer)

	// what the page may offer: the plain fake hosts nothing, "mac" takes input and gives frames
	var info map[string]bool
	code, b, _ := e.send(t, e.owner, "GET", "/api/backends/mac/hosted", nil)
	if json.Unmarshal(b, &info); code != 200 || !info["input"] || !info["frame"] {
		t.Fatalf("info: %d %s", code, b)
	}
	code, b, _ = e.send(t, e.owner, "GET", "/api/backends/fake/hosted", nil)
	if json.Unmarshal(b, &info); code != 200 || info["input"] || info["frame"] {
		t.Fatalf("info of an engine without a hosted system: %d %s", code, b)
	}

	// a developer may not drive the installation's hosted system
	events := map[string]any{"events": []map[string]any{{"type": "click", "x": 10, "y": 20}, {"type": "key", "keys": []string{"MetaLeft", "Space"}}, {"type": "text", "text": "hi"}}}
	if code, b, _ := e.send(t, dev, "POST", "/api/backends/mac/hosted/input", events); code != http.StatusForbidden {
		t.Fatalf("developer: %d %s", code, b)
	}
	if code, _, _ := e.send(t, dev, "GET", "/api/backends/mac/hosted/frame", nil); code != http.StatusForbidden {
		t.Fatalf("developer frame: %d", code)
	}
	if len(mac.got) != 0 {
		t.Fatal("events reached the engine without permission")
	}

	// the admin's events arrive in order, unchanged
	code, b, _ = e.send(t, e.owner, "POST", "/api/backends/mac/hosted/input", events)
	if code != 200 || !strings.Contains(string(b), `"sent":3`) {
		t.Fatalf("input: %d %s", code, b)
	}
	if len(mac.got) != 3 || mac.got[0].Type != "click" || mac.got[0].X == nil || *mac.got[0].X != 10 || *mac.got[0].Y != 20 ||
		strings.Join(mac.got[1].Keys, "+") != "MetaLeft+Space" || mac.got[2].Text != "hi" {
		t.Fatalf("events: %+v", mac.got)
	}

	// nothing to send, an engine that cannot, and the engine's own refusal all say so
	if code, b, _ := e.send(t, e.owner, "POST", "/api/backends/mac/hosted/input", map[string]any{"events": []any{}}); code != http.StatusBadRequest {
		t.Fatalf("empty batch: %d %s", code, b)
	}
	if code, b, _ := e.send(t, e.owner, "POST", "/api/backends/fake/hosted/input", events); code == 200 || !strings.Contains(string(b), "takes no pointer or keyboard input") {
		t.Fatalf("engine without input: %d %s", code, b)
	}
	mac.fail = errors.New("the hosted system is stopped")
	if code, b, _ := e.send(t, e.owner, "POST", "/api/backends/mac/hosted/input", events); code == 200 || !strings.Contains(string(b), "the hosted system is stopped") {
		t.Fatalf("engine error: %d %s", code, b)
	}

	// the frame is a JPEG, never cached, with the quality kept inside its range
	req, _ := http.NewRequest("GET", e.srv.URL+"/api/backends/mac/hosted/frame?q=5", nil)
	req.AddCookie(e.owner)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "image/jpeg" || res.Header.Get("Cache-Control") != "no-store" || !strings.HasPrefix(string(body), "\xff\xd8") || mac.q != 30 {
		t.Fatalf("frame: %d %q %q quality %d", res.StatusCode, res.Header.Get("Content-Type"), res.Header.Get("Cache-Control"), mac.q)
	}
	if code, b, _ := e.send(t, e.owner, "GET", "/api/backends/fake/hosted/frame", nil); code == 200 || !strings.Contains(string(b), "no quick picture") {
		t.Fatalf("frame of an engine without one: %d %s", code, b)
	}
}

// The setup key is the machine's own key: it opens the API from the machine itself and from nowhere else, not even
// through a proxy that runs on the machine.
func TestSetupKeyWorksOnlyOnTheMachineItself(t *testing.T) {
	e := newEnv(t)
	h := e.s.Handler()
	get := func(remote string, hdr map[string]string) int {
		r := httptest.NewRequest("GET", "/api/admin/users", nil)
		r.RemoteAddr = remote
		r.Header.Set("Authorization", "Bearer "+token)
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if c := get("127.0.0.1:50000", nil); c != http.StatusOK {
		t.Fatalf("from the machine itself: %d", c)
	}
	if c := get("[::1]:50000", nil); c != http.StatusOK {
		t.Fatalf("from the machine itself over IPv6: %d", c)
	}
	for name, c := range map[string]int{
		"another machine":            get("203.0.113.9:50000", nil),
		"a private network address":  get("100.64.0.7:50000", nil),
		"through a local proxy":      get("127.0.0.1:50000", map[string]string{"X-Forwarded-For": "203.0.113.9"}),
		"through a proxy (RFC 7239)": get("127.0.0.1:50000", map[string]string{"Forwarded": "for=203.0.113.9"}),
	} {
		if c != http.StatusUnauthorized {
			t.Errorf("%s: the setup key was accepted (%d)", name, c)
		}
	}
	// creating the first account with the code still works from anywhere: that is what the code is for
	b := newBareEnv(t)
	r := httptest.NewRequest("POST", "/api/auth/setup", strings.NewReader(`{"code":"`+token+`","email":"o@example.com","name":"O","password":"owner password!","org":"T"}`))
	r.RemoteAddr = "203.0.113.9:50000"
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "http://"+r.Host)
	w := httptest.NewRecorder()
	b.s.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("first account from another machine: %d %s", w.Code, w.Body.String())
	}
}

type stoppableHosted struct {
	*hostedFake
	can bool
}

func (s *stoppableHosted) CanStopGuest() bool { return s.can }

// The page offers Stop macOS only where the hosted system can be stopped (xnulinux in vmapple mode).
func TestHostedInfoSaysWhetherTheGuestCanStop(t *testing.T) {
	e := newEnv(t)
	vm := &stoppableHosted{hostedFake: &hostedFake{fake: &fake{}}, can: true}
	e.m.Backends["mac"] = vm
	var info map[string]bool
	if code, b, _ := e.send(t, e.owner, "GET", "/api/backends/mac/hosted", nil); json.Unmarshal(b, &info) != nil || code != 200 || !info["stop"] {
		t.Fatalf("vmapple guest: %d %s", code, b)
	}
	vm.can = false
	info = nil
	if code, b, _ := e.send(t, e.owner, "GET", "/api/backends/mac/hosted", nil); json.Unmarshal(b, &info) != nil || code != 200 || info["stop"] {
		t.Fatalf("module-hosted macOS: %d %s", code, b)
	}
}
