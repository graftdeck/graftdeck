package panel

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/session"
	"github.com/graftdeck/graftdeck/internal/store"
	"github.com/graftdeck/graftdeck/internal/uitree"
)

// inspectFake answers the device tools the Inspect tab and the biometric menu use, with a real x86sim capture or an
// Android dump, and records every call.
type inspectFake struct {
	*fake
	structured []byte
	shotWidth  int
	mu         sync.Mutex
	calls      []toolCall
	snapshot   func(context.Context) error
}

type toolCall struct {
	name string
	args map[string]any
}

func (f *inspectFake) DeviceTools(context.Context) ([]backend.ToolDef, error) { return nil, nil }

func (f *inspectFake) CallDeviceTool(ctx context.Context, _ backend.Device, name string, args map[string]any) (json.RawMessage, error) {
	f.mu.Lock()
	f.calls = append(f.calls, toolCall{name, args})
	f.mu.Unlock()
	text := func(s string) (json.RawMessage, error) {
		return json.Marshal(map[string]any{"content": []map[string]any{{"type": "text", "text": s}}})
	}
	switch name {
	case "snapshot":
		if f.snapshot != nil {
			if err := f.snapshot(ctx); err != nil {
				return nil, err
			}
		}
		return json.Marshal(map[string]any{"content": []map[string]any{{"type": "text", "text": "screen"}},
			"structuredContent": json.RawMessage(f.structured)})
	case "screenshot":
		var b bytes.Buffer
		png.Encode(&b, image.NewGray(image.Rect(0, 0, f.shotWidth, 10)))
		return json.Marshal(map[string]any{"content": []map[string]any{{"type": "image", "mimeType": "image/png",
			"data": base64.StdEncoding.EncodeToString(b.Bytes())}}})
	case "sim_biometric":
		if args["action"] == "enroll" && args["kind"] == "optic" {
			return json.Marshal(map[string]any{"content": []map[string]any{{"type": "text", "text": "no Optic ID here"}}, "isError": true})
		}
		return text(`{"biometric": "` + args["action"].(string) + `", "schema": 1}`)
	default:
		return text("ok")
	}
}

func (f *inspectFake) last() toolCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[len(f.calls)-1]
}

type inspectEnv struct {
	handler http.Handler
	server  *Server
	org     string
	user    string
	owner   *http.Cookie
}

func newInspectEnv(t *testing.T, f *inspectFake) *inspectEnv {
	t.Helper()
	root := t.TempDir()
	ids, err := identity.Open(filepath.Join(root, "identity.json"))
	if err != nil {
		t.Fatal(err)
	}
	user, org, err := ids.Setup("owner@example.com", "Owner", "owner password!", "Team")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.New(filepath.Join(root, "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	m := &session.Manager{Store: st, Backends: map[string]backend.Backend{"fake": f}, Default: "fake"}
	s := &Server{Manager: m, Identity: ids}
	e := &inspectEnv{handler: s.Handler(), server: s, org: org.ID, user: user.ID}
	e.owner = e.cookie(t, user)
	return e
}

func (e *inspectEnv) cookie(t *testing.T, user identity.User) *http.Cookie {
	t.Helper()
	raw, err := e.server.Identity.StartVerifiedSession(user, e.org, "", "")
	if err != nil {
		t.Fatal(err)
	}
	return &http.Cookie{Name: sessionCookie, Value: raw}
}

func (e *inspectEnv) open(t *testing.T) string {
	t.Helper()
	x := &store.Session{ID: store.NewID(), State: store.Ready, Backend: "fake", Owner: e.user, Org: e.org}
	if err := e.server.Manager.Store.Create(x); err != nil {
		t.Fatal(err)
	}
	return x.ID
}

func (e *inspectEnv) request(ctx context.Context, cookie *http.Cookie, method, path string, body any) *httptest.ResponseRecorder {
	data, _ := json.Marshal(body)
	req := httptest.NewRequestWithContext(ctx, method, path, bytes.NewReader(data))
	req.AddCookie(cookie)
	req.Header.Set("Origin", "http://"+req.Host)
	w := httptest.NewRecorder()
	e.handler.ServeHTTP(w, req)
	return w
}

func (e *inspectEnv) do(t *testing.T, method, path string, body any) (int, []byte) {
	t.Helper()
	w := e.request(t.Context(), e.owner, method, path, body)
	return w.Code, w.Body.Bytes()
}

func (e *inspectEnv) viewer(t *testing.T) *http.Cookie {
	t.Helper()
	ids := e.server.Identity
	user, err := ids.CreateUser("viewer@example.com", "Viewer", "viewer password!")
	if err != nil {
		t.Fatal(err)
	}
	if err := ids.AddMember(e.org, user.ID, identity.Viewer); err != nil {
		t.Fatal(err)
	}
	return e.cookie(t, user)
}

type inspectAnswer struct {
	Platform   string           `json:"platform"`
	Width      float64          `json:"width"`
	Scale      float64          `json:"scale"`
	Screenshot string           `json:"screenshot"`
	Source     string           `json:"source"`
	Elements   []inspectElement `json:"elements"`
}

// The Inspect tab gets the elements of a real x86sim capture with their locators over a screenshot whose scale it can
// place them with, and its taps, typing and biometric menu go through the device tools.
func TestInspectIOSElementsActionsAndBiometrics(t *testing.T) {
	capture, err := os.ReadFile(filepath.Join("..", "uitree", "testdata", "ios-app.json"))
	if err != nil {
		t.Fatal(err)
	}
	f := &inspectFake{fake: &fake{}, structured: capture, shotWidth: 804} // a 2x screenshot of a 402 pt screen
	e := newInspectEnv(t, f)
	id := e.open(t)

	code, b := e.do(t, "GET", "/api/sessions/"+id+"/inspect", nil)
	var a inspectAnswer
	if code != 200 || json.Unmarshal(b, &a) != nil {
		t.Fatalf("inspect: %d %s", code, b)
	}
	if a.Platform != "ios" || a.Width != 402 || a.Scale != 2 || !strings.HasPrefix(a.Screenshot, "data:image/png;base64,") ||
		!strings.Contains(a.Source, `<XCUIElementTypeButton type="XCUIElementTypeButton" name="tap" label="Tap me"`) {
		t.Fatalf("inspect answer: platform %q width %v scale %v source %.200q", a.Platform, a.Width, a.Scale, a.Source)
	}
	var tap *inspectElement
	for i := range a.Elements {
		if a.Elements[i].ID == "tap" {
			tap = &a.Elements[i]
		}
	}
	if tap == nil || tap.Ref != "@e8" || tap.Type != "XCUIElementTypeButton" || tap.Rect["w"] == 0 || len(tap.Locators) == 0 {
		t.Fatalf("the Tap me button: %+v", tap)
	}
	if l := tap.Locators[0]; l.Tool != "Appium" || l.Strategy != "accessibility id" || l.Value != "tap" {
		t.Fatalf("best locator: %+v", l)
	}
	// the panel reads these JSON names (inspector.js); Go decoding above ignores case, so check the raw answer
	if !strings.Contains(string(b), `"locators":[{"tool":"Appium","strategy":"accessibility id","value":"tap"}`) {
		t.Fatalf("locators are not in the panel's JSON form: %.400s", b[strings.Index(string(b), `"locators"`):])
	}

	for _, c := range []struct {
		path string
		body map[string]any
		tool string
		args map[string]any
	}{
		{"/inspect/tap", map[string]any{"ref": "@e8"}, "tap", map[string]any{"target": "@e8", "after": "none"}},
		{"/inspect/tap", map[string]any{"x": 10, "y": 20}, "tap", map[string]any{"x": 10.0, "y": 20.0, "after": "none"}},
		{"/inspect/type", map[string]any{"ref": "@e8", "text": "hi"}, "type", map[string]any{"target": "@e8", "text": "hi", "after": "none"}},
		{"/biometric", map[string]any{"action": "enroll", "kind": "face"}, "sim_biometric", map[string]any{"action": "enroll", "kind": "face"}},
		{"/biometric", map[string]any{"action": "match"}, "sim_biometric", map[string]any{"action": "match"}},
	} {
		code, b := e.do(t, "POST", "/api/sessions/"+id+c.path, c.body)
		got := f.last()
		gotArgs, _ := json.Marshal(got.args)
		wantArgs, _ := json.Marshal(c.args)
		if code != 200 || got.name != c.tool || string(gotArgs) != string(wantArgs) {
			t.Fatalf("%s %v: %d %s, called %s %s, want %s %s", c.path, c.body, code, b, got.name, gotArgs, c.tool, wantArgs)
		}
	}
	if code, b := e.do(t, "POST", "/api/sessions/"+id+"/biometric", map[string]any{"action": "nomatch"}); code != 200 ||
		!strings.Contains(string(b), `"message":"Non-matching biometric sent"`) {
		t.Fatalf("biometric message: %d %s", code, b)
	}
	if code, b := e.do(t, "POST", "/api/sessions/"+id+"/biometric", map[string]any{"action": "enroll", "kind": "optic"}); code == 200 ||
		!strings.Contains(string(b), "no Optic ID here") {
		t.Fatalf("an engine's refusal is passed on: %d %s", code, b)
	}
	for _, bad := range []struct {
		path string
		body map[string]any
	}{
		{"/inspect/tap", map[string]any{}},
		{"/inspect/type", map[string]any{"ref": "@e8"}},
		{"/biometric", map[string]any{"action": "shake"}},
		{"/biometric", map[string]any{"action": "match", "kind": "iris"}},
	} {
		if code, _ := e.do(t, "POST", "/api/sessions/"+id+bad.path, bad.body); code != 400 {
			t.Fatalf("%s %v: %d", bad.path, bad.body, code)
		}
	}

	viewer := e.viewer(t)
	before := len(f.calls)
	if w := e.request(t.Context(), viewer, "GET", "/api/sessions/"+id+"/inspect", nil); w.Code != 403 {
		t.Fatalf("a viewer inspects: %d", w.Code)
	}
	for _, path := range []string{"/inspect/tap", "/inspect/type", "/biometric"} {
		if w := e.request(t.Context(), viewer, "POST", "/api/sessions/"+id+path, map[string]any{"ref": "@e8", "text": "x", "action": "match"}); w.Code != 403 {
			t.Fatalf("a viewer posts %s: %d", path, w.Code)
		}
	}
	if len(f.calls) != before {
		t.Fatal("the viewer's requests reached the device")
	}
}

// On Android the dump's elements come with pixel rects, and a password field's text appears nowhere in the answer.
func TestInspectAndroidHidesPasswords(t *testing.T) {
	capture, err := os.ReadFile(filepath.Join("..", "uitree", "testdata", "android-edge.json"))
	if err != nil {
		t.Fatal(err)
	}
	f := &inspectFake{fake: &fake{}, structured: capture, shotWidth: 30}
	e := newInspectEnv(t, f)
	id := e.open(t)
	code, b := e.do(t, "GET", "/api/sessions/"+id+"/inspect", nil)
	var a inspectAnswer
	if code != 200 || json.Unmarshal(b, &a) != nil {
		t.Fatalf("inspect: %d %s", code, b)
	}
	if a.Platform != "android" || a.Scale != 1 || !strings.Contains(a.Source, "<hierarchy") {
		t.Fatalf("android answer: %q %v %.100q", a.Platform, a.Scale, a.Source)
	}
	if strings.Contains(string(b), "secret") {
		t.Fatalf("the password field's text left the server: %s", b)
	}
	found := false
	for _, el := range a.Elements {
		if el.Password {
			found = true
		}
	}
	if !found {
		t.Fatal("the password field is missing from the elements")
	}
	if code, _ := e.do(t, "POST", "/api/sessions/"+id+"/inspect/tap", map[string]any{"ref": "@e1"}); code != 200 || f.last().args["target"] != "@e1" {
		t.Fatalf("android tap: %d %v", code, f.last().args)
	}
}

func TestInspectSingleFlightPerSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	started, release := make(chan struct{}), make(chan struct{})
	var first sync.Once
	f := &inspectFake{fake: &fake{}, structured: []byte(`{"platform":"android","screen":[30,10]}`), shotWidth: 30}
	f.snapshot = func(ctx context.Context) error {
		wait := false
		first.Do(func() { wait = true; close(started) })
		if wait {
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}
	e := newInspectEnv(t, f)
	path := "/api/sessions/" + e.open(t) + "/inspect"
	other := "/api/sessions/" + e.open(t) + "/inspect"
	done := make(chan *httptest.ResponseRecorder, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		done <- e.request(ctx, e.owner, "GET", path, nil)
	}()
	defer func() {
		cancel()
		select {
		case <-finished:
		case <-time.After(time.Second):
			t.Error("first inspect did not stop")
		}
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("first snapshot never started")
	}
	f.mu.Lock()
	before := len(f.calls)
	f.mu.Unlock()
	if w := e.request(ctx, e.owner, "GET", path, nil); w.Code != http.StatusTooManyRequests {
		t.Fatalf("second inspect: %d", w.Code)
	}
	f.mu.Lock()
	after := len(f.calls)
	f.mu.Unlock()
	if before != after {
		t.Fatal("the rejected request reached the device")
	}
	if w := e.request(ctx, e.owner, "GET", other, nil); w.Code != 200 {
		t.Fatalf("other session: %d %s", w.Code, w.Body)
	}
	close(release)
	select {
	case w := <-done:
		if w.Code != 200 {
			t.Fatalf("first inspect: %d %s", w.Code, w.Body)
		}
	case <-ctx.Done():
		t.Fatal("first inspect did not finish")
	}
	if w := e.request(ctx, e.owner, "GET", path, nil); w.Code != 200 {
		t.Fatalf("inspect after completion: %d %s", w.Code, w.Body)
	}
}

type inspectCancelsDuringLoop struct {
	context.Context
	cancel context.CancelFunc
	checks int
}

func (ctx *inspectCancelsDuringLoop) Err() error {
	ctx.checks++
	if ctx.checks == 3 {
		ctx.cancel()
	}
	return ctx.Context.Err()
}

func TestInspectStopsLocatorsWhenCanceled(t *testing.T) {
	base, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx := &inspectCancelsDuringLoop{Context: base, cancel: cancel}
	s := uitree.Screen{Elements: make([]uitree.Element, 100)}
	elements, err := inspectElements(ctx, s)
	if len(elements) != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("inspect after cancellation: %d elements, %v", len(elements), err)
	}
}

func TestInspectReusesLocatorIndex(t *testing.T) {
	raw := []byte(`{"front":["app"],"elements":[` +
		strings.TrimSuffix(strings.Repeat(`{"app":"app","layer":"app","label":"same","role":"button"},`, 120), ",") + "]}")
	s, err := uitree.FromX86Sim(raw)
	if err != nil {
		t.Fatal(err)
	}
	allocs := testing.AllocsPerRun(3, func() {
		elements, err := inspectElements(t.Context(), s)
		if err != nil || len(elements) != len(s.Elements) || len(elements[len(elements)-1].Locators) == 0 {
			t.Fatalf("inspect: %d elements, %v", len(elements), err)
		}
	})
	if allocs > 10000 {
		t.Fatalf("allocated %.0f times for %d elements", allocs, len(s.Elements))
	}
}
