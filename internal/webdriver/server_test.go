package webdriver

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/graftdeck/graftdeck/internal/backend"
)

type checkCall struct {
	caller Caller
	id     string
}

type biometricCall struct {
	caller           Caller
	id, action, kind string
}

type deviceToolCall struct {
	caller   Caller
	id, name string
	args     map[string]any
}

type recordCall struct {
	caller           Caller
	id, method, path string
	status           int
	took             time.Duration
}

type fakeBroker struct {
	mu         sync.Mutex
	url        string
	owners     map[string]Caller
	unready    map[string]bool
	held       string // why commands that act are refused
	opens      []Capabilities
	checks     []checkCall
	closes     []Driven
	closeBy    []Caller
	biometrics []biometricCall
	tools      []deviceToolCall
	toolResult json.RawMessage
	toolError  error
	records    []recordCall
	extra      map[string]any
	app        string
	onOpen     func(context.Context, Capabilities) error
	onOpening  func(context.Context) error
	onClose    func(context.Context, Driven) error
	onCommand  func(context.Context, string) (func(), error)
	afterClose func()
	bioError   error
	dial       func(context.Context, string, string) (net.Conn, error)
}

func newFakeBroker(url string) *fakeBroker {
	return &fakeBroker{url: url, owners: make(map[string]Caller), unready: make(map[string]bool)}
}

func (b *fakeBroker) Open(ctx context.Context, c Caller, caps Capabilities, track func(Driven) error) (Driven, error) {
	b.mu.Lock()
	b.opens = append(b.opens, maps.Clone(caps))
	seq := len(b.opens)
	b.mu.Unlock()
	if b.onOpen != nil {
		if err := b.onOpen(ctx, caps); err != nil {
			return Driven{}, err
		}
	}
	id, attached := caps["graftdeck:session"].(string)
	if !attached {
		id = fmt.Sprintf("outer-%d", seq)
	}
	d := Driven{
		Session: id, Platform: strings.ToLower(caps["platformName"].(string)),
		Inner: b.url, Attached: attached, Extra: b.extra, App: b.app,
	}
	b.mu.Lock()
	if _, exists := b.owners[id]; exists {
		b.mu.Unlock()
		return Driven{}, errors.New("already allocated")
	}
	if err := track(d); err != nil {
		b.mu.Unlock()
		return Driven{}, err
	}
	b.owners[id] = c
	b.mu.Unlock()
	if b.onOpening != nil {
		return d, b.onOpening(ctx)
	}
	return d, nil
}

func (b *fakeBroker) Close(ctx context.Context, c Caller, d Driven) error {
	if b.onClose != nil {
		if err := b.onClose(ctx, d); err != nil {
			return err
		}
	}
	b.mu.Lock()
	delete(b.owners, d.Session)
	b.closes = append(b.closes, d)
	b.closeBy = append(b.closeBy, c)
	b.mu.Unlock()
	if b.afterClose != nil {
		b.afterClose()
	}
	return nil
}

func (b *fakeBroker) Check(_ context.Context, c Caller, id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.checks = append(b.checks, checkCall{c, id})
	if b.unready[id] {
		return ErrSessionNotReady
	}
	if b.owners[id] != c {
		return errors.New("access denied")
	}
	return nil
}

func (b *fakeBroker) Biometric(_ context.Context, c Caller, id, action, kind string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.biometrics = append(b.biometrics, biometricCall{c, id, action, kind})
	return b.bioError
}

func (b *fakeBroker) Tool(_ context.Context, c Caller, id, name string, args map[string]any) (json.RawMessage, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.tools = append(b.tools, deviceToolCall{c, id, name, args})
	return b.toolResult, b.toolError
}

func (b *fakeBroker) BeginCommand(ctx context.Context, _ Caller, id string, reads bool) (func(), error) {
	if b.held != "" && !reads {
		return nil, ErrDeviceHeld{b.held}
	}
	if b.onCommand != nil {
		return b.onCommand(ctx, id)
	}
	return func() {}, nil
}

func (b *fakeBroker) Record(_ context.Context, c Caller, id, method, path string, status int, took time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.records = append(b.records, recordCall{c, id, method, path, status, took})
}

type innerCall struct {
	method, uri, body string
	headers           http.Header
}

type fakeInner struct {
	server *httptest.Server
	pipe   *pipeListener
	mu     sync.Mutex
	calls  []innerCall
	serial int
}

func startInner(t *testing.T, override func(http.ResponseWriter, *http.Request) bool) *fakeInner {
	t.Helper()
	inner := &fakeInner{}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		if !errors.Is(err, os.ErrPermission) {
			t.Fatalf("httptest could not bind a loopback port: %v", err)
		}
		t.Logf("loopback binding denied (%v), running HTTP over net.Pipe", err)
		inner.pipe = &pipeListener{accept: make(chan net.Conn), closed: make(chan struct{})}
		listener = inner.pipe
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read inner request: %v", err)
			return
		}
		inner.mu.Lock()
		inner.calls = append(inner.calls, innerCall{r.Method, r.URL.RequestURI(), string(body), r.Header.Clone()})
		create := r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/session")
		serial := inner.serial
		if create {
			inner.serial++
			serial = inner.serial
		}
		inner.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if override != nil && override(w, r) {
			return
		}
		if create {
			id := fmt.Sprintf("inner-%d", serial)
			if strings.Contains(string(body), `"platformName"`) {
				// UiAutomator2 replies with the session ID at the top level.
				fmt.Fprintf(w, `{"sessionId":%q,"value":{"capabilities":{}}}`, id)
			} else {
				fmt.Fprintf(w, `{"sessionId":%q,"value":{"sessionId":%q,"capabilities":{"device":"iphone"}}}`, id, id)
			}
			return
		}
		fmt.Fprint(w, `{"value":null}`)
	})
	inner.server = &httptest.Server{Listener: listener, Config: &http.Server{Handler: handler}}
	inner.server.Start()
	t.Cleanup(inner.server.Close)
	return inner
}

func (i *fakeInner) broker() *fakeBroker {
	b := newFakeBroker(i.server.URL)
	if i.pipe != nil {
		b.dial = i.pipe.dial
	}
	return b
}

// pipeListener lets the HTTP transport and httptest.Server exchange bytes in
// sandboxes that deny socket binding.
type pipeListener struct {
	accept chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.accept:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *pipeListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8080}
}

func (l *pipeListener) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	client, server := net.Pipe()
	var err error
	select {
	case l.accept <- server:
		return client, nil
	case <-l.closed:
		err = net.ErrClosed
	case <-ctx.Done():
		err = ctx.Err()
	}
	_ = client.Close()
	_ = server.Close()
	return nil, err
}

func (i *fakeInner) requests() []innerCall {
	i.mu.Lock()
	defer i.mu.Unlock()
	return slices.Clone(i.calls)
}

func testAuthorize(r *http.Request) (Caller, error) {
	switch r.Header.Get("Authorization") {
	case "Bearer alpha":
		return "leader", nil
	case "Bearer beta":
		return "other", nil
	}
	if user, token, ok := r.BasicAuth(); ok && user == "webdriverio" && token == "alpha" {
		return "leader", nil
	}
	return nil, errors.New("authorization failed with a private credential")
}

func testServer(t *testing.T, b *fakeBroker, options Options) *Server {
	t.Helper()
	s := newTestGateway(b, options)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := s.Shutdown(ctx); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	return s
}

func newTestGateway(b *fakeBroker, options Options) *Server {
	s := New(b, testAuthorize, options)
	if b.dial != nil {
		s.client.Transport.(*http.Transport).DialContext = b.dial
	}
	return s
}

func call(s *Server, method, path, body, auth string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", auth)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

const iosRequest = `{"capabilities":{"alwaysMatch":{"platformName":"iOS","appium:bundleId":"com.example.app"}}}`
const androidRequest = `{"capabilities":{"alwaysMatch":{"platformName":"Android","appium:appPackage":"com.example.app","appium:appActivity":".Main"}}}`

func create(t *testing.T, s *Server, path, body string) string {
	t.Helper()
	w := call(s, http.MethodPost, path, body, "Bearer alpha")
	if w.Code != http.StatusOK {
		t.Fatalf("create status %d: %s", w.Code, w.Body)
	}
	var envelope struct {
		Value struct{ SessionID string }
	}
	if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil || envelope.Value.SessionID == "" {
		t.Fatalf("invalid create response: %s (%v)", w.Body, err)
	}
	return envelope.Value.SessionID
}

func assertJSON(t *testing.T, got, want string) {
	t.Helper()
	decode := func(raw string) any {
		t.Helper()
		var value any
		decoder := json.NewDecoder(strings.NewReader(raw))
		decoder.UseNumber()
		if err := decoder.Decode(&value); err != nil {
			t.Fatalf("invalid JSON %s: %v", raw, err)
		}
		return value
	}
	if !reflect.DeepEqual(decode(got), decode(want)) {
		t.Errorf("JSON mismatch\ngot  %s\nwant %s", got, want)
	}
}

func assertError(t *testing.T, w *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var body struct {
		Value errorValue
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil ||
		w.Code != status || body.Value.Error != code || body.Value.Message == "" {
		t.Fatalf("got %d %s, want %d %q with a message", w.Code, w.Body, status, code)
	}
	if !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Errorf("non-JSON content type %q", w.Header().Get("Content-Type"))
	}
}

func TestSessionCreationNamesTheBrokersApp(t *testing.T) {
	for _, tc := range []struct{ name, body, golden string }{
		{"iOS without bundleId", `{"capabilities":{"alwaysMatch":{"platformName":"iOS","graftdeck:project":"HelloAgent/ios"}}}`,
			`{"capabilities":{"alwaysMatch":{"bundleId":"org.built"},"firstMatch":[{}]}}`},
		{"iOS with its own bundleId", `{"capabilities":{"alwaysMatch":{"platformName":"iOS","appium:bundleId":"org.client"}}}`,
			`{"capabilities":{"alwaysMatch":{"bundleId":"org.client"},"firstMatch":[{}]}}`},
		{"Android", `{"capabilities":{"alwaysMatch":{"platformName":"Android"}}}`,
			`{"capabilities":{"alwaysMatch":{},"firstMatch":[{"platformName":"Android"}]}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inner := startInner(t, nil)
			b := inner.broker()
			b.app = "org.built"
			s := testServer(t, b, Options{})
			if w := call(s, http.MethodPost, "/session", tc.body, "Bearer alpha"); w.Code != http.StatusOK {
				t.Fatalf("create status %d: %s", w.Code, w.Body)
			}
			requests := inner.requests()
			if len(requests) != 1 || requests[0].uri != "/session" {
				t.Fatalf("inner requests: %+v", requests)
			}
			assertJSON(t, requests[0].body, tc.golden)
		})
	}
}

// A refusal from Graftdeck reaches the client: a fresh Cuttlefish install without source builds answered only "could
// not create a device automation session", hiding what to do.
func TestSessionCreationSaysWhyGraftdeckRefused(t *testing.T) {
	inner := startInner(t, nil)
	b := inner.broker()
	b.onOpen = func(context.Context, Capabilities) error {
		return errors.New("android backend cannot build from source: backend.android.source_builds does not permit running Gradle here. Upload a prebuilt APK.\nsecond line")
	}
	s := testServer(t, b, Options{})
	w := call(s, http.MethodPost, "/session", `{"capabilities":{"alwaysMatch":{"platformName":"Android","graftdeck:project":"HelloAgent/android"}}}`, "Bearer alpha")
	body := w.Body.String()
	if w.Code == http.StatusOK || !strings.Contains(body, "session not created") ||
		!strings.Contains(body, "Upload a prebuilt APK.") || strings.Contains(body, "second line") {
		t.Fatalf("status %d: %s", w.Code, body)
	}
}

func TestSessionCreation(t *testing.T) {
	for _, tc := range []struct {
		name, route, body, golden string
	}{
		{"Python5/iOS", "/session",
			`{"capabilities":{"alwaysMatch":{"platformName":"iOS","appium:automationName":"XCUITest","appium:bundleId":"org.python","appium:processArguments":{"args":["-mode","test"],"env":{"TEST":"yes"}},"appium:waitForQuiescence":false,"appium:maxTypingFrequency":42,"appium:defaultAlertAction":"dismiss","appium:autoAcceptAlerts":true,"appium:shouldUseTestManagerForVisibilityDetection":false,"appium:shouldUseSingletonTestManager":true,"appium:eventloopIdleDelaySec":1.5},"firstMatch":[{}]}}`,
			`{"capabilities":{"alwaysMatch":{"bundleId":"org.python","arguments":["-mode","test"],"environment":{"TEST":"yes"},"shouldWaitForQuiescence":false,"maxTypingFrequency":42,"defaultAlertAction":"accept","shouldUseTestManagerForVisibilityDetection":false,"shouldUseSingletonTestManager":true,"eventloopIdleDelaySec":1.5},"firstMatch":[{}]}}`},
		{"Python5/Android", "/session",
			`{"capabilities":{"alwaysMatch":{"platformName":"Android","appium:deviceName":"Pixel","appium:automationName":"UiAutomator2","appium:appPackage":"org.python","appium:appActivity":".Main","appium:noReset":true},"firstMatch":[{}]}}`,
			`{"capabilities":{"alwaysMatch":{},"firstMatch":[{"platformName":"Android","deviceName":"Pixel","automationName":"UiAutomator2","appPackage":"org.python","appActivity":".Main","noReset":true}]}}`},
		{"Java10/iOS", "/wd/hub/session",
			`{"capabilities":{"firstMatch":[{"platformName":"IOS","appium:automationName":"XCUITest","appium:bundleId":"org.java","appium:autoDismissAlerts":true}]}}`,
			`{"capabilities":{"alwaysMatch":{"bundleId":"org.java","defaultAlertAction":"dismiss"},"firstMatch":[{}]}}`},
		{"Java10/Android", "/wd/hub/session",
			`{"capabilities":{"firstMatch":[{"platformName":"ANDROID","appium:automationName":"UiAutomator2","appium:appPackage":"org.java","appium:appActivity":".Main","appium:udid":"emulator-5554"}]}}`,
			`{"capabilities":{"alwaysMatch":{},"firstMatch":[{"platformName":"ANDROID","automationName":"UiAutomator2","appPackage":"org.java","appActivity":".Main","udid":"emulator-5554"}]}}`},
		{"WebdriverIO9/iOS", "/wd/hub/session",
			`{"capabilities":{"alwaysMatch":{"platformName":"ios","appium:deviceName":"phone","appium:bundleId":"org.other","appium:options":{"bundleId":"org.wdio","waitForQuiescence":true}},"firstMatch":[{"appium:automationName":"XCUITest"}]},"desiredCapabilities":{"platformName":"Android"}}`,
			`{"capabilities":{"alwaysMatch":{"bundleId":"org.wdio","shouldWaitForQuiescence":true},"firstMatch":[{}]}}`},
		{"WebdriverIO9/Android", "/wd/hub/session",
			`{"capabilities":{"alwaysMatch":{"platformName":"android","appium:deviceName":"Pixel"},"firstMatch":[{"appium:appPackage":"org.wdio","appium:appActivity":".Home","appium:automationName":"UiAutomator2"}]},"desiredCapabilities":{"platformName":"iOS"}}`,
			`{"capabilities":{"alwaysMatch":{},"firstMatch":[{"platformName":"android","deviceName":"Pixel","appPackage":"org.wdio","appActivity":".Home","automationName":"UiAutomator2"}]}}`},
		{"KeepApp/iOS", "/session",
			`{"capabilities":{"alwaysMatch":{"platformName":"iOS","appium:bundleId":"org.keep","appium:shouldTerminateApp":false,"appium:forceAppLaunch":false}}}`,
			`{"capabilities":{"alwaysMatch":{"bundleId":"org.keep","shouldTerminateApp":false,"forceAppLaunch":false},"firstMatch":[{}]}}`},
		{"Legacy/iOS", "/wd/hub/session",
			`{"desiredCapabilities":{"platformName":"iOS","bundleId":"org.legacy","waitForQuiescence":false}}`,
			`{"capabilities":{"alwaysMatch":{"bundleId":"org.legacy","shouldWaitForQuiescence":false},"firstMatch":[{}]}}`},
		{"Legacy/Android", "/wd/hub/session",
			`{"desiredCapabilities":{"platformName":"android","deviceName":"emulator","appPackage":"org.legacy","appActivity":".Home"}}`,
			`{"capabilities":{"alwaysMatch":{},"firstMatch":[{"platformName":"android","deviceName":"emulator","appPackage":"org.legacy","appActivity":".Home"}]}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inner := startInner(t, nil)
			b := inner.broker()
			b.extra = map[string]any{
				"deviceName": "farm-device", "platformVersion": "27.2",
				"udid": "real-id", "graftdeck:liveUrl": "https://panel.example/device",
			}
			s := testServer(t, b, Options{})
			w := call(s, http.MethodPost, tc.route, tc.body, "Bearer alpha")
			if w.Code != http.StatusOK {
				t.Fatalf("create status %d: %s", w.Code, w.Body)
			}
			requests := inner.requests()
			if len(requests) != 1 || requests[0].method != http.MethodPost || requests[0].uri != "/session" {
				t.Fatalf("inner requests: %+v", requests)
			}
			assertJSON(t, requests[0].body, tc.golden)
			var result struct {
				Value struct {
					SessionID    string
					Capabilities Capabilities
				}
			}
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			want := maps.Clone(b.extra)
			want["graftdeck:session"] = "outer-1"
			want["platformName"] = b.opens[0]["platformName"]
			want["automationName"] = "XCUITest"
			if strings.HasSuffix(tc.name, "/Android") {
				want["automationName"] = "UiAutomator2"
			}
			if result.Value.SessionID != "outer-1" || !reflect.DeepEqual(result.Value.Capabilities, Capabilities(want)) {
				t.Errorf("unexpected create response: %s", w.Body)
			}
			if requests[0].headers.Get("Authorization") != "" {
				t.Error("gateway credentials reached device server")
			}
		})
	}
}

func TestCapabilityMatching(t *testing.T) {
	inner := startInner(t, nil)
	b := inner.broker()
	b.onOpen = func(_ context.Context, caps Capabilities) error {
		if caps["platformName"] == "iOS" {
			return errors.New("no available iOS device")
		}
		return nil
	}
	s := testServer(t, b, Options{})
	body := `{"capabilities":{"alwaysMatch":{"appium:noReset":true},"firstMatch":[{"platformName":"linux"},{"platformName":"iOS"},{"platformName":"Android","appium:appPackage":"org.fallback"}]}}`
	if id := create(t, s, "/session", body); id != "outer-2" {
		t.Errorf("outer ID = %q", id)
	}
	if len(b.opens) != 2 || b.opens[0]["platformName"] != "iOS" || b.opens[1]["platformName"] != "Android" {
		t.Fatalf("broker attempts: %v", b.opens)
	}
	assertJSON(t, inner.requests()[0].body, `{"capabilities":{"alwaysMatch":{},"firstMatch":[{"noReset":true,"platformName":"Android","appPackage":"org.fallback"}]}}`)
}

func TestInvalidCapabilities(t *testing.T) {
	b := newFakeBroker("")
	s := testServer(t, b, Options{})
	for _, tc := range []struct{ name, body string }{
		{"malformed", `{"capabilities":`},
		{"trailing", iosRequest + `{}`},
		{"missing-platform", `{"capabilities":{"firstMatch":[{}]}}`},
		{"unknown-platform", `{"desiredCapabilities":{"platformName":"Linux"}}`},
		{"numeric-platform", `{"desiredCapabilities":{"platformName":3}}`},
		{"null-capabilities", `{"capabilities":null}`},
		{"null-alwaysMatch", `{"capabilities":{"alwaysMatch":null}}`},
		{"empty-firstMatch", `{"capabilities":{"firstMatch":[]}}`},
		{"invalid-firstMatch-entry", `{"capabilities":{"alwaysMatch":{"platformName":"iOS"},"firstMatch":[{},null]}}`},
		{"duplicate", `{"capabilities":{"alwaysMatch":{"platformName":"iOS"},"firstMatch":[{},{"platformName":"iOS"}]}}`},
		{"invalid-timeout", `{"desiredCapabilities":{"platformName":"iOS","newCommandTimeout":-1}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertError(t, call(s, http.MethodPost, "/session", tc.body, "Bearer alpha"), http.StatusBadRequest, "invalid argument")
		})
	}
	if len(b.opens) != 0 {
		t.Errorf("invalid session requests opened devices: %v", b.opens)
	}
}

func TestProxyAndRecord(t *testing.T) {
	inner := startInner(t, func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case strings.HasSuffix(r.URL.Path, "/element"):
			w.Header().Set("Connection", "X-Inner-Hop")
			w.Header().Set("X-Inner-Hop", "secret")
			w.Header().Set("X-Inner-End", "kept")
			fmt.Fprint(w, `{"sessionId":"inner-1","value":{"element-6066-11e4-a52e-4f735466cecf":"inner-1","sessionId":"inner-1","nested":[{"sessionId":"inner-1"},{"sessionId":"unrelated"}],"text":"inner-1","number":9007199254740993}}`)
		case strings.HasSuffix(r.URL.Path, "/source"):
			fmt.Fprint(w, `{"value":"<node text=\"inner-1\"/>"}`)
		case strings.HasSuffix(r.URL.Path, "/screenshot"):
			fmt.Fprint(w, `{"value":"iVBORw0KGgo="}`)
		case strings.HasSuffix(r.URL.Path, "/unknown"):
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"value":{"error":"unknown command","message":"not implemented","traceback":"device trace"}}`)
		default:
			return false
		}
		return true
	})
	b := inner.broker()
	b.url += "/wda/"
	s := testServer(t, b, Options{})
	id := create(t, s, "/wd/hub/session", iosRequest)
	base := "/wd/hub/session/" + id
	findBody := `{ "using":"accessibility id", "value":"inner-1" }`
	r := httptest.NewRequest(http.MethodPost, base+"/element?some=value", strings.NewReader(findBody))
	r.SetBasicAuth("webdriverio", "alpha")
	r.Header.Set("Connection", "Keep-Alive, X-Client-Hop")
	r.Header.Set("X-Client-Hop", "secret")
	r.Header.Set("X-Client-End", "kept")
	r.Header.Set("Proxy-Authorization", "Bearer private")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 200 || w.Header().Get("X-Inner-Hop") != "" || w.Header().Get("X-Inner-End") != "" {
		t.Fatalf("find response %d, %v: %s", w.Code, w.Header(), w.Body)
	}
	assertJSON(t, w.Body.String(), `{"sessionId":"outer-1","value":{"element-6066-11e4-a52e-4f735466cecf":"inner-1","sessionId":"outer-1","nested":[{"sessionId":"outer-1"},{"sessionId":"unrelated"}],"text":"inner-1","number":9007199254740993}}`)
	find := inner.requests()[1]
	if find.method != http.MethodPost || find.uri != "/wda/session/inner-1/element?some=value" ||
		find.body != findBody || find.headers.Get("X-Client-End") != "" {
		t.Errorf("inner find: %+v", find)
	}
	for _, name := range []string{"Connection", "X-Client-Hop", "Authorization", "Proxy-Authorization"} {
		if find.headers.Get(name) != "" {
			t.Errorf("forwarded %s", name)
		}
	}
	for _, tc := range []struct{ method, path, body, value string }{
		{http.MethodPost, "/element/opaque%20id/click", `{}`, `{"value":null}`},
		{http.MethodGet, "/source", "", `{"value":"<node text=\"inner-1\"/>"}`},
		{http.MethodGet, "/screenshot", "", `{"value":"iVBORw0KGgo="}`},
		{http.MethodPost, "/execute/sync", `{"script":"mobile: vendorExtension","args":[{"url":"example://route"}]}`, `{"value":null}`},
	} {
		w = call(s, tc.method, base+tc.path, tc.body, "Bearer alpha")
		if w.Code != 200 || w.Body.String() != tc.value {
			t.Errorf("%s response %d: %s", tc.path, w.Code, w.Body)
		}
	}
	w = call(s, http.MethodGet, base+"/unknown", "", "Bearer alpha")
	assertError(t, w, 404, "unknown command")
	assertJSON(t, w.Body.String(), `{"value":{"error":"unknown command","message":"not implemented","stacktrace":""}}`)
	requests := inner.requests()
	if len(requests) != 7 {
		t.Fatalf("inner requests: %+v", requests)
	}
	if requests[2].uri != "/wda/session/inner-1/element/opaque%20id/click" ||
		requests[5].body != `{"script":"mobile: vendorExtension","args":[{"url":"example://route"}]}` {
		t.Errorf("wrong click or execute request: %+v %+v", requests[2], requests[5])
	}
	wantPaths := []string{"/element", "/element/opaque id/click", "/source", "/screenshot", "/execute/sync", "/unknown"}
	wantMethods := []string{"POST", "POST", "GET", "GET", "POST", "GET"}
	wantStatus := []int{200, 200, 200, 200, 200, 404}
	if len(b.records) != len(wantPaths) || len(b.checks) != 1+len(wantPaths) {
		t.Fatalf("checks = %v, records = %v", b.checks, b.records)
	}
	for i, got := range b.records {
		if got.caller != "leader" || got.id != id || got.method != wantMethods[i] ||
			got.path != base+wantPaths[i] || got.status != wantStatus[i] || got.took <= 0 {
			t.Errorf("record %d: %+v", i, got)
		}
	}
}

func TestProxyResponseHeaders(t *testing.T) {
	inner := startInner(t, func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(r.URL.Path, "/source") {
			return false
		}
		w.Header().Set("Set-Cookie", "device=value")
		w.Header().Set("Clear-Site-Data", `"cookies"`)
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("X-Content-Type-Options", "device")
		w.Header().Set("Cache-Control", "public")
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, `{"value":"source"}`)
		return true
	})
	s := testServer(t, inner.broker(), Options{})
	id := create(t, s, "/session", iosRequest)
	r := httptest.NewRequest(http.MethodGet, "/session/"+id+"/source", nil)
	r.Header.Set("Authorization", "Bearer alpha")
	w := httptest.NewRecorder()
	w.Header().Set("X-Content-Type-Options", "nosniff")
	s.ServeHTTP(w, r)
	assertJSON(t, w.Body.String(), `{"value":"source"}`)
	want := http.Header{
		"Content-Type":           {"application/json; charset=utf-8"},
		"Cache-Control":          {"no-store"},
		"X-Content-Type-Options": {"nosniff"},
	}
	if w.Code != http.StatusOK || !reflect.DeepEqual(w.Result().Header, want) {
		t.Fatalf("proxy response %d headers = %v, want %v", w.Code, w.Result().Header, want)
	}
}

func TestProxyRequestHeaders(t *testing.T) {
	inner := startInner(t, nil)
	s := testServer(t, inner.broker(), Options{})
	id := create(t, s, "/session", iosRequest)
	r := httptest.NewRequest(http.MethodPost, "/session/"+id+"/element", strings.NewReader(`{}`))
	r.Header.Set("Authorization", "Bearer alpha")
	r.Header.Set("Cookie", "panel=value")
	r.Header.Set("Origin", "https://example.test")
	r.Header.Set("X-Client-Custom", "client")
	r.Header.Set("User-Agent", "client")
	r.Header.Set("Accept-Encoding", "client")
	r.Header.Set("Content-Type", "application/json; charset=utf-8")
	r.Header.Add("Accept", "application/json")
	r.Header.Add("Accept", "text/plain")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("proxy response %d: %s", w.Code, w.Body)
	}
	headers := inner.requests()[1].headers
	for _, name := range []string{"Cookie", "Authorization", "Origin", "X-Client-Custom"} {
		if headers.Get(name) != "" {
			t.Errorf("forwarded %s", name)
		}
	}
	if headers.Get("User-Agent") == "client" || headers.Get("Accept-Encoding") == "client" ||
		headers.Get("Content-Type") != "application/json; charset=utf-8" ||
		!reflect.DeepEqual(headers.Values("Accept"), []string{"application/json", "text/plain"}) {
		t.Errorf("inner headers = %v", headers)
	}
}

func TestAuthorization(t *testing.T) {
	inner := startInner(t, nil)
	b := inner.broker()
	var authorized atomic.Int32
	s := testServer(t, b, Options{Version: "test-build"})
	s.authorize = func(r *http.Request) (Caller, error) {
		authorized.Add(1)
		return testAuthorize(r)
	}
	w := call(s, http.MethodGet, "/status", "", "")
	assertError(t, w, 401, "unknown error")
	if strings.Contains(w.Body.String(), "private credential") {
		t.Error("authorization error exposed credentials")
	}
	assertError(t, call(s, http.MethodPost, "/session", iosRequest, "Bearer wrong"), 401, "unknown error")
	assertError(t, call(s, http.MethodGet, "/outside", "", ""), 401, "unknown error")
	assertError(t, call(s, http.MethodGet, "/outside", "", "Bearer alpha"), 404, "unknown command")
	w = call(s, http.MethodGet, "/wd/hub/status", "", "Bearer alpha")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body)
	}
	assertJSON(t, w.Body.String(), `{"value":{"ready":true,"message":"Graftdeck WebDriver gateway","build":{"version":"test-build"}}}`)
	id := create(t, s, "/session", iosRequest)
	assertError(t, call(s, http.MethodGet, "/session/"+id+"/source", "", ""), 401, "unknown error")
	if got := authorized.Load(); got != 8 {
		t.Errorf("authorize called %d times, want 8", got)
	}
	if len(inner.requests()) != 1 {
		t.Errorf("unauthorized request was proxied: %+v", inner.requests())
	}

	public := testServer(t, b, Options{PublicStatus: true})
	public.authorize = s.authorize
	if w := call(public, http.MethodGet, "/status", "", ""); w.Code != http.StatusOK {
		t.Errorf("public status = %d: %s", w.Code, w.Body)
	}
	assertError(t, call(public, http.MethodPost, "/session", iosRequest, ""), 401, "unknown error")
	if got := authorized.Load(); got != 10 {
		t.Errorf("authorize called %d times with public status, want 10", got)
	}
}

type readFunc func([]byte) (int, error)

func (read readFunc) Read(p []byte) (int, error) { return read(p) }

type deadlineRecorder struct {
	*httptest.ResponseRecorder
	deadline time.Time
}

func (w *deadlineRecorder) SetReadDeadline(deadline time.Time) error {
	w.deadline = deadline
	return nil
}

func TestRequestChecksAfterBody(t *testing.T) {
	for _, tc := range []struct {
		name, method, suffix string
		create, revoke       bool
	}{
		{"revoked create", http.MethodPost, "", true, true},
		{"revoked command", http.MethodPost, "/element", false, true},
		{"revoked delete", http.MethodDelete, "", false, true},
		{"stale command", http.MethodPost, "/element", false, false},
		{"stale delete", http.MethodDelete, "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inner := startInner(t, nil)
			b := inner.broker()
			s := testServer(t, b, Options{})
			path, body, id, wantRequests := "/session", iosRequest, "", 0
			if !tc.create {
				id = create(t, s, path, body)
				path, body, wantRequests = path+"/"+id+tc.suffix, `{}`, 1
			}
			revoked := false
			s.authorize = func(r *http.Request) (Caller, error) {
				if revoked {
					return nil, errors.New("caller revoked")
				}
				return testAuthorize(r)
			}
			w := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
			payload := strings.NewReader(body)
			r := httptest.NewRequest(tc.method, path, readFunc(func(p []byte) (int, error) {
				if !w.deadline.After(time.Now()) {
					t.Error("reading without a deadline")
				}
				if tc.revoke {
					revoked = true
				} else {
					b.mu.Lock()
					delete(b.owners, id)
					b.mu.Unlock()
				}
				return payload.Read(p)
			}))
			r.Header.Set("Authorization", "Bearer alpha")
			s.ServeHTTP(w, r)
			if tc.revoke {
				assertError(t, w.ResponseRecorder, 401, "unknown error")
			} else {
				assertError(t, w.ResponseRecorder, 404, "invalid session id")
			}
			if !w.deadline.IsZero() || len(inner.requests()) != wantRequests || len(b.closes) != 0 || len(b.records) != 0 {
				t.Errorf("deadline=%s, inner requests=%d, closes=%d, records=%d", w.deadline, len(inner.requests()), len(b.closes), len(b.records))
			}
		})
	}
}

func TestNonOwnerGetsInvalidSessionID(t *testing.T) {
	inner := startInner(t, nil)
	b := inner.broker()
	s := testServer(t, b, Options{})
	id := create(t, s, "/session", iosRequest)
	assertError(t, call(s, http.MethodGet, "/session/"+id+"/source", "", "Bearer beta"), 404, "invalid session id")
	assertError(t, call(s, http.MethodDelete, "/session/"+id, "", "Bearer beta"), 404, "invalid session id")
	assertError(t, call(s, http.MethodGet, "/session/missing/source", "", "Bearer alpha"), 404, "invalid session id")
	if !reflect.DeepEqual(b.checks, []checkCall{{"leader", id}, {"other", id}, {"other", id}, {"leader", "missing"}}) {
		t.Errorf("checks = %+v", b.checks)
	}
	if len(inner.requests()) != 1 || len(b.closes) != 0 || len(b.records) != 0 {
		t.Error("unauthorized session commands reached the device or activity log")
	}
}

func TestBiometrics(t *testing.T) {
	inner := startInner(t, nil)
	b := inner.broker()
	s := testServer(t, b, Options{})
	ios := create(t, s, "/session", iosRequest)
	android := create(t, s, "/wd/hub/session", androidRequest)
	for _, tc := range []struct {
		id, route, script, arg, action, kind string
	}{
		{ios, "/execute/sync", "mobile: enrollBiometric", `{"isEnabled":true}`, "enroll", ""},
		{ios, "/execute", "mobile: enrollBiometric", `{"isEnabled":false}`, "unenroll", ""},
		{ios, "/%65xecute/sync", "mobile: sendBiometricMatch", `{"type":"faceId","match":true}`, "match", "face"},
		{ios, "/execute", "mobile: sendBiometricMatch", `{"type":"touchId","match":false}`, "nomatch", "touch"},
		{android, "/execute/sync", "mobile: enrollBiometric", `{"isEnabled":true}`, "enroll", ""},
		{android, "/execute/sync", "mobile: fingerprint", `{"fingerprintId":1}`, "match", "touch"},
		{android, "/execute", "mobile: fingerprint", `{"fingerprintId":2}`, "nomatch", "touch"},
	} {
		path := "/wd/hub/session/" + tc.id + tc.route
		body := fmt.Sprintf(`{"script":%q,"args":[%s]}`, tc.script, tc.arg)
		w := call(s, http.MethodPost, path, body, "Bearer alpha")
		if w.Code != 200 {
			t.Fatalf("%s: status %d, %s", tc.script, w.Code, w.Body)
		}
		assertJSON(t, w.Body.String(), `{"value":null}`)
		want := biometricCall{"leader", tc.id, tc.action, tc.kind}
		if len(b.biometrics) == 0 || b.biometrics[len(b.biometrics)-1] != want {
			t.Errorf("%s: biometric calls %+v, want last call %+v", tc.script, b.biometrics, want)
		}
	}
	assertError(t, call(s, http.MethodPost, "/session/"+ios+"/execute", `{"script":"mobile: sendBiometricMatch","args":[{"type":"wrong","match":true}]}`, "Bearer alpha"), 400, "invalid argument")
	b.bioError = errors.New("sensitive backend detail")
	failed := call(s, http.MethodPost, "/session/"+android+"/execute", `{"script":"mobile: fingerprint","args":[{"fingerprintId":1}]}`, "Bearer alpha")
	assertError(t, failed, 500, "unknown error")
	if strings.Contains(failed.Body.String(), "sensitive backend detail") {
		t.Error("backend error exposed private details")
	}
	// Graftdeck's own refusal says why (Cuttlefish has no fingerprint sensor), as device_sim_biometric does over MCP.
	b.bioError = fmt.Errorf("device tool: %w", backend.ErrUnsupported{Backend: "android", Op: "simulate a fingerprint", Why: "sim_biometric works on the Android Emulator engine only"})
	refused := call(s, http.MethodPost, "/session/"+android+"/execute", `{"script":"mobile: fingerprint","args":[{"fingerprintId":1}]}`, "Bearer alpha")
	assertError(t, refused, 500, "unknown error")
	if !strings.Contains(refused.Body.String(), "device biometric command failed: android backend cannot simulate a fingerprint: sim_biometric works on the Android Emulator engine only") {
		t.Errorf("refusal without its reason: %s", refused.Body)
	}
	if len(inner.requests()) != 2 || len(b.biometrics) != 9 || len(b.records) != 10 {
		t.Errorf("inner requests %d, biometric calls %d, records %d", len(inner.requests()), len(b.biometrics), len(b.records))
	}
}

func TestBodyLimits(t *testing.T) {
	const limit = 512
	inner := startInner(t, func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(r.URL.Path, "/source") {
			return false
		}
		w.Header().Set("Content-Encoding", "gzip")
		zip := gzip.NewWriter(w)
		fmt.Fprintf(zip, `{"value":%q}`, strings.Repeat("x", limit))
		_ = zip.Close()
		return true
	})
	b := inner.broker()
	s := testServer(t, b, Options{MaxBodyBytes: limit})
	large := strings.Repeat("X", limit+1)
	assertError(t, call(s, http.MethodPost, "/session", large, "Bearer alpha"), 400, "invalid argument")
	if len(b.opens) != 0 {
		t.Fatal("oversized creation reached Broker.Open")
	}
	id := create(t, s, "/session", iosRequest)
	for _, tc := range []struct {
		name string
		size int64
	}{{"known", limit + 1}, {"streamed", -1}} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/session/"+id+"/element", strings.NewReader(large))
			r.ContentLength = tc.size
			r.Header.Set("Authorization", "Bearer alpha")
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			assertError(t, w, 400, "invalid argument")
		})
	}
	if len(inner.requests()) != 1 {
		t.Fatal("oversized command reached device")
	}
	atLimit := `{"x":"` + strings.Repeat("x", limit-8) + `"}`
	if len(atLimit) != limit {
		t.Fatalf("bad fixture size: %d", len(atLimit))
	}
	if w := call(s, http.MethodPost, "/session/"+id+"/element", atLimit, "Bearer alpha"); w.Code != 200 {
		t.Fatalf("body at limit: %d %s", w.Code, w.Body)
	}
	assertError(t, call(s, http.MethodGet, "/session/"+id+"/source", "", "Bearer alpha"), 500, "unknown error")
}

func TestReadOnlyRequestsIgnoreBodies(t *testing.T) {
	inner := startInner(t, nil)
	s := testServer(t, inner.broker(), Options{MaxBodyBytes: 512})
	id := create(t, s, "/session", iosRequest)
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/status"},
		{http.MethodGet, "/session/" + id + "/source"},
		{http.MethodHead, "/session/" + id + "/source"},
	} {
		r := httptest.NewRequest(tc.method, tc.path, readFunc(func([]byte) (int, error) {
			t.Errorf("%s %s read the request body", tc.method, tc.path)
			return 0, io.EOF
		}))
		r.Header.Set("Authorization", "Bearer alpha")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if tc.method == http.MethodGet && w.Code != http.StatusOK {
			t.Errorf("%s %s returned %d", tc.method, tc.path, w.Code)
		}
	}
	if requests := inner.requests(); len(requests) != 3 || requests[1].body != "" || requests[2].body != "" {
		t.Fatalf("unexpected requests: %+v", requests)
	}
}

func TestStatusDoesNotWaitForAnIgnoredBody(t *testing.T) {
	gateway := testServer(t, newFakeBroker(""), Options{})
	listener := &pipeListener{accept: make(chan net.Conn), closed: make(chan struct{})}
	server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: gateway}}
	server.Start()
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	conn, err := listener.dial(ctx, "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprint(conn, "GET /status HTTP/1.1\r\nHost: example.test\r\nAuthorization: Bearer alpha\r\nContent-Length: 2\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodGet})
	if err != nil {
		t.Fatalf("status waited for the ignored body: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status with an ignored body = %d", response.StatusCode)
	}
}

func TestFirstMatchLimit(t *testing.T) {
	inner := startInner(t, nil)
	b := inner.broker()
	s := testServer(t, b, Options{})
	request := func(count int) string {
		return `{"capabilities":{"alwaysMatch":{"platformName":"iOS"},"firstMatch":[` + strings.Repeat(`{},`, count-1) + `{}]}}`
	}
	assertError(t, call(s, http.MethodPost, "/session", request(17), "Bearer alpha"), 400, "invalid argument")
	if len(b.opens) != 0 {
		t.Fatal("too many firstMatch candidates reached the broker")
	}
	create(t, s, "/session", request(16))
}

func TestProxyErrorOmitsDeviceTraces(t *testing.T) {
	inner := startInner(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/session" || r.Method == http.MethodDelete {
			return false
		}
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"value":{"error":"invalid argument","message":"choose a valid value","stacktrace":"trace one","traceback":"trace two","data":{"kind":"example"}}}`)
		return true
	})
	s := testServer(t, inner.broker(), Options{})
	id := create(t, s, "/session", iosRequest)
	w := call(s, http.MethodPost, "/session/"+id+"/element", `{}`, "Bearer alpha")
	assertError(t, w, 400, "invalid argument")
	assertJSON(t, w.Body.String(), `{"value":{"error":"invalid argument","message":"choose a valid value","stacktrace":"","data":{"kind":"example"}}}`)
}

func TestProxyRejectsTraversal(t *testing.T) {
	inner := startInner(t, nil)
	b := inner.broker()
	s := testServer(t, b, Options{})
	id := create(t, s, "/session", iosRequest)
	for _, path := range []string{"/../another-id/source", "/%2e%2e/another-id/source", "/x%2f..%2f..%2fother/source",
		"/element/id%252Ename", "/element/id%252fname", "/element/id%255Cname",
		"/element/part%2Fname/text", "/element/part%5cname/text"} {
		assertError(t, call(s, http.MethodGet, "/session/"+id+path, "", "Bearer alpha"), 400, "invalid argument")
	}
	if len(inner.requests()) != 1 {
		t.Error("path traversal reached device")
	}
}

func TestProxyUsesCanonicalCommandPath(t *testing.T) {
	inner := startInner(t, nil)
	s := testServer(t, inner.broker(), Options{})
	id := create(t, s, "/session", iosRequest)
	w := call(s, http.MethodGet, "/session/"+id+"/element//test%20name/text/?one=1", "", "Bearer alpha")
	if got := inner.requests(); w.Code != 200 || len(got) != 2 || got[1].uri != "/session/inner-1/element/test%20name/text/?one=1" {
		t.Fatalf("unexpected canonical proxy request: HTTP %d, %+v", w.Code, got)
	}
}

func TestProxyRegistersCommandUntilDispatchCompletes(t *testing.T) {
	var active atomic.Bool
	inner := startInner(t, func(w http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(r.URL.Path, "/source") {
			if !active.Load() {
				t.Error("the device received a command without an active broker registration")
			}
			fmt.Fprint(w, `{"value":"screen"}`)
			return true
		}
		return false
	})
	b := inner.broker()
	b.onCommand = func(_ context.Context, id string) (func(), error) {
		if !active.CompareAndSwap(false, true) {
			t.Error("the command was admitted twice")
		}
		return func() { active.Store(false) }, nil
	}
	s := testServer(t, b, Options{})
	id := create(t, s, "/session", iosRequest)
	got := call(s, http.MethodGet, "/session/"+id+"/source", "", "Bearer alpha")
	if got.Code != 200 || active.Load() {
		t.Fatalf("dispatch returned HTTP %d with active registration %v", got.Code, active.Load())
	}
}

// While a person has the device, a test's commands that act fail with the reason and the ones that look still work;
// its WebDriver session is the same one once the device is back.
func TestHeldDeviceRefusesOnlyCommandsThatAct(t *testing.T) {
	inner := startInner(t, nil)
	b := inner.broker()
	s := testServer(t, b, Options{})
	id := create(t, s, "/session", iosRequest)
	b.held = "Sam has taken this device over"
	before := len(inner.requests())
	for _, c := range [][2]string{{"POST", "/element/e1/click"}, {"POST", "/actions"}, {"DELETE", "/actions"}, {"POST", "/url"}, {"POST", "/execute/sync"}} {
		w := call(s, c[0], "/session/"+id+c[1], `{}`, "Bearer alpha")
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), `"unknown error"`) || !strings.Contains(w.Body.String(), b.held) {
			t.Fatalf("%s %s on a held device: HTTP %d %s", c[0], c[1], w.Code, w.Body)
		}
	}
	if n := len(inner.requests()) - before; n != 0 {
		t.Fatalf("%d refused commands reached the device", n)
	}
	for _, c := range [][2]string{{"GET", "/source"}, {"GET", "/screenshot"}, {"POST", "/element"}, {"POST", "/element/e1/elements"}} {
		if w := call(s, c[0], "/session/"+id+c[1], `{"using":"id","value":"x"}`, "Bearer alpha"); w.Code != http.StatusOK {
			t.Fatalf("%s %s only looks: HTTP %d %s", c[0], c[1], w.Code, w.Body)
		}
	}
	b.held = ""
	if w := call(s, "POST", "/session/"+id+"/element/e1/click", `{}`, "Bearer alpha"); w.Code != http.StatusOK {
		t.Fatalf("after the hand-back: HTTP %d %s", w.Code, w.Body)
	}
}

func TestRecordCapsCommandPath(t *testing.T) {
	inner := startInner(t, nil)
	b := inner.broker()
	s := testServer(t, b, Options{})
	id := create(t, s, "/session", iosRequest)
	prefix := "/session/" + id + "/" + strings.Repeat("p", 255-len("/session/"+id+"/"))
	path := prefix + "é" + strings.Repeat("x", 300)
	w := call(s, http.MethodGet, path, "", "Bearer alpha")
	if w.Code != http.StatusOK || len(inner.requests()) != 2 || len(b.records) != 1 {
		t.Fatalf("response %d, requests %d, records %d", w.Code, len(inner.requests()), len(b.records))
	}
	if got := b.records[0].path; got != prefix || len(got) > 256 || !utf8.ValidString(got) {
		t.Errorf("recorded invalid or unbounded path of %d bytes", len(got))
	}
}

func TestInnerServerDown(t *testing.T) {
	inner := startInner(t, nil)
	b := inner.broker()
	s := testServer(t, b, Options{})
	id := create(t, s, "/session", iosRequest)
	inner.server.Close()
	assertError(t, call(s, http.MethodGet, "/session/"+id+"/source", "", "Bearer alpha"), 500, "unknown error")
	assertError(t, call(s, http.MethodDelete, "/session/"+id, "", "Bearer alpha"), 500, "unknown error")
	assertError(t, call(s, http.MethodPost, "/session", iosRequest, "Bearer alpha"), 500, "session not created")
	if len(b.closes) != 2 || b.closes[0].Session != id || b.closes[1].Session != "outer-2" {
		t.Errorf("broker cleanup after transport failure: %v", b.closes)
	}
	if len(b.records) != 2 || b.records[0].status != 500 || b.records[1].status != 500 {
		t.Errorf("records after transport failure: %v", b.records)
	}
}
