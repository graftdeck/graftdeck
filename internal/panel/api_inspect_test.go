package panel

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
)

// inspectFake answers the device tools the Inspect tab and the biometric menu use, with a real x86sim capture or an
// Android dump, and records every call.
type inspectFake struct {
	*fake
	structured []byte
	shotWidth  int
	mu         sync.Mutex
	calls      []toolCall
}

type toolCall struct {
	name string
	args map[string]any
}

func (f *inspectFake) DeviceTools(context.Context) ([]backend.ToolDef, error) { return nil, nil }

func (f *inspectFake) CallDeviceTool(_ context.Context, _ backend.Device, name string, args map[string]any) (json.RawMessage, error) {
	f.mu.Lock()
	f.calls = append(f.calls, toolCall{name, args})
	f.mu.Unlock()
	text := func(s string) (json.RawMessage, error) {
		return json.Marshal(map[string]any{"content": []map[string]any{{"type": "text", "text": s}}})
	}
	switch name {
	case "snapshot":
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

func openInspectSession(t *testing.T, e *env, backendName string) string {
	t.Helper()
	code, b := e.do(t, "POST", "/api/sessions", map[string]any{"backend": backendName})
	var j job
	json.Unmarshal(b, &j)
	if code != 202 || e.waitJob(t, j.ID).State != "done" {
		t.Fatalf("open %s session: %d %s", backendName, code, b)
	}
	return j.Session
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
	e := newEnv(t)
	capture, err := os.ReadFile(filepath.Join("..", "uitree", "testdata", "ios-app.json"))
	if err != nil {
		t.Fatal(err)
	}
	f := &inspectFake{fake: &fake{}, structured: capture, shotWidth: 804} // a 2x screenshot of a 402 pt screen
	e.m.Backends["fake"] = f
	id := openInspectSession(t, e, "fake")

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

	// a viewer may look but not act
	viewer := e.member(t, "viewer@example.com", identity.Viewer)
	if code, _, _ := e.send(t, viewer, "GET", "/api/sessions/"+id+"/inspect", nil); code != 200 {
		t.Fatalf("a viewer inspects: %d", code)
	}
	for _, path := range []string{"/inspect/tap", "/inspect/type", "/biometric"} {
		if code, _, _ := e.send(t, viewer, "POST", "/api/sessions/"+id+path, map[string]any{"ref": "@e8", "text": "x", "action": "match"}); code != 403 {
			t.Fatalf("a viewer posts %s: %d", path, code)
		}
	}
}

// On Android the dump's elements come with pixel rects, and a password field's text appears nowhere in the answer.
func TestInspectAndroidHidesPasswords(t *testing.T) {
	e := newEnv(t)
	capture, err := os.ReadFile(filepath.Join("..", "uitree", "testdata", "android-edge.json"))
	if err != nil {
		t.Fatal(err)
	}
	f := &inspectFake{fake: &fake{}, structured: capture, shotWidth: 30}
	e.m.Backends["fake"] = f
	id := openInspectSession(t, e, "fake")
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
