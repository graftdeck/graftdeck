package panel

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"graftdeck/internal/backend"
	"graftdeck/internal/logx"
	"graftdeck/internal/mcp"
	"graftdeck/internal/session"
	"graftdeck/internal/store"
	"graftdeck/internal/tokens"
)

// fake is a backend that answers instantly, so the panel can be tested without a simulator.
type fake struct{ released int }

func (f *fake) Name() string { return "fake" }
func (f *fake) Health(context.Context) (map[string]string, error) {
	return map[string]string{"xcode": "Xcode 27.2"}, nil
}
func (f *fake) Create(context.Context, string, backend.Target) (backend.Device, error) {
	return backend.Device{ID: "DEV-1"}, nil
}
func (f *fake) Boot(context.Context, backend.Device) error            { return nil }
func (f *fake) Release(context.Context, backend.Device) error         { f.released++; return nil }
func (f *fake) Sync(context.Context, string, string) (string, error)  { return "/remote/proj", nil }
func (f *fake) Install(context.Context, backend.Device, string) error { return nil }
func (f *fake) Launch(context.Context, backend.Device, string) error  { return nil }
func (f *fake) Exec(_ context.Context, cmd string, w io.Writer) (int, error) {
	io.WriteString(w, "ran: "+cmd)
	return 0, nil
}
func (f *fake) Screenshot(_ context.Context, _ backend.Device, w io.Writer) error {
	_, err := w.Write([]byte("\x89PNG fake"))
	return err
}
func (f *fake) Build(_ context.Context, _ string, _ backend.Device, _, _ string, w io.Writer) (backend.BuildResult, error) {
	io.WriteString(w, "** BUILD SUCCEEDED **\n")
	return backend.BuildResult{App: "/remote/X.app", BundleID: "lab.x", Duration: time.Second}, nil
}
func (f *fake) Devices(context.Context) ([]backend.DeviceState, error) {
	return []backend.DeviceState{{ID: "DEV-1", State: "running", Running: true, Model: "iPhone 17 Pro"}, {ID: "spare", State: "off"}}, nil
}

const token = "0123456789abcdef0123456789abcdef"

type env struct {
	srv      *httptest.Server
	s        *Server
	m        *session.Manager
	projects string
	cfgFile  string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	home := t.TempDir()
	logs := filepath.Join(home, "logs")
	if err := logx.Init(logs, "debug", "json"); err != nil {
		t.Fatal(err)
	}
	st, _ := store.New(filepath.Join(home, "sessions"))
	m := &session.Manager{Store: st, Backends: map[string]backend.Backend{"fake": &fake{}}, Default: "fake"}
	projects := filepath.Join(home, "projects")
	os.MkdirAll(filepath.Join(projects, "HelloWorld"), 0o755)
	ms := mcp.New("graftdeck", "test", mcp.Instructions)
	mcp.Register(ms, mcp.Deps{Manager: m, ProjectsDir: projects, LogsDir: logs, DefaultDevice: "iPhone 17 Pro"})
	s := &Server{Name: "graftdeck", Version: "test", Manager: m, Token: token, LogsDir: logs, ProjectsDir: projects, DefaultDev: "iPhone 17 Pro",
		ConfigFile: filepath.Join(home, "graftdeck.json"), MCP: ms.HTTP(MCPIdentity), AllowExec: true,
		Tokens: &tokens.Store{Path: filepath.Join(home, "agent-tokens.json")}}
	srv := httptest.NewServer(s.Handler())
	s.PublicURL = srv.URL
	t.Cleanup(srv.Close)
	return &env{srv: srv, s: s, m: m, projects: projects, cfgFile: s.ConfigFile}
}

// do sends a request as the panel page would: cookie plus the page's own Origin on actions.
func (e *env) do(t *testing.T, method, path string, body any) (int, []byte) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	}
	req, _ := http.NewRequest(method, e.srv.URL+path, rd)
	req.AddCookie(&http.Cookie{Name: "graftdeck_token", Value: token})
	if method != http.MethodGet {
		req.Header.Set("Origin", e.srv.URL)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func (e *env) waitJob(t *testing.T, id string) job {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, j := range e.s.jobs.snapshot("") {
			if j.ID == id && j.State != "running" {
				return j
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("job %s did not finish", id)
	return job{}
}

func TestAuthTokenCookieAndOrigin(t *testing.T) {
	e := newEnv(t)
	resp, _ := http.Get(e.srv.URL + "/api/info")
	if resp.StatusCode != 401 {
		t.Fatalf("no token: %d", resp.StatusCode)
	}
	resp, _ = http.Get(e.srv.URL + "/api/info?t=" + token)
	if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Set-Cookie"), "graftdeck_token=") {
		t.Fatalf("?t: %d %q", resp.StatusCode, resp.Header.Get("Set-Cookie"))
	}
	// an action with the cookie but from another page (no or foreign Origin) is refused
	for _, origin := range []string{"", "http://127.0.0.1:9999"} {
		req, _ := http.NewRequest("POST", e.srv.URL+"/api/restart", nil)
		req.AddCookie(&http.Cookie{Name: "graftdeck_token", Value: token})
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		resp, _ := http.DefaultClient.Do(req)
		if resp.StatusCode != 403 {
			t.Fatalf("origin %q: %d, want 403", origin, resp.StatusCode)
		}
	}
	// a bearer token (CLI, an agent) needs no Origin
	req, _ := http.NewRequest("POST", e.srv.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	resp, _ = http.DefaultClient.Do(req)
	if resp.StatusCode != 200 {
		t.Fatalf("bearer POST: %d", resp.StatusCode)
	}
}

// A session opened from the panel shows up at once (preparing), its job opens and runs it, the timeline has each step.
func TestCreateRunScreenshotCloseFromThePanel(t *testing.T) {
	e := newEnv(t)
	code, b := e.do(t, "POST", "/api/sessions", map[string]any{"project": "HelloWorld", "run": true})
	if code != 202 {
		t.Fatalf("create: %d %s", code, b)
	}
	var j job
	json.Unmarshal(b, &j)
	if j.Session == "" {
		t.Fatalf("job has no session id: %s", b)
	}
	if done := e.waitJob(t, j.ID); done.State != "done" {
		t.Fatalf("job %+v", done)
	}
	sess, _ := e.m.Store.Get(j.Session)
	if sess.State != store.Ready || sess.Actor.Kind != "human" || sess.Project != filepath.Join(e.projects, "HelloWorld") {
		t.Fatalf("session %+v", sess)
	}
	code, b = e.do(t, "GET", "/api/sessions/"+j.Session+"/timeline", nil)
	var tl []session.Entry
	json.Unmarshal(b, &tl)
	events := map[string]bool{}
	for _, x := range tl {
		events[x.Event] = true
	}
	for _, want := range []string{"session.created", "device.booted", "session.ready", "build.end", "app.install", "app.launch"} {
		if !events[want] {
			t.Fatalf("timeline lacks %s: %v", want, events)
		}
	}
	code, b = e.do(t, "POST", "/api/sessions/"+j.Session+"/screenshot", nil)
	var shot map[string]string
	json.Unmarshal(b, &shot)
	if code != 200 || shot["file"] == "" {
		t.Fatalf("screenshot %d %s", code, b)
	}
	code, b = e.do(t, "GET", "/api/sessions/"+j.Session+"/files/screenshots/"+shot["file"], nil)
	if code != 200 || !strings.HasPrefix(string(b), "\x89PNG") {
		t.Fatalf("screenshot file %d", code)
	}
	code, b = e.do(t, "GET", "/api/sessions/"+j.Session, nil)
	if code != 200 || !strings.Contains(string(b), `"screenshots":[{`) || !strings.Contains(string(b), `"caps"`) {
		t.Fatalf("session detail %d %s", code, b)
	}
	code, b = e.do(t, "POST", "/api/sessions/"+j.Session+"/down", nil)
	json.Unmarshal(b, &j)
	if code != 202 || e.waitJob(t, j.ID).State != "done" {
		t.Fatalf("down %d %s", code, b)
	}
	if s, _ := e.m.Store.Get(sess.ID); s.State != store.Closed {
		t.Fatalf("state after close %q", s.State)
	}
}

func TestProjectOutsideTheProjectsFolderIsRefused(t *testing.T) {
	e := newEnv(t)
	for _, p := range []string{"/etc", "../../etc", filepath.Join(e.projects, "..")} {
		code, b := e.do(t, "POST", "/api/sessions", map[string]any{"project": p})
		if code != 400 || !strings.Contains(string(b), "projects folder") {
			t.Fatalf("project %q: %d %s", p, code, b)
		}
	}
}

// Features the backend lacks answer 501 with the reason, never a crash or a hang.
func TestMissingCapabilitiesAnswer501(t *testing.T) {
	e := newEnv(t)
	s, err := e.m.Up(context.Background(), store.Actor{Kind: "agent", Name: "t"}, "", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/apps", "/live"} {
		code, b := e.do(t, "GET", "/api/sessions/"+s.ID+p, nil)
		if code != 501 {
			t.Fatalf("%s: %d %s", p, code, b)
		}
	}
	code, b := e.do(t, "POST", "/api/sessions/"+s.ID+"/exec", map[string]string{"cmd": "uname"})
	if code != 200 || !strings.Contains(string(b), "ran: uname") {
		t.Fatalf("exec: %d %s", code, b)
	}
	e.s.AllowExec = false
	if code, _ := e.do(t, "POST", "/api/sessions/"+s.ID+"/exec", map[string]string{"cmd": "uname"}); code != 403 {
		t.Fatalf("exec off: %d", code)
	}
}

func TestDevicesShowTheirOwnerSession(t *testing.T) {
	e := newEnv(t)
	s, _ := e.m.Up(context.Background(), store.Actor{Kind: "agent", Name: "t"}, "", backend.Target{}, "")
	deadline := time.Now().Add(5 * time.Second)
	for {
		code, b := e.do(t, "GET", "/api/devices", nil)
		if code == 200 && strings.Contains(string(b), s.ID) {
			if !strings.Contains(string(b), `"spare"`) {
				t.Fatalf("devices without an owner are listed too: %s", b)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("devices %d %s", code, b)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// The settings page saves only a configuration Graftdeck accepts, and keeps the previous file.
func TestConfigValidateAndSave(t *testing.T) {
	e := newEnv(t)
	code, b := e.do(t, "PUT", "/api/config", map[string]any{"text": `{"panel":{"listn":"x"}}`})
	if code != 400 || !strings.Contains(string(b), "listn") {
		t.Fatalf("unknown key: %d %s", code, b)
	}
	code, b = e.do(t, "PUT", "/api/config", map[string]any{"text": `{"session":{"timeouts":{"launch":"soon"}}}`})
	if code != 400 || !strings.Contains(string(b), "session.timeouts.launch") {
		t.Fatalf("bad duration: %d %s", code, b)
	}
	code, _ = e.do(t, "PUT", "/api/config", map[string]any{"text": "// mine\n{\"session\":{\"default_device\":\"iPhone 16\"}}", "dry_run": true})
	if code != 200 {
		t.Fatalf("dry run %d", code)
	}
	if _, err := os.Stat(e.cfgFile); !os.IsNotExist(err) {
		t.Fatal("a dry run wrote the file")
	}
	os.WriteFile(e.cfgFile, []byte("{}\n"), 0o600)
	code, b = e.do(t, "PUT", "/api/config", map[string]any{"text": "// mine\n{\"session\":{\"default_device\":\"iPhone 16\"}}"})
	if code != 200 {
		t.Fatalf("save %d %s", code, b)
	}
	if got, _ := os.ReadFile(e.cfgFile); !strings.Contains(string(got), "iPhone 16") {
		t.Fatalf("file %q", got)
	}
	if bak, _ := os.ReadFile(e.cfgFile + ".bak"); string(bak) != "{}\n" {
		t.Fatalf("backup %q", bak)
	}
}

func TestLogsFilter(t *testing.T) {
	e := newEnv(t)
	logx.For("relay").Warn("relay failed", "event", "relay.error")
	logx.For("panel").Info("hello", "event", "x")
	code, b := e.do(t, "GET", "/api/logs?level=WARN&component=relay", nil)
	var l []map[string]any
	json.Unmarshal(b, &l)
	if code != 200 || len(l) == 0 {
		t.Fatalf("%d %s", code, b)
	}
	for _, x := range l {
		if x["component"] != "relay" || x["level"] != "WARN" {
			t.Fatalf("filter let through %v", x)
		}
	}
}

// The panel's /mcp is Graftdeck's MCP server: an agent with the token opens a session and closes it.
func TestMCPOverHTTP(t *testing.T) {
	e := newEnv(t)
	call := func(sid string, body string) (map[string]any, string) {
		req, _ := http.NewRequest("POST", e.srv.URL+"/mcp", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		if sid != "" {
			req.Header.Set("Mcp-Session-Id", sid)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		json.NewDecoder(resp.Body).Decode(&out)
		return out, resp.Header.Get("Mcp-Session-Id")
	}
	init, sid := call("", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","clientInfo":{"name":"test-agent"}}}`)
	if sid == "" || init["result"] == nil {
		t.Fatalf("initialize: %v", init)
	}
	r, _ := call(sid, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"session_open","arguments":{"project":"HelloWorld"}}}`)
	text := r["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	var opened map[string]any
	json.Unmarshal([]byte(text), &opened)
	id, _ := opened["session"].(string)
	if id == "" {
		t.Fatalf("session_open: %v", r)
	}
	r, _ = call(sid, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"session_wait","arguments":{"session":"`+id+`","timeout_s":10}}}`)
	if !strings.Contains(r["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string), `"ready"`) {
		t.Fatalf("session_wait: %v", r)
	}
	s, _ := e.m.Store.Get(id)
	if s.Actor.Kind != "agent" || s.Actor.Name != "test-agent" {
		t.Fatalf("the session is not the agent's: %+v", s.Actor)
	}
	r, _ = call(sid, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"session_close","arguments":{"session":"`+id+`"}}}`)
	if r["result"].(map[string]any)["isError"] == true {
		t.Fatalf("close: %v", r)
	}
}
