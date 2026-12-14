package panel

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/store"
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
}

func (f *automationFake) StartAutomation(context.Context, backend.Device, backend.AutomationOptions) (backend.Automation, error) {
	f.mu.Lock()
	f.started++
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

func jsonString(v any) string { b, _ := json.Marshal(v); return string(b) }
