package panel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/logx"
	"github.com/graftdeck/graftdeck/internal/projects"
	"github.com/graftdeck/graftdeck/internal/store"
	"github.com/graftdeck/graftdeck/internal/webdriver"
)

// The WebDriver gateway (internal/webdriver) makes Graftdeck an Appium server and device farm: a client's new
// session becomes a Graftdeck session on a pool device, with Appium's own on-device server (WebDriverAgent on iOS,
// UiAutomator2 on Android) started on it, and the gateway proxies the client's commands there. This file is its
// Broker: who may do what, and the session work.

// webdriverOpenTimeout bounds opening a device, building or installing the app and starting the automation server.
const webdriverOpenTimeout = 30 * time.Minute

type webdriverBroker struct {
	s     *Server
	mu    sync.Mutex
	stops map[string]func(context.Context) error // session → its automation server's Stop
}

// webdriverHandler serves the gateway at /wd/hub and at the root paths Appium 2 clients use (/session, /status).
func (s *Server) webdriverHandler() http.Handler {
	if s.webdriver == nil {
		s.webdriver = webdriver.New(&webdriverBroker{s: s, stops: map[string]func(context.Context) error{}},
			s.webdriverAuthorize, webdriver.Options{Version: s.Version})
		if s.Manager != nil {
			// a session closed from the panel, by its idle timeout or with its device lost stops its WebDriver session
			// and automation server before the device goes back
			wd := s.webdriver
			s.Manager.OnSessionEnding(func(ctx context.Context, id string) { wd.End(ctx, id) })
		}
	}
	return s.webdriver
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

func (b *webdriverBroker) Open(ctx context.Context, c webdriver.Caller, caps webdriver.Capabilities) (webdriver.Driven, error) {
	p, err := b.principal(c)
	if err != nil {
		return webdriver.Driven{}, err
	}
	who := principalActor(p)
	platform := strings.ToLower(capString(caps, "platformName"))
	if platform != "ios" && platform != "android" {
		return webdriver.Driven{}, errors.New("platformName must be iOS or Android")
	}
	ctx, cancel := context.WithTimeout(ctx, webdriverOpenTimeout)
	defer cancel()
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
		sess, built, err := m.PrepareSource(who, name, target, resolve, src)
		if err != nil {
			return webdriver.Driven{}, err
		}
		if x, err = m.Start(ctx, who, sess.ID); err != nil {
			built.RemoveCheckout()
			_ = m.Down(context.WithoutCancel(ctx), who, sess.ID, "the WebDriver session could not open its device")
			return webdriver.Driven{}, err
		}
		if x.Project != "" {
			if _, err := m.Run(ctx, who, x.ID, capString(caps, "graftdeck:scheme"), nil); err != nil {
				_ = m.Down(context.WithoutCancel(ctx), who, x.ID, "the WebDriver session's app did not build")
				return webdriver.Driven{}, fmt.Errorf("build and install the app: %w", err)
			}
		}
	}
	closeOnFail := func(why string) {
		if !attached {
			_ = m.Down(context.WithoutCancel(ctx), who, x.ID, why)
		}
	}
	be, err := m.Backend(x.Backend)
	if err != nil {
		closeOnFail("no engine")
		return webdriver.Driven{}, err
	}
	auto, ok := be.(backend.AutomationServer)
	if !ok {
		closeOnFail("the engine has no automation server")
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
		closeOnFail("Appium's automation server did not start")
		return webdriver.Driven{}, fmt.Errorf("start the automation server: %w", err)
	}
	if platform == "android" && bundle != "" {
		// UiAutomator2's own session does not start the app (Appium's driver does it with adb): bring it to the front
		if err := m.AppAction(ctx, who, x.ID, "launch", bundle); err != nil {
			_ = a.Stop(context.WithoutCancel(ctx))
			closeOnFail("the app did not launch")
			return webdriver.Driven{}, fmt.Errorf("launch %s: %w", bundle, err)
		}
	}
	b.mu.Lock()
	b.stops[x.ID] = a.Stop
	b.mu.Unlock()
	m.Note(x.ID, who, "WebDriver session started", "event", "webdriver.session", "platform", platform, "attached", attached)
	return webdriver.Driven{Session: x.ID, Platform: platform, Inner: a.BaseURL, Attached: attached, App: bundle,
		Extra: map[string]any{"deviceName": x.Device, "platformVersion": x.Runtime, "udid": x.Endpoints["device"],
			"graftdeck:sessionUrl": strings.TrimRight(b.s.PublicURL, "/") + "/#/devices/" + x.ID}}, nil
}

func (b *webdriverBroker) Close(ctx context.Context, c webdriver.Caller, d webdriver.Driven) error {
	p, err := b.principal(c)
	if err != nil {
		return err
	}
	who := principalActor(p)
	b.mu.Lock()
	stop := b.stops[d.Session]
	delete(b.stops, d.Session)
	b.mu.Unlock()
	var errs []error
	if stop != nil {
		errs = append(errs, stop(ctx))
	}
	b.s.Manager.Note(d.Session, who, "WebDriver session ended", "event", "webdriver.session_end")
	if !d.Attached {
		// Releasing a device can outlast the client's cleanup window (an Android Emulator takes seconds to stop; seen
		// on the Windows test PC, 15 Dec 00:53, DELETE answered 500 after 10 s while the release went on): the release keeps its own
		// deadline (session.timeouts.release) and the Manager logs its outcome; the WebDriver session ends either way.
		done := make(chan error, 1)
		go func() {
			done <- b.s.Manager.Down(context.WithoutCancel(ctx), who, d.Session, "its WebDriver session ended")
		}()
		select {
		case err := <-done:
			errs = append(errs, err)
		case <-ctx.Done():
			logx.For("webdriver").Info("device release continues after the WebDriver session ended", "event", "webdriver.release_async", "session_id", d.Session)
		}
	}
	return errors.Join(errs...)
}

// Check: the caller may drive the session (as the panel's own session actions are checked); someone else's session
// looks like no session.
func (b *webdriverBroker) Check(_ context.Context, c webdriver.Caller, id string) error {
	p, err := b.principal(c)
	if err != nil {
		return err
	}
	x, err := b.s.Manager.Store.Get(id)
	if err != nil || !p.CanSession(b.s.sessionOrg(x.Org), x.Owner, true) || x.State != store.Ready {
		return errors.New("no such session") // a closed or lost session takes no more commands
	}
	return nil
}

func (b *webdriverBroker) Biometric(ctx context.Context, c webdriver.Caller, id, action, kind string) error {
	args := map[string]any{"action": action}
	if kind != "" {
		args["kind"] = kind
	}
	_, err := b.Tool(ctx, c, id, "sim_biometric", args)
	return err
}

func (b *webdriverBroker) Tool(ctx context.Context, c webdriver.Caller, id, name string, args map[string]any) (json.RawMessage, error) {
	p, err := b.principal(c)
	if err != nil {
		return nil, err
	}
	m := b.s.Manager
	who := principalActor(p)
	switch name {
	case "app_launch", "app_terminate", "app_uninstall", "app_state":
		x, err := m.Store.Get(id)
		if err != nil {
			return nil, err
		}
		engine, err := m.Backend(x.Backend)
		if err != nil {
			return nil, err
		}
		// Android exposes these operations through the session app API.
		if engine.Name() == "android" {
			bundle, _ := args["bundle_id"].(string)
			if name == "app_state" {
				return b.androidAppState(ctx, id, bundle)
			}
			return nil, m.AppAction(ctx, who, id, strings.TrimPrefix(name, "app_"), bundle)
		}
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

func (b *webdriverBroker) Record(_ context.Context, c webdriver.Caller, id, method, path string, status int, took time.Duration) {
	p, err := b.principal(c)
	if err != nil {
		return
	}
	b.s.Manager.Note(id, principalActor(p), "WebDriver "+method+" "+path, "event", "webdriver.command",
		"status", status, "duration_ms", took.Milliseconds())
}
