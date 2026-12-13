package session

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/replay"
)

// toolFake is an engine with device tools that answers each tool with a fixed text, as x86sim and Android do.
type toolFake struct {
	*fakeBackend
	mu      sync.Mutex
	answers map[string]string
	failing map[string]bool // answers isError
	hideURL bool            // Android's open_url: the url argument becomes "[redacted]" (android_ui.go)
}

func (f *toolFake) DeviceTools(context.Context) ([]backend.ToolDef, error) { return nil, nil }
func (f *toolFake) CallDeviceTool(_ context.Context, _ backend.Device, name string, args map[string]any) (json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.hideURL && name == "open_url" {
		args["url"] = "[redacted]"
	}
	return json.Marshal(map[string]any{"content": []map[string]string{{"type": "text", "text": f.answers[name]}}, "isError": f.failing[name]})
}

func newToolManager(t *testing.T) (*Manager, *toolFake, string) {
	t.Helper()
	f := &toolFake{fakeBackend: &fakeBackend{}, answers: map[string]string{}, failing: map[string]bool{}}
	m := newTestManager(t, f)
	return m, f, up(t, m).ID
}

func callTool(t *testing.T, ctx context.Context, m *Manager, id, tool string, args map[string]any) {
	t.Helper()
	if _, err := m.CallDeviceTool(ctx, agent, id, tool, args); err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
}

func eventsText(t *testing.T, m *Manager, id string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(m.Store.Dir(id), "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const iosScreen = `device ram2 · 402x874 pt · front lab.x
app lab.x:
@e17 button "General" id=com.apple.settings.general (201,319)
@e9 textfield "Email" (100,100)
@e5 securefield "Password" (100,150)`

// Every kind of device action an agent takes is kept with what replays it: a ref becomes the element's id, label and
// point; the password typed into a secure field becomes a variable, in the step and in the timeline's args alike.
func TestRecordingKeepsEveryActionKind(t *testing.T) {
	m, f, id := newToolManager(t)
	ctx := t.Context()
	f.answers["snapshot"] = iosScreen
	f.answers["tap"] = "tapped @e17 button \"General\" at (201,319)\n" + iosScreen
	if err := m.AppAction(ctx, agent, id, "launch", "lab.x"); err != nil {
		t.Fatal(err)
	}
	callTool(t, ctx, m, id, "snapshot", map[string]any{})
	callTool(t, ctx, m, id, "tap", map[string]any{"target": "@e17"})
	callTool(t, ctx, m, id, "tap", map[string]any{"target": "@e17"}) // the first tap's answer named it without its id
	f.answers["type"] = `typed "me@example.com" into @e9 textfield "Email" (now "me@example.com")`
	callTool(t, ctx, m, id, "type", map[string]any{"target": "@e9", "text": "me@example.com"})
	f.answers["type"] = `typed 9 characters into @e5 securefield "Password"`
	callTool(t, ctx, m, id, "type", map[string]any{"target": "@e5", "text": "hunter2!x", "submit": true})
	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{"swipe", map[string]any{"direction": "up", "after": "none"}},
		{"scroll", map[string]any{"direction": "down", "amount": 0.5}},
		{"key", map[string]any{"key": "return"}},
		{"press", map[string]any{"button": "home"}},
		{"open_url", map[string]any{"url": "lab://item/3"}},
		{"wait_for", map[string]any{"target": "Welcome", "timeout": 5.0}},
		{"expect", map[string]any{"target": "id:total", "contains": "$42"}},
		{"app_launch", map[string]any{"bundle_id": "lab.other", "env": map[string]any{"MODE": "test"}}},
		{"app_terminate", map[string]any{"bundle_id": "lab.other"}},
		{"screenshot", map[string]any{}},
	} {
		callTool(t, ctx, m, id, c.tool, c.args)
	}

	sc, err := m.TestScript(id)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, st := range sc.Steps {
		got = append(got, st.Action)
	}
	want := []string{"launch", "tap", "tap", "type", "type", "swipe", "scroll", "key", "press", "open_url", "wait_for", "expect", "launch", "terminate"}
	if !slices.Equal(got, want) {
		t.Fatalf("steps %v, want %v", got, want)
	}
	if sc.AppID != "lab.x" || sc.Schema != replay.Schema || strings.Join(sc.Vars, ",") != "PASSWORD" {
		t.Fatalf("script head: %+v", sc)
	}
	tap := sc.Steps[1]
	if e := tap.Element; e == nil || e.Arg != "target" || e.Label != "General" || e.ID != "com.apple.settings.general" || e.Role != "button" ||
		e.X == nil || *e.X != 201 || *e.Y != 319 || len(tap.Args) != 0 {
		t.Fatalf("tap on a ref: %+v %+v", tap, tap.Element)
	}
	if again := sc.Steps[2].Element; again == nil || again.ID != "com.apple.settings.general" || again.Label != "General" {
		t.Fatalf("a second tap on the same ref: %+v", sc.Steps[2])
	}
	if st := sc.Steps[3]; st.Args["text"] != "me@example.com" || st.Element == nil || st.Element.Label != "Email" {
		t.Fatalf("typing into a field by ref: %+v", st)
	}
	if st := sc.Steps[4]; st.Args["text"] != "${PASSWORD}" || st.Args["submit"] != true || !slices.Equal(st.Vars, []string{"PASSWORD"}) || !st.Element.Secure {
		t.Fatalf("a password: %+v", st)
	}
	if st := sc.Steps[5]; st.Args["direction"] != "up" || st.Args["after"] != nil {
		t.Fatalf("swipe keeps its own arguments only: %+v", st)
	}
	if st := sc.Steps[9]; st.Args["url"] != "lab://item/3" || len(st.Vars) != 0 {
		t.Fatalf("a plain link stays: %+v", st)
	}
	if st := sc.Steps[11]; st.Args["target"] != "id:total" || st.Args["contains"] != "$42" {
		t.Fatalf("expect: %+v", st)
	}
	if st := sc.Steps[12]; st.Args["bundle_id"] != "lab.other" || st.Note == "" || st.Args["env"] != nil {
		t.Fatalf("x86sim's app_launch: %+v", st)
	}
	if err := sc.Validate(); err != nil {
		t.Fatalf("an exported script is a valid one: %v", err)
	}
	b, _ := json.Marshal(sc)
	if regexp.MustCompile(`@e\d`).Match(b) || strings.Contains(string(b), "hunter2") {
		t.Fatalf("a ref or the password is in the script: %s", b)
	}
	events := eventsText(t, m, id)
	if strings.Contains(events, "hunter2") || !strings.Contains(events, `text=\"${PASSWORD}\"`) {
		t.Fatalf("the timeline shows the password or not its placeholder:\n%s", events)
	}
	flow, _, err := m.ExportTest(id, "maestro")
	if err != nil || !strings.Contains(string(flow), "appId: \"lab.x\"") || !strings.Contains(string(flow), "id: \"com\\\\.apple\\\\.settings\\\\.general\"") {
		t.Fatalf("maestro export: %v\n%s", err, flow)
	}
}

// An action's own answer names the element when no snapshot showed it (x86sim: "tapped @e40 cell "Row 1" at ...").
func TestRefIsResolvedFromTheActionsAnswer(t *testing.T) {
	m, f, id := newToolManager(t)
	f.answers["tap"] = "tapped @e40 cell \"Row 1\" at (12,34)\nscreen"
	callTool(t, t.Context(), m, id, "tap", map[string]any{"target": "@e40"})
	f.answers["tap"] = "done"
	callTool(t, t.Context(), m, id, "tap", map[string]any{"target": "@e99"})
	sc, err := m.TestScript(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(sc.Steps) != 1 || sc.Steps[0].Element == nil || sc.Steps[0].Element.Label != "Row 1" || *sc.Steps[0].Element.Y != 34 {
		t.Fatalf("steps: %+v", sc.Steps)
	}
	if len(sc.Notes) != 1 || !strings.Contains(sc.Notes[0], "@e99") {
		t.Fatalf("a ref no screen showed is left out and said so: %v", sc.Notes)
	}
}

// Android: the password flag of the snapshot (uiautomator's password attribute) makes text typed after tapping that
// field a variable, also when the snapshot showed another field focused (Android's tap answers only "Input sent");
// an element with no label is kept by its resource-id; Android's hidden link stays hidden.
func TestAndroidPasswordAndHiddenLinkStayOutOfTheRecording(t *testing.T) {
	m, f, id := newToolManager(t)
	ctx := t.Context()
	f.hideURL = true
	f.answers["snapshot"] = "e1233 EditText text=\"me@example.com\" content-desc=\"Email\" focused editable bounds=[0,70][100,90]\n" +
		"e1234 Button text=\"OK\" resource-id=\"app:id/ok\" clickable bounds=[0,0][10,20]\n" +
		"e1235 EditText resource-id=\"app:id/pin\" editable password bounds=[0,30][100,60]"
	f.answers["tap"] = "Input sent"
	f.answers["type"] = "Input sent"
	callTool(t, ctx, m, id, "snapshot", map[string]any{})
	callTool(t, ctx, m, id, "tap", map[string]any{"ref": "e1235"})
	callTool(t, ctx, m, id, "type", map[string]any{"text": "9876"})
	callTool(t, ctx, m, id, "tap", map[string]any{"target": "@e1234"})
	callTool(t, ctx, m, id, "open_url", map[string]any{"url": "https://example.test/?token=abcdef"})
	sc, err := m.TestScript(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(sc.Steps) != 4 {
		t.Fatalf("steps: %+v", sc.Steps)
	}
	if e := sc.Steps[0].Element; e == nil || e.Arg != "ref" || e.ID != "app:id/pin" || !e.Secure || *e.X != 50 {
		t.Fatalf("tap on the field: %+v", sc.Steps[0])
	}
	if st := sc.Steps[1]; st.Args["text"] != "${APP_ID_PIN}" || !slices.Equal(st.Vars, []string{"APP_ID_PIN"}) {
		t.Fatalf("text typed after tapping a password field: %+v", st)
	}
	if e := sc.Steps[2].Element; e == nil || e.Label != "OK" || e.ID != "app:id/ok" {
		t.Fatalf("tap on @e1234: %+v", sc.Steps[2])
	}
	if st := sc.Steps[3]; st.Args["url"] != "${URL}" || !slices.Equal(st.Vars, []string{"URL"}) || st.Note == "" {
		t.Fatalf("a link the engine hid: %+v", st)
	}
	if events := eventsText(t, m, id); strings.Contains(events, "9876") || strings.Contains(events, "abcdef") {
		t.Fatalf("a secret in the timeline:\n%s", events)
	}
}

// Secrets that no field marks still stay out: a failed type, a token typed anywhere, a link with credentials, the
// password fields of fill and batch, and the values a replay types for a script's variables.
func TestSecretsNeverReachTheTimeline(t *testing.T) {
	m, f, id := newToolManager(t)
	ctx := t.Context()
	f.answers["type"] = `typed "x" into @e9 textfield "Notes"`
	f.failing["type"] = true
	callTool(t, ctx, m, id, "type", map[string]any{"text": "failedsecret1"})
	f.failing["type"] = false
	callTool(t, ctx, m, id, "type", map[string]any{"text": "gdk_0123456789abcdef0123"})
	callTool(t, ctx, m, id, "open_url", map[string]any{"url": "https://example.test/reset?password=linksecret9"})
	callTool(t, ctx, m, id, "fill", map[string]any{"fields": []any{map[string]any{"target": "Email", "text": "me@example.com"},
		map[string]any{"target": "Password", "text": "fillsecret7"}}})
	callTool(t, ctx, m, id, "batch", map[string]any{"steps": []any{map[string]any{"tool": "tap", "target": "Password"},
		map[string]any{"tool": "type", "text": "batchsecret5"}, map[string]any{"tool": "open_url", "url": "lab://reset/batchlink4"}}})
	callTool(t, WithReplayVars(ctx, map[string]string{"CODE": "replayvalue3"}), m, id, "type", map[string]any{"target": "Notes", "text": "replayvalue3"})
	events := eventsText(t, m, id)
	for _, secret := range []string{"failedsecret1", "gdk_0123456789abcdef0123", "linksecret9", "fillsecret7", "batchsecret5", "batchlink4", "replayvalue3"} {
		if strings.Contains(events, secret) {
			t.Errorf("%s reached the timeline", secret)
		}
	}
	if !strings.Contains(events, "[13 characters]") {
		t.Errorf("a failed type does not say how much was typed:\n%s", events)
	}
	sc, err := m.TestScript(id)
	if err != nil {
		t.Fatal(err)
	}
	var vars []string
	for _, st := range sc.Steps {
		vars = append(vars, st.Vars...)
	}
	if !slices.Equal(vars, []string{"SECRET", "URL", "CODE"}) || strings.Join(sc.Vars, ",") != "SECRET,URL,CODE" {
		t.Fatalf("variables %v %v in %+v", vars, sc.Vars, sc.Steps)
	}
	notes := strings.Join(sc.Notes, "\n")
	if !strings.Contains(notes, "device_fill cannot be replayed yet") || !strings.Contains(notes, "device_batch cannot be replayed yet") {
		t.Fatalf("notes: %s", notes)
	}
}
