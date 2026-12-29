package panel

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/logx"
	"github.com/graftdeck/graftdeck/internal/mcp"
	"github.com/graftdeck/graftdeck/internal/projects"
	"github.com/graftdeck/graftdeck/internal/session"
	"github.com/graftdeck/graftdeck/internal/store"
	"github.com/graftdeck/graftdeck/internal/webdriver"
)

// The WebDriver gateway (internal/webdriver) makes Graftdeck an Appium server and device farm: a client's new
// session becomes a Graftdeck session on a pool device, with Appium's own on-device server (WebDriverAgent on iOS,
// UiAutomator2 on Android) started on it, and the gateway proxies the client's commands there. This file is its
// Broker: who may do what, and the session work.

type webdriverBroker struct {
	s             *Server
	mu            sync.Mutex
	releases      int
	released      chan struct{}
	releaseErrors []error
}

type webdriverGateway interface {
	mcp.WebDriverGateway
	http.Handler
	Shutdown(context.Context) error
}

// webdriverHandler serves the gateway at /wd/hub and at the root paths Appium 2 clients use (/session, /status).
// WebDriver answers the Appium / WebDriver gateway (made on first use), for the MCP tools that describe and manage it.
func (s *Server) WebDriver() mcp.WebDriverGateway {
	s.webdriverHandler()
	return s.webdriver
}

func (s *Server) webdriverHandler() http.Handler {
	if s.webdriver == nil {
		s.webdriver = webdriver.New(&webdriverBroker{s: s},
			s.webdriverAuthorize, webdriver.Options{Version: s.Version, MaxBodyBytes: 4 << 20, MaxResponseBytes: 64 << 20})
		if s.Manager != nil {
			// a session closed from the panel, by its idle timeout or with its device lost stops its WebDriver session
			// and automation server before the device goes back
			wd := s.webdriver
			s.Manager.OnSessionEnding(func(ctx context.Context, id string) { wd.End(ctx, id) })
		}
	}
	return s.webdriver
}

func (s *Server) withWebDriverCORS(next http.Handler) http.Handler {
	if len(s.WebDriverCORSOrigins) == 0 {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origins := r.Header.Values("Origin")
		if len(origins) != 1 || !slices.Contains(s.WebDriverCORSOrigins, origins[0]) || !webDriverCORSPath(r.URL.EscapedPath()) {
			next.ServeHTTP(w, r)
			return
		}
		h := w.Header()
		h.Set("Access-Control-Allow-Origin", origins[0])
		h.Add("Vary", "Origin")
		if r.Method == http.MethodOptions {
			h.Set("Access-Control-Allow-Methods", "GET, POST, DELETE")
			h.Set("Access-Control-Allow-Headers", "authorization, content-type")
			h.Set("Access-Control-Max-Age", "600")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func webDriverCORSPath(escapedPath string) bool {
	// Let the mux handle noncanonical paths, including redirects outside WebDriver.
	if clean := strings.TrimSuffix(escapedPath, "/"); path.Clean(clean) != clean {
		return false
	}
	route := strings.TrimPrefix(escapedPath, "/wd/hub")
	return route == "/status" || route == "/session" || strings.HasPrefix(route, "/session/")
}

// Shutdown closes the WebDriver gateway's sessions (their automation servers stop and their Graftdeck sessions close,
// attached ones stay open), so that a restart does not leave WebDriverAgent or UiAutomator2 running on a device.
func (s *Server) Shutdown(ctx context.Context) error {
	if s.webdriver == nil {
		return nil
	}
	return s.webdriver.Shutdown(ctx)
}

// webdriverAuthorize lets a WebDriver client in with a token: as a bearer header, or as the password of HTTP Basic
// (WebdriverIO's user/key, http://user:TOKEN@host/wd/hub). Browser cookies are not accepted here.
func (s *Server) webdriverAuthorize(r *http.Request) (webdriver.Caller, error) {
	r = r.Clone(r.Context())
	r.Header.Del("Cookie")
	if _, pass, ok := r.BasicAuth(); ok && !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		r.Header.Set("Authorization", "Bearer "+pass)
	}
	p, _, err := s.resolve(r)
	if err != nil {
		return nil, err
	}
	if p.Kind == "" {
		return nil, errors.New("a token is needed: send Authorization: Bearer <token> (make one on the Agents page)")
	}
	if !p.Can(identity.PermUse) {
		return nil, errors.New("your role (" + roleText(p) + ") may not drive devices")
	}
	return p, nil
}

func principalActor(p identity.Principal) store.Actor {
	return store.Actor{Kind: p.ActorKind(), Name: p.Name(), Org: p.Org, Owner: p.Subject()}
}

func (b *webdriverBroker) principal(c webdriver.Caller) (identity.Principal, error) {
	p, ok := c.(identity.Principal)
	if !ok {
		return identity.Principal{}, errors.New("unknown caller")
	}
	return p, nil
}

func capString(caps webdriver.Capabilities, keys ...string) string {
	for _, k := range keys {
		if v, ok := caps[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// engineFor picks the engine of a platform: the default engine when it serves it, else the first that does.
func (b *webdriverBroker) engineFor(platform string) (string, backend.Backend, error) {
	m := b.s.Manager
	match := func(be backend.Backend) bool { return (be.Name() == "android") == (platform == "android") }
	if be, err := m.Backend(m.Default); err == nil && match(be) {
		return m.Default, be, nil
	}
	for _, name := range m.Names() {
		if be, err := m.Backend(name); err == nil && match(be) {
			return name, be, nil
		}
	}
	return "", nil, fmt.Errorf("no %s engine is enabled on this Graftdeck", platform)
}

func (b *webdriverBroker) Open(ctx context.Context, c webdriver.Caller, caps webdriver.Capabilities, track func(webdriver.Driven) error) (webdriver.Driven, error) {
	p, err := b.principal(c)
	if err != nil {
		return webdriver.Driven{}, err
	}
	who := principalActor(p)
	platform := strings.ToLower(capString(caps, "platformName"))
	if platform != "ios" && platform != "android" {
		return webdriver.Driven{}, errors.New("platformName must be iOS or Android")
	}
	m := b.s.Manager
	var x *store.Session
	attached := false
	if id := capString(caps, "graftdeck:session"); id != "" {
		// drive a session that is already open (someone watches it live, or a test runs on it again)
		if err := b.Check(ctx, c, id); err != nil {
			return webdriver.Driven{}, err
		}
		if x, err = m.Store.Get(id); err != nil {
			return webdriver.Driven{}, err
		}
		// Only a live session of this platform with its device: a closed session's device can belong to another
		// session by now (pool devices keep their IDs).
		if be, err := m.Backend(x.Backend); err != nil || x.Endpoints["device"] == "" ||
			(be.Name() == "android") != (platform == "android") {
			return webdriver.Driven{}, fmt.Errorf("graftdeck:session %s is not an open %s session", id, platform)
		}
		if err := m.StillFree(id, who, "WebDriver session"); err != nil {
			return webdriver.Driven{}, err
		}
		attached = true
	} else {
		name, _, err := b.engineFor(platform)
		if err != nil {
			return webdriver.Driven{}, err
		}
		target := backend.Target{Device: capString(caps, "appium:deviceName", "deviceName"),
			Runtime: capString(caps, "appium:platformVersion", "platformVersion")}
		if target.Device == "" {
			target.Device = m.DeviceDefault(name, b.s.DefaultDev)
		}
		src := projects.Source{Upload: capString(caps, "graftdeck:upload", "appium:app", "app"),
			Project: capString(caps, "graftdeck:project"), Git: capString(caps, "graftdeck:git")}
		if strings.ContainsAny(src.Upload, "/\\:") {
			return webdriver.Driven{}, errors.New("appium:app takes a Graftdeck upload id (send the app with upload_start or the panel first), or use graftdeck:project")
		}
		resolve := func(reserve func() error) (string, *projects.Unpacked, error) {
			return b.s.Uploads.ResolveForSession(ctx, b.s.CheckoutsDir, who.Org, src, b.s.projectPath, reserve)
		}
		sess, built, err := m.PrepareSourceContext(ctx, who, name, target, resolve, src)
		if err != nil {
			return webdriver.Driven{}, err
		}
		if x, err = m.Start(ctx, who, sess.ID); err != nil {
			built.RemoveCheckout()
			_ = m.Down(context.WithoutCancel(ctx), who, sess.ID, "the WebDriver session could not open its device")
			return webdriver.Driven{}, err
		}
	}
	// Teardown runs after Open returns, even when opening fails after track.
	var stop func(context.Context) error
	driven := webdriver.Driven{Session: x.ID, Platform: platform, Attached: attached, Stop: func(ctx context.Context) error {
		if stop != nil {
			return stop(ctx)
		}
		return nil
	}}
	if err := track(driven); err != nil {
		if !attached {
			_ = m.Down(context.WithoutCancel(ctx), who, x.ID, "the WebDriver session could not be tracked")
		}
		return webdriver.Driven{}, err
	}
	if err := b.Check(ctx, c, x.ID); err != nil {
		return webdriver.Driven{}, err
	}
	if !attached && x.Project != "" {
		if _, err := m.Run(ctx, who, x.ID, capString(caps, "graftdeck:scheme"), nil); err != nil {
			return webdriver.Driven{}, fmt.Errorf("build and install the app: %w", err)
		}
	}
	be, err := m.Backend(x.Backend)
	if err != nil {
		return webdriver.Driven{}, err
	}
	auto, ok := be.(backend.AutomationServer)
	if !ok {
		return webdriver.Driven{}, fmt.Errorf("the %s engine cannot run Appium's automation server", be.Name())
	}
	bundle := capString(caps, "appium:bundleId", "bundleId", "appium:appPackage", "appPackage")
	if bundle == "" {
		if x2, err := m.Store.Get(x.ID); err == nil {
			if v, ok := x2.Stats["app"].(string); ok {
				bundle = v
			}
		}
	}
	// The lease session scopes every device step to this session's lease: a device that went back to the pool
	// meanwhile is refused, not driven for whoever holds it now.
	a, err := auto.StartAutomation(backend.WithLeaseSession(ctx, x.ID), backend.Device{ID: x.Endpoints["device"]},
		backend.AutomationOptions{BundleID: bundle})
	if err != nil {
		return webdriver.Driven{}, fmt.Errorf("start the automation server: %w", err)
	}
	stop = a.Stop
	if platform == "android" && bundle != "" {
		// UiAutomator2's own session does not start the app (Appium's driver does it with adb): bring it to the front
		if err := m.AppAction(ctx, who, x.ID, "launch", bundle); err != nil {
			return webdriver.Driven{}, fmt.Errorf("launch %s: %w", bundle, err)
		}
	}
	m.Note(x.ID, who, "WebDriver session started", "event", "webdriver.session", "platform", platform, "attached", attached)
	driven.Inner, driven.App = a.BaseURL, bundle
	driven.Extra = map[string]any{"deviceName": x.Device, "platformVersion": x.Runtime, "udid": x.Endpoints["device"],
		"graftdeck:sessionUrl": strings.TrimRight(b.s.PublicURL, "/") + "/#/devices/" + x.ID}
	return driven, nil
}

func (b *webdriverBroker) Close(ctx context.Context, c webdriver.Caller, d webdriver.Driven) error {
	p, err := b.principal(c)
	if err != nil {
		return err
	}
	who := principalActor(p)
	var errs []error
	if d.Stop != nil {
		errs = append(errs, d.Stop(ctx))
	}
	b.s.Manager.Note(d.Session, who, "WebDriver session ended", "event", "webdriver.session_end")
	if !d.Attached {
		// Releasing a device can outlast the client's cleanup window (an Android Emulator takes seconds to stop; seen
		// on the Windows test PC, 15 Dec 00:53, DELETE answered 500 after 10 s while the release went on): the release keeps its own
		// deadline (session.timeouts.release) and the Manager logs its outcome; the WebDriver session ends either way.
		done := make(chan error)
		wait, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		b.mu.Lock()
		if b.releases == 0 {
			b.released = make(chan struct{})
		}
		b.releases++
		b.mu.Unlock()
		go func() {
			err := b.s.Manager.Down(context.WithoutCancel(ctx), who, d.Session, "its WebDriver session ended")
			if held := (session.ErrHeld{}); errors.As(err, &held) {
				// a person has the device: it stays theirs, and session.idle_timeout closes it later
				logx.For("webdriver").Info("device kept for the person who took it over", "event", "webdriver.release_held", "session_id", d.Session)
				err = nil
			}
			select {
			case done <- err:
				err = nil // Close received the outcome.
			case <-wait.Done():
			}
			b.mu.Lock()
			defer b.mu.Unlock()
			if err != nil {
				b.releaseErrors = append(b.releaseErrors, fmt.Errorf("release WebDriver session %s: %w", d.Session, err))
			}
			b.releases--
			if b.releases == 0 {
				close(b.released)
			}
		}()
		select {
		case err := <-done:
			errs = append(errs, err)
		case <-wait.Done():
			logx.For("webdriver").Info("device release continues after the WebDriver session ended", "event", "webdriver.release_async", "session_id", d.Session)
		}
	}
	return errors.Join(errs...)
}

// Wait waits for device releases after the gateway has drained its broker calls.
func (b *webdriverBroker) Wait(ctx context.Context) error {
	b.mu.Lock()
	done, pending := b.released, b.releases != 0
	b.mu.Unlock()
	var waitErr error
	if pending {
		select {
		case <-done:
		case <-ctx.Done():
			waitErr = ctx.Err()
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return errors.Join(errors.Join(b.releaseErrors...), waitErr)
}

// Check: the caller may drive the session (as the panel's own session actions are checked); someone else's session
// looks like no session.
func (b *webdriverBroker) Check(_ context.Context, c webdriver.Caller, id string) error {
	p, err := b.principal(c)
	if err != nil {
		return err
	}
	x, err := b.s.Manager.Store.Get(id)
	if err != nil || x.State != store.Ready {
		return webdriver.ErrSessionNotReady
	}
	if !p.CanSession(b.s.sessionOrg(x.Org), x.Owner, true) {
		return errors.New("no such session")
	}
	return nil
}

func (b *webdriverBroker) Biometric(ctx context.Context, c webdriver.Caller, id, action, kind string) error {
	args := map[string]any{"action": action}
	if kind != "" {
		args["kind"] = kind
	}
	raw, err := b.Tool(ctx, c, id, "sim_biometric", args)
	if err != nil {
		return err
	}
	// The engine can answer with a tool error (isError) rather than a failed call: that is a failed command too.
	var res struct {
		IsError bool `json:"isError"`
		Content []struct {
			Type, Text string
		} `json:"content"`
	}
	if json.Unmarshal(raw, &res) == nil && res.IsError {
		var why []string
		for _, c := range res.Content {
			if c.Type == "text" && strings.TrimSpace(c.Text) != "" {
				why = append(why, strings.TrimSpace(c.Text))
			}
		}
		return fmt.Errorf("sim_biometric %s: %s", action, cmp.Or(strings.Join(why, "; "), "the device answered an error"))
	}
	return nil
}

func (b *webdriverBroker) Tool(ctx context.Context, c webdriver.Caller, id, name string, args map[string]any) (json.RawMessage, error) {
	p, err := b.principal(c)
	if err != nil {
		return nil, err
	}
	m := b.s.Manager
	who := principalActor(p)
	switch name {
	case "app_launch", "app_terminate", "app_uninstall", "app_state", "app_clear_data":
		x, err := m.Store.Get(id)
		if err != nil {
			return nil, err
		}
		engine, err := m.Backend(x.Backend)
		if err != nil {
			return nil, err
		}
		android := engine.Name() == "android"
		bundle, _ := args["bundle_id"].(string)
		bundle = strings.TrimSpace(bundle)
		if android {
			if !projects.ValidAndroidPackage(bundle) {
				return nil, errors.New("invalid Android package name")
			}
		} else if err := backend.ValidateBundleID(bundle); err != nil {
			return nil, err
		}
		// Android exposes most app operations through the session app API.
		if android && name != "app_clear_data" {
			if name == "app_state" {
				return b.androidAppState(ctx, id, bundle)
			}
			return nil, m.AppAction(ctx, who, id, strings.TrimPrefix(name, "app_"), bundle)
		}
		args = maps.Clone(args)
		args["bundle_id"] = bundle
	case "sim_biometric", "open_url", "press", "sim_orientation", "sim_location", "nfc_tag", "nfc_apdu":
	default:
		return nil, webdriver.ErrToolUnsupported
	}
	return m.CallDeviceTool(ctx, who, id, name, args)
}

func (b *webdriverBroker) androidAppState(ctx context.Context, id, bundle string) (json.RawMessage, error) {
	m := b.s.Manager
	apps, err := m.Apps(ctx, id)
	if err != nil {
		return nil, err
	}
	app := map[string]any{"installed": false, "state": 0}
	for _, candidate := range apps {
		if candidate.BundleID != bundle {
			continue
		}
		app = map[string]any{"installed": true}
		foreground, err := m.ForegroundApp(ctx, id)
		if err != nil {
			return nil, err
		}
		if foreground.ID == bundle {
			app["state"] = 4
		}
		break
	}
	return json.Marshal(map[string]any{"structuredContent": map[string]any{"apps": []any{app}}})
}

func (b *webdriverBroker) BeginCommand(ctx context.Context, c webdriver.Caller, id string, reads bool) (func(), error) {
	p, err := b.principal(c)
	if err != nil {
		return nil, err
	}
	finish, err := b.s.Manager.BeginWebDriverCommand(ctx, principalActor(p), id, reads)
	if held := (session.ErrHeld{}); errors.As(err, &held) {
		return nil, webdriver.ErrDeviceHeld{Why: held.Error()}
	}
	return finish, err
}

func (b *webdriverBroker) Record(ctx context.Context, c webdriver.Caller, id, method, path string, status int, took time.Duration) {
	p, err := b.principal(c)
	if err != nil {
		return
	}
	b.s.Manager.NoteActivity(ctx, id, principalActor(p), "WebDriver "+method+" "+path, "event", "webdriver.command",
		"status", status, "duration_ms", took.Milliseconds())
}
