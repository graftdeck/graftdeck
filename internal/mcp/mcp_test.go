package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/session"
	"github.com/graftdeck/graftdeck/internal/store"
)

// fake is a backend with device tools (like x86sim's MCP): it records the device each call went to.
type fake struct {
	calledOn []string
}

func (f *fake) Name() string                                         { return "fake" }
func (f *fake) Health(context.Context) (map[string]string, error)    { return map[string]string{}, nil }
func (f *fake) Boot(context.Context, backend.Device) error           { return nil }
func (f *fake) Release(context.Context, backend.Device) error        { return nil }
func (f *fake) Sync(context.Context, string, string) (string, error) { return "/r", nil }
func (f *fake) Install(context.Context, backend.Device, string) error {
	return nil
}
func (f *fake) Launch(context.Context, backend.Device, string) error { return nil }
func (f *fake) Exec(context.Context, string, io.Writer) (int, error) { return 0, nil }
func (f *fake) Screenshot(_ context.Context, _ backend.Device, w io.Writer) error {
	_, err := w.Write([]byte("\x89PNGdata"))
	return err
}
func (f *fake) Create(_ context.Context, id string, _ backend.Target) (backend.Device, error) {
	return backend.Device{ID: "dev-" + id}, nil
}
func (f *fake) Build(context.Context, string, backend.Device, string, string, io.Writer) (backend.BuildResult, error) {
	return backend.BuildResult{App: "/r/X.app", BundleID: "lab.x"}, nil
}
func (f *fake) DeviceTools(context.Context) ([]backend.ToolDef, error) {
	return []backend.ToolDef{{Name: "tap", Description: "Tap an element", InputSchema: json.RawMessage(
		`{"type":"object","properties":{"phone":{"type":"string"},"target":{"type":"string"}},"required":["target"]}`),
		Annotations: json.RawMessage(`{"readOnlyHint":false}`)}}, nil
}
func (f *fake) CallDeviceTool(_ context.Context, d backend.Device, name string, args map[string]any) (json.RawMessage, error) {
	f.calledOn = append(f.calledOn, d.ID+":"+name+":"+args["target"].(string))
	return json.RawMessage(`{"content":[{"type":"text","text":"tapped"}]}`), nil
}

func newServer(t *testing.T) (*Server, *session.Manager, *fake) {
	t.Helper()
	st, _ := store.New(t.TempDir())
	fb := &fake{}
	m := &session.Manager{Store: st, Backends: map[string]backend.Backend{"fake": fb}, Default: "fake"}
	projects := t.TempDir()
	os.MkdirAll(filepath.Join(projects, "App"), 0o755)
	s := New("graftdeck", "test", Instructions)
	s.AllowAdmin = true
	Register(s, Deps{Manager: m, ProjectsDir: projects, DefaultDevice: "iPhone 17 Pro", ConfigFile: filepath.Join(t.TempDir(), "graftdeck.json")})
	return s, m, fb
}

func call(t *testing.T, s *Server, c *Caller, method string, params any) map[string]any {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	resp := s.Handle(context.Background(), c, b)
	out, _ := json.Marshal(resp)
	var m map[string]any
	json.Unmarshal(out, &m)
	return m
}

func toolText(t *testing.T, r map[string]any) (string, bool) {
	t.Helper()
	res, _ := r["result"].(map[string]any)
	if res == nil {
		t.Fatalf("no result: %v", r)
	}
	content, _ := res["content"].([]any)
	var b strings.Builder
	for _, c := range content {
		if m, ok := c.(map[string]any); ok && m["type"] == "text" {
			b.WriteString(m["text"].(string))
		}
	}
	isErr, _ := res["isError"].(bool)
	return b.String(), isErr
}

func toolNames(t *testing.T, s *Server, c *Caller) map[string]map[string]any {
	r := call(t, s, c, "tools/list", map[string]any{})
	out := map[string]map[string]any{}
	list := r["result"].(map[string]any)["tools"]
	if list == nil {
		return out
	}
	for _, x := range list.([]any) {
		m := x.(map[string]any)
		out[m["name"].(string)] = m
	}
	return out
}

// agentTok is an agent token's caller in organization o1 with a role.
func agentTok(id, label string, role identity.Role) *Caller {
	return &Caller{Transport: "test", DefaultOrg: "o1", P: identity.Principal{Kind: "token", Org: "o1", Role: role, Via: "token",
		Token: &identity.Token{ID: id, Kind: identity.Agent, Org: "o1", Label: label, Role: role}}}
}

// local is this machine's caller (instance admin).
func local(client string) *Caller {
	return &Caller{Client: client, Transport: "test", DefaultOrg: "o1", P: identity.Local("o1", "test")}
}

func TestInitializeAnswersTheClientsVersion(t *testing.T) {
	s, _, _ := newServer(t)
	c := &Caller{Transport: "test"}
	r := call(t, s, c, "initialize", map[string]any{"protocolVersion": "2025-03-26", "clientInfo": map[string]any{"name": "claude-code"}})
	res := r["result"].(map[string]any)
	if res["protocolVersion"] != "2025-03-26" || c.Client != "claude-code" || !strings.Contains(res["instructions"].(string), "session_open") {
		t.Fatalf("initialize %v client %q", res, c.Client)
	}
	if call(t, s, c, "nope", nil)["error"] == nil {
		t.Fatal("unknown method accepted")
	}
	// a notification gets no answer
	if s.Handle(context.Background(), c, []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)) != nil {
		t.Fatal("answered a notification")
	}
}

func TestSessionWaitAdvertisesThatPreparingRequiresAnotherCall(t *testing.T) {
	s, m, _ := newServer(t)
	c := local("test")
	sess, err := m.Prepare(store.Actor{Kind: "agent", Name: "test", Org: "o1"}, "", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	a := map[string]any{"session": sess.ID, "timeout_s": 1}
	r := call(t, s, c, "tools/call", map[string]any{"name": "session_wait", "arguments": a})
	body, failed := toolText(t, r)
	var state struct{ State store.State }
	if failed || json.Unmarshal([]byte(body), &state) != nil || state.State != store.Preparing {
		t.Fatalf("wait during boot: %s", body)
	}
	description, _ := toolNames(t, s, c)["session_wait"]["description"].(string)
	if !strings.Contains(description, "timeout can return preparing") || !strings.Contains(description, "session_run only after the state is ready") {
		t.Fatalf("client instructions for a timed-out wait: %q", description)
	}
	if _, err := m.Start(t.Context(), sess.Actor, sess.ID); err != nil {
		t.Fatal(err)
	}
	r = call(t, s, c, "tools/call", map[string]any{"name": "session_wait", "arguments": a})
	body, failed = toolText(t, r)
	if failed || json.Unmarshal([]byte(body), &state) != nil || state.State != store.Ready {
		t.Fatalf("wait after boot: %s", body)
	}
}

type preparingBackend struct {
	*fake
	progress backend.Pretranslation
}

func TestSessionOpenWaitCapAndSessionWaitQueue(t *testing.T) {
	s, m, _ := newServer(t)
	m.MaxConcurrent, m.RoomWait = 1, 7*time.Second
	c := agentTok("dev", "Dev", identity.Developer)
	lifetime, disconnect := context.WithCancel(t.Context())
	defer disconnect()
	c.lifetime = lifetime
	tool := func(name string, args map[string]any) (string, bool) {
		t.Helper()
		return toolText(t, call(t, s, c, "tools/call", map[string]any{"name": name, "arguments": args}))
	}
	open := func(args map[string]any) string {
		t.Helper()
		body, failed := tool("session_open", args)
		var result struct{ Session string }
		if failed || json.Unmarshal([]byte(body), &result) != nil || result.Session == "" {
			t.Fatalf("session_open: %s", body)
		}
		return result.Session
	}
	if _, err := m.Up(t.Context(), store.Actor{Org: c.P.Org, Owner: c.P.Subject()}, "", backend.Target{}, ""); err != nil {
		t.Fatal(err)
	}
	for _, value := range []any{-1, 3601, 0.5, "1", nil} {
		if body, failed := tool("session_open", map[string]any{"wait_s": value}); !failed || !strings.Contains(body, "wait_s must be an integer") {
			t.Fatalf("wait_s %v: %s", value, body)
		}
	}
	if body, failed := tool("session_open", map[string]any{"wait_s": 0}); !failed || !strings.Contains(body, "installation limit") {
		t.Fatalf("wait_s 0: %s", body)
	}
	first, second := open(nil), open(nil)
	if body, failed := tool("session_wait", map[string]any{"session": second, "timeout_s": 1}); failed {
		t.Fatal(body)
	} else {
		var result struct {
			State     store.State
			Preparing session.Preparing
		}
		if json.Unmarshal([]byte(body), &result) != nil || result.State != store.Preparing || result.Preparing.Waiting == nil {
			t.Fatalf("session_wait did not show waiting: %s", body)
		}
		w := result.Preparing.Waiting
		if w.For != "organization limit" || w.Ahead == nil || *w.Ahead != 1 || w.Since.IsZero() || !strings.Contains(w.Reason, "installation limit") {
			t.Fatalf("session_wait queue: %s", body)
		}
	}
	capped := open(map[string]any{"wait_s": 1})
	body, failed := tool("session_wait", map[string]any{"session": capped, "timeout_s": 3})
	var state struct{ State store.State }
	if failed || json.Unmarshal([]byte(body), &state) != nil || state.State != store.Failed || !strings.Contains(body, "timed out waiting") || !strings.Contains(body, "installation limit") {
		t.Fatalf("cap did not end the open: %s", body)
	}
	disconnect()
	for _, id := range []string{first, second} {
		// The withdrawn open passes through release_pending while its release runs; on a loaded CI runner that
		// outlasted one 2 s wait ("state": "release_pending", "reason": "room: context canceled", 15 Dec 2026).
		var body string
		var failed bool
		for deadline := time.Now().Add(15 * time.Second); ; {
			body, failed = tool("session_wait", map[string]any{"session": id, "timeout_s": 2})
			if failed || json.Unmarshal([]byte(body), &state) != nil || state.State != store.Releasing || time.Now().After(deadline) {
				break
			}
		}
		if failed || state.State != store.Failed || !strings.Contains(body, "context canceled") {
			t.Fatalf("disconnect did not withdraw open: %s", body)
		}
	}
}

func (b *preparingBackend) Pretranslation(context.Context) (backend.Pretranslation, error) {
	return b.progress, nil
}

func (*preparingBackend) PretranslationAction(context.Context, string) error { return nil }

func TestSessionToolsReportEnginePreparationToViewers(t *testing.T) {
	s, m, fb := newServer(t)
	b := &preparingBackend{fake: fb, progress: backend.Pretranslation{
		State: "running", ChunksDone: 330, ChunksTotal: 597, Message: "/private/cache",
	}}
	m.Backends["fake"] = b
	x, err := m.Up(t.Context(), store.Actor{Kind: "human", Org: "o1"}, "fake", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	viewer := agentTok("viewer", "View", identity.Viewer)
	read := func(tool string) string {
		t.Helper()
		r := call(t, s, viewer, "tools/call", map[string]any{"name": tool, "arguments": map[string]any{"session": x.ID}})
		body, failed := toolText(t, r)
		var result map[string]json.RawMessage
		if failed || json.Unmarshal([]byte(body), &result) != nil {
			t.Fatalf("%s: %s", tool, body)
		}
		if value := result["preparing"]; value != nil {
			var compact bytes.Buffer
			if err := json.Compact(&compact, value); err != nil {
				t.Fatal(err)
			}
			return compact.String()
		}
		return ""
	}
	const want = `{"state":"running","chunks_done":330,"chunks_total":597}`
	for _, tool := range []string{"session_get", "session_wait"} {
		if got := read(tool); got != want {
			t.Fatalf("%s preparing = %s, want %s", tool, got, want)
		}
	}
	b.progress = backend.Pretranslation{State: "idle", UpToDate: 597, Total: 597}
	m.InvalidatePretranslation("fake")
	for _, tool := range []string{"session_get", "session_wait"} {
		if got := read(tool); got != "" {
			t.Fatalf("%s reports preparation after completion: %s", tool, got)
		}
	}
}

// Roles: a developer token sees no installation tools and cannot drive another agent's session; device tools are
// offered with "session" in place of the backend's "phone" and act on that session's device only.
func TestDeveloperDrivesOnlyItsOwnSessions(t *testing.T) {
	s, m, fb := newServer(t)
	alice := agentTok("t_alice", "alice", identity.Developer)
	bob := agentTok("t_bob", "bob", identity.Developer)
	owner := local("panel-owner")

	tools := toolNames(t, s, alice)
	for _, admin := range []string{"config_set", "config_get", "device_power", "logs_query", "devices_list"} {
		if _, ok := tools[admin]; ok {
			t.Fatalf("a developer sees %s", admin)
		}
	}
	tap, ok := tools["device_tap"]
	if !ok {
		t.Fatalf("device_tap missing: %v", tools)
	}
	schema := tap["inputSchema"].(map[string]any)
	props := schema["properties"].(map[string]any)
	if props["phone"] != nil || props["session"] == nil || !strings.Contains(strings.Join(toStrings(schema["required"]), ","), "session") {
		t.Fatalf("device_tap schema %v", schema)
	}
	if _, ok := toolNames(t, s, owner)["config_set"]; !ok {
		t.Fatal("owner lacks config_set")
	}

	txt, isErr := toolText(t, call(t, s, alice, "tools/call", map[string]any{"name": "session_open", "arguments": map[string]any{"project": "App"}}))
	if isErr {
		t.Fatal(txt)
	}
	var opened map[string]any
	json.Unmarshal([]byte(txt), &opened)
	id := opened["session"].(string)
	waitReady(t, m, id)
	if x, _ := m.Store.Get(id); x.Actor != (store.Actor{Kind: "agent", Name: "alice", Org: "o1", Owner: "token:t_alice"}) || x.Org != "o1" || x.Owner != "token:t_alice" {
		t.Fatalf("session %+v, want alice's in o1", x)
	}

	// bob may see alice's session (same organization) but not tap on it or close it
	if txt, isErr := toolText(t, call(t, s, bob, "tools/call", map[string]any{"name": "device_tap", "arguments": map[string]any{"session": id, "target": "OK"}})); !isErr || !strings.Contains(txt, "not yours to drive") {
		t.Fatalf("bob tapped alice's session: %q", txt)
	}
	if txt, _ := toolText(t, call(t, s, bob, "tools/call", map[string]any{"name": "sessions_list", "arguments": map[string]any{}})); !strings.Contains(txt, id) {
		t.Fatalf("bob does not see the organization's session: %s", txt)
	}
	// an agent of another organization sees nothing of it
	eve := agentTok("t_eve", "eve", identity.Admin)
	eve.P.Org, eve.P.Token.Org = "o2", "o2"
	if txt, _ := toolText(t, call(t, s, eve, "tools/call", map[string]any{"name": "sessions_list", "arguments": map[string]any{}})); strings.Contains(txt, id) {
		t.Fatalf("another organization lists the session: %s", txt)
	}
	if _, isErr := toolText(t, call(t, s, eve, "tools/call", map[string]any{"name": "session_get", "arguments": map[string]any{"session": id}})); !isErr {
		t.Fatal("another organization read the session")
	}
	// a viewer token gets only read-only tools
	viewer := agentTok("t_v", "watcher", identity.Viewer)
	vt := toolNames(t, s, viewer)
	if _, ok := vt["session_open"]; ok {
		t.Fatal("a viewer may open sessions")
	}
	if _, ok := vt["session_get"]; !ok {
		t.Fatal("a viewer lacks session_get")
	}
	if _, isErr := toolText(t, call(t, s, bob, "tools/call", map[string]any{"name": "session_close", "arguments": map[string]any{"session": id}})); !isErr {
		t.Fatal("bob closed alice's session")
	}
	// alice taps her own: it reaches her device, whatever "phone" she passes
	if txt, isErr := toolText(t, call(t, s, alice, "tools/call", map[string]any{"name": "device_tap", "arguments": map[string]any{"session": id, "target": "OK", "phone": "someone-else"}})); isErr || txt != "tapped" {
		t.Fatalf("alice's tap: %q %v", txt, isErr)
	}
	if len(fb.calledOn) != 1 || fb.calledOn[0] != "dev-"+id+":tap:OK" {
		t.Fatalf("device calls %v", fb.calledOn)
	}
	// the tap is in the session's timeline, as alice
	tl, _ := m.Timeline(context.Background(), id)
	found := false
	for _, e := range tl {
		found = found || (e.Event == "tool.tap" && e.Actor == "agent:alice")
	}
	if !found {
		t.Fatalf("no tool.tap by agent:alice in %+v", tl)
	}
	// an admin token may drive every session of its organization
	team := agentTok("t_ci", "ci", identity.Admin)
	if _, isErr := toolText(t, call(t, s, team, "tools/call", map[string]any{"name": "session_record", "arguments": map[string]any{"session": id, "action": "stop"}})); isErr {
		// the fake backend cannot record: what matters is that the call got past the check
		if txt, _ := toolText(t, call(t, s, team, "tools/call", map[string]any{"name": "session_record", "arguments": map[string]any{"session": id, "action": "stop"}})); strings.Contains(txt, "not yours") {
			t.Fatal("admin refused")
		}
	}
}

func TestScreenshotIsAnImageAndUnknownToolIsAnError(t *testing.T) {
	s, m, _ := newServer(t)
	c := local("x")
	sess, err := m.Up(context.Background(), store.Actor{Kind: "agent", Name: "x"}, "", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	r := call(t, s, c, "tools/call", map[string]any{"name": "session_screenshot", "arguments": map[string]any{"session": sess.ID}})
	content := r["result"].(map[string]any)["content"].([]any)
	img := content[0].(map[string]any)
	if img["type"] != "image" || img["mimeType"] != "image/png" || img["data"] == "" {
		t.Fatalf("screenshot content %v", img)
	}
	if _, isErr := toolText(t, call(t, s, c, "tools/call", map[string]any{"name": "nope"})); !isErr {
		t.Fatal("unknown tool did not fail")
	}
}

func TestConfigSetValidatesAndSaves(t *testing.T) {
	s, _, _ := newServer(t)
	c := local("")
	if txt, isErr := toolText(t, call(t, s, c, "tools/call", map[string]any{"name": "config_set", "arguments": map[string]any{"text": `{"panel":{"nope":1}}`}})); !isErr || !strings.Contains(txt, "nope") {
		t.Fatalf("bad config accepted: %q", txt)
	}
	if txt, isErr := toolText(t, call(t, s, c, "tools/call", map[string]any{"name": "config_set", "arguments": map[string]any{"text": `{"session":{"default_device":"iPhone 16"}}`}})); isErr {
		t.Fatal(txt)
	}
}

// stdio: one JSON message per line in, one answer per line out; notifications get none.
func TestStdio(t *testing.T) {
	s, _, _ := newServer(t)
	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"clientInfo":{"name":"t"}}}` + "\n" +
		`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n" + `{"jsonrpc":"2.0","id":2,"method":"tools/list"}` + "\n")
	var out bytes.Buffer
	if err := s.ServeStdio(context.Background(), in, &out, identity.Principal{Kind: "local", Org: "o1", Role: identity.Admin, Via: "stdio"}, "o1"); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[1], `"session_open"`) || strings.Contains(lines[1], `"config_set"`) {
		t.Fatalf("stdio answers: %d lines; team scope must not list admin tools", len(lines))
	}
}

func waitReady(t *testing.T, m *session.Manager, id string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if x, _ := m.Store.Get(id); x != nil && x.State == store.Ready {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("session %s never became ready", id)
}

func toStrings(v any) []string {
	var out []string
	if l, ok := v.([]any); ok {
		for _, x := range l {
			out = append(out, x.(string))
		}
	}
	return out
}

// A token's agent may open only projects under the projects folder; an instance admin may name any folder.
func TestSessionOpenConfinesTokenAgentsToTheProjectsFolder(t *testing.T) {
	s, m, _ := newServer(t)
	agentC := agentTok("t_a", "a", identity.Admin)
	for _, p := range []string{"/etc", "../../etc"} {
		txt, isErr := toolText(t, call(t, s, agentC, "tools/call", map[string]any{"name": "session_open", "arguments": map[string]any{"project": p}}))
		if !isErr || !strings.Contains(txt, "not inside the projects folder") {
			t.Fatalf("project %q: %q", p, txt)
		}
	}
	owner := local("")
	txt, isErr := toolText(t, call(t, s, owner, "tools/call", map[string]any{"name": "session_open", "arguments": map[string]any{"project": t.TempDir()}}))
	if isErr {
		t.Fatalf("owner with an absolute path: %q", txt)
	}
	var opened map[string]any
	json.Unmarshal([]byte(txt), &opened)
	waitReady(t, m, opened["session"].(string)) // its start runs in the background; let it finish before cleanup
}

func TestProjectPathByAuthority(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "external")); err != nil {
		t.Fatal(err)
	}
	real, _ := filepath.EvalSymlinks(outside)
	rel, _ := filepath.Rel(root, outside)
	for _, p := range []string{"external", rel} {
		if got, err := projectPath(root, p, false); err != nil || got != real {
			t.Errorf("unconfined %s: %s %v", p, got, err)
		}
		if _, err := projectPath(root, p, true); err == nil {
			t.Error("outside project accepted")
		}
	}
	if _, err := projectPath(root, "typo", true); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Error(err)
	}
}

func TestUnavailableGitLeavesNoSession(t *testing.T) {
	s, m, _ := newServer(t)
	_, failed := toolText(t, call(t, s, local("owner"), "tools/call", map[string]any{"name": "session_open", "arguments": map[string]string{"git": "https://example.org/app"}}))
	if all, err := m.Store.List(false); err != nil || !failed || len(all) != 0 {
		t.Fatal(failed, all, err)
	}
}

type catalogFake struct {
	*fake
	models []string
}

func (c *catalogFake) Models(context.Context) ([]string, error) { return c.models, nil }

// session_open refuses a model the backend does not list, at once and with the models of that name, instead of a
// session that fails when the engine creates the device; a listed model (in any case) opens as before.
func TestSessionOpenRefusesAnUnknownModel(t *testing.T) {
	st, _ := store.New(t.TempDir())
	fb := &catalogFake{fake: &fake{}, models: []string{"iPhone 17 Pro", "iPad Air 11-inch (M3)", "iPad (A16)"}}
	m := &session.Manager{Store: st, Backends: map[string]backend.Backend{"fake": fb}, Default: "fake"}
	s := New("graftdeck", "test", Instructions)
	Register(s, Deps{Manager: m, DefaultDevice: "iPhone 17 Pro"})
	alice := agentTok("t_a", "a", identity.Developer)
	open := func(device string) (string, bool) {
		return toolText(t, call(t, s, alice, "tools/call", map[string]any{"name": "session_open", "arguments": map[string]any{"device": device}}))
	}
	txt, isErr := open("iPad")
	if !isErr || !strings.Contains(txt, `unknown device model "iPad"`) || !strings.Contains(txt, "iPad Air 11-inch (M3), iPad (A16)") ||
		!strings.Contains(txt, "devices_models") {
		t.Fatalf("unknown model: %v %s", isErr, txt)
	}
	if list, _ := m.Store.List(false); len(list) != 0 {
		t.Fatalf("a session was made for an unknown model: %d", len(list))
	}
	txt, isErr = open("ipad air 11-inch (m3)")
	var opened map[string]any
	if isErr || json.Unmarshal([]byte(txt), &opened) != nil || opened["session"] == nil {
		t.Fatalf("listed model: %v %s", isErr, txt)
	}
	waitReady(t, m, opened["session"].(string))
}
