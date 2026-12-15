package panel

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/admin"
	"github.com/graftdeck/graftdeck/internal/audit"
	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/logx"
	"github.com/graftdeck/graftdeck/internal/mcp"
	"github.com/graftdeck/graftdeck/internal/projects"
	"github.com/graftdeck/graftdeck/internal/session"
	"github.com/graftdeck/graftdeck/internal/store"
)

// fake is a backend that answers instantly, so the panel can be tested without a simulator.
type fake struct {
	released                          int
	installed, launch, xcode, fetched string
}

func (f *fake) Name() string { return "fake" }
func (f *fake) Health(context.Context) (map[string]string, error) {
	return map[string]string{"xcode": "Xcode 27.2"}, nil
}
func (f *fake) Create(context.Context, string, backend.Target) (backend.Device, error) {
	return backend.Device{ID: "DEV-1"}, nil
}
func (f *fake) Boot(context.Context, backend.Device) error           { return nil }
func (f *fake) Release(context.Context, backend.Device) error        { f.released++; return nil }
func (f *fake) Sync(context.Context, string, string) (string, error) { return "/remote/proj", nil }
func (f *fake) Install(_ context.Context, _ backend.Device, app string) error {
	f.installed = app
	return nil
}
func (f *fake) Launch(_ context.Context, _ backend.Device, id string) error {
	f.launch = id
	return nil
}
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
func (f *fake) InstallXcode(_ context.Context, xip string, w io.Writer) error {
	b, err := os.ReadFile(xip)
	fmt.Fprintf(w, "installing %s (%d bytes)\n", filepath.Base(xip), len(b))
	f.xcode = string(b)
	return err
}
func (f *fake) RuntimeCatalog(context.Context) ([]backend.RuntimeEntry, error) {
	return []backend.RuntimeEntry{{Build: "24B8117", Name: "iOS 27.2", Installed: true}, {Build: "24C5037i", Name: "iOS 27.3 beta", Beta: true}}, nil
}
func (f *fake) FetchRuntime(_ context.Context, b string, w io.Writer) error {
	fmt.Fprintf(w, "fetching %s\r50%%\r100%%\ndone\n", b)
	f.fetched = b
	return nil
}
func (f *fake) DeleteRuntime(_ context.Context, b string, dry bool, w io.Writer) error {
	fmt.Fprintf(w, "would remove %s (dry %v)\n", b, dry)
	return nil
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
	home     string
	owner    *http.Cookie // the first account (instance admin, owner of the first organization)
	org      string
}

func init() { identity.TestIterations = 1000 }

func newEnv(t *testing.T) *env {
	t.Helper()
	e := newBareEnv(t)
	code, b, c := e.send(t, nil, "POST", "/api/auth/setup", map[string]any{"code": token, "email": "owner@example.com", "name": "Owner",
		"password": "owner password!", "org": "Team"})
	if code != 200 || c == nil {
		t.Fatalf("setup: %d %s", code, b)
	}
	e.owner, e.org = c, e.s.Identity.FirstOrg()
	return e
}

// newBareEnv is a panel with no account yet.
func newBareEnv(t *testing.T) *env {
	t.Helper()
	home := t.TempDir()
	logs := filepath.Join(home, "logs")
	if err := logx.Init(logs, "debug", "json"); err != nil {
		t.Fatal(err)
	}
	st, _ := store.New(filepath.Join(home, "sessions"))
	m := &session.Manager{Store: st, Backends: map[string]backend.Backend{"fake": &fake{}}, Default: "fake"}
	projDir := filepath.Join(home, "projects")
	os.MkdirAll(filepath.Join(projDir, "HelloWorld"), 0o755)
	ids, err := identity.Open(filepath.Join(home, "identity.json"))
	if err != nil {
		t.Fatal(err)
	}
	ms := mcp.New("graftdeck", "test", mcp.Instructions)
	ms.AllowAdmin = true
	mcp.Register(ms, mcp.Deps{Manager: m, ProjectsDir: projDir, LogsDir: logs, DefaultDevice: "iPhone 17 Pro"})
	s := &Server{Name: "graftdeck", Version: "test", Manager: m, LogsDir: logs, ProjectsDir: projDir, DefaultDev: "iPhone 17 Pro",
		ConfigFile: filepath.Join(home, "graftdeck.json"), MCP: ms.HTTP(MCPIdentity), AllowExec: true,
		Identity: ids, Audit: &audit.Log{Path: filepath.Join(home, "audit.jsonl")}, SetupKey: token, SetupKeyFile: filepath.Join(home, "panel.token"),
		LegacyTokensFile: filepath.Join(home, "agent-tokens.json"), Uploads: &projects.Store{Root: filepath.Join(home, "uploads"), Limits: projects.DefaultLimits},
		CheckoutsDir: filepath.Join(home, "checkouts")}
	m.Admit = func(a store.Actor) error { return s.AdmitSession(a.Org) }
	srv := httptest.NewServer(s.Handler())
	s.PublicURL = srv.URL
	t.Cleanup(srv.Close)
	return &env{srv: srv, s: s, m: m, projects: projDir, cfgFile: s.ConfigFile, home: home}
}

// send makes a request as a browser page would (cookie c, the page's Origin on actions) and returns the sign-in
// cookie the answer set, if any.
func (e *env) send(t *testing.T, c *http.Cookie, method, path string, body any) (int, []byte, *http.Cookie) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	}
	req, _ := http.NewRequest(method, e.srv.URL+path, rd)
	if c != nil {
		req.AddCookie(c)
	}
	if method != http.MethodGet {
		req.Header.Set("Origin", e.srv.URL)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	var set *http.Cookie
	for _, x := range resp.Cookies() {
		if strings.HasPrefix(x.Name, sessionCookie) && x.Value != "" {
			set = x
		}
	}
	return resp.StatusCode, b, set
}

// do sends a request as the owner.
func (e *env) do(t *testing.T, method, path string, body any) (int, []byte) {
	t.Helper()
	code, b, _ := e.send(t, e.owner, method, path, body)
	return code, b
}

// member makes an account with a role in the first organization (through an invitation) and returns its cookie.
func (e *env) member(t *testing.T, email string, role identity.Role) *http.Cookie {
	t.Helper()
	code, b := e.do(t, "POST", "/api/org/invites", map[string]any{"role": role})
	if code != 200 {
		t.Fatalf("invite: %d %s", code, b)
	}
	var inv struct{ URL string }
	json.Unmarshal(b, &inv)
	secret := inv.URL[strings.LastIndex(inv.URL, "/")+1:]
	code, b, c := e.send(t, nil, "POST", "/api/auth/invite/accept", map[string]any{"secret": secret, "email": email, "name": email, "password": "member password!"})
	if code != 200 || c == nil {
		t.Fatalf("accept: %d %s", code, b)
	}
	return c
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

func TestSetupSignInAndOrigin(t *testing.T) {
	e := newBareEnv(t)
	code, b, _ := e.send(t, nil, "GET", "/api/auth/state", nil)
	if code != 200 || !strings.Contains(string(b), `"setup_needed":true`) {
		t.Fatalf("state: %d %s", code, b)
	}
	if code, _, _ := e.send(t, nil, "GET", "/api/info", nil); code != 401 {
		t.Fatalf("no sign-in: %d", code)
	}
	// the old ?t= link no longer signs anyone in
	if code, _, _ := e.send(t, nil, "GET", "/api/info?t="+token, nil); code != 401 {
		t.Fatalf("?t= still works: %d", code)
	}
	if code, b, _ := e.send(t, nil, "POST", "/api/auth/setup", map[string]any{"code": "wrong", "email": "a@example.com", "password": "long enough pw"}); code != 403 || !strings.Contains(string(b), "panel.token") {
		t.Fatalf("wrong setup code: %d %s", code, b)
	}
	code, b, c := e.send(t, nil, "POST", "/api/auth/setup", map[string]any{"code": token, "email": "a@example.com", "name": "A", "password": "long enough pw", "org": "Lab"})
	if code != 200 || c == nil || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode {
		t.Fatalf("setup: %d %s %+v", code, b, c)
	}
	if code, _, _ := e.send(t, nil, "POST", "/api/auth/setup", map[string]any{"code": token, "email": "b@example.com", "password": "long enough pw"}); code != 409 {
		t.Fatalf("second setup: %d", code)
	}
	if code, b, _ := e.send(t, c, "GET", "/api/me", nil); code != 200 || !strings.Contains(string(b), `"instance_admin":true`) || !strings.Contains(string(b), `"Lab"`) {
		t.Fatalf("me: %d %s", code, b)
	}
	// an action with the cookie but from another page (no or a foreign Origin) is refused
	for _, origin := range []string{"", "http://127.0.0.1:9999"} {
		req, _ := http.NewRequest("POST", e.srv.URL+"/api/restart", nil)
		req.AddCookie(c)
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		resp, _ := http.DefaultClient.Do(req)
		if resp.StatusCode != 403 {
			t.Fatalf("origin %q: %d, want 403", origin, resp.StatusCode)
		}
	}
	// the setup key stays a local admin key for a bearer client (no Origin needed)
	req, _ := http.NewRequest("POST", e.srv.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	resp, _ := http.DefaultClient.Do(req)
	if resp.StatusCode != 200 {
		t.Fatalf("bearer POST: %d", resp.StatusCode)
	}
	// MCP refuses a browser cookie: an MCP client carries its own credential
	req, _ = http.NewRequest("POST", e.srv.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	req.AddCookie(c)
	resp, _ = http.DefaultClient.Do(req)
	if resp.StatusCode != 401 || !strings.Contains(resp.Header.Get("WWW-Authenticate"), "Bearer") {
		t.Fatalf("cookie at /mcp: %d", resp.StatusCode)
	}
	// sign-in: wrong password, then throttled after five, right one, sign-out
	e.s.limits = throttle{}
	for i := 0; i < 5; i++ {
		if code, _, _ := e.send(t, nil, "POST", "/api/auth/login", map[string]any{"email": "a@example.com", "password": "nope nope nope"}); code != 401 {
			t.Fatalf("wrong password %d: %d", i, code)
		}
	}
	if code, _, _ := e.send(t, nil, "POST", "/api/auth/login", map[string]any{"email": "a@example.com", "password": "long enough pw"}); code != 429 {
		t.Fatalf("not throttled: %d", code)
	}
	e.s.limits = throttle{}
	code, _, c2 := e.send(t, nil, "POST", "/api/auth/login", map[string]any{"email": "A@example.com ", "password": "long enough pw"})
	if code != 200 || c2 == nil {
		t.Fatalf("login: %d", code)
	}
	if code, _, _ := e.send(t, c2, "POST", "/api/auth/logout", nil); code != 200 {
		t.Fatalf("logout: %d", code)
	}
	if code, _, _ := e.send(t, c2, "GET", "/api/me", nil); code != 401 {
		t.Fatalf("after logout: %d", code)
	}
	// audit has the setup, the failures and the sign-in; never a password
	raw, _ := os.ReadFile(filepath.Join(e.home, "audit.jsonl"))
	if !strings.Contains(string(raw), `"setup"`) || !strings.Contains(string(raw), `"login.failed"`) || strings.Contains(string(raw), "long enough") {
		t.Fatalf("audit %s", raw)
	}
}

// Every API route declares a permission: without a sign-in only public routes answer; a viewer gets 403 (or 404 for
// a session) on everything above viewing.
func TestEveryRouteDeclaresAPermission(t *testing.T) {
	e := newEnv(t)
	viewer := e.member(t, "viewer@example.com", identity.Viewer)
	sess, err := e.m.Up(context.Background(), store.Actor{Kind: "human", Name: "Owner", Org: e.org, Owner: "user:x"}, "", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(e.s.routes) < 50 {
		t.Fatalf("only %d routes registered", len(e.s.routes))
	}
	fill := strings.NewReplacer("{id}", sess.ID, "{kind}", "screenshots", "{name}", "x.png", "{bundle}", "lab.x", "{action}", "launch",
		"{what}", "stop", "{backend}", "fake", "{file}", "Xcode_27.2.xip", "{build}", "24B8117", "{jid}", "j1", "{uid}", "u_x", "{iid}", "i_x", "{tid}", "t_x", "{oid}", "o_x", "{bid}", "abcdefabcdef", "{run}", "r_x", "{state}", "abcdefghij", "{rid}", "ci_x", "{package}", "system-images;android-35;google_apis;x86_64")
	for _, rt := range e.s.routes {
		method, path, _ := strings.Cut(rt.Pattern, " ")
		path = fill.Replace(path)
		if strings.Contains(path, "{") {
			t.Fatalf("route %s has an unfilled parameter", rt.Pattern)
		}
		code, _, _ := e.send(t, nil, method, path, map[string]any{})
		if rt.Perm == identity.PermPublic { // sign-in pages: they answer for themselves (a wrong password is a 401)
			continue
		}
		if code != 401 {
			t.Errorf("%s without sign-in: %d, want 401", rt.Pattern, code)
		}
		if rt.Perm > identity.PermView {
			code, b, _ := e.send(t, viewer, method, path, map[string]any{})
			if code != 403 && code != 404 {
				t.Errorf("%s (needs %s) as a viewer: %d %s", rt.Pattern, rt.Perm, code, b)
			}
		}
	}
}

// A friend is invited, joins with a new account, opens a session of their own; roles decide who drives what.
func TestInvitationsRolesAndSessionOwnership(t *testing.T) {
	e := newEnv(t)
	dev := e.member(t, "dev@example.com", identity.Developer)
	viewer := e.member(t, "viewer@example.com", identity.Viewer)
	admin := e.member(t, "admin@example.com", identity.Admin)

	// an invitation is used once
	code, b := e.do(t, "POST", "/api/org/invites", map[string]any{"role": "viewer", "ttl_days": 1})
	var inv struct{ URL string }
	json.Unmarshal(b, &inv)
	secret := inv.URL[strings.LastIndex(inv.URL, "/")+1:]
	if code != 200 || !strings.Contains(inv.URL, "/#/invite/gdi_") {
		t.Fatalf("invite %d %s", code, b)
	}
	if code, b, _ := e.send(t, nil, "POST", "/api/auth/invite", map[string]any{"secret": secret}); code != 200 || !strings.Contains(string(b), `"Team"`) {
		t.Fatalf("lookup %d %s", code, b)
	}
	e.send(t, nil, "POST", "/api/auth/invite/accept", map[string]any{"secret": secret, "email": "v2@example.com", "password": "member password!"})
	if code, _, _ := e.send(t, nil, "POST", "/api/auth/invite/accept", map[string]any{"secret": secret, "email": "v3@example.com", "password": "member password!"}); code == 200 {
		t.Fatal("invitation used twice")
	}
	// a developer cannot invite above their role (they cannot invite at all), an admin cannot make owners
	if code, _, _ := e.send(t, dev, "POST", "/api/org/invites", map[string]any{"role": "viewer"}); code != 403 {
		t.Fatalf("developer invited: %d", code)
	}
	if code, _, _ := e.send(t, admin, "POST", "/api/org/invites", map[string]any{"role": "owner"}); code != 403 {
		t.Fatalf("admin invited an owner: %d", code)
	}

	// the developer's own session
	code, b, _ = e.send(t, dev, "POST", "/api/sessions", map[string]any{"project": "HelloWorld"})
	var j job
	json.Unmarshal(b, &j)
	if code != 202 || e.waitJob(t, j.ID).State != "done" {
		t.Fatalf("developer session: %d %s", code, b)
	}
	x, _ := e.m.Store.Get(j.Session)
	if x.Org != e.org || !strings.HasPrefix(x.Owner, "user:") || x.Actor.Name != "dev@example.com" {
		t.Fatalf("session %+v", x)
	}
	if code, _, _ := e.send(t, viewer, "POST", "/api/sessions", map[string]any{}); code != 403 {
		t.Fatalf("viewer opened a session: %d", code)
	}
	// the viewer sees it but may not drive it; the admin drives it; the developer drives their own
	if code, b, _ := e.send(t, viewer, "GET", "/api/sessions", nil); code != 200 || !strings.Contains(string(b), j.Session) || !strings.Contains(string(b), `"can_drive":false`) {
		t.Fatalf("viewer list %d %s", code, b)
	}
	if code, _, _ := e.send(t, viewer, "POST", "/api/sessions/"+j.Session+"/screenshot", nil); code != 403 {
		t.Fatalf("viewer drove: %d", code)
	}
	if code, _, _ := e.send(t, dev, "POST", "/api/sessions/"+j.Session+"/screenshot", nil); code != 200 {
		t.Fatalf("owner of the session refused: %d", code)
	}
	if code, _, _ := e.send(t, admin, "POST", "/api/sessions/"+j.Session+"/screenshot", nil); code != 200 {
		t.Fatalf("admin refused: %d", code)
	}
	// a second developer may watch but not drive the first one's session
	dev2 := e.member(t, "dev2@example.com", identity.Developer)
	if code, _, _ := e.send(t, dev2, "POST", "/api/sessions/"+j.Session+"/down", nil); code != 403 {
		t.Fatalf("another developer closed it: %d", code)
	}
	// command box: instance admins only
	if code, _, _ := e.send(t, admin, "POST", "/api/sessions/"+j.Session+"/exec", map[string]string{"cmd": "id"}); code != 403 {
		t.Fatalf("org admin used exec: %d", code)
	}

	// roles: an admin cannot touch the owner, the owner can promote; nobody removes the last owner
	var org struct {
		Members []identity.MemberInfo `json:"members"`
	}
	_, b = e.do(t, "GET", "/api/org", nil)
	json.Unmarshal(b, &org)
	ids := map[string]string{}
	for _, m := range org.Members {
		ids[m.Email] = m.User
	}
	if code, _, _ := e.send(t, admin, "PUT", "/api/org/members/"+ids["owner@example.com"], map[string]any{"role": "viewer"}); code != 403 {
		t.Fatalf("admin demoted the owner: %d", code)
	}
	if code, _, _ := e.send(t, admin, "PUT", "/api/org/members/"+ids["dev@example.com"], map[string]any{"role": "viewer"}); code != 200 {
		t.Fatalf("admin changed a developer: %d", code)
	}
	if code, _ := e.do(t, "DELETE", "/api/org/members/"+ids["owner@example.com"], nil); code != 400 {
		t.Fatalf("removed the last owner: %d", code)
	}
	if code, _ := e.do(t, "DELETE", "/api/org/members/"+ids["dev2@example.com"], nil); code != 200 {
		t.Fatalf("remove: %d", code)
	}
	if code, _, _ := e.send(t, dev2, "GET", "/api/sessions", nil); code != 403 {
		t.Fatalf("a removed member still lists sessions: %d", code)
	}
}

// Organizations are walled off from each other; an organization's limit of live sessions holds.
func TestOrganizationsAreSeparateAndLimited(t *testing.T) {
	e := newEnv(t)
	code, b := e.do(t, "POST", "/api/admin/orgs", map[string]any{"name": "Other"})
	var o2 identity.Org
	json.Unmarshal(b, &o2)
	if code != 200 || o2.ID == "" {
		t.Fatalf("org: %d %s", code, b)
	}
	sess, _ := e.m.Up(context.Background(), store.Actor{Kind: "human", Name: "Owner", Org: e.org, Owner: "user:x"}, "", backend.Target{}, "")
	// a member of Other only (invited there by the owner switching into it)
	if code, _ := e.do(t, "POST", "/api/me/org", map[string]any{"org": o2.ID}); code != 200 {
		t.Fatalf("switch: %d", code)
	}
	outsider := e.member(t, "out@example.com", identity.Admin)
	if code, b, _ := e.send(t, outsider, "GET", "/api/sessions", nil); code != 200 || strings.Contains(string(b), sess.ID) {
		t.Fatalf("another organization's session listed: %d %s", code, b)
	}
	if code, _, _ := e.send(t, outsider, "GET", "/api/sessions/"+sess.ID, nil); code != 404 {
		t.Fatalf("another organization's session readable: %d", code)
	}
	if code, _, _ := e.send(t, outsider, "POST", "/api/me/org", map[string]any{"org": e.org}); code != 403 {
		t.Fatalf("switched into an organization they are not in: %d", code)
	}
	// limit of 1 live session in Other
	if code, b := e.do(t, "PUT", "/api/admin/orgs/"+o2.ID, map[string]any{"limits": map[string]any{"live_sessions": 1}}); code != 200 {
		t.Fatalf("limits: %d %s", code, b)
	}
	code, b, _ = e.send(t, outsider, "POST", "/api/sessions", map[string]any{})
	var j job
	json.Unmarshal(b, &j)
	if code != 202 || e.waitJob(t, j.ID).State != "done" {
		t.Fatalf("first: %d %s", code, b)
	}
	if code, b, _ := e.send(t, outsider, "POST", "/api/sessions", map[string]any{}); code == 202 || !strings.Contains(string(b), "limit") {
		t.Fatalf("over the limit: %d %s", code, b)
	}
}

// Agent tokens: made by an admin, shown once, accepted at /mcp with the token's role; revoked tokens stop at once.
// Tokens from before accounts existed keep working in the first organization.
func TestTokensAndLegacyMigration(t *testing.T) {
	e := newBareEnv(t)
	legacy := "gdk_" + strings.Repeat("ab", 24)
	os.WriteFile(e.s.LegacyTokensFile, []byte(`[{"id":"a1","label":"old-bot","scope":"team","hash":"`+identity.Hash(legacy)+`","created":"2026-12-01T00:00:00Z"}]`), 0o600)
	_, _, c := e.send(t, nil, "POST", "/api/auth/setup", map[string]any{"code": token, "email": "o@example.com", "password": "owner password!"})
	e.owner = c
	mcpCall := func(tok, body string) int {
		req, _ := http.NewRequest("POST", e.srv.URL+"/mcp", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := mcpCall(legacy, `{"jsonrpc":"2.0","id":1,"method":"ping"}`); code != 200 {
		t.Fatalf("migrated token: %d", code)
	}
	if _, err := os.Stat(e.s.LegacyTokensFile + ".migrated"); err != nil {
		t.Fatal("agent-tokens.json not renamed")
	}
	code, b := e.do(t, "POST", "/api/tokens", map[string]any{"kind": "agent", "label": "claude", "role": "developer", "ttl_days": 30})
	var made struct {
		Token  string
		Record admin.TokenView
	}
	json.Unmarshal(b, &made)
	if code != 200 || !strings.HasPrefix(made.Token, "gdk_") || made.Record.Role != identity.Developer {
		t.Fatalf("token: %d %s", code, b)
	}
	if code := mcpCall(made.Token, `{"jsonrpc":"2.0","id":1,"method":"ping"}`); code != 200 {
		t.Fatalf("new token: %d", code)
	}
	// the token never appears in a list again
	_, b = e.do(t, "GET", "/api/tokens", nil)
	if strings.Contains(string(b), made.Token) || !strings.Contains(string(b), "claude") {
		t.Fatalf("list %s", b)
	}
	if code, _ := e.do(t, "POST", "/api/tokens/"+made.Record.ID+"/revoke", nil); code != 200 {
		t.Fatalf("revoke %d", code)
	}
	if code := mcpCall(made.Token, `{"jsonrpc":"2.0","id":1,"method":"ping"}`); code != 401 {
		t.Fatalf("revoked token: %d", code)
	}
}

// A forgotten password: an instance admin makes a reset link; it works once.
func TestPasswordResetLink(t *testing.T) {
	e := newEnv(t)
	code, b := e.do(t, "POST", "/api/admin/users", map[string]any{"email": "new@example.com", "name": "New", "org": e.org, "role": "developer"})
	var made struct{ URL string }
	json.Unmarshal(b, &made)
	if code != 200 || !strings.Contains(made.URL, "/#/reset/gdr_") {
		t.Fatalf("create: %d %s", code, b)
	}
	secret := made.URL[strings.LastIndex(made.URL, "/")+1:]
	if code, b, _ := e.send(t, nil, "POST", "/api/auth/reset", map[string]any{"secret": secret}); code != 200 || !strings.Contains(string(b), "new@example.com") {
		t.Fatalf("lookup %d %s", code, b)
	}
	if code, _, _ := e.send(t, nil, "POST", "/api/auth/reset/use", map[string]any{"secret": secret, "password": "a new password!"}); code != 200 {
		t.Fatalf("use %d", code)
	}
	if code, _, _ := e.send(t, nil, "POST", "/api/auth/reset/use", map[string]any{"secret": secret, "password": "another password"}); code == 200 {
		t.Fatal("reset link used twice")
	}
	if code, _, c := e.send(t, nil, "POST", "/api/auth/login", map[string]any{"email": "new@example.com", "password": "a new password!"}); code != 200 || c == nil {
		t.Fatalf("login with the new password: %d", code)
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
	if sess.State != store.Ready || sess.Actor.Kind != "human" || sess.Actor.Name != "Owner" || sess.Org != e.org || sess.Project != filepath.Join(e.projects, "HelloWorld") {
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
		method := "GET"
		if p == "/live" {
			method = "POST"
		}
		code, b := e.do(t, method, "/api/sessions/"+s.ID+p, nil)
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

// A built app sent from the browser (an .ipa, in two chunks) runs without a build: installed and launched as it is.
func TestUploadedAppRunsWithoutABuild(t *testing.T) {
	e := newEnv(t)
	info, _ := os.ReadFile(filepath.Join("..", "projects", "testdata", "Info.bin.plist"))
	var zb bytes.Buffer
	zw := zip.NewWriter(&zb)
	w, _ := zw.Create("Payload/Hello.app/Info.plist")
	w.Write(info)
	zw.Close()
	data := zb.Bytes()
	code, b := e.do(t, "POST", "/api/uploads", map[string]any{"name": "Hello.ipa", "size": len(data)})
	var st struct {
		URL    string
		Upload projects.Upload
	}
	json.Unmarshal(b, &st)
	if code != 200 || st.Upload.ID == "" {
		t.Fatalf("start: %d %s", code, b)
	}
	put := func(off int, part []byte) int {
		req, _ := http.NewRequest("PUT", e.srv.URL+st.URL, bytes.NewReader(part))
		req.AddCookie(e.owner)
		req.Header.Set("Origin", e.srv.URL)
		req.Header.Set("Upload-Offset", strconv.Itoa(off))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if c := put(0, data[:10]); c != 200 {
		t.Fatalf("chunk 1: %d", c)
	}
	if c := put(0, data[10:]); c != 409 { // wrong offset
		t.Fatalf("wrong offset: %d", c)
	}
	if c := put(10, data[10:]); c != 200 {
		t.Fatalf("chunk 2: %d", c)
	}
	// another member cannot write into someone else's upload (running it is the organization's: api_apps_test.go)
	dev := e.member(t, "dev@example.com", identity.Developer)
	if code, _, _ := e.send(t, dev, "GET", st.URL, nil); code != 404 {
		t.Fatalf("someone else's upload: %d", code)
	}
	code, b = e.do(t, "POST", "/api/sessions", map[string]any{"upload": st.Upload.ID, "run": true})
	var j job
	json.Unmarshal(b, &j)
	if code != 202 || e.waitJob(t, j.ID).State != "done" {
		t.Fatalf("session: %d %s", code, b)
	}
	f := e.m.Backends["fake"].(*fake)
	if f.installed != "/remote/proj/Payload/Hello.app" || f.launch != "dev.graftdeck.hello" {
		t.Fatalf("installed %q launched %q", f.installed, f.launch)
	}
	x, _ := e.m.Store.Get(j.Session)
	if x.Stats[session.StatPrebuiltBundle] != "dev.graftdeck.hello" {
		t.Fatalf("stats %+v", x.Stats)
	}
}

// The Xcode library: an .xip added by upload and by link lands in the folder, installs on an engine as a job with its
// log; runtimes download as jobs. Members who are not installation admins cannot touch any of it.
func TestXcodeLibraryAndRuntimes(t *testing.T) {
	e := newEnv(t)
	e.s.XcodesDir = filepath.Join(e.home, "xcodes")
	e.s.MaxXipBytes = 1 << 20
	os.MkdirAll(e.s.XcodesDir, 0o755)
	data := []byte("not really an xip")
	code, b := e.do(t, "POST", "/api/xcodes/uploads", map[string]any{"name": "MyXcode.xip", "size": len(data)})
	if code != 400 || !strings.Contains(string(b), "Xcode_27.2.xip") {
		t.Fatalf("badly named: %d %s", code, b)
	}
	code, b = e.do(t, "POST", "/api/xcodes/uploads", map[string]any{"name": "Xcode_27.2.xip", "size": len(data)})
	var st struct{ URL string }
	json.Unmarshal(b, &st)
	req, _ := http.NewRequest("PUT", e.srv.URL+st.URL, bytes.NewReader(data))
	req.AddCookie(e.owner)
	req.Header.Set("Origin", e.srv.URL)
	req.Header.Set("Upload-Offset", "0")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("chunk: %v %v", err, resp.StatusCode)
	}
	if _, err := os.Stat(filepath.Join(e.s.XcodesDir, "Xcode_27.2.xip")); err != nil {
		t.Fatal("the upload is not in the library")
	}
	// a link (https)
	files := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("xip from a mirror")) }))
	defer files.Close()
	e.s.HTTPClient = files.Client()
	code, b = e.do(t, "POST", "/api/xcodes/add", map[string]any{"url": files.URL + "/dl/Xcode_27.3.xip"})
	var j job
	json.Unmarshal(b, &j)
	if code != 202 || e.waitJob(t, j.ID).State != "done" {
		t.Fatalf("link: %d %s %+v", code, b, e.waitJob(t, j.ID))
	}
	if got, _ := os.ReadFile(filepath.Join(e.s.XcodesDir, "Xcode_27.3.xip")); string(got) != "xip from a mirror" {
		t.Fatalf("downloaded %q", got)
	}
	if code, _ := e.do(t, "POST", "/api/xcodes/add", map[string]any{"url": "http://example.com/Xcode_1.0.xip"}); code != 400 {
		t.Fatalf("plain http accepted: %d", code)
	}
	code, b = e.do(t, "GET", "/api/xcodes", nil)
	if !strings.Contains(string(b), `"27.3"`) || !strings.Contains(string(b), `"install_xcode":true`) {
		t.Fatalf("list %s", b)
	}
	// install on the engine: a job with its log
	code, b = e.do(t, "POST", "/api/engines/fake/xcode/install", map[string]any{"file": "Xcode_27.2.xip"})
	json.Unmarshal(b, &j)
	if code != 202 || e.waitJob(t, j.ID).State != "done" || e.m.Backends["fake"].(*fake).xcode != string(data) {
		t.Fatalf("install %d %s", code, b)
	}
	code, b = e.do(t, "GET", "/api/jobs/"+j.ID, nil)
	if !strings.Contains(string(b), "installing Xcode_27.2.xip") {
		t.Fatalf("job log %s", b)
	}
	// runtimes
	code, b = e.do(t, "POST", "/api/engines/fake/runtimes/24C5037i/fetch", nil)
	json.Unmarshal(b, &j)
	if code != 202 || e.waitJob(t, j.ID).State != "done" || e.m.Backends["fake"].(*fake).fetched != "24C5037i" {
		t.Fatalf("fetch %d %s", code, b)
	}
	_, b = e.do(t, "GET", "/api/jobs/"+j.ID, nil)
	var full job
	json.Unmarshal(b, &full)
	if len(full.Log) != 2 || full.Log[0] != "100%" || full.Log[1] != "done" {
		t.Fatalf("a redrawn progress line keeps its last state: %q", full.Log)
	}
	// nobody but an installation admin
	dev := e.member(t, "admin2@example.com", identity.Admin)
	for _, c := range [][2]string{{"POST", "/api/engines/fake/runtimes/24B8117/delete"}, {"POST", "/api/engines/fake/xcode/install"}, {"DELETE", "/api/xcodes/files/Xcode_27.2.xip"}} {
		if code, _, _ := e.send(t, dev, c[0], c[1], map[string]any{"file": "Xcode_27.2.xip"}); code != 403 {
			t.Fatalf("%v by an org admin: %d", c, code)
		}
	}
	if code, _ := e.do(t, "DELETE", "/api/xcodes/files/Xcode_27.2.xip", nil); code != 200 {
		t.Fatalf("delete %d", code)
	}
}

// MCP sign-in: a client finds the authorization server from a 401, registers, the user approves on the consent
// page, the client trades the code (PKCE, resource) for tokens, calls /mcp, refreshes; mistakes are refused.
func TestMCPSignInWithOAuth(t *testing.T) {
	e := newEnv(t)
	e.s.MaxTokenDays = 30
	nocookie := func(method, path, ctype, body string) (*http.Response, []byte) {
		req, _ := http.NewRequest(method, e.srv.URL+path, strings.NewReader(body))
		if ctype != "" {
			req.Header.Set("Content-Type", ctype)
		}
		cl := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := cl.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, b
	}
	// 1. the challenge names the resource metadata
	resp, _ := nocookie("POST", "/mcp", "application/json", `{"jsonrpc":"2.0","id":1,"method":"ping"}`)
	wa := resp.Header.Get("WWW-Authenticate")
	if resp.StatusCode != 401 || !strings.Contains(wa, `resource_metadata="`+e.srv.URL+`/.well-known/oauth-protected-resource/mcp"`) {
		t.Fatalf("challenge %d %q", resp.StatusCode, wa)
	}
	_, b := nocookie("GET", "/.well-known/oauth-protected-resource/mcp", "", "")
	var prm struct {
		Resource string   `json:"resource"`
		AS       []string `json:"authorization_servers"`
	}
	json.Unmarshal(b, &prm)
	if prm.Resource != e.srv.URL+"/mcp" || len(prm.AS) != 1 || prm.AS[0] != e.srv.URL {
		t.Fatalf("resource metadata %s", b)
	}
	_, b = nocookie("GET", "/.well-known/oauth-authorization-server", "", "")
	var asm map[string]any
	json.Unmarshal(b, &asm)
	if asm["issuer"] != e.srv.URL || asm["client_id_metadata_document_supported"] != true || !strings.Contains(string(b), `"S256"`) {
		t.Fatalf("AS metadata %s", b)
	}
	// 2. dynamic registration (no cookie, no Origin: a CLI)
	resp, b = nocookie("POST", "/oauth/register", "application/json", `{"client_name":"Claude Code","redirect_uris":["http://localhost:51234/callback"]}`)
	var reg struct {
		ClientID string `json:"client_id"`
	}
	json.Unmarshal(b, &reg)
	if resp.StatusCode != 201 || !strings.HasPrefix(reg.ClientID, "gdc_") {
		t.Fatalf("register %d %s", resp.StatusCode, b)
	}
	if resp, _ := nocookie("POST", "/oauth/register", "application/json", `{"redirect_uris":["http://evil.example/cb"]}`); resp.StatusCode != 400 {
		t.Fatalf("plain http redirect registered: %d", resp.StatusCode)
	}
	// 3. authorize: bad redirect shows an error, good request goes to the consent page
	verifier := "a-very-long-verifier-string-that-is-random-enough-0123456789"
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{"response_type": {"code"}, "client_id": {reg.ClientID}, "redirect_uri": {"http://localhost:60000/callback"}, "state": {"xyz"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}, "resource": {e.srv.URL + "/mcp"}}
	bad := url.Values{}
	for k, v := range q {
		bad[k] = v
	}
	bad.Set("redirect_uri", "https://attacker.example/cb")
	if resp, _ := nocookie("GET", "/oauth/authorize?"+bad.Encode(), "", ""); resp.StatusCode != 400 {
		t.Fatalf("unregistered redirect: %d", resp.StatusCode)
	}
	resp, _ = nocookie("GET", "/oauth/authorize?"+q.Encode(), "", "")
	if resp.StatusCode != 302 || !strings.HasPrefix(resp.Header.Get("Location"), "/#/authorize?") {
		t.Fatalf("authorize %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	// 4. the owner approves on the consent page (a loopback redirect on another port is the same client)
	code, b := e.do(t, "POST", "/api/oauth/consent", map[string]any{"query": q.Encode()})
	if code != 200 || !strings.Contains(string(b), "Claude Code") {
		t.Fatalf("consent %d %s", code, b)
	}
	code, b = e.do(t, "POST", "/api/oauth/decide", map[string]any{"query": q.Encode(), "approve": true, "org": e.org, "role": "developer", "days": 7})
	var dec struct{ Redirect string }
	json.Unmarshal(b, &dec)
	ru, _ := url.Parse(dec.Redirect)
	authCodeV := ru.Query().Get("code")
	if code != 200 || ru.Query().Get("state") != "xyz" || ru.Query().Get("iss") != e.srv.URL || authCodeV == "" {
		t.Fatalf("decide %d %s", code, b)
	}
	// 5. token: a wrong verifier fails and burns the code
	form := url.Values{"grant_type": {"authorization_code"}, "code": {authCodeV}, "client_id": {reg.ClientID}, "redirect_uri": {"http://localhost:60000/callback"},
		"code_verifier": {"wrong"}, "resource": {e.srv.URL + "/mcp"}}
	if resp, _ := nocookie("POST", "/oauth/token", "application/x-www-form-urlencoded", form.Encode()); resp.StatusCode != 400 {
		t.Fatalf("wrong verifier: %d", resp.StatusCode)
	}
	form.Set("code_verifier", verifier)
	if resp, _ := nocookie("POST", "/oauth/token", "application/x-www-form-urlencoded", form.Encode()); resp.StatusCode != 400 {
		t.Fatal("a code worked after a failed try")
	}
	// a fresh code, the right verifier
	_, b = e.do(t, "POST", "/api/oauth/decide", map[string]any{"query": q.Encode(), "approve": true, "org": e.org, "role": "developer", "days": 7})
	json.Unmarshal(b, &dec)
	ru, _ = url.Parse(dec.Redirect)
	form.Set("code", ru.Query().Get("code"))
	resp, b = nocookie("POST", "/oauth/token", "application/x-www-form-urlencoded", form.Encode())
	var tok struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
		Type    string `json:"token_type"`
	}
	json.Unmarshal(b, &tok)
	if resp.StatusCode != 200 || tok.Type != "Bearer" || tok.Access == "" || tok.Refresh == "" {
		t.Fatalf("token %d %s", resp.StatusCode, b)
	}
	bearer := func(tokv, path, body string) int {
		req, _ := http.NewRequest("POST", e.srv.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tokv)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if c := bearer(tok.Access, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"ping"}`); c != 200 {
		t.Fatalf("/mcp with the access token: %d", c)
	}
	// the token is for /mcp only
	if c := bearer(tok.Access, "/api/admin/orgs", `{"name":"x"}`); c != 401 {
		t.Fatalf("access token on the admin API: %d", c)
	}
	// 6. refresh rotates; the old refresh token then fails and revokes the new pair
	rf := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tok.Refresh}, "client_id": {reg.ClientID}}
	resp, b = nocookie("POST", "/oauth/token", "application/x-www-form-urlencoded", rf.Encode())
	var tok2 struct {
		Access string `json:"access_token"`
	}
	json.Unmarshal(b, &tok2)
	if resp.StatusCode != 200 || tok2.Access == "" || tok2.Access == tok.Access {
		t.Fatalf("refresh %d %s", resp.StatusCode, b)
	}
	if c := bearer(tok.Access, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"ping"}`); c != 401 {
		t.Fatalf("the rotated access token still works: %d", c)
	}
	if resp, _ := nocookie("POST", "/oauth/token", "application/x-www-form-urlencoded", rf.Encode()); resp.StatusCode != 400 {
		t.Fatal("a refresh token worked twice")
	}
	if c := bearer(tok2.Access, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"ping"}`); c != 401 {
		t.Fatalf("replay did not revoke the new token: %d", c)
	}
	// 7. a viewer cannot approve with more than their role
	viewer := e.member(t, "viewer@example.com", identity.Viewer)
	_, b, _ = e.send(t, viewer, "POST", "/api/oauth/decide", map[string]any{"query": q.Encode(), "approve": true, "org": e.org, "role": "admin"})
	json.Unmarshal(b, &dec)
	ru, _ = url.Parse(dec.Redirect)
	form.Set("code", ru.Query().Get("code"))
	_, b = nocookie("POST", "/oauth/token", "application/x-www-form-urlencoded", form.Encode())
	json.Unmarshal(b, &tok)
	tk, _, err := e.s.Identity.CheckToken(tok.Access)
	if err != nil || tk.Role != identity.Viewer {
		t.Fatalf("viewer's sign-in role %q %v", tk.Role, err)
	}
}

// Every route called with an agent token and with the setup key answers without a server error (no handler assumes a
// signed-in browser user), and links use the configured public address.
func TestEveryRouteWithTokensAndLinksFollowTheAddress(t *testing.T) {
	e := newEnv(t)
	sess, _ := e.m.Up(context.Background(), store.Actor{Kind: "human", Name: "Owner", Org: e.org, Owner: "user:x"}, "", backend.Target{}, "")
	_, b := e.do(t, "POST", "/api/tokens", map[string]any{"kind": "agent", "label": "walker", "role": "admin", "ttl_days": 1})
	var made struct{ Token string }
	json.Unmarshal(b, &made)
	fill := strings.NewReplacer("{id}", sess.ID, "{kind}", "screenshots", "{name}", "x.png", "{bundle}", "lab.x", "{action}", "launch",
		"{what}", "stop", "{backend}", "fake", "{file}", "Xcode_27.2.xip", "{build}", "24B8117", "{jid}", "j1",
		"{uid}", "u_x", "{iid}", "i_x", "{tid}", "t_x", "{oid}", "o_x", "{bid}", "abcdefabcdef", "{run}", "r_x", "{state}", "abcdefghij", "{rid}", "ci_x", "{package}", "system-images;android-35;google_apis;x86_64")
	for _, key := range []string{made.Token, token} {
		for _, rt := range e.s.routes {
			method, path, _ := strings.Cut(rt.Pattern, " ")
			if path == "/api/restart" || strings.HasSuffix(path, "/down") {
				continue // they would end the test server's state, not crash it
			}
			req, _ := http.NewRequest(method, e.srv.URL+fill.Replace(path), strings.NewReader("{}"))
			req.Header.Set("Authorization", "Bearer "+key)
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("%s: %v", rt.Pattern, err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode >= 500 && resp.StatusCode != 501 {
				t.Errorf("%s with %s: %d %s", rt.Pattern, key[:4], resp.StatusCode, body)
			}
		}
	}
	// An unserved Host cannot change the invitation link, even with a matching Origin.
	req, _ := http.NewRequest("POST", e.srv.URL+"/api/org/invites", strings.NewReader(`{"role":"viewer"}`))
	req.Host = "100.64.0.7:7390"
	req.AddCookie(e.owner)
	req.Header.Set("Origin", "http://100.64.0.7:7390")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(b), `"url":"`+e.s.PublicURL+`/#/invite/gdi_`) {
		t.Fatalf("invite through another address: %d %s", resp.StatusCode, b)
	}
	// tokens last at most agents.max_ttl_days
	e.s.MaxTokenDays = 30
	if code, b := e.do(t, "POST", "/api/tokens", map[string]any{"kind": "personal", "label": "x", "ttl_days": 90}); code != 400 || !strings.Contains(string(b), "1 to 30") {
		t.Fatalf("90-day token: %d %s", code, b)
	}
}

// Behind a trusted reverse proxy the visitor's address comes from X-Forwarded-For (sign-in throttling keys on it);
// an untrusted sender cannot pick its address.
func TestClientIPBehindATrustedProxy(t *testing.T) {
	_, n, _ := net.ParseCIDR("10.0.0.0/8")
	s := &Server{TrustedProxies: []*net.IPNet{n}}
	mk := func(remote, xff string) *http.Request {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = remote
		if xff != "" {
			r.Header.Set("X-Forwarded-For", xff)
		}
		return r
	}
	for _, c := range []struct{ remote, xff, want string }{
		{"10.0.0.5:1234", "203.0.113.9", "203.0.113.9"},
		{"10.0.0.5:1234", "198.51.100.1, 203.0.113.9, 10.0.0.2", "203.0.113.9"},
		{"203.0.113.50:999", "1.2.3.4", "203.0.113.50"},
		{"10.0.0.5:1234", "", "10.0.0.5"},
	} {
		if got := s.clientIP(mk(c.remote, c.xff)); got != c.want {
			t.Errorf("%s / %q: %s, want %s", c.remote, c.xff, got, c.want)
		}
	}
}

// Two panels on one machine keep separate sign-in cookies (browsers share cookies across a host's ports); HTTPS
// cookies carry the host prefix.
func TestCookieNamePerPort(t *testing.T) {
	for in, want := range map[string]string{"http://127.0.0.1:7390": "graftdeck_session_7390", "http://127.0.0.1:7490": "graftdeck_session_7490",
		"https://deck.example.com": "__Host-graftdeck_session"} {
		if got := (&Server{PublicURL: in}).cookieName(); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}

// The caller an /mcp request is let in as rechecks its token against the identity store, without the raw token: an
// MCP task started with it stops once the token is revoked (mcp tasks.go watch).
func TestMCPOverHTTPCallerRechecksItsToken(t *testing.T) {
	e := newEnv(t)
	raw, tok, err := e.s.Identity.CreateToken(identity.Agent, e.org, "", "ci", identity.Developer, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	var got mcp.Caller
	h := e.s.mcpAuth(func(_ http.ResponseWriter, r *http.Request) { got = MCPIdentity(r) })
	r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader("{}"))
	r.Header.Set("Authorization", "Bearer "+raw)
	h(httptest.NewRecorder(), r)
	if got.Holds == nil || !got.Holds() {
		t.Fatalf("a live token's caller: holds %v", got.Holds != nil)
	}
	if err := e.s.Identity.RevokeToken(tok.ID); err != nil {
		t.Fatal(err)
	}
	if got.Holds() {
		t.Fatal("the caller of a revoked token still holds")
	}
}

// Before the first account a fresh installation has no organization: the setup key still opens sessions, but an upload
// or a token, which belong to an organization, is refused with what to do (it read "no upload up_…" before; MCP's
// upload_start reaches the same projects.Store.Start, TestUploadNeedsAnOrganization). After setup the same calls work.
func TestSetupKeySaysToCreateTheFirstAccountBeforeUploadsAndTokens(t *testing.T) {
	e := newBareEnv(t)
	bearer := func(path, body string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest("POST", e.srv.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	const want = "create the first account with the setup code"
	if code, b := bearer("/api/uploads", `{"name":"HelloAndroid-src.zip","size":10}`); code != 400 || !strings.Contains(b, want) {
		t.Fatalf("REST upload before setup: %d %s", code, b)
	}
	if code, b := bearer("/api/tokens", `{"kind":"agent","label":"ci","role":"developer","ttl_days":1}`); code != 409 || !strings.Contains(b, want) {
		t.Fatalf("token before setup: %d %s", code, b)
	}
	if code, b, c := e.send(t, nil, "POST", "/api/auth/setup", map[string]any{"code": token, "email": "owner@example.com", "name": "Owner",
		"password": "owner password!", "org": "Team"}); code != 200 || c == nil {
		t.Fatalf("setup: %d %s", code, b)
	}
	if code, b := bearer("/api/uploads", `{"name":"HelloAndroid-src.zip","size":10}`); code != 200 || !strings.Contains(b, `"up_`) {
		t.Fatalf("REST upload after setup: %d %s", code, b)
	}
	if code, b := bearer("/api/tokens", `{"kind":"agent","label":"ci","role":"developer","ttl_days":1}`); code != 200 {
		t.Fatalf("token after setup: %d %s", code, b)
	}
}
