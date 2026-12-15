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

	"github.com/graftdeck/graftdeck/internal/audit"
	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/projects"
	"github.com/graftdeck/graftdeck/internal/session"
	"github.com/graftdeck/graftdeck/internal/store"
)

type panelFixture struct {
	*Server
	h      http.Handler
	owner  identity.User
	org    string
	cookie string
}

func fixture(t *testing.T) *panelFixture {
	t.Helper()
	dir := t.TempDir()
	ids, err := identity.Open(filepath.Join(dir, "identity.json"))
	if err != nil {
		t.Fatal(err)
	}
	owner, org, err := ids.Setup("owner@example.org", "Owner", "example password", "Team")
	if err != nil {
		t.Fatal(err)
	}
	cookie, err := ids.StartSession(owner.ID, org.ID, "", "")
	if err != nil {
		t.Fatal(err)
	}
	st, _ := store.New(filepath.Join(dir, "sessions"))
	s := &Server{Identity: ids, PublicURL: "http://panel.test:7854", DevicePublicURL: "https://relay.test", ProjectsDir: t.TempDir(), CheckoutsDir: t.TempDir(), Uploads: &projects.Store{Root: t.TempDir(), Limits: projects.DefaultLimits}, Audit: &audit.Log{Path: filepath.Join(dir, "audit")}, Manager: &session.Manager{Store: st, Default: "fake", Backends: map[string]backend.Backend{"fake": &fake{}}, LinkTTL: time.Hour}}
	s.Manager.Admit = func(a store.Actor) error { return s.AdmitSession(a.Org) }
	return &panelFixture{s, s.Handler(), owner, org.ID, cookie}
}

func (f *panelFixture) req(method, path, cred, body string) *http.Request {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Origin", f.PublicURL)
	if strings.HasPrefix(cred, "gds_") {
		r.AddCookie(&http.Cookie{Name: f.cookieName(), Value: cred})
	} else if cred != "" {
		r.Header.Set("Authorization", "Bearer "+cred)
	}
	return r
}

func (f *panelFixture) call(method, path, cred, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, f.req(method, path, cred, body))
	return w
}

func (f *panelFixture) member(t *testing.T, role identity.Role) (identity.User, string) {
	u, err := f.Identity.CreateUser(string(role)+"@example.org", "Member", "another good password")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Identity.AddMember(f.org, u.ID, role); err != nil {
		t.Fatal(err)
	}
	c, _ := f.Identity.StartSession(u.ID, f.org, "", "")
	return u, c
}

func TestBearerAccountBoundary(t *testing.T) {
	f := fixture(t)
	f.Identity.CreateOrg("Hidden", f.owner.ID)
	raw, _, _ := f.Identity.CreateToken(identity.Personal, f.org, f.owner.ID, "limited", identity.Viewer, time.Hour)
	_, other, _ := f.Identity.CreateToken(identity.Personal, f.org, f.owner.ID, "private", identity.Developer, time.Hour)
	if w := f.call("GET", "/api/me", raw, ""); w.Code != 200 || strings.Contains(w.Body.String(), "Hidden") || !strings.Contains(w.Body.String(), f.org) {
		t.Error(w.Body.String())
	}
	if w := f.call("GET", "/api/tokens", raw, ""); strings.Contains(w.Body.String(), other.ID) {
		t.Error("listed another personal token")
	}
	for _, p := range []string{"PUT /api/me", "POST /api/me/password", "GET /api/me/browsers", "POST /api/me/browsers/test/end", "POST /api/tokens/" + other.ID + "/revoke", "GET /api/xcodes"} {
		m, path, _ := strings.Cut(p, " ")
		if w := f.call(m, path, raw, `{"name":"changed"}`); w.Code != 403 {
			t.Errorf("%s got %d", p, w.Code)
		}
	}
}

func TestPersonalTokenCeiling(t *testing.T) {
	f := fixture(t)
	for _, r := range []identity.Role{identity.Developer, identity.Viewer} {
		_, c := f.member(t, r)
		if w := f.call("POST", "/api/tokens", c, `{"kind":"personal","role":"admin","label":"high"}`); w.Code != 403 {
			t.Errorf("%s granted admin: %d", r, w.Code)
		}
		if w := f.call("POST", "/api/tokens", c, `{"kind":"personal","label":"self"}`); (w.Code == 200) != (r == identity.Developer) {
			t.Errorf("%s: %d", r, w.Code)
		}
	}
}

func TestCookieConflict(t *testing.T) {
	f := fixture(t)
	r := f.req("GET", "/api/me", f.cookie, "")
	r.AddCookie(&http.Cookie{Name: f.cookieName(), Value: "other"})
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	paths := map[string]bool{}
	for _, c := range w.Result().Cookies() {
		if c.MaxAge < 0 {
			paths[c.Path] = true
		}
	}
	if w.Code != 401 || !paths["/"] || !paths["/api"] {
		t.Errorf("cookie conflict: %d %v", w.Code, paths)
	}
	f.PublicURL = "https://panel.test:7854"
	if f.cookieName() != "__Host-graftdeck_session_7854" {
		t.Error(f.cookieName())
	}
}

func TestLegacySessionNeverTransfers(t *testing.T) {
	f := fixture(t)
	st := f.Manager.Store
	if err := st.Create(&store.Session{ID: "legacy", State: store.Ready, Backend: "fake"}); err != nil {
		t.Fatal(err)
	}
	if w := f.call("GET", "/api/sessions/legacy", f.cookie, ""); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	o, err := f.Identity.CreateOrg("Second", f.owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.Identity.DeleteOrg(f.org); err != nil {
		t.Fatal(err)
	}
	f.org = o.ID
	_, member := f.member(t, identity.Admin)
	if w := f.call("GET", "/api/sessions/legacy", member, ""); w.Code != 404 {
		t.Errorf("transferred to %s: %d", o.ID, w.Code)
	}
	if w := f.call("GET", "/api/sessions", f.cookie, ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"id":"legacy"`) || !strings.Contains(w.Body.String(), `"can_drive":true`) {
		t.Error(w.Code, w.Body.String())
	}
	if w := f.call("GET", "/api/sessions/legacy", f.cookie, ""); w.Code != 200 {
		t.Errorf("operator cannot recover orphan: %d", w.Code)
	}
	var started job
	w := f.call("POST", "/api/sessions/legacy/down", f.cookie, "")
	if w.Code != http.StatusAccepted || json.Unmarshal(w.Body.Bytes(), &started) != nil {
		t.Fatal(w.Code, w.Body.String())
	}
	until := time.Now().Add(2 * time.Second)
	for time.Now().Before(until) {
		if j, ok := f.jobs.get(started.ID); ok && j.State != "running" {
			x, err := st.Get("legacy")
			if err != nil || j.State != "done" || x.State != store.Closed || x.Org != "" {
				t.Fatal(j, x, err)
			}
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("pending legacy close")
}

func TestSessionGuardAndFiles(t *testing.T) {
	f := fixture(t)
	_, c := f.member(t, identity.Viewer)
	st := f.Manager.Store
	read := func() *httptest.ResponseRecorder { return f.call("GET", "/api/sessions/s", c, "") }
	missing := read()
	if err := st.Create(&store.Session{ID: "s", Org: "elsewhere"}); err != nil {
		t.Fatal(err)
	}
	hidden := read()
	if hidden.Code != 404 || missing.Code != 404 || hidden.Body.String() != missing.Body.String() {
		t.Error(missing.Body.String(), hidden.Body.String())
	}
	for _, tc := range [][3]string{{"logs", "app.html", "text/plain; charset=utf-8"}, {"screenshots", "a.png", "image/png"}, {"recordings", "b.mp4", "video/mp4"}} {
		dir := filepath.Join(st.Dir("s"), tc[0])
		os.MkdirAll(dir, 0700)
		os.WriteFile(filepath.Join(dir, tc[1]), []byte("<html>"), 0600)
		w := f.call("GET", "/api/sessions/s/files/"+tc[0]+"/"+tc[1]+"?download=1", f.cookie, "")
		if w.Code != 200 || w.Header().Get("Content-Type") != tc[2] || w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Content-Disposition") == "" {
			t.Error(w.Code, w.Header())
		}
	}
}

type recordingViewer struct {
	liveFake
	issued, revoked []string
	ttl             []time.Duration
}

func (v *recordingViewer) LiveLink(ctx context.Context, d backend.Device, label string, ttl time.Duration, control bool) (backend.LiveLink, error) {
	v.issued = append(v.issued, label)
	v.ttl = append(v.ttl, ttl)
	link, err := v.liveFake.LiveLink(ctx, d, label, ttl, control)
	link.Expires = time.Now().Add(ttl)
	return link, err
}

func (v *recordingViewer) RevokeLinks(_ context.Context, _ backend.Device, label string) error {
	v.revoked = append(v.revoked, label)
	return nil
}

func TestLiveLinkPolicy(t *testing.T) {
	f := fixture(t)
	u, c := f.member(t, identity.Developer)
	v := &recordingViewer{liveFake: liveFake{link: "/?t=1&phone=d"}}
	f.Manager.Backends["fake"] = v
	s, err := f.Manager.Up(t.Context(), store.Actor{Org: f.org, Owner: "user:" + u.ID}, "fake", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/sessions/" + s.ID + "/live"
	for _, p := range []string{path, "/api/backends/fake/ui"} {
		if w := f.call("GET", p, f.cookie, ""); w.Code == 200 || len(v.issued) != 0 {
			t.Error("rotated on GET", p)
		}
	}
	for _, suffix := range []string{"", "?role=view"} {
		if w := f.call("POST", path+suffix, c, ""); w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if !v.control[0] || v.control[1] || v.ttl[0] != 15*time.Minute || v.issued[0] == v.issued[1] {
		t.Error("wrong links", v.control, v.issued, v.ttl)
	}
	v.revoked = nil
	if w := f.call("PUT", "/api/org/members/"+u.ID, f.cookie, `{"role":"viewer"}`); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	for _, l := range v.issued {
		if len(v.revoked) == 0 || !strings.HasPrefix(l, v.revoked[0]) {
			t.Error("not revoked", l)
		}
	}
	if w := f.call("POST", path+"?role=view", c, ""); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	v.revoked = nil
	if w := f.call("DELETE", "/api/org/members/"+u.ID, f.cookie, ""); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if len(v.revoked) != 1 || !strings.HasPrefix(v.issued[len(v.issued)-1], v.revoked[0]) {
		t.Error("member's share survived removal")
	}
	v.link = "@other.test/"
	if w := f.call("POST", path, f.cookie, ""); w.Code == 200 {
		t.Error("unsafe relay URL")
	}
}

func TestOutsideServerSymlink(t *testing.T) {
	f := fixture(t)
	if err := os.Symlink(t.TempDir(), filepath.Join(f.ProjectsDir, "outside")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.projectPath("outside"); err == nil {
		t.Fatal("accepted symlink out")
	}
}

type streamEngine struct {
	fake
	started chan struct{}
}

func (b *streamEngine) AppLog(ctx context.Context, _ backend.Device, _ string, _ int, _ bool, _ io.Writer) error {
	close(b.started)
	<-ctx.Done()
	return ctx.Err()
}

type streamRecorder struct {
	*httptest.ResponseRecorder
	started chan struct{}
}

func (w *streamRecorder) Flush() {
	select {
	case <-w.started:
	default:
		close(w.started)
	}
	w.ResponseRecorder.Flush()
}

func TestStreamAuthorization(t *testing.T) {
	for _, kind := range []string{"events", "applog", "expiry"} {
		t.Run(kind, func(t *testing.T) {
			f := fixture(t)
			f.StreamRecheck = 10 * time.Millisecond
			u, cred := f.member(t, identity.Developer)
			b := &streamEngine{started: make(chan struct{})}
			f.Manager.Backends["fake"] = b
			s, err := f.Manager.Up(t.Context(), store.Actor{Org: f.org}, "", backend.Target{}, "")
			if err != nil {
				t.Fatal(err)
			}
			path := "/api/sessions/" + s.ID + "/applog?follow=1&bundle=dev.x"
			if kind == "events" {
				path = "/api/sessions/" + s.ID + "/events?follow=1"
				if err := os.WriteFile(filepath.Join(f.Manager.Store.Dir(s.ID), "events.jsonl"), []byte("{}\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if kind == "expiry" {
				f.StreamRecheck = time.Hour
				cred, _, err = f.Identity.CreateToken(identity.Personal, f.org, u.ID, "short", identity.Viewer, 180*time.Millisecond)
				if err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			r := f.req("GET", path, cred, "").WithContext(ctx)
			w := &streamRecorder{httptest.NewRecorder(), b.started}
			done := make(chan struct{})
			go func() { defer close(done); f.h.ServeHTTP(w, r) }()
			select {
			case <-b.started:
			case <-time.After(time.Second):
				t.Fatal("stream did not start")
			}
			if kind != "expiry" {
				if err := f.Identity.RemoveMember(f.org, u.ID); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("stream survived access loss")
			}
		})
	}
}

type deadlineRecorder struct {
	*httptest.ResponseRecorder
	deadlines []time.Time
}

func (w *deadlineRecorder) SetReadDeadline(d time.Time) error {
	w.deadlines = append(w.deadlines, d)
	return nil
}

func TestChunkIdleDeadline(t *testing.T) {
	f := fixture(t)
	f.ChunkIdle = 5 * time.Second
	u, err := f.Uploads.Start(f.org, "user:"+f.owner.ID, "x", 4)
	if err != nil {
		t.Fatal(err)
	}
	r := f.req("PUT", "/api/uploads/"+u.ID, f.cookie, "")
	r.Header.Set("Upload-Offset", "0")
	r.Body = io.NopCloser(io.MultiReader(strings.NewReader("a"), strings.NewReader("b")))
	w := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	before := time.Now()
	f.h.ServeHTTP(w, r)
	ds := w.deadlines
	if w.Code != 200 || len(ds) < 3 || !ds[len(ds)-1].IsZero() || ds[0].Before(before.Add(f.ChunkIdle)) || ds[1].Before(ds[0]) {
		t.Error(w.Code, ds)
	}
}

func TestUploadInspectionRecovery(t *testing.T) {
	f := fixture(t)
	u, err := f.Uploads.Start(f.org, "owner", "a.zip", 1)
	if err != nil {
		t.Fatal(err)
	}
	u, err = f.Uploads.Append(f.org, u.ID, 0, strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	f.inspectUpload(u, func(string, string) (projects.Upload, error) { panic("private details") })
	got, err := f.Uploads.Get(f.org, u.ID)
	if err != nil || got.Info == nil || got.Info.Error == "" || strings.Contains(got.Info.Error, "private") {
		t.Fatalf("inspection error not stored safely: %+v %v", got.Info, err)
	}
}

type linkEngine struct {
	fake
	called bool
}

func (b *linkEngine) RevokeLink(context.Context, string) error { b.called = true; return nil }
func TestBadEnginePaths(t *testing.T) {
	f := fixture(t)
	b := &linkEngine{}
	f.Manager.Backends["fake"] = b
	for _, path := range []string{"/api/backends/fake/links/..%2Fbad/revoke", "/api/backends/fake/links/%2E%2E/revoke", "/api/backends/fake/links/a%23b/revoke", "/api/engines/fake/runtimes/a%2Fb/fetch", "/api/engines/fake/runtimes/--help/delete"} {
		if w := f.call("POST", path, f.cookie, ""); w.Code != 400 {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
	if b.called {
		t.Fatal("invalid id sent to engine")
	}
}

func TestOAuthReportsRealLifetime(t *testing.T) {
	f := fixture(t)
	f.MaxTokenDays = 30
	f.OAuthAccessTTL = time.Hour
	_, raw, _, err := f.Identity.CreateOAuthToken(f.org, f.owner.ID, "client", "Label", "mcp", identity.Developer, time.Hour, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	r := f.req("POST", "/oauth/token", "", "grant_type=refresh_token&client_id=client&refresh_token="+raw)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	var resp struct {
		Seconds int `json:"expires_in"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); w.Code != 200 || err != nil || resp.Seconds <= 0 || resp.Seconds > 60 {
		t.Fatalf("code %d expires_in %d %v", w.Code, resp.Seconds, err)
	}
}

func TestThrottleReservesAttempts(t *testing.T) {
	var th throttle
	gate := make(chan struct{})
	wait := make(chan time.Duration, 20)
	for range 20 {
		go func() { <-gate; wait <- th.attempt("address") }()
	}
	close(gate)
	allowed := 0
	for range 20 {
		if <-wait == 0 {
			allowed++
		}
	}
	if allowed != 5 {
		t.Errorf("%d simultaneous attempts allowed", allowed)
	}
}

func TestWebEngineRequests(t *testing.T) {
	for name, wants := range map[string][]string{
		"engines.js":    {"links/${encodeURIComponent(k.dataset.lk)}", "/ui`, {method: \"POST\"}"},
		"versions.js":   {"${encodeURIComponent(r.build)}/fetch", "${encodeURIComponent(r.build)}/check-delete", "${encodeURIComponent(r.build)}/delete"},
		"simulators.js": {"/live?role=view`, {method: \"POST\"}", "r.ttl_seconds", "performance.now()", "clearTimeout(renewal)"},
	} {
		b, err := webFS.ReadFile("web/js/" + name)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range wants {
			if !strings.Contains(string(b), want) {
				t.Errorf("%s missing %q", name, want)
			}
		}
	}
}

func TestAdmissionAndSourceErrors(t *testing.T) {
	f := fixture(t)
	f.Manager.MaxConcurrent = 1
	for _, body := range []string{`{"git":"file:///secret"}`, `{"git":"https://example.org/ok","git_ref":"-flag"}`} {
		if w := f.call("POST", "/api/sessions", f.cookie, body); w.Code != 400 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if w := f.call("POST", "/api/sessions", f.cookie, `{"git":"https://169.254.169.254/app"}`); w.Code != 400 ||
		!strings.Contains(w.Body.String(), "link-local") || !strings.Contains(w.Body.String(), "uploads.git_allowed_hosts") {
		t.Fatal(w.Code, w.Body.String())
	}
	if all, err := f.Manager.Store.List(false); err != nil || len(all) != 0 {
		t.Fatal("invalid source left history", all, err)
	}
	if err := os.Mkdir(f.Manager.Store.Dir("broken"), 0700); err != nil {
		t.Fatal(err)
	}
	w := f.call("POST", "/api/sessions", f.cookie, "{}")
	if w.Code != 500 || !strings.Contains(w.Body.String(), "broken") {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestOrganizationLimitQueuesPanelOpens(t *testing.T) {
	f := fixture(t)
	f.Manager.RoomWait, f.Manager.MaxConcurrent = 5*time.Second, 8
	if err := f.Identity.SetLimits(f.org, identity.Limits{LiveSessions: 1}); err != nil {
		t.Fatal(err)
	}
	open := func() string {
		t.Helper()
		w := f.call("POST", "/api/sessions", f.cookie, "{}")
		var job struct {
			SessionID string `json:"session_id"`
		}
		if w.Code != http.StatusAccepted || json.Unmarshal(w.Body.Bytes(), &job) != nil || job.SessionID == "" {
			t.Fatalf("open: %d %s", w.Code, w.Body)
		}
		return job.SessionID
	}
	await := func(id string, state store.State, ahead int) {
		t.Helper()
		for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			w := f.call("GET", "/api/sessions/"+id, f.cookie, "")
			var detail struct {
				Session   store.Session
				Preparing session.Preparing
			}
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &detail) != nil {
				t.Fatalf("detail: %d %s", w.Code, w.Body)
			}
			if detail.Session.State == state {
				if state == store.Ready {
					if detail.Preparing.Waiting != nil || detail.Session.Endpoints["device"] == "" {
						t.Fatalf("ready detail: %s", w.Body)
					}
					return
				}
				q := detail.Preparing.Waiting
				if q != nil && q.For == "organization limit" && q.Ahead != nil && *q.Ahead == ahead && strings.Contains(q.Reason, "organization already has 1") &&
					!q.Since.IsZero() && detail.Session.Endpoints["device"] == "" {
					return
				}
			}
		}
		t.Fatalf("session %s never reached %s with %d ahead", id, state, ahead)
	}
	closeDevice := func(id string) {
		t.Helper()
		if w := f.call("POST", "/api/sessions/"+id+"/down", f.cookie, "{}"); w.Code >= 300 {
			t.Fatalf("close: %d %s", w.Code, w.Body)
		}
	}
	active := open()
	await(active, store.Ready, 0)
	first, second := open(), open()
	await(first, store.Preparing, 0)
	await(second, store.Preparing, 1)
	if w := f.call("GET", "/api/options", f.cookie, ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"for":"organization limit","ahead":2`) {
		t.Fatalf("new device options did not show the queue: %d %s", w.Code, w.Body)
	}
	closeDevice(active)
	await(first, store.Ready, 0)
	await(second, store.Preparing, 0)
	closeDevice(first)
	await(second, store.Ready, 0)
}

type timedViewer struct {
	liveFake
	remaining time.Duration
}

func (v *timedViewer) RevokeLinks(ctx context.Context, _ backend.Device, _ string) error {
	end, _ := ctx.Deadline()
	v.remaining = time.Until(end)
	return nil
}
func TestAccountRevocationBudget(t *testing.T) {
	f := fixture(t)
	v := &timedViewer{}
	f.Manager.Backends["fake"] = v
	if _, err := f.Manager.Up(t.Context(), store.Actor{Org: f.org}, "fake", backend.Target{}, ""); err != nil {
		t.Fatal(err)
	}
	f.revokeViewer(f.req("POST", "/", f.cookie, ""), f.org, f.owner.ID)
	if v.remaining <= 0 || v.remaining > 5*time.Second {
		t.Fatal(v.remaining)
	}
}

func TestBusyPasswordDoesNotChargeAttempts(t *testing.T) {
	f := fixture(t)
	ids, err := identity.OpenWithLimits(f.Identity.Path, time.Hour, 1)
	if err != nil {
		t.Fatal(err)
	}
	f.Identity = ids
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		ids.AuthenticateAfter("", "", func() error { close(entered); <-release; return identity.ErrBusy })
	}()
	defer func() { close(release); <-done }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("no slot")
	}
	f.limits.failed("email:" + f.owner.Email)
	for range 6 {
		for _, path := range []string{"/api/auth/login", "/api/me/password"} {
			w := f.call("POST", path, f.cookie, `{"email":"owner@example.org"}`)
			if w.Code != 503 || w.Header().Get("Retry-After") == "" {
				t.Fatal(path, w.Code, w.Body.String())
			}
		}
	}
	if len(f.limits.m) != 1 || f.limits.m["email:"+f.owner.Email].n != 1 {
		t.Fatal("throttle changed")
	}
}

func TestDuplicateCookieRecovery(t *testing.T) {
	f := fixture(t)
	for _, path := range []string{"/", "/api/auth/state", "/api/auth/login", "/api/auth/logout"} {
		method := "POST"
		if path == "/" || path == "/api/auth/state" {
			method = "GET"
		}
		r := f.req(method, path, f.cookie, `{"email":"owner@example.org","password":"example password"}`)
		r.AddCookie(&http.Cookie{Name: f.cookieName(), Value: "ambiguous"})
		w := httptest.NewRecorder()
		f.h.ServeHTTP(w, r)
		if w.Code != 200 || len(w.Result().Cookies()) == 0 || path == "/api/auth/state" && !strings.Contains(w.Body.String(), `"signed_in":false`) {
			t.Error(path, w.Code, w.Body.String())
		}
	}
}

func TestAdminRevocation(t *testing.T) {
	f := fixture(t)
	admin, _, _ := f.Identity.CreateToken(identity.Agent, f.org, "", "team", identity.Admin, time.Hour)
	limited, _, _ := f.Identity.CreateToken(identity.Personal, f.org, f.owner.ID, "limited", identity.Admin, time.Hour)
	f.SetupKey = "local"
	for _, cred := range []string{admin, f.SetupKey} {
		_, target, err := f.Identity.CreateToken(identity.Personal, f.org, f.owner.ID, "revoke", identity.Developer, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		path := "/api/tokens/" + target.ID + "/revoke"
		if w := f.call("POST", path, limited, ""); w.Code != 403 {
			t.Fatal("personal token revoked another", w.Code)
		}
		r := f.req("POST", path, cred, "")
		r.RemoteAddr = "127.0.0.1:41920"
		w := httptest.NewRecorder()
		f.h.ServeHTTP(w, r)
		tok, err := f.Identity.Token(target.ID)
		if w.Code != 200 || err != nil || tok.Revoked == nil {
			t.Fatal(w.Code, w.Body.String(), err)
		}
	}
}

func TestStreamSurvivesAuthorizedSwitch(t *testing.T) {
	f := fixture(t)
	f.StreamRecheck = 5 * time.Millisecond
	if err := f.Manager.Store.Create(&store.Session{ID: "watch", Org: f.org, State: store.Ready}); err != nil {
		t.Fatal(err)
	}
	r := f.req("GET", "/api/sessions/watch/events", f.cookie, "")
	r.SetPathValue("id", "watch")
	p, _, _ := f.resolve(r)
	ctx, cancel := f.streamContext(r.WithContext(context.WithValue(r.Context(), principalKey{}, p)))
	defer cancel()
	r.Header.Del("Cookie")
	o, err := f.Identity.CreateOrg("Other", f.owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Identity.SwitchOrg(f.cookie, o.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
		t.Fatal("still authorized")
	case <-time.After(50 * time.Millisecond):
	}
	if err := f.Identity.EndSession(f.cookie); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("survived logout")
	}
}

func TestFrameRenewalAndRetirement(t *testing.T) {
	f := fixture(t)
	f.DeviceViewerPath = "/viewer"
	f.DevicePublicURL = "https://relay.test/devices"
	_, viewer := f.member(t, identity.Viewer)
	v := &recordingViewer{liveFake: liveFake{link: "/?t=a%2Bb&phone=d"}}
	f.Manager.Backends["fake"] = v
	x, err := f.Manager.Up(t.Context(), store.Actor{Org: f.org}, "fake", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/sessions/" + x.ID + "/live"
	for _, cred := range []string{f.cookie, viewer} {
		v.issued, v.revoked = nil, nil
		want := 15 * time.Minute
		if cred == viewer {
			want = f.Manager.LinkTTL
		}
		for _, suffix := range []string{"", "?renew=b"} {
			w := f.call("POST", path+suffix, cred, "")
			var reply struct {
				TTL             float64 `json:"ttl_seconds"`
				Viewer, Control bool
				URL             string
			}
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &reply) != nil || !reply.Viewer || reply.Control != (cred == f.cookie) || reply.TTL > want.Seconds() || reply.TTL < want.Seconds()-2 || reply.URL != "https://relay.test/devices/viewer/?t=a%2Bb&phone=d" {
				t.Fatal(w.Code, w.Body.String())
			}
		}
		if v.issued[0] == v.issued[1] || v.revoked[1] != v.issued[1] || strings.HasPrefix(v.issued[0], v.revoked[1]) {
			t.Fatal("disconnected outgoing frame", v.issued, v.revoked)
		}
		if w := f.call("POST", path+"?retire=a", cred, ""); w.Code != 200 || v.revoked[2] != v.issued[0] || len(v.issued) != 2 {
			t.Fatal("did not retire old link")
		}
		if w := f.call("POST", path+"?renew=other", cred, ""); w.Code != 400 || len(v.issued) != 2 {
			t.Fatal("unbounded labels")
		}
	}
}

// The same account signed in on two browsers (a Windows and a macOS one) watches one device in both: a fresh screen
// in one browser revokes only that browser's links, never the other's (they shared one label and kept reconnecting).
func TestSameAccountInTwoBrowsersWatchesWithoutCuttingTheOtherOff(t *testing.T) {
	f := fixture(t)
	f.DeviceViewerPath = "/viewer"
	f.DevicePublicURL = "https://relay.test/devices"
	user, firstBrowser := f.member(t, identity.Viewer)
	secondBrowser, err := f.Identity.StartSession(user.ID, f.org, "", "")
	if err != nil {
		t.Fatal(err)
	}
	v := &recordingViewer{liveFake: liveFake{link: "/?t=a%2Bb&phone=d"}}
	f.Manager.Backends["fake"] = v
	x, err := f.Manager.Up(t.Context(), store.Actor{Org: f.org}, "fake", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/sessions/" + x.ID + "/live"
	for _, cred := range []string{firstBrowser, secondBrowser} {
		if w := f.call("POST", path, cred, ""); w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if len(v.issued) != 2 || len(v.revoked) != 2 {
		t.Fatalf("issued %v revoked %v", v.issued, v.revoked)
	}
	// the second browser's fresh open revoked its own labels only, not the first browser's link
	if strings.HasPrefix(v.issued[0], v.revoked[1]) || !strings.HasPrefix(v.issued[1], v.revoked[1]) {
		t.Fatalf("the second browser revoked the first one's screen: issued %v revoked %v", v.issued, v.revoked)
	}
}
