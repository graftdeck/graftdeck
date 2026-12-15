package panel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/projects"
	"github.com/graftdeck/graftdeck/internal/session"
	"github.com/graftdeck/graftdeck/internal/store"
	"github.com/graftdeck/graftdeck/internal/webdriver"
)

// automationFake is an engine whose devices run a stand-in for WebDriverAgent: an httptest server that answers the
// W3C calls a client's test makes.
type automationFake struct {
	*inspectFake
	inner   *httptest.Server
	mu      sync.Mutex
	started int
	stopped int
	paths   []string
	leases  []string // the lease session of each start
}

func (f *automationFake) StartAutomation(ctx context.Context, _ backend.Device, _ backend.AutomationOptions) (backend.Automation, error) {
	f.mu.Lock()
	f.started++
	f.leases = append(f.leases, backend.LeaseSession(ctx))
	f.mu.Unlock()
	return backend.Automation{BaseURL: f.inner.URL, Stop: func(context.Context) error {
		f.mu.Lock()
		f.stopped++
		f.mu.Unlock()
		return nil
	}}, nil
}

func newAutomationFake(t *testing.T) *automationFake {
	f := &automationFake{inspectFake: &inspectFake{fake: &fake{}}}
	f.inner = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.paths = append(f.paths, r.Method+" "+r.URL.Path)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "POST" && r.URL.Path == "/session":
			io.WriteString(w, `{"value":{"sessionId":"inner-1","capabilities":{"sdkVersion":"27.2"}},"sessionId":"inner-1"}`)
		case r.URL.Path == "/session/inner-1/source":
			io.WriteString(w, `{"value":"<XCUIElementTypeApplication/>","sessionId":"inner-1"}`)
		case r.Method == "DELETE" && r.URL.Path == "/session/inner-1":
			io.WriteString(w, `{"value":null}`)
		default:
			w.WriteHeader(404)
			io.WriteString(w, `{"value":{"error":"unknown command","message":"`+r.URL.Path+`"}}`)
		}
	}))
	t.Cleanup(f.inner.Close)
	return f
}

func (e *env) wd(t *testing.T, method, path, auth string, body any) (int, map[string]any) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, e.srv.URL+path, rd)
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

// An Appium client opens a session through the panel's gateway: Graftdeck opens a device, starts the automation
// server on it and proxies the client's commands; deleting the WebDriver session closes the Graftdeck session.
func TestWebDriverGatewayOpensProxiesAndCloses(t *testing.T) {
	e := newEnv(t)
	f := newAutomationFake(t)
	e.m.Backends["fake"] = f
	bearer := "Bearer " + token // the setup key, from this machine (the test server is loopback)

	if code, _ := e.wd(t, "GET", "/status", "", nil); code != 401 {
		t.Fatalf("status without a token: %d", code)
	}
	if code, out := e.wd(t, "GET", "/wd/hub/status", bearer, nil); code != 200 || out["value"].(map[string]any)["ready"] != true {
		t.Fatalf("status: %d %v", code, out)
	}
	// HTTP Basic with the token as the password (WebdriverIO's user and key)
	req, _ := http.NewRequest("GET", e.srv.URL+"/status", nil)
	req.SetBasicAuth("graftdeck", token)
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != 200 {
		t.Fatalf("basic auth: %v %v", resp, err)
	}
	// a browser's sign-in cookie is not a WebDriver credential
	creq, _ := http.NewRequest("GET", e.srv.URL+"/status", nil)
	creq.AddCookie(e.owner)
	if resp, _ := http.DefaultClient.Do(creq); resp.StatusCode != 401 {
		t.Fatalf("cookie only: %d", resp.StatusCode)
	}

	caps := map[string]any{"capabilities": map[string]any{"alwaysMatch": map[string]any{"platformName": "iOS",
		"appium:automationName": "XCUITest", "appium:bundleId": "dev.graftdeck.helloagent"}, "firstMatch": []any{map[string]any{}}}}
	code, out := e.wd(t, "POST", "/session", bearer, caps)
	value, _ := out["value"].(map[string]any)
	id, _ := value["sessionId"].(string)
	if code != 200 || id == "" {
		t.Fatalf("new session: %d %v", code, out)
	}
	got := value["capabilities"].(map[string]any)
	if got["graftdeck:session"] != id || !strings.HasSuffix(got["graftdeck:sessionUrl"].(string), "/#/devices/"+id) {
		t.Fatalf("capabilities: %v", got)
	}
	x, err := e.m.Store.Get(id)
	if err != nil || x.State != store.Ready {
		t.Fatalf("the Graftdeck session behind it: %+v %v", x, err)
	}
	if code, out := e.wd(t, "GET", "/session/"+id+"/source", bearer, nil); code != 200 || out["value"] != "<XCUIElementTypeApplication/>" || out["sessionId"] != id {
		t.Fatalf("proxied source: %d %v", code, out)
	}
	if code, _ := e.wd(t, "GET", "/session/"+id+"/source", "Bearer not-a-token", nil); code != 401 {
		t.Fatalf("a wrong token: %d", code)
	}
	if code, _ := e.wd(t, "DELETE", "/session/"+id, bearer, nil); code != 200 {
		t.Fatalf("delete: %d", code)
	}
	f.mu.Lock()
	started, stopped, paths := f.started, f.stopped, strings.Join(f.paths, ",")
	f.mu.Unlock()
	if started != 1 || stopped != 1 || !strings.Contains(paths, "POST /session,GET /session/inner-1/source,DELETE /session/inner-1") {
		t.Fatalf("automation server: started %d stopped %d, inner calls %s", started, stopped, paths)
	}
	if x, _ := e.m.Store.Get(id); x.State != store.Closed && x.State != store.Closing {
		t.Fatalf("the Graftdeck session stays %s after the WebDriver session ended", x.State)
	}
	tl, _ := e.m.Timeline(context.Background(), id)
	b, _ := json.Marshal(tl)
	if !strings.Contains(string(b), "WebDriver GET /source") && !strings.Contains(string(b), "webdriver.command") {
		t.Fatalf("the commands are not in the session's activity: %s", b)
	}
}

// The automation server starts under its session's lease; a session that ends from elsewhere (the panel, its idle
// timeout, a lost device) stops it and its WebDriver session; a closed session cannot be attached again.
func TestWebDriverGatewayFollowsTheSessionsLife(t *testing.T) {
	e := newEnv(t)
	f := newAutomationFake(t)
	e.m.Backends["fake"] = f
	bearer := "Bearer " + token
	caps := func(extra map[string]any) map[string]any {
		always := map[string]any{"platformName": "iOS", "appium:bundleId": "dev.graftdeck.helloagent"}
		for k, v := range extra {
			always[k] = v
		}
		return map[string]any{"capabilities": map[string]any{"alwaysMatch": always}}
	}
	code, out := e.wd(t, "POST", "/session", bearer, caps(nil))
	id, _ := out["value"].(map[string]any)["sessionId"].(string)
	if code != 200 || id == "" {
		t.Fatalf("new session: %d %v", code, out)
	}
	f.mu.Lock()
	leases := slices.Clone(f.leases)
	f.mu.Unlock()
	if len(leases) != 1 || leases[0] != id {
		t.Fatalf("automation started under lease sessions %q, want [%s]", leases, id)
	}
	if err := e.m.Down(context.Background(), store.Actor{Kind: "system", Name: "test"}, id, "closed from the panel"); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	stopped := f.stopped
	f.mu.Unlock()
	if stopped != 1 {
		t.Fatalf("closing the Graftdeck session stopped the automation server %d times, want 1", stopped)
	}
	if code, out := e.wd(t, "GET", "/session/"+id+"/source", bearer, nil); code != 404 {
		t.Fatalf("a command after the session closed: %d %v", code, out)
	}
	if code, out := e.wd(t, "POST", "/session", bearer, caps(map[string]any{"graftdeck:session": id})); code == 200 {
		t.Fatalf("attached to a closed session: %v", out)
	}
	f.mu.Lock()
	started := f.started
	f.mu.Unlock()
	if started != 1 {
		t.Fatalf("an automation server started for the closed session (%d starts)", started)
	}
}

// An engine without an automation server answers "session not created" and leaves no device open.
func TestWebDriverGatewayWithoutAutomationServer(t *testing.T) {
	e := newEnv(t)
	e.m.Backends["fake"] = &inspectFake{fake: &fake{}}
	code, out := e.wd(t, "POST", "/session", "Bearer "+token, map[string]any{"capabilities": map[string]any{
		"alwaysMatch": map[string]any{"platformName": "iOS"}}})
	if code < 400 || !strings.Contains(strings.ToLower(jsonString(out)), "session not created") {
		t.Fatalf("new session without an automation server: %d %v", code, out)
	}
	list, _ := e.m.Store.List(true)
	for _, x := range list {
		if x.State == store.Ready || x.State == store.Preparing {
			t.Fatalf("a device stayed open: %+v", x)
		}
	}
}

func TestWebDriverGitSourceUsesNetworkPolicy(t *testing.T) {
	f := fixture(t)
	b := &webdriverBroker{s: f.Server}
	caller := identity.Principal{Kind: "local", Org: f.org}
	_, err := b.Open(t.Context(), caller, webdriver.Capabilities{
		"platformName": "iOS", "graftdeck:git": "https://[fd00::1]/app",
	}, func(webdriver.Driven) error {
		t.Error("WebDriver session reached tracking")
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "private") || !strings.Contains(err.Error(), "uploads.git_allowed_hosts") {
		t.Fatalf("git refusal: %v", err)
	}
	if all, err := f.Manager.Store.List(false); err != nil || len(all) != 0 {
		t.Fatalf("refused source left history: %v, %v", all, err)
	}
}

func TestWebDriverToolReachesDevice(t *testing.T) {
	f := &inspectFake{fake: &fake{}}
	b, id := newWebDriverToolBroker(t, f)
	caller := identity.Principal{Kind: "token", Token: &identity.Token{Kind: identity.Agent, Label: "WebDriver tester"}}
	got, err := b.Tool(t.Context(), caller, id, "press", map[string]any{"button": "home"})
	if err != nil || string(got) != `{"content":[{"text":"ok","type":"text"}]}` {
		t.Fatalf("press result: %s, %v", got, err)
	}
	last := f.last()
	if last.name != "press" || len(last.args) != 1 || last.args["button"] != "home" {
		t.Fatalf("device tool: %+v", last)
	}
	timeline, err := b.s.Manager.Timeline(t.Context(), id)
	if err != nil || !strings.Contains(jsonString(timeline), "tool.press") ||
		!strings.Contains(jsonString(timeline), "WebDriver tester") {
		t.Fatalf("device tool activity missing: %v %v", timeline, err)
	}
}

func TestWebDriverToolRejectsUnlistedTools(t *testing.T) {
	f := &inspectFake{fake: &fake{}}
	b, id := newWebDriverToolBroker(t, f)
	if _, err := b.Tool(t.Context(), identity.Principal{Kind: "local"}, id, "unlisted_tool", nil); !errors.Is(err, webdriver.ErrToolUnsupported) {
		t.Fatalf("unlisted tool: %v", err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("unlisted tool reached the device: %v", f.calls)
	}
}

func TestWebDriverToolValidatesAppIdentifiers(t *testing.T) {
	f := &inspectFake{fake: &fake{}}
	b, id := newWebDriverToolBroker(t, f)
	c := identity.Principal{Kind: "local"}
	for _, invalid := range []string{"--flag", "../bad", "test app"} {
		if _, err := b.Tool(t.Context(), c, id, "app_uninstall", map[string]any{"bundle_id": invalid}); err == nil {
			t.Errorf("accepted invalid iOS ID %q", invalid)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("invalid ID reached the device: %v", f.calls)
	}
	if _, err := b.Tool(t.Context(), c, id, "app_state", map[string]any{"bundle_id": " test.app \t"}); err != nil || f.last().args["bundle_id"] != "test.app" {
		t.Fatalf("valid iOS ID did not reach the device trimmed: %v", err)
	}
	android := &webdriverAndroidToolFake{fake: &fake{}}
	b, id = newWebDriverToolBroker(t, android)
	if _, err := b.Tool(t.Context(), c, id, "app_uninstall", map[string]any{"bundle_id": "test.invalid-package"}); err == nil || android.uninstalled != "" {
		t.Fatalf("invalid Android package reached the device: %q, %v", android.uninstalled, err)
	}
	if _, err := b.Tool(t.Context(), c, id, "app_uninstall", map[string]any{"bundle_id": " test.app "}); err != nil || android.uninstalled != "test.app" {
		t.Fatalf("valid Android package did not reach the device trimmed: %q, %v", android.uninstalled, err)
	}
}

func newWebDriverToolBroker(t *testing.T, be backend.Backend) (*webdriverBroker, string) {
	t.Helper()
	st, err := store.New(filepath.Join(t.TempDir(), "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	id := store.NewID()
	x := &store.Session{ID: id, State: store.Ready, Backend: be.Name(), Endpoints: map[string]string{"device": "DEV-1"}}
	if err := st.Create(x); err != nil {
		t.Fatal(err)
	}
	m := &session.Manager{Store: st, Backends: map[string]backend.Backend{be.Name(): be}, Default: be.Name()}
	return &webdriverBroker{s: &Server{Manager: m}}, id
}

type webdriverAndroidToolFake struct {
	*fake
	installed, foreground string
	stopped, uninstalled  string
}

func (*webdriverAndroidToolFake) Name() string { return "android" }

func (f *webdriverAndroidToolFake) ListApps(context.Context, backend.Device) ([]backend.App, error) {
	return []backend.App{{BundleID: f.installed}}, nil
}

func (f *webdriverAndroidToolFake) ForegroundApp(context.Context, backend.Device) (backend.ForegroundApp, error) {
	return backend.ForegroundApp{ID: f.foreground}, nil
}

func (f *webdriverAndroidToolFake) Terminate(_ context.Context, _ backend.Device, id string) error {
	f.stopped = id
	return nil
}

func (f *webdriverAndroidToolFake) Uninstall(_ context.Context, _ backend.Device, id string) error {
	f.uninstalled = id
	return nil
}

func TestWebDriverAndroidAppTools(t *testing.T) {
	f := &webdriverAndroidToolFake{fake: &fake{}, installed: "test.app"}
	b, id := newWebDriverToolBroker(t, f)
	caller := identity.Principal{Kind: "local"}
	args := map[string]any{"bundle_id": "test.app"}
	for _, tool := range []string{"app_launch", "app_terminate", "app_uninstall"} {
		if _, err := b.Tool(t.Context(), caller, id, tool, args); err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
	}
	if f.launch != "test.app" || f.stopped != "test.app" || f.uninstalled != "test.app" {
		t.Fatalf("app action targets: launch %q, terminate %q, uninstall %q", f.launch, f.stopped, f.uninstalled)
	}
	for _, tc := range []struct{ installed, foreground, want string }{
		{"test.app", "", `{"structuredContent":{"apps":[{"installed":true}]}}`},
		{"test.app", "test.app", `{"structuredContent":{"apps":[{"installed":true,"state":4}]}}`},
		{"other.app", "other.app", `{"structuredContent":{"apps":[{"installed":false,"state":0}]}}`},
	} {
		f.installed, f.foreground = tc.installed, tc.foreground
		got, err := b.Tool(t.Context(), caller, id, "app_state", args)
		if err != nil || string(got) != tc.want {
			t.Fatalf("state = %s, %v, want %s", got, err, tc.want)
		}
	}
}

func jsonString(v any) string { b, _ := json.Marshal(v); return string(b) }

// slowRelease is an engine whose device release takes longer than a WebDriver client's cleanup window.
type slowRelease struct {
	*fake
	started, release chan struct{}
	err              error
}

func (f *slowRelease) Release(ctx context.Context, d backend.Device) error {
	close(f.started)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-f.release:
		if f.err != nil {
			return f.err
		}
		return f.fake.Release(ctx, d)
	}
}

// Ending the WebDriver session does not wait for, or fail on, a device release that outlasts the cleanup window: the
// release goes on and closes the session.
func TestWebDriverShutdownWaitsForSlowRelease(t *testing.T) {
	f := &slowRelease{fake: &fake{}, started: make(chan struct{}), release: make(chan struct{})}
	b, id := newWebDriverToolBroker(t, f)
	b.s.webdriver = webdriver.New(b, nil, webdriver.Options{})
	var finish sync.Once
	defer finish.Do(func() { close(f.release) })
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	p := identity.Principal{Kind: "local"}
	if err := b.Close(ctx, p, webdriver.Driven{Session: id, Platform: "ios"}); err != nil {
		t.Fatalf("Close failed on a release that is still going: %v", err)
	}
	select {
	case <-f.started:
	case <-time.After(time.Second):
		t.Fatal("release did not start")
	}
	short, cancelShort := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancelShort()
	if err := b.s.Shutdown(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Shutdown returned while the release was still blocked: %v", err)
	}
	finish.Do(func() { close(f.release) })
	long, cancelLong := context.WithTimeout(t.Context(), time.Second)
	defer cancelLong()
	if err := b.s.Shutdown(long); err != nil {
		t.Fatalf("Shutdown after release unblocked: %v", err)
	}
	if x, err := b.s.Manager.Store.Get(id); err != nil || x.State != store.Closed {
		t.Fatalf("release did not close the session: %+v, %v", x, err)
	}
}

func TestWebDriverShutdownReportsReleaseErrorAfterCloseReturns(t *testing.T) {
	releaseErr := errors.New("failed to release test device")
	f := &slowRelease{fake: &fake{}, started: make(chan struct{}), release: make(chan struct{}), err: releaseErr}
	b, id := newWebDriverToolBroker(t, f)
	b.s.webdriver = webdriver.New(b, nil, webdriver.Options{})
	caller := identity.Principal{Kind: "local"}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := b.Close(ctx, caller, webdriver.Driven{Session: id, Platform: "ios"}); err != nil {
		t.Fatalf("Close waited for the blocked release: %v", err)
	}
	close(f.release)
	wait, cancelWait := context.WithTimeout(t.Context(), time.Second)
	defer cancelWait()
	if err := b.s.Shutdown(wait); !errors.Is(err, releaseErr) {
		t.Fatalf("Shutdown dropped the release error: %v", err)
	}
	if err := b.s.Shutdown(wait); !errors.Is(err, releaseErr) {
		t.Fatalf("Shutdown called after release completed dropped the error: %v", err)
	}
}

type exclusiveAutomationFake struct {
	*fake
	running bool
	stops   int
}

func (f *exclusiveAutomationFake) StartAutomation(context.Context, backend.Device, backend.AutomationOptions) (backend.Automation, error) {
	if f.running {
		return backend.Automation{}, errors.New("automation is already running")
	}
	f.running = true
	return backend.Automation{Stop: func(context.Context) error {
		f.stops++
		f.running = false
		return nil
	}}, nil
}

func TestWebDriverFailedReattachLeavesPreviousAllocationRunning(t *testing.T) {
	f := &exclusiveAutomationFake{fake: &fake{}}
	b, id := newWebDriverToolBroker(t, f)
	if _, err := b.s.Manager.Store.Update(id, func(x *store.Session) error { x.Org = "o_test"; return nil }); err != nil {
		t.Fatal(err)
	}
	caller := identity.Principal{Kind: "local", InstanceAdmin: true}
	caps := webdriver.Capabilities{"platformName": "iOS", "graftdeck:session": id}
	open := func() (webdriver.Driven, error) {
		var tracked webdriver.Driven
		_, err := b.Open(t.Context(), caller, caps, func(d webdriver.Driven) error {
			tracked = d
			return nil
		})
		return tracked, err
	}
	old, err := open()
	if err != nil {
		t.Fatal(err)
	}
	// The gateway accepts track while the old allocation is closing, then
	// tears down the failed open using the tracked value.
	failed, err := open()
	if err == nil || failed.Session != id {
		t.Fatalf("second attach should fail after tracking: %+v, %v", failed, err)
	}
	if err := b.Close(t.Context(), caller, failed); err != nil || !f.running || f.stops != 0 {
		t.Fatalf("failed attach stopped the earlier allocation: %v, stopped %d times", err, f.stops)
	}
	if err := b.Close(t.Context(), caller, old); err != nil || f.running || f.stops != 1 {
		t.Fatalf("the original allocation lost its stop handle: %v, stopped %d times", err, f.stops)
	}
}

func TestWebDriverReservationWaitHonorsCancellation(t *testing.T) {
	for _, reserveBeforeResolve := range []bool{false, true} {
		b, _ := newWebDriverToolBroker(t, &fake{})
		m := b.s.Manager
		m.RoomWait = 2 * time.Second
		unlock, busy, err := store.TryLockFile(filepath.Join(m.Store.Root, ".record.lock"))
		if err != nil || busy {
			t.Fatalf("could not hold the reservation lock: %v", err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		resolving := make(chan struct{})
		done := make(chan error, 1)
		go func() {
			_, _, err := m.PrepareSourceContext(ctx, store.Actor{}, "fake", backend.Target{}, func(reserve func() error) (string, *projects.Unpacked, error) {
				close(resolving)
				if reserveBeforeResolve {
					return "", nil, reserve()
				}
				return "", nil, nil
			})
			done <- err
		}()
		select {
		case <-resolving:
		case <-time.After(time.Second):
			unlock()
			cancel()
			t.Fatal("source resolution did not start")
		}
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("reserved under a cancelled context: %v", err)
			}
		case <-time.After(500 * time.Millisecond):
			t.Error("reservation ignored the caller's cancellation")
			unlock()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Error("reservation did not finish after the lock was released")
			}
			continue
		}
		unlock()
	}
}

func TestWebDriverRecordRefreshesActivity(t *testing.T) {
	b, id := newWebDriverToolBroker(t, &fake{})
	m := b.s.Manager
	old := time.Now().Add(-2 * time.Hour)
	if _, err := m.Store.Update(id, func(x *store.Session) error { x.LastActive = old; return nil }); err != nil {
		t.Fatal(err)
	}
	caller := identity.Principal{Kind: "local"}
	b.Record(t.Context(), caller, id, "GET", "/source", 200, time.Second)
	first, err := m.Store.Get(id)
	if err != nil || time.Since(first.LastActive) >= time.Minute {
		t.Fatalf("command did not refresh activity: %+v, %v", first, err)
	}
	b.Record(t.Context(), caller, id, "GET", "/screenshot", 200, time.Second)
	second, err := m.Store.Get(id)
	if err != nil || !second.LastActive.Equal(first.LastActive) {
		t.Fatalf("second command was not throttled: %+v, %v", second, err)
	}
}

func TestWebDriverPanelLimitsRequestBodies(t *testing.T) {
	b, _ := newWebDriverToolBroker(t, &fake{})
	s := b.s
	var err error
	s.Identity, err = identity.Open(filepath.Join(t.TempDir(), "identity.json"))
	if err != nil {
		t.Fatal(err)
	}
	s.SetupKey = "test-setup-key"
	h := s.webdriverHandler()
	for _, path := range []string{"/session", "/session/unknown/element"} {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(strings.Repeat("x", (4<<20)+1)))
		r.RemoteAddr = "127.0.0.1:12345"
		r.Header.Set("Authorization", "Bearer "+s.SetupKey)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "request body exceeds size limit") {
			t.Errorf("%s accepted an oversized body: %d %s", path, w.Code, w.Body)
		}
	}
}
