package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/inspect"
)

type inspectBackend struct {
	*fake
	capture json.RawMessage
	devices []string
}

func (*inspectBackend) DeviceTools(context.Context) ([]backend.ToolDef, error) {
	return []backend.ToolDef{{Name: "snapshot", Description: "Read the screen"}}, nil
}

func (f *inspectBackend) CallDeviceTool(_ context.Context, d backend.Device, name string, args map[string]any) (json.RawMessage, error) {
	f.devices = append(f.devices, d.ID)
	if name != "snapshot" || len(args) != 1 || args["json"] != true {
		return nil, fmt.Errorf("unexpected device call %s %v", name, args)
	}
	return json.Marshal(map[string]any{"content": []Content{Text("backend snapshot")}, "structuredContent": f.capture})
}

func inspectFixture(t *testing.T, name string) json.RawMessage {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "uitree", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func newInspectServer(t *testing.T, raw json.RawMessage) (*Server, *Caller, *inspectBackend, string) {
	t.Helper()
	s, m, f := newServer(t)
	engine := &inspectBackend{fake: f, capture: raw}
	m.Backends["fake"] = engine
	dev := agentTok("dev", "Dev", identity.Developer)
	x := openToolSession(t, m, dev, "")
	waitReady(t, m, x.ID)
	return s, dev, engine, x.ID
}

func inspectToolResult(t *testing.T, reply map[string]any) (map[string]any, string) {
	t.Helper()
	summary, failed := toolText(t, reply)
	result, ok := reply["result"].(map[string]any)["structuredContent"].(map[string]any)
	if failed || !ok || summary == "" {
		t.Fatalf("expected structured and text results: %v", reply)
	}
	return result, summary
}

func TestSessionInspectIOSRefAndSource(t *testing.T) {
	s, dev, f, id := newInspectServer(t, inspectFixture(t, "ios-app.json"))
	snapshot, _ := inspectToolResult(t, callTool(t, s, dev, "device_snapshot", map[string]any{"session": id, "json": true}))
	ref := ""
	for _, item := range snapshot["elements"].([]any) {
		e := item.(map[string]any)
		if e["id"] == "tap" {
			ref = "@" + e["ref"].(string)
			break
		}
	}
	reply := callTool(t, s, dev, "session_inspect", map[string]any{"session": id, "ref": ref, "source": true, "max": 1})
	result, summary := inspectToolResult(t, reply)
	screen := result["screen"].(map[string]any)
	elements := result["elements"].([]any)
	if result["platform"] != "ios" || result["app"] != "dev.graftdeck.helloagent" || screen["width"] != 402.0 || screen["height"] != 874.0 ||
		result["count"] != 1.0 || result["truncated"] != false || len(elements) != 1 {
		t.Fatalf("unexpected iOS inspect: %v", result)
	}
	e := elements[0].(map[string]any)
	rect := e["rect"].(map[string]any)
	if e["ref"] != ref || ref != "@e8" || e["type"] != "XCUIElementTypeButton" || e["id"] != "tap" || e["name"] != "tap" ||
		e["label"] != "Tap me" || e["text"] != "Tap me" || e["value"] != "" || e["enabled"] != true || e["visible"] != true ||
		e["selected"] != false || e["focused"] != false || e["checked"] != false || e["clickable"] != true || e["password"] != false ||
		rect["x"] != 144.3 || rect["y"] != 497.0 || rect["w"] != 113.7 || rect["h"] != 56.3 || len(e) != 16 {
		t.Fatalf("unexpected iOS element: %v", e)
	}
	best := e["locators"].([]any)[0].(map[string]any)
	if best["tool"] != "Appium" || best["strategy"] != "accessibility id" || best["value"] != "tap" ||
		!strings.Contains(summary, `@e8 XCUIElementTypeButton — Appium accessibility id "tap"`) ||
		!strings.Contains(result["source"].(string), `name="unlock"`) {
		t.Fatalf("unexpected locator or full-screen source: %v %q", best, summary)
	}
	if len(f.devices) != 2 || f.devices[0] != "dev-"+id || f.devices[1] != f.devices[0] {
		t.Fatalf("snapshot calls to the session device: %v", f.devices)
	}
	requireToolError(t, s, dev, "session_inspect", map[string]any{"session": id, "ref": "@e999"}, "no element with ref")
}

func TestSessionInspectAndroidMasksPasswordsAndCapsElements(t *testing.T) {
	s, dev, f, id := newInspectServer(t, inspectFixture(t, "android-edge.json"))
	result, summary := inspectToolResult(t, callTool(t, s, dev, "session_inspect", map[string]any{"session": id, "max": 2}))
	elements := result["elements"].([]any)
	screen := result["screen"].(map[string]any)
	if result["platform"] != "android" || result["app"] != "dev.example" || screen["width"] != 30.0 || screen["height"] != 40.0 ||
		result["count"] != 5.0 || result["truncated"] != true || len(elements) != 2 || result["source"] != nil ||
		!strings.Contains(summary, "2 of 5 elements shown") {
		t.Fatalf("unexpected capped Android inspect: %v, %q", result, summary)
	}
	e := elements[1].(map[string]any)
	if e["ref"] != "@e1" || e["id"] != "dev.example:id/tap" || e["type"] != "android.widget.Button" ||
		e["label"] != `Café "OK"` || e["visible"] != true || e["checked"] != true {
		t.Fatalf("unexpected Android button: %v", e)
	}
	reply := callTool(t, s, dev, "session_inspect", map[string]any{"session": id, "source": true})
	result, _ = inspectToolResult(t, reply)
	pin := result["elements"].([]any)[3].(map[string]any)
	if pin["id"] != "android:id/pin" || pin["password"] != true || pin["text"] != "" || pin["value"] != "" ||
		!strings.Contains(result["source"].(string), "<hierarchy") || strings.Contains(fmt.Sprint(reply), "secret") {
		t.Fatal("Android inspect missed the password field or exposed its contents")
	}
	f.capture = json.RawMessage(`{"front":["app"],"elements":[` +
		strings.TrimSuffix(strings.Repeat(`{"app":"app","layer":"app","role":"button"},`, 205), ",") + "]}")
	result, _ = inspectToolResult(t, callTool(t, s, dev, "session_inspect", map[string]any{"session": id}))
	if result["count"] != 207.0 || len(result["elements"].([]any)) != 200 || result["truncated"] != true || result["source"] != nil {
		t.Fatalf("unexpected defaults: count=%v truncated=%v returned=%d", result["count"], result["truncated"], len(result["elements"].([]any)))
	}
}

// Android refs change with every snapshot, so session_inspect also selects elements by an Appium locator.
func TestSessionInspectSelectsByLocator(t *testing.T) {
	s, dev, f, id := newInspectServer(t, inspectFixture(t, "android-edge.json"))
	inspectBy := func(args map[string]any) (map[string]any, string) {
		t.Helper()
		args["session"] = id
		return inspectToolResult(t, callTool(t, s, dev, "session_inspect", args))
	}
	result, summary := inspectBy(map[string]any{"using": "id", "value": "dev.example:id/tap"})
	elements := result["elements"].([]any)
	if result["count"] != 2.0 || result["truncated"] != false || len(elements) != 2 || !strings.Contains(summary, "2 of 2 elements shown") ||
		elements[0].(map[string]any)["ref"] != "@e1" || elements[1].(map[string]any)["ref"] != "@e2" {
		t.Fatalf("locator selection %v, %q", result, summary)
	}
	if locators := elements[1].(map[string]any)["locators"].([]any); len(locators) != 1 ||
		locators[0].(map[string]any)["strategy"] != "xpath" {
		t.Fatalf("locators of a selected element ignore the rest of the screen: %v", locators)
	}
	if result, _ = inspectBy(map[string]any{"using": "id", "value": "tap", "max": 1}); result["count"] != 2.0 ||
		result["truncated"] != true || len(result["elements"].([]any)) != 1 {
		t.Fatalf("capped locator selection %v", result)
	}
	if result, summary = inspectBy(map[string]any{"using": "id", "value": "missing"}); result["count"] != 0.0 ||
		len(result["elements"].([]any)) != 0 || !strings.Contains(summary, "0 of 0") {
		t.Fatalf("no match %v, %q", result, summary)
	}
	requireToolError(t, s, dev, "session_inspect", map[string]any{"session": id, "using": "xpath", "value": ""}, "invalid selector")
	calls := len(f.devices)
	for _, tc := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"using": "id"}, "give using and value together"},
		{map[string]any{"value": "tap"}, "give using and value together"},
		{map[string]any{"using": "id", "value": 1}, "using and value must be strings"},
		{map[string]any{"using": "id", "value": "tap", "ref": "@e1"}, "not both"},
	} {
		tc.args["session"] = id
		requireToolError(t, s, dev, "session_inspect", tc.args, tc.want)
	}
	if len(f.devices) != calls {
		t.Fatalf("invalid locator arguments reached the device: %v", f.devices[calls:])
	}
}

func TestSessionLocateMatchesAndSelectorErrors(t *testing.T) {
	s, dev, f, id := newInspectServer(t, inspectFixture(t, "android-edge.json"))
	locate := func(using, value string) map[string]any {
		t.Helper()
		result, _ := inspectToolResult(t, callTool(t, s, dev, "session_locate", map[string]any{"session": id, "using": using, "value": value}))
		return result
	}
	result := locate("id", "tap")
	matches := result["matches"].([]any)
	if result["count"] != 2.0 || len(matches) != 2 {
		t.Fatalf("duplicate ID matches: %v", result)
	}
	for i, ref := range []string{"@e1", "@e2"} {
		e := matches[i].(map[string]any)
		rect := e["rect"].(map[string]any)
		if e["ref"] != ref || e["type"] != "android.widget.Button" || e["id"] != "dev.example:id/tap" ||
			e["label"] != `Café "OK"` || e["text"] != `Café <&> "it's" 👆` || rect["x"] != []float64{-2, 15}[i] || rect["h"] != 16.0 {
			t.Fatalf("unexpected match: %v", e)
		}
	}
	if got := locate("id", "pin"); got["count"] != 1.0 || got["matches"].([]any)[0].(map[string]any)["text"] != "" {
		t.Fatal("locator match missed the password field or exposed its contents")
	}
	if got := locate("-android uiautomator", `new UiSelector().resourceId("dev.example:id/tap").instance(1)`); got["count"] != 1.0 ||
		got["matches"].([]any)[0].(map[string]any)["ref"] != "@e2" {
		t.Fatalf("UiAutomator match: %v", got)
	}
	f.capture = inspectFixture(t, "ios-app.json")
	result = locate("id", "tap") // The iOS fixture has one button with this ID instead of two.
	if result["count"] != 1.0 || result["matches"].([]any)[0].(map[string]any)["ref"] != "@e8" {
		t.Fatalf("locate reused a previous snapshot: %v", result)
	}
	result = locate("xpath", `//XCUIElementTypeButton[@name='missing']`)
	if result["count"] != 0.0 || len(result["matches"].([]any)) != 0 {
		t.Fatalf("unexpected no-match result: %v", result)
	}
	for _, test := range []struct{ using, value, reason string }{
		{"xpath", "", "invalid selector: xpath: expected element name"},
		{"-android uiautomator", "new UiSelector()", `invalid selector: strategy "-android uiautomator" is unsupported on ios`},
		{"css selector", "#tap", `invalid selector: unsupported strategy "css selector"`},
	} {
		requireToolError(t, s, dev, "session_locate", map[string]any{"session": id, "using": test.using, "value": test.value}, test.reason)
	}
	if len(f.devices) != 8 {
		t.Fatalf("expected one snapshot per locate, got %d", len(f.devices))
	}
}

func TestSessionInspectAndLocateRequireControl(t *testing.T) {
	s, _, f, id := newInspectServer(t, inspectFixture(t, "ios-app.json"))
	viewer := agentTok("view", "Viewer", identity.Viewer)
	other := agentTok("other", "Other developer", identity.Developer)
	visible := toolNames(t, s, viewer)
	for name, args := range map[string]map[string]any{
		"session_inspect": {"session": id},
		"session_locate":  {"session": id, "using": "id", "value": "tap"},
	} {
		if visible[name] != nil {
			t.Errorf("viewer can see %s", name)
		}
		requireToolError(t, s, viewer, name, args, "unknown tool")
		requireToolError(t, s, other, name, args, "not yours to drive")
	}
	if len(f.devices) != 0 {
		t.Fatalf("a denied call reached the device: %v", f.devices)
	}
}

func TestSessionInspectValidatesArgumentsAndSnapshot(t *testing.T) {
	s, dev, f, id := newInspectServer(t, nil)
	for _, tc := range []struct {
		key  string
		arg  any
		want string
	}{
		{"ref", "@e1 @e2", "one device_snapshot element ref"},
		{"source", "true", "source must be a boolean"},
		{"max", 1.5, "max must be an integer"},
		{"max", 0, "max must be an integer"},
		{"max", inspect.MaxElements + 1, "max must be an integer"},
	} {
		requireToolError(t, s, dev, "session_inspect", map[string]any{"session": id, tc.key: tc.arg}, tc.want)
	}
	if len(f.devices) != 0 {
		t.Fatalf("invalid arguments reached the device: %v", f.devices)
	}
	requireToolError(t, s, dev, "session_inspect", map[string]any{"session": id}, "snapshot has no structured form")
	requireToolError(t, s, dev, "session_locate", map[string]any{"session": id, "using": "id", "value": "tap"}, "snapshot has no structured form")
}
