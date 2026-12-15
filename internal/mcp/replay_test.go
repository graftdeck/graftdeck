package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/replay"
	"github.com/graftdeck/graftdeck/internal/session"
	"github.com/graftdeck/graftdeck/internal/store"
)

// replayFake is an engine whose "Log In" button shows from a given look at the screen on. native: it finds targets by
// id: and label and has wait_for (x86sim); else only snapshot refs work (Android).
type replayFake struct {
	*fake
	native bool
	appear int // the button is there from this snapshot (Android) or tap (x86sim) on
	// failExpect: expect fails and its answer repeats what was typed (x86sim's FAIL names what it found)
	failExpect bool
	// refuseKey: device_key fails with an error that quotes the key, as Android's does (android_input.go)
	refuseKey bool
	mu        sync.Mutex
	looks     int
	taps      []string
	typed     []string
	calls     []string
}

func (f *replayFake) DeviceTools(context.Context) ([]backend.ToolDef, error) {
	schema := json.RawMessage(`{"type":"object","properties":{"phone":{"type":"string"},"target":{"type":"string"},"text":{"type":"string"}}}`)
	names := []string{"snapshot", "tap", "type", "expect"}
	if f.native {
		names = append(names, "wait_for")
	}
	if f.refuseKey {
		names = append(names, "key")
	}
	var out []backend.ToolDef
	for _, n := range names {
		out = append(out, backend.ToolDef{Name: n, InputSchema: schema})
	}
	return out, nil
}

func (f *replayFake) CallDeviceTool(_ context.Context, _ backend.Device, name string, args map[string]any) (json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, name)
	answer := func(text string, isErr bool) (json.RawMessage, error) {
		return json.Marshal(map[string]any{"content": []map[string]string{{"type": "text", "text": text}}, "isError": isErr})
	}
	switch name {
	case "snapshot":
		f.looks++
		if f.looks >= f.appear {
			return answer(`e101 Button text="Log In" resource-id="app:id/login" clickable bounds=[0,0][10,10]`, false)
		}
		return answer(`e100 TextView text="Loading" bounds=[0,0][10,10]`, false)
	case "tap":
		target, _ := args["target"].(string)
		if ref, ok := args["ref"].(string); ok { // Android's tap takes ref or target
			target = ref
		}
		if x, ok := args["x"].(float64); ok {
			target = fmt.Sprintf("%g,%g", x, args["y"])
		}
		f.taps = append(f.taps, target)
		if f.native {
			if target == "id:login" && len(f.taps) >= f.appear {
				return answer(`tapped @e3 button "Log In" at (5,5)`, false)
			}
			return answer("no element matches "+target, true)
		}
		if target == "@e101" || args["x"] != nil {
			return answer("Input sent", false)
		}
		return answer("unknown, stale or untappable Android ref; take a new snapshot", true)
	case "type":
		f.typed = append(f.typed, args["text"].(string))
		return answer(`typed 11 characters into @e5 securefield "Password"`, false)
	case "key":
		if f.refuseKey {
			return nil, fmt.Errorf("unknown Android key %q; use a key name such as Enter or an Android keycode number", args["key"])
		}
	case "expect":
		if f.failExpect && len(f.typed) > 0 {
			return answer(`FAIL: no "Welcome"; nearest: textfield "Password" value="`+f.typed[len(f.typed)-1]+`"`, true)
		}
	}
	return answer("PASS", false)
}

func newReplayServer(t *testing.T, f *replayFake) (*Server, *session.Manager, string) {
	t.Helper()
	old := replayPoll
	replayPoll = time.Millisecond
	t.Cleanup(func() { replayPoll = old })
	st, _ := store.New(t.TempDir())
	m := &session.Manager{Store: st, Backends: map[string]backend.Backend{"fake": f}, Default: "fake"}
	s := New("graftdeck", "test", Instructions)
	d := Deps{Manager: m, ProjectsDir: t.TempDir(), ConfigFile: filepath.Join(t.TempDir(), "graftdeck.json"), PanelURL: "https://panel.test"}
	Register(s, d)
	registerReplay(s, d)
	x, err := m.Up(t.Context(), store.Actor{Kind: "agent", Name: "Dev", Org: "o1", Owner: "token:dev"}, "fake", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	return s, m, x.ID
}

const loginScript = `{"schema": "graftdeck.replay/v1", "steps": [
 {"action": "launch", "args": {"bundle_id": "lab.x"}},
 {"action": "tap", "element": {"arg": "target", "role": "button", "label": "Log In", "id": "login"}},
 {"action": "type", "args": {"text": "${PASSWORD}"}, "vars": ["PASSWORD"]},
 {"action": "expect", "args": {"target": "Welcome"}}]}`

type replayAnswer struct {
	Passed  bool
	Steps   int
	Results []struct {
		Step     int
		Action   string
		OK       bool
		Attempts int
		Error    string
	}
	Failed *struct {
		Step       int
		Error      string
		Element    string
		Screenshot struct{ File, URL string }
	}
}

func runReplay(t *testing.T, s *Server, c *Caller, args map[string]any) (replayAnswer, string, bool) {
	t.Helper()
	text, isErr := toolText(t, call(t, s, c, "tools/call", map[string]any{"name": "session_replay", "arguments": args}))
	var out replayAnswer
	if !isErr {
		if err := json.Unmarshal([]byte(text), &out); err != nil {
			t.Fatalf("answer: %v %s", err, text)
		}
	}
	return out, text, isErr
}

// x86sim: the element is named by its id for the engine to find; the tap is tried again until the button shows; the
// variable's value is typed but never recorded; the replayed session exports again with the same variable.
func TestReplayRunsAScriptAndWaitsForTheElement(t *testing.T) {
	f := &replayFake{fake: &fake{}, native: true, appear: 3}
	s, m, id := newReplayServer(t, f)
	dev := agentTok("dev", "Dev", identity.Developer)
	var script map[string]any
	json.Unmarshal([]byte(loginScript), &script)
	out, text, isErr := runReplay(t, s, dev, map[string]any{"session": id, "script": script, "vars": map[string]any{"PASSWORD": "s3cret-pass"}, "wait_s": 2})
	if isErr || !out.Passed || len(out.Results) != 4 || out.Failed != nil {
		t.Fatalf("replay: %s", text)
	}
	if r := out.Results[1]; !r.OK || r.Attempts != 3 || r.Action != "tap" {
		t.Fatalf("tap waited for its element: %+v", r)
	}
	if !slices.Equal(f.taps, []string{"id:login", "id:login", "id:login"}) || !slices.Equal(f.typed, []string{"s3cret-pass"}) {
		t.Fatalf("engine calls: taps %v typed %v", f.taps, f.typed)
	}
	if strings.Contains(text, "s3cret") {
		t.Fatalf("the answer holds the value: %s", text)
	}
	events, _ := os.ReadFile(filepath.Join(m.Store.Dir(id), "events.jsonl"))
	if strings.Contains(string(events), "s3cret") || !strings.Contains(string(events), `"event":"app.launch"`) ||
		strings.Count(string(events), `"event":"tool.tap"`) != 3 || !strings.Contains(string(events), `"actor":"agent:Dev"`) {
		t.Fatalf("the replay's steps in the timeline:\n%s", events)
	}
	// the replayed session is a recording of its own
	body, isErr := toolText(t, call(t, s, dev, "tools/call", map[string]any{"name": "session_export_test", "arguments": map[string]any{"session": id}}))
	sc, err := replay.Parse(body)
	if isErr || err != nil || len(sc.Steps) != 4 || sc.Steps[2].Args["text"] != "${PASSWORD}" || sc.AppID != "lab.x" {
		t.Fatalf("export of the replayed session: %v %s", err, body)
	}
	flow, isErr := toolText(t, call(t, s, dev, "tools/call", map[string]any{"name": "session_export_test", "arguments": map[string]any{"session": id, "format": "maestro"}}))
	if isErr || !strings.Contains(flow, "appId: \"lab.x\"\n---\n- launchApp\n- tapOn:\n    id: \"login\"\n- inputText: \"${PASSWORD}\"") {
		t.Fatalf("maestro: %s", flow)
	}
}

func TestReplayExportAppiumThroughMCP(t *testing.T) {
	f := &replayFake{fake: &fake{}, native: true, appear: 1}
	s, _, id := newReplayServer(t, f)
	dev := agentTok("dev", "Dev", identity.Developer)
	out, msg, isErr := runReplay(t, s, dev, map[string]any{
		"session": id, "script": loginScript, "vars": map[string]any{"PASSWORD": "s3cret-pass"},
	})
	if isErr || !out.Passed {
		t.Fatalf("recorded test run: %s", msg)
	}
	list := result(t, call(t, s, dev, "tools/list", map[string]any{}))
	advertised := false
	for _, item := range list["tools"].([]any) {
		tool := item.(map[string]any)
		if tool["name"] == "session_export_test" {
			properties := tool["inputSchema"].(map[string]any)["properties"].(map[string]any)
			formats := properties["format"].(map[string]any)["enum"].([]any)
			advertised = slices.Contains(formats, "appium") && strings.Contains(tool["description"].(string), "Appium-Python-Client 5")
			break
		}
	}
	if !advertised {
		t.Fatal("tools/list must advertise the appium export")
	}
	body, isErr := toolText(t, call(t, s, dev, "tools/call", map[string]any{
		"name": "session_export_test", "arguments": map[string]any{"session": id, "format": "appium"},
	}))
	if isErr || strings.Contains(body, "s3cret-pass") || !strings.Contains(body, `driver.activate_app("lab.x")`) ||
		!strings.Contains(body, `find(driver, AppiumBy.ACCESSIBILITY_ID, "login").click()`) ||
		!strings.Contains(body, `field.send_keys(os.environ["PASSWORD"])`) {
		t.Fatalf("appium: %s", body)
	}
}

// The first step that fails ends the run: what it waited for, its error and a screenshot of the screen; later steps
// never run. A variable without a value fails its step before anything is typed.
func TestReplayStopsAtTheFirstFailureWithAScreenshot(t *testing.T) {
	f := &replayFake{fake: &fake{}, native: true, appear: 1000}
	s, m, id := newReplayServer(t, f)
	dev := agentTok("dev", "Dev", identity.Developer)
	out, text, isErr := runReplay(t, s, dev, map[string]any{"session": id, "script": loginScript, "vars": map[string]any{"PASSWORD": "x"}, "wait_s": 0.05})
	if isErr || out.Passed || out.Failed == nil || out.Failed.Step != 2 || len(out.Results) != 2 || !strings.Contains(out.Failed.Error, "no element matches id:login") ||
		!strings.Contains(out.Failed.Element, `"Log In"`) {
		t.Fatalf("failure: %s", text)
	}
	if len(f.typed) != 0 {
		t.Fatalf("a step after the failure ran: %v", f.typed)
	}
	shot := out.Failed.Screenshot
	if shot.File == "" || shot.URL != "https://panel.test/api/sessions/"+id+"/files/screenshots/"+shot.File {
		t.Fatalf("screenshot: %+v", shot)
	}
	if _, err := os.Stat(filepath.Join(m.Store.Dir(id), "screenshots", shot.File)); err != nil {
		t.Fatal(err)
	}

	f.appear = 0
	out, text, _ = runReplay(t, s, dev, map[string]any{"session": id, "script": loginScript})
	if out.Passed || out.Failed == nil || out.Failed.Step != 3 || !strings.Contains(out.Failed.Error, "PASSWORD") || len(f.typed) != 0 {
		t.Fatalf("a missing variable: %s", text)
	}
}

// Android has no label targets: the runner looks at new snapshots until the element is there and taps its fresh ref.
// An element nothing names is tapped at its point.
func TestReplayFindsAnElementByItsRefOnAndroid(t *testing.T) {
	f := &replayFake{fake: &fake{}, appear: 2}
	s, _, id := newReplayServer(t, f)
	script := `{"schema": "graftdeck.replay/v1", "steps": [{"action": "tap", "element": {"arg": "ref", "label": "Log In", "id": "app:id/login"}},
		{"action": "tap", "element": {"arg": "ref", "x": 5, "y": 6}}]}`
	out, text, isErr := runReplay(t, s, agentTok("dev", "Dev", identity.Developer), map[string]any{"session": id, "script": script, "wait_s": 2})
	if isErr || !out.Passed || !slices.Equal(f.taps, []string{"@e101", "5,6"}) || f.looks != 2 {
		t.Fatalf("android: %s taps %v looks %d", text, f.taps, f.looks)
	}
}

// Replay drives: only who may drive the session runs a script; another organization's session does not exist for the
// caller, for the export too; a viewer may export but not replay; a bad script runs nothing.
func TestReplayAndExportCheckTheCaller(t *testing.T) {
	f := &replayFake{fake: &fake{}, native: true}
	s, _, id := newReplayServer(t, f)
	outsider := &Caller{Transport: "test", DefaultOrg: "o1", P: identity.Principal{Kind: "token", Org: "o2", Role: identity.Admin, Via: "token",
		Token: &identity.Token{ID: "out", Kind: identity.Agent, Org: "o2", Label: "Outsider", Role: identity.Admin}}}
	for _, tool := range []string{"session_replay", "session_export_test"} {
		text, isErr := toolText(t, call(t, s, outsider, "tools/call", map[string]any{"name": tool, "arguments": map[string]any{"session": id, "script": loginScript}}))
		if !isErr || !strings.Contains(text, "no session") {
			t.Fatalf("%s by another organization: %s", tool, text)
		}
	}
	other := agentTok("other", "Other", identity.Developer)
	if _, text, isErr := runReplay(t, s, other, map[string]any{"session": id, "script": loginScript}); !isErr || !strings.Contains(text, "not yours to drive") {
		t.Fatalf("another member's session: %s", text)
	}
	viewer := agentTok("viewer", "Viewer", identity.Viewer)
	if _, text, isErr := runReplay(t, s, viewer, map[string]any{"session": id, "script": loginScript}); !isErr || !strings.Contains(text, "unknown tool") {
		t.Fatalf("a viewer replayed: %s", text)
	}
	if text, isErr := toolText(t, call(t, s, viewer, "tools/call", map[string]any{"name": "session_export_test", "arguments": map[string]any{"session": id}})); isErr || !strings.Contains(text, replay.Schema) {
		t.Fatalf("a viewer exports: %s", text)
	}
	bad := `{"schema": "graftdeck.replay/v1", "steps": [{"action": "tap", "args": {"target": "OK"}}, {"action": "config_set"}]}`
	if _, text, isErr := runReplay(t, s, agentTok("dev", "Dev", identity.Developer), map[string]any{"session": id, "script": bad}); !isErr || !strings.Contains(text, "step 2") || len(f.calls) != 0 {
		t.Fatalf("a bad script: %s, engine calls %v", text, f.calls)
	}
}

// An engine's answer that repeats a typed value never shows it: not in the step's error, not in Graftdeck's log.
func TestReplayErrorsNeverShowAVariablesValue(t *testing.T) {
	f := &replayFake{fake: &fake{}, native: true, failExpect: true}
	s, _, id := newReplayServer(t, f)
	var logged bytes.Buffer
	s.log = slog.New(slog.NewJSONHandler(&logged, nil))
	out, text, isErr := runReplay(t, s, agentTok("dev", "Dev", identity.Developer), map[string]any{"session": id, "script": loginScript,
		"vars": map[string]any{"PASSWORD": "s3cret-pass"}, "wait_s": 0.01})
	if isErr || out.Passed || out.Failed == nil || out.Failed.Step != 4 || !strings.Contains(out.Failed.Error, `value="${PASSWORD}"`) {
		t.Fatalf("failed expect: %s", text)
	}
	if strings.Contains(text, "s3cret") || strings.Contains(logged.String(), "s3cret") || !strings.Contains(logged.String(), "device_expect") {
		t.Fatalf("the value in the answer or the log:\n%s\n%s", text, logged.String())
	}
}

// An engine's error (not an isError answer) that quotes a variable's value is masked before Graftdeck's log and the
// session's timeline get it, Go-quoted as Android quotes it; a variable never fills an app's bundle id, which the
// timeline names as it is.
func TestReplayEngineErrorsNeverLogAVariablesValue(t *testing.T) {
	f := &replayFake{fake: &fake{}, native: true, refuseKey: true}
	s, m, id := newReplayServer(t, f)
	var logged bytes.Buffer
	s.log = slog.New(slog.NewJSONHandler(&logged, nil))
	script := `{"schema": "graftdeck.replay/v1", "steps": [{"action": "key", "args": {"key": "${KEY}"}, "vars": ["KEY"]}]}`
	out, text, isErr := runReplay(t, s, agentTok("dev", "Dev", identity.Developer), map[string]any{"session": id, "script": script,
		"vars": map[string]any{"KEY": `x"q\zz-secret-77`}})
	if isErr || out.Passed || out.Failed == nil || !strings.Contains(out.Failed.Error, `unknown Android key "${KEY}"`) {
		t.Fatalf("failed key: %s", text)
	}
	events, _ := os.ReadFile(filepath.Join(m.Store.Dir(id), "events.jsonl"))
	if strings.Contains(text, "secret-77") || strings.Contains(logged.String(), "secret-77") || strings.Contains(string(events), "secret-77") ||
		!strings.Contains(logged.String(), "device_key") || !strings.Contains(string(events), "unknown Android key") {
		t.Fatalf("the value in the answer, the log or the timeline:\n%s\n%s\n%s", text, logged.String(), events)
	}

	launch := `{"schema": "graftdeck.replay/v1", "steps": [{"action": "launch", "args": {"bundle_id": "${APP}"}, "vars": ["APP"]}]}`
	out, text, _ = runReplay(t, s, agentTok("dev", "Dev", identity.Developer), map[string]any{"session": id, "script": launch,
		"vars": map[string]any{"APP": "lab.secretapp"}})
	events, _ = os.ReadFile(filepath.Join(m.Store.Dir(id), "events.jsonl"))
	if out.Passed || out.Failed == nil || !strings.Contains(out.Failed.Error, "takes no variables") || strings.Contains(string(events), "secretapp") ||
		strings.Contains(logged.String(), "secretapp") {
		t.Fatalf("a variable in a launch: %s\n%s", text, events)
	}
}

// An engine's isError answer is masked completely before tail-truncation, so neither a variable longer than 2000 bytes
// nor a shorter variable straddling the 2000-byte cut leaks a fragment into the step error.
func TestReplayMasksLongVariableBeforeTruncatingEngineError(t *testing.T) {
	f := &replayFake{fake: &fake{}, native: true, failExpect: true}
	s, _, id := newReplayServer(t, f)
	dev := agentTok("dev", "Dev", identity.Developer)

	longSecret := strings.Repeat("s3cr3t-", 300) + "TAIL-LEAK-999" // > 2000 bytes, <= 4096 bytes
	out, text, isErr := runReplay(t, s, dev, map[string]any{"session": id, "script": loginScript,
		"vars": map[string]any{"PASSWORD": longSecret}, "wait_s": 0.01})
	if isErr || out.Passed || out.Failed == nil || out.Failed.Step != 4 || !strings.Contains(out.Failed.Error, `value="${PASSWORD}"`) {
		t.Fatalf("long secret expect: %s", text)
	}
	if strings.Contains(text, "TAIL-LEAK-999") || strings.Contains(text, "s3cr3t-") {
		t.Fatalf("fragment of long variable leaked in replay error: %s", text)
	}

	// A shorter variable placed right across the 2000-byte tail boundary must also be masked whole before cutting.
	pad := strings.Repeat("z", 1990)
	boundaryScript := `{"schema": "graftdeck.replay/v1", "steps": [` +
		`{"action": "type", "args": {"text": "${PASSWORD}` + pad + `"}, "vars": ["PASSWORD"]},` +
		`{"action": "expect", "args": {"target": "Welcome"}}]}`
	shortSecret := "S3CRET-BOUNDARY-TOKEN"
	out, text, isErr = runReplay(t, s, dev, map[string]any{"session": id, "script": boundaryScript,
		"vars": map[string]any{"PASSWORD": shortSecret}, "wait_s": 0.01})
	if isErr || out.Passed || out.Failed == nil || out.Failed.Step != 2 {
		t.Fatalf("boundary secret expect: %s", text)
	}
	if strings.Contains(text, "TOKEN") || strings.Contains(text, "BOUNDARY") || strings.Contains(text, "S3CRET") {
		t.Fatalf("fragment of boundary variable leaked in replay error: %s", text)
	}
}
