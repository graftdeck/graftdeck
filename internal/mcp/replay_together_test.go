package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/session"
	"github.com/graftdeck/graftdeck/internal/store"
)

// phoneFake is an engine of one platform with one screen: a Log In button and, once it was tapped, a greeting.
type phoneFake struct {
	*fake
	name   string // x86sim or android
	screen string // what a snapshot shows
	hello  string // what expect finds; "" fails
	meet   *sync.WaitGroup
	mu     sync.Mutex
	did    []string
}

func (f *phoneFake) Name() string { return f.name }

func (f *phoneFake) Launch(_ context.Context, _ backend.Device, app string) error {
	f.note("launch " + app)
	return nil
}

func (f *phoneFake) Terminate(_ context.Context, _ backend.Device, app string) error {
	f.note("terminate " + app)
	return errors.New("not running") // as simctl says of an app that does not run: the launch goes on
}

func (f *phoneFake) ListApps(context.Context, backend.Device) ([]backend.App, error) { return nil, nil }
func (f *phoneFake) Uninstall(context.Context, backend.Device, string) error         { return nil }

func (f *phoneFake) note(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.did = append(f.did, s)
}

func (f *phoneFake) DeviceTools(context.Context) ([]backend.ToolDef, error) {
	var out []backend.ToolDef
	for _, n := range []string{"snapshot", "tap", "expect", "wait_for", "swipe"} {
		out = append(out, backend.ToolDef{Name: n, InputSchema: json.RawMessage(`{"type":"object"}`)})
	}
	return out, nil
}

func (f *phoneFake) CallDeviceTool(ctx context.Context, _ backend.Device, name string, args map[string]any) (json.RawMessage, error) {
	answer := func(text string, isErr bool) (json.RawMessage, error) {
		return json.Marshal(map[string]any{"content": []map[string]string{{"type": "text", "text": text}}, "isError": isErr})
	}
	if name == "snapshot" {
		return answer(f.screen, false)
	}
	f.note(fmt.Sprint(name, " ", args["target"]))
	switch name {
	case "tap":
		if f.meet != nil { // both devices are at this step at the same time, or the test's deadline passes
			f.meet.Done()
			met := make(chan struct{})
			go func() { f.meet.Wait(); close(met) }()
			select {
			case <-met:
			case <-time.After(5 * time.Second):
				return answer("the other device never came", true)
			}
		}
	case "expect":
		if f.hello == "" {
			return answer(`FAIL: no "Hello ana"`, true)
		}
	}
	return answer("PASS", false)
}

const iphoneScreen = `@e3 button "Log In" id=login (201,525)`
const androidScreen = `e7 Button text="LOG IN" resource-id="dev.shop.android:id/login" clickable bounds=[0,0][10,10]`

func newPhones(t *testing.T, iphone, android *phoneFake) (*Server, *session.Manager, string, string) {
	t.Helper()
	old := replayPoll
	replayPoll = time.Millisecond
	t.Cleanup(func() { replayPoll = old })
	st, _ := store.New(t.TempDir())
	m := &session.Manager{Store: st, Backends: map[string]backend.Backend{"x86sim": iphone, "android": android}, Default: "x86sim"}
	s := New("graftdeck", "test", Instructions)
	d := Deps{Manager: m, ProjectsDir: t.TempDir(), PanelURL: "https://panel.test"}
	Register(s, d)
	registerReplay(s, d)
	who := store.Actor{Kind: "agent", Name: "Dev", Org: "o1", Owner: "token:dev"}
	var ids []string
	for engine, app := range map[string]string{"x86sim": "dev.shop.ios", "android": "dev.shop.android"} {
		x, err := m.Up(t.Context(), who, engine, backend.Target{}, "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Update(x.ID, func(x *store.Session) error { x.Stats = map[string]any{"app": app}; return nil }); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, engine+" "+x.ID)
	}
	slices.Sort(ids) // android first
	return s, m, strings.TrimPrefix(ids[1], "x86sim "), strings.TrimPrefix(ids[0], "android ")
}

const shopScript = `{"schema": "graftdeck.replay/v1", "app_id": "dev.shop.ios", "backend": "x86sim", "steps": [
 {"action": "launch", "args": {"bundle_id": "dev.shop.ios"}},
 {"action": "tap", "element": {"arg": "target", "role": "button", "label": "Log In", "id": "login", "x": 201, "y": 525}},
 {"action": "expect", "args": {"target": "Hello ana"}}]}`

type togetherAnswer struct {
	Running, Passed bool
	Steps           []togetherStep
	Differs         []int
	Rerun           []string
	Devices         []struct {
		Session, Device, Platform, State string
		Results                          []struct {
			OK    bool
			MS    *int64
			Error string
		}
		Failed *struct {
			Step       int
			Before     string
			Screenshot struct{ URL string }
		}
	}
}

func runTogether(t *testing.T, s *Server, c *Caller, args map[string]any) (togetherAnswer, string, bool) {
	t.Helper()
	text, isErr := toolText(t, call(t, s, c, "tools/call", map[string]any{"name": "session_replay_together", "arguments": args}))
	var out togetherAnswer
	if !isErr {
		if err := json.Unmarshal([]byte(text), &out); err != nil {
			t.Fatalf("answer: %v %s", err, text)
		}
	}
	return out, text, isErr
}

// An iPhone's script runs on both phones at once: each launches its own app and taps the button its own screen shows.
func TestReplayTogetherRunsOneScriptOnBothPlatforms(t *testing.T) {
	var meet sync.WaitGroup
	meet.Add(2)
	iphone := &phoneFake{fake: &fake{}, name: "x86sim", screen: iphoneScreen, hello: "Hello ana", meet: &meet}
	android := &phoneFake{fake: &fake{}, name: "android", screen: androidScreen, hello: "Hello ana", meet: &meet}
	s, _, i, a := newPhones(t, iphone, android)
	out, text, isErr := runTogether(t, s, agentTok("dev", "Dev", identity.Developer), map[string]any{"sessions": []string{i, a}, "script": shopScript, "wait_s": 1})
	if isErr || !out.Passed || out.Running || len(out.Differs) != 0 || len(out.Rerun) != 0 || len(out.Devices) != 2 || len(out.Steps) != 3 {
		t.Fatalf("both pass: %s", text)
	}
	if out.Devices[0].Session != i || out.Devices[0].Platform != "iOS" || out.Devices[1].Platform != "Android" || out.Steps[1].What != `tap button "Log In" id=login` {
		t.Fatalf("the order asked for, with names: %s", text)
	}
	for _, d := range out.Devices {
		if len(d.Results) != 3 || d.Results[2].MS == nil || d.State != "passed" {
			t.Fatalf("every step has a result and a time: %s", text)
		}
	}
	if want := []string{"launch dev.shop.ios", "tap id:login", "expect Hello ana"}; !slices.Equal(iphone.did, want) {
		t.Fatalf("iPhone: %v", iphone.did)
	}
	if want := []string{"terminate dev.shop.android", "launch dev.shop.android", "tap @e7", "expect Hello ana"}; !slices.Equal(android.did, want) {
		t.Fatalf("Android: %v", android.did)
	}
}

// A failure stays on its device: the other finishes, the answer names the step they did not agree on, and rerun runs
// the script again on the failed one only. The script comes from the iPhone's own recording this time.
func TestReplayTogetherComparesAFailureAndRunsOnlyItAgain(t *testing.T) {
	iphone := &phoneFake{fake: &fake{}, name: "x86sim", screen: iphoneScreen, hello: "Hello ana"}
	android := &phoneFake{fake: &fake{}, name: "android", screen: androidScreen}
	s, _, i, a := newPhones(t, iphone, android)
	dev := agentTok("dev", "Dev", identity.Developer)
	if _, text, isErr := runTogether(t, s, dev, map[string]any{"sessions": []string{i, a}, "from": i}); !isErr || !strings.Contains(text, "no recorded actions yet") {
		t.Fatalf("nothing recorded: %s", text)
	}
	if out, text, _ := runReplay(t, s, dev, map[string]any{"session": i, "script": shopScript}); !out.Passed {
		t.Fatalf("recording: %s", text)
	}
	iphone.did = nil
	out, text, isErr := runTogether(t, s, dev, map[string]any{"sessions": []string{a, i}, "from": i, "wait_s": 0})
	if isErr || out.Passed || !slices.Equal(out.Differs, []int{3}) || !slices.Equal(out.Rerun, []string{a}) || out.Devices[1].State != "passed" {
		t.Fatalf("one failed: %s", text)
	}
	if f := out.Devices[0].Failed; f == nil || f.Step != 3 || f.Before != "PASS" || // what the tap before it answered
		!strings.HasPrefix(f.Screenshot.URL, "https://panel.test/api/sessions/"+a+"/files/screenshots/") {
		t.Fatalf("the failure with its screenshot: %s", text)
	}
	ran := len(iphone.did)
	android.hello = "Hello ana"
	if out, text, _ := runTogether(t, s, dev, map[string]any{"sessions": out.Rerun, "from": i}); !out.Passed || len(out.Devices) != 1 || len(iphone.did) != ran {
		t.Fatalf("rerun of the failed one: %s, iPhone %v", text, iphone.did)
	}
}

// What cannot work is refused before any device is touched.
func TestReplayTogetherRefusesBeforeItTouchesADevice(t *testing.T) {
	iphone := &phoneFake{fake: &fake{}, name: "x86sim", screen: iphoneScreen, hello: "x"}
	android := &phoneFake{fake: &fake{}, name: "android", screen: androidScreen, hello: "x"}
	s, m, i, a := newPhones(t, iphone, android)
	dev := agentTok("dev", "Dev", identity.Developer)
	points := `{"schema": "graftdeck.replay/v1", "backend": "x86sim", "steps": [{"action": "swipe", "args": {"direction": "up"}}, {"action": "tap", "args": {"x": 5, "y": 6}}]}`
	secret := `{"schema": "graftdeck.replay/v1", "vars": ["PASSWORD"], "steps": [{"action": "wait_for", "args": {"target": "OK"}}]}`
	for name, c := range map[string]struct {
		who  *Caller
		args map[string]any
		want string
	}{
		"a point of the other screen": {dev, map[string]any{"sessions": []string{i, a}, "script": points}, "step 2 (tap): it touches a point of the iOS screen"},
		"a variable without a value":  {dev, map[string]any{"sessions": []string{i, a}, "script": secret}, "variable PASSWORD"},
		"one session twice":           {dev, map[string]any{"sessions": []string{i, i}, "script": shopScript}, "twice"},
		"no sessions":                 {dev, map[string]any{"sessions": []string{}, "script": shopScript}, "1 to 8"},
		"no script":                   {dev, map[string]any{"sessions": []string{i}}, "give a script"},
		"both scripts":                {dev, map[string]any{"sessions": []string{i}, "script": shopScript, "from": i}, "not both"},
		"someone else's session":      {agentTok("other", "Other", identity.Developer), map[string]any{"sessions": []string{i, a}, "script": shopScript}, "not yours to drive"},
		"a viewer":                    {agentTok("viewer", "Viewer", identity.Viewer), map[string]any{"sessions": []string{i, a}, "script": shopScript}, "unknown tool"},
	} {
		if _, text, isErr := runTogether(t, s, c.who, c.args); !isErr || !strings.Contains(text, c.want) {
			t.Errorf("%s: %s", name, text)
		}
	}
	// a person of two organizations cannot join their devices: whoever may see one device's results sees them all
	x, err := m.Up(t.Context(), store.Actor{Kind: "agent", Name: "Dev", Org: "o2", Owner: "token:dev"}, "x86sim", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	both := Caller{P: identity.Principal{Kind: "local", InstanceAdmin: true, Role: identity.Owner}, DefaultOrg: "o1"}
	if _, err := s.PrepareTogether(t.Context(), m, both, TogetherRequest{Sessions: []string{i, x.ID}, Script: shopScript}, ""); err == nil || !strings.Contains(err.Error(), "one organization") {
		t.Errorf("two organizations: %v", err)
	}
	// a person has the iPhone: an agent's joint run does not start on the Android device either
	person := store.Actor{Kind: "human", Name: "Ana", Org: "o1", Owner: "user:ana"}
	if _, err := m.TakeOver(t.Context(), person, i); err != nil {
		t.Fatal(err)
	}
	if _, text, isErr := runTogether(t, s, dev, map[string]any{"sessions": []string{a, i}, "script": shopScript}); !isErr || !strings.Contains(text, "Ana has taken this device over") {
		t.Errorf("a held device: %s", text)
	}
	if len(iphone.did)+len(android.did) != 0 {
		t.Errorf("a refused run touched a device: %v %v", iphone.did, android.did)
	}
	// but the person who has it can run it from the panel
	mine := *dev
	mine.Person = true
	run, err := s.PrepareTogether(t.Context(), m, mine, TogetherRequest{Sessions: []string{i, a}, Script: shopScript}, "")
	if err != nil {
		t.Fatal(err)
	}
	run.Run(t.Context())
	if b, _ := json.Marshal(run); !strings.Contains(string(b), `"passed":true`) {
		t.Fatalf("the person's own run: %s", b)
	}
}
