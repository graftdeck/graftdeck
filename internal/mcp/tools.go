package mcp

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/graftdeck/graftdeck/internal/audit"
	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/hoststat"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/logx"
	"github.com/graftdeck/graftdeck/internal/projects"
	"github.com/graftdeck/graftdeck/internal/relay"
	"github.com/graftdeck/graftdeck/internal/session"
	"github.com/graftdeck/graftdeck/internal/store"
	"github.com/graftdeck/graftdeck/internal/vault"
)

// Deps is what the tools act on. Everything comes from the running Graftdeck (serve) or the CLI's config.
// hostedFrameQuality is the JPEG quality of hosted_screen's picture: readable text at a size an agent can take.
const hostedFrameQuality = 70

// uploadChunkBytes is the largest PUT an upload takes (the panel's maxChunk); sessionLogBytes bounds session_log.
const uploadChunkBytes = 64 << 20
const sessionLogBytes = 60000

type Deps struct {
	Manager         *session.Manager
	ConfigFile      string
	LogsDir         string
	XcodesDir       string
	CacheDir        string
	ProjectsDir     string
	DefaultDevice   string
	DevicePublicURL string // the relay, for live links ("" = none)
	// DeviceViewerPath: where the relay serves Graftdeck's own device viewer ("" = links open the device server's page)
	DeviceViewerPath string
	PanelURL         string
	Host             *hoststat.Reader
	Restart          func() error // nil in the stdio server (it is not the long-running Graftdeck)
	AllowExec        bool
	Uploads          *projects.Store // apps and projects sent by agents (upload_start); nil: no uploads
	CheckoutsDir     string          // where git repositories are fetched ("" : no git)
	Audit            *audit.Log
	Secrets          *vault.Vault // organizations' secrets for device_type_secret (nil: no secret tools)
	// WebDriver answers the panel's Appium / WebDriver gateway (nil in the stdio server, which has none);
	// AutomationVersions names the pinned on-device servers' versions ("ios", "android").
	WebDriver          func() WebDriverGateway
	AutomationVersions map[string]string
}

// Instructions tell an agent how to use Graftdeck in a few lines (sent at initialize).
const Instructions = `Graftdeck gives you iOS and Android app sessions on the enabled engines.
Typical loop: session_open (backend, device, project folder) -> session_wait until ready -> session_run (sync, build,
install, launch; on failure: the build log's first error lines, then its tail; session_log reads any log) -> look with device_snapshot (elements with refs, cheap) or
session_screenshot (pixels) -> act with device_tap / device_type / device_swipe ... (every device_* tool acts on your
session's own device; pass "session") -> read the app's log with session_app_log -> edit code -> session_run again ->
session_close when done (a session holds a simulator and memory until closed).
A person can watch and use the same device: session_live_link gives a link for a browser. Every call you make is in
the session's timeline (session_timeline). Read-only tools change nothing. Admin tools (devices outside sessions,
configuration, restart) manage the installation itself. Use engine_list, engine_settings_get and xcodes_list to
inspect an installation. Tools that start installation jobs return an ID; job_get reads their state and log tail.
Testing: session_test runs XCTest, Android instrumentation or Maestro; Graftdeck is also an Appium server and
device farm: webdriver_info says how to connect and what it serves, session_inspect gives verified locators
(on Android select by locator, since refs change with every snapshot), session_locate checks one, device_sim_biometric enrolls and matches Face ID / fingerprints, session_export_test
turns a session into a replay script, Maestro flow or Appium test; webdriver_sessions / webdriver_end manage runs.
NFC (Android): device_nfc_tag presents an NDEF tag (status shows reads and decoded writes) and device_nfc_apdu sends APDUs
to the app's HostApduService; Cuttlefish (Android 15+) has both over its virtual NFC radio, the Emulator delivers tags as
intents (tag I/O needs the graftdeck-nfc library in the app); not on iPhones yet.`

func sessionArg() map[string]any {
	return P("string", "the session id (from session_open or sessions_list)")
}

// Register adds Graftdeck's own tools; device tools are added through s.Dynamic.
func Register(s *Server, d Deps) {
	m := d.Manager
	who := func(c Caller) store.Actor {
		return store.Actor{Kind: "agent", Name: c.Name(), Org: c.sessionOrg(c.P.Org), Owner: c.P.Subject()}
	}
	effective := config.Default()
	cfgLoaded := false
	stateAudit := d.Audit
	if d.ConfigFile != "" {
		if cfg, _, err := config.Load(d.ConfigFile); err == nil {
			effective, cfgLoaded = cfg, true
			if stateAudit == nil {
				stateAudit = &audit.Log{Path: filepath.Join(cfg.Paths.Home, "audit.jsonl")}
			}
		} else if stateAudit == nil {
			logx.For("mcp").Warn("saved state audit path unavailable", "event", "audit.config", "err", err.Error())
		}
	}
	registerLocalAdmin(s, d, effective, cfgLoaded, stateAudit)
	auditState := func(c Caller, action, id string) {
		if err := stateAudit.Add(audit.Entry{Org: who(c).Org, Actor: c.P.Subject(), Name: c.Name(), Action: action, Target: id}); err != nil {
			logx.For("mcp").Warn("audit entry not written", "event", "audit.write", "action", action, "err", err.Error())
		}
	}
	// own reads the "session" argument and checks the caller may see it (control=false) or drive it: its own
	// sessions, or every session of its organization for an admin.
	own := func(c Caller, a map[string]any, control bool) (string, error) {
		id, err := Need(a, "session")
		if err != nil {
			return "", err
		}
		x, err := m.Store.Get(id)
		if err != nil {
			return "", err
		}
		if !c.Sees(x.Org, x.Owner) { // another organization's session: the same answer as for an id that does not exist
			return "", fmt.Errorf("no session %q", id)
		}
		if control && !c.Drives(x.Org, x.Owner) {
			return "", fmt.Errorf("session %s is not yours to drive (opened by %s:%s)", id, x.Actor.Kind, x.Actor.Name)
		}
		return id, nil
	}
	// fileURL is where the caller's token can GET one of a session's files (logs, screenshots, recordings).
	fileURL := func(c Caller, id, kind, name string) string {
		return cmp.Or(c.PanelURL, d.PanelURL) + "/api/sessions/" + url.PathEscape(id) + "/files/" + kind + "/" + url.PathEscape(name)
	}
	visible := func(c Caller, l []*store.Session) []*store.Session {
		out := []*store.Session{}
		for _, x := range l {
			if c.Sees(x.Org, x.Owner) {
				out = append(out, x)
			}
		}
		return out
	}

	s.Add(Tool{Name: "status", ReadOnly: true, Description: "graftdeck at a glance: enabled backends (default first) and what each can do, live sessions, the host's CPU, memory and disk.",
		Schema: Object(map[string]any{}),
		Run: func(ctx context.Context, c Caller, a map[string]any) ([]Content, error) {
			var bs []map[string]any
			for _, n := range m.Names() {
				b, _ := m.Backend(n)
				bs = append(bs, map[string]any{"name": n, "default": n == m.Default, "can": capList(b)})
			}
			live, _ := m.Store.List(true)
			live = visible(c, live)
			out := map[string]any{"backends": bs, "live_sessions": brief(live), "you": map[string]any{"name": c.Name(), "org": c.P.Org,
				"role": c.P.Role, "instance_admin": c.P.InstanceAdmin}}
			if d.Host != nil {
				out["host"] = d.Host.Read()
			}
			if base := cmp.Or(c.PanelURL, d.PanelURL); base != "" {
				out["panel"] = base
			}
			return []Content{JSON(out)}, nil
		}})

	var checksMu sync.Mutex
	type check struct {
		done   chan struct{}
		result []Content
	}
	var pending *check
	var unchecked []map[string]any
	for _, name := range m.Names() {
		unchecked = append(unchecked, map[string]any{"name": name, "default": name == m.Default, "checked": false})
	}
	last := []Content{JSON(unchecked)}
	s.Add(Tool{Name: "backends", ReadOnly: true, Description: "Last known backend health and toolchain. Installation admins can request a fresh check.",
		Schema: Object(map[string]any{"fresh": P("boolean", "check every backend now (installation admin only)")}),
		Run: func(ctx context.Context, c Caller, a map[string]any) ([]Content, error) {
			checksMu.Lock()
			if !Bool(a, "fresh") || !s.AllowAdmin || !c.P.Can(identity.PermInstance) {
				result := last
				checksMu.Unlock()
				return result, nil
			}
			if p := pending; p != nil {
				checksMu.Unlock()
				select {
				case <-p.done:
					return p.result, nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			p := &check{done: make(chan struct{})}
			pending = p
			checksMu.Unlock()
			var out []map[string]any
			for _, n := range m.Names() {
				b, _ := m.Backend(n)
				hctx, cancel := context.WithTimeout(ctx, 90*time.Second)
				e := map[string]any{"name": n, "default": n == m.Default, "checked": true}
				h, err := b.Health(hctx)
				e["health"] = h
				if err != nil {
					e["health_error"] = err.Error()
				}
				if tc, ok := b.(backend.Toolchain); ok {
					if ti, err := tc.Toolchain(hctx); err == nil {
						e["toolchain"] = ti
					} else {
						e["toolchain_error"] = err.Error()
					}
				}
				cancel()
				out = append(out, e)
			}
			checksMu.Lock()
			p.result = []Content{JSON(out)}
			last = p.result
			pending = nil
			close(p.done)
			checksMu.Unlock()
			return p.result, nil
		}})

	s.Add(Tool{Name: "sessions_list", ReadOnly: true, Description: "Sessions, newest first: id, state (preparing, ready, lost, closing, closed, failed), backend, device, who opened it.",
		Schema: Object(map[string]any{"live": P("boolean", "only sessions that still hold a device (default true)")}),
		Run: func(ctx context.Context, c Caller, a map[string]any) ([]Content, error) {
			liveOnly := true
			if v, ok := a["live"].(bool); ok {
				liveOnly = v
			}
			l, err := m.Store.List(liveOnly)
			if err != nil {
				return nil, err
			}
			return []Content{JSON(brief(visible(c, l)))}, nil
		}})

	s.Add(Tool{Name: "session_open", Description: "Open a fresh simulator or restore a saved device state from your organization. Optionally attach an upload (upload_start), git repository, or server project. Returns a session id while the device boots in the background. Call session_wait.",
		Schema: Object(map[string]any{
			"backend": P("string", "backend name (status lists them); default: the default backend"),
			"device":  P("string", "device model, e.g. \"iPhone 17 Pro\" (devices_models lists them); default: "+d.DefaultDevice),
			"runtime": P("string", "runtime build or version (defaults to the saved state's runtime when using state)"),
			"state":   P("string", "saved device state id from states_list (x86sim)"),
			"pool":    P("boolean", "false: a device of the session's own instead of a ready one from the pool (needed to save a state from it; it boots cold); default true"),
			"upload":  P("string", "an upload id from upload_start, once its file is sent: a project as .zip/.tar.gz, or a built .app (zipped), .ipa or .apk"),
			"git":     P("string", "an https git repository to fetch (shallow)"),
			"git_ref": P("string", "branch or tag of git"),
			"project": P("string", "a project folder on the server: a name under the projects folder ("+d.ProjectsDir+"); an absolute path only for an instance admin"),
			"run":     P("boolean", "build (or, for a built app, install) and run it as soon as the device is up"),
			"wait_s":  map[string]any{"type": "integer", "minimum": 0, "maximum": 3600, "description": "cap the wait for room in seconds; 0 fails immediately, default session.room_wait"},
		}),
		Run: func(ctx context.Context, c Caller, a map[string]any) ([]Content, error) {
			// Only an instance admin (including explicitly elevated stdio) may name any folder.
			serverPath := func(p string) (string, error) { return projectPath(d.ProjectsDir, p, !c.P.InstanceAdmin) }
			src := projects.Source{Project: Str(a, "project"), Upload: Str(a, "upload"), Git: Str(a, "git"), GitRef: Str(a, "git_ref")}
			engine, id := Str(a, "backend"), Str(a, "state")
			target := backend.Target{Device: Str(a, "device"), Runtime: Str(a, "runtime")}
			if value, present := a["wait_s"]; present {
				seconds := Int(a, "wait_s", -1)
				if seconds < 0 || seconds > 3600 || (value != seconds && value != float64(seconds)) {
					return nil, errors.New("wait_s must be an integer between 0 and 3600")
				}
				wait := time.Duration(seconds) * time.Second
				target.RoomWait = &wait
			}
			if v, ok := a["pool"].(bool); ok && !v {
				target.NoPool = true
			}
			resolve := func(reserve func() error) (string, *projects.Unpacked, error) {
				return d.Uploads.ResolveForSession(ctx, d.CheckoutsDir, c.sessionOrg(c.P.Org), src, serverPath, reserve)
			}
			if id == "" && target.Device != "" {
				if err := knownModel(ctx, m, engine, target.Device); err != nil {
					return nil, err
				}
			}
			var sess *store.Session
			var built *projects.Unpacked
			var err error
			if id != "" {
				sess, built, err = m.PrepareSavedSource(who(c), engine, target, id, resolve, src)
			} else {
				if target.Device == "" {
					target.Device = m.DeviceDefault(engine, d.DefaultDevice)
				}
				sess, built, err = m.PrepareSource(who(c), engine, target, resolve, src)
			}
			if err != nil {
				return nil, err
			}
			if err := ctx.Err(); err != nil {
				built.RemoveCheckout()
				_ = m.Down(context.WithoutCancel(ctx), who(c), sess.ID, "open caller disconnected")
				return nil, err
			}
			run := Bool(a, "run")
			bctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
			openCtx, stop := c.openContext(bctx)
			go func() {
				defer cancel()
				_, err := m.Start(openCtx, who(c), sess.ID)
				stop()
				if err != nil {
					built.RemoveCheckout()
					return
				}
				if run && sess.Project != "" {
					_, _ = m.Run(bctx, who(c), sess.ID, "", nil)
				}
			}()
			return []Content{JSON(map[string]any{"session": sess.ID, "state": sess.State, "backend": sess.Backend, "device": sess.Device,
				"next": "session_wait with this session"})}, nil
		}})

	s.Add(Tool{Name: "states_list", ReadOnly: true, Description: "List saved device states in your organization.",
		Schema: Object(map[string]any{}),
		Run: func(ctx context.Context, c Caller, a map[string]any) ([]Content, error) {
			states, err := m.ListSavedStates(who(c).Org)
			if err != nil {
				return nil, err
			}
			return []Content{JSON(states)}, nil
		}})
	s.Add(Tool{Name: "state_save", Description: "Save a ready x86sim device for your organization. Clears its clipboard, stops it to copy its apps and data, then restarts it. This can take several minutes.",
		Schema: Object(map[string]any{"session": sessionArg(), "title": P("string", "name shown to your organization")}, "session", "title"),
		Run: func(ctx context.Context, c Caller, a map[string]any) ([]Content, error) {
			id, err := own(c, a, true)
			if err != nil {
				return nil, err
			}
			title, err := Need(a, "title")
			if err != nil {
				return nil, err
			}
			state, err := m.SaveState(ctx, who(c), id, title, c.sessionOrg(""))
			if state.ID != "" {
				auditState(c, "state.save", state.ID)
			}
			if err != nil {
				if state.ID != "" {
					err = fmt.Errorf("saved state %s: %w", state.ID, err)
				}
				return nil, err
			}
			return []Content{JSON(state)}, nil
		}})
	s.Add(Tool{Name: "state_delete", Destructive: true, Description: "Delete a saved device state from your organization's catalog. Existing devices restored from it keep running.",
		Schema: Object(map[string]any{"state": P("string", "id from states_list")}, "state"),
		Run: func(ctx context.Context, c Caller, a map[string]any) ([]Content, error) {
			id, err := Need(a, "state")
			if err != nil {
				return nil, err
			}
			if err := m.DeleteState(ctx, who(c).Org, id); err != nil {
				return nil, err
			}
			auditState(c, "state.delete", id)
			return []Content{JSON(map[string]bool{"ok": true})}, nil
		}})

	if d.Uploads != nil {
		s.Add(Tool{Name: "upload_start", Description: "Start sending your app to Graftdeck: returns an upload id and the address to PUT the file to (chunks of at most 64 MB, each with the header Upload-Offset: <bytes already sent> and your Authorization header; a GET tells where to resume). Then pass the upload id to session_open.",
			Schema: Object(map[string]any{"name": P("string", "file name: MyApp.zip, MyApp.tar.gz, MyApp.ipa, MyApp.app.zip or MyApp.apk"), "size": P("integer", "file size in bytes")}, "name", "size"),
			Run: func(ctx context.Context, c Caller, a map[string]any) ([]Content, error) {
				u, err := d.Uploads.Start(c.sessionOrg(c.P.Org), c.P.Subject(), Str(a, "name"), int64(Int(a, "size", 0)))
				if err != nil {
					return nil, err
				}
				addr := cmp.Or(c.PanelURL, d.PanelURL) + "/api/uploads/" + u.ID
				return []Content{JSON(map[string]any{"upload": u.ID, "url": addr, "max_chunk_bytes": uploadChunkBytes,
					"example": uploadExample(u.Name, addr, u.Size, uploadChunkBytes)})}, nil
			}})
	}

	s.Add(Tool{Name: "session_wait", ReadOnly: true, Description: "Wait for a session and return its state and any failure reason. The timeout can return preparing. Repeat session_wait while the state is preparing and call session_run only after the state is ready. The optional preparing object shows a capacity queue or iOS engine progress.",
		Schema: Object(map[string]any{"session": sessionArg(), "timeout_s": P("integer", "longest wait in seconds (default 120, at most 900)")}, "session"),
		Run: func(ctx context.Context, c Caller, a map[string]any) ([]Content, error) {
			id, err := own(c, a, false)
			if err != nil {
				return nil, err
			}
			limit := time.Duration(clamp(Int(a, "timeout_s", 120), 1, 900)) * time.Second
			end := time.Now().Add(limit)
			for {
				x, err := m.Store.Get(id)
				if err != nil {
					return nil, err
				}
				if x.State != store.Preparing && x.State != store.Closing || time.Now().After(end) {
					result := map[string]any{"session": id, "state": x.State, "reason": x.Reason, "device": x.Endpoints["device"]}
					if p := m.SessionPreparing(ctx, x); p != nil {
						result["preparing"] = p
					}
					return []Content{JSON(result)}, nil
				}
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(min(2*time.Second, time.Until(end))):
				}
			}
		}})

	s.Add(Tool{Name: "session_get", ReadOnly: true, Description: "A session's record, its files (build and test logs, screenshots, recordings: paths on the server, and in urls the addresses your token can GET) and its last 30 timeline entries. The optional preparing object shows iOS engine progress that can slow a device.",
		Schema: Object(map[string]any{"session": sessionArg()}, "session"),
		Run: func(ctx context.Context, c Caller, a map[string]any) ([]Content, error) {
			id, err := own(c, a, false)
			if err != nil {
				return nil, err
			}
			x, err := m.Store.Get(id)
			if err != nil {
				return nil, err
			}
			tl, _ := m.Timeline(ctx, id)
			if len(tl) > 30 {
				tl = tl[len(tl)-30:]
			}
			files, urls := map[string][]string{}, map[string][]string{}
			for _, k := range []string{"logs", "screenshots", "recordings"} {
				ents, _ := os.ReadDir(filepath.Join(m.Store.Dir(id), k))
				for _, e := range ents {
					files[k] = append(files[k], filepath.Join(m.Store.Dir(id), k, e.Name()))
					urls[k] = append(urls[k], fileURL(c, id, k, e.Name()))
				}
			}
			result := map[string]any{"session": x, "files": files, "urls": urls, "timeline": tl}
			if p := m.SessionPreparing(ctx, x); p != nil {
				result["preparing"] = p
			}
			return []Content{JSON(result)}, nil
		}})

	s.Add(Tool{Name: "session_run", Description: "Copy the session's project again, build it for the simulator, install and launch it (as Xcode's Run). With upload, the session first takes that upload's code (send changed code with upload_start): the same device and an incremental build, no new session. On a build failure the answer starts with the build log's first error lines, then the end of the build log; session_log reads the whole log. Blocks until the app runs (or fails).",
		Schema: Object(map[string]any{"session": sessionArg(), "scheme": P("string", "scheme (default: the project folder's name)"),
			"upload": P("string", "an upload id from upload_start with new code for this session (a project or a built app, as session_open takes one)")}, "session"),
		Run: func(ctx context.Context, c Caller, a map[string]any) ([]Content, error) {
			id, err := own(c, a, true)
			if err != nil {
				return nil, err
			}
			src := projects.Source{Upload: Str(a, "upload")}
			var resolve func(func() error) (string, *projects.Unpacked, error)
			if src.Upload != "" {
				x, err := m.Store.Get(id)
				if err != nil {
					return nil, err
				}
				// the upload must be the session's organization's, as for session_open
				resolve = func(reserve func() error) (string, *projects.Unpacked, error) {
					return d.Uploads.ResolveForSession(ctx, d.CheckoutsDir, x.Org, src, nil, reserve)
				}
			}
			log := logx.Tail{Limit: s.BuildTailBytes}
			res, err := m.RunSource(ctx, who(c), id, Str(a, "scheme"), resolve, src, &log)
			if err != nil {
				// The end of an Xcode log lists the commands that failed, not why: err starts with the build log's
				// first error lines (session.Run), the log's end comes last.
				var b strings.Builder
				b.WriteString(err.Error())
				if res.Log != "" {
					fmt.Fprintf(&b, "\nbuild log: %s (session_log reads it; GET %s)", res.Log, fileURL(c, id, "logs", res.Log))
				}
				fmt.Fprintf(&b, "\n--- end of the build log ---\n%s", log.String())
				return nil, errors.New(b.String())
			}
			return []Content{JSON(map[string]any{"running": res.BundleID, "app": res.App, "build_ms": res.Duration.Milliseconds(),
				"incremental": res.Incremental, "install_skipped": res.InstallSkipped, "log": res.Log})}, nil
		}})

	s.Add(Tool{Name: "session_test", Description: "Run the project's tests on this session's device. Returns counts, failures and saved artifacts; a run that gave no verdict has error and, in errors, the test log's first error lines (session_log reads the whole log). A run that stopped early (this call was closed, the deadline passed, the engine died) keeps the tests that had finished, read from its log, with partial true. Blocks until the run finishes; closing the call stops the run.",
		Schema: Object(map[string]any{
			"session": sessionArg(), "scheme": P("string", "shared Xcode test scheme"),
			"target":       P("string", "optional iOS test target or test identifier"),
			"app":          P("string", "optional app path inside a prebuilt upload"),
			"test_bundle":  P("string", "test APK, XCUITest runner app, or logic XCTest bundle path inside a prebuilt upload"),
			"component":    P("string", "Android test package/runner, if the test APK has multiple runners"),
			"record":       P("boolean", "record the screen during the run and keep the video with the results"),
			"retry_failed": P("integer", "run each failed test again, alone, up to this many times (0-3); one that passes on a retry counts as passed and is listed under flaky"),
			"flow":         P("string", "Android: a Maestro flow file or folder inside the upload or project, run with maestro test instead of instrumentation tests (needs backend.android.maestro); app installs that APK first"),
			"env":          map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}, "description": "a Maestro flow's variables (${NAME}), such as a password; their values never reach the test log"},
		}, "session"),
		Raw: func(ctx context.Context, c Caller, a map[string]any) (json.RawMessage, error) {
			id, err := own(c, a, true)
			if err != nil {
				return nil, err
			}
			result, err := m.Test(ctx, who(c), id, session.TestOptions{
				Scheme: Str(a, "scheme"), Target: Str(a, "target"), App: Str(a, "app"),
				TestBundle: Str(a, "test_bundle"), Component: Str(a, "component"), RetryFailed: Int(a, "retry_failed", 0),
				Flow: Str(a, "flow"), Env: flowEnv(a), Record: Bool(a, "record"),
			}, nil)
			if result == nil {
				return nil, err
			}
			answer := struct {
				*session.TestResult
				LogURL string `json:"log_url,omitempty"`
			}{result, fileURL(c, id, "logs", result.Log)}
			content := []Content{JSON(answer)}
			if err != nil && result.Error == "" {
				content = append(content, Text(err.Error()))
			}
			return json.Marshal(map[string]any{"content": content, "structuredContent": answer, "isError": err != nil})
		}})

	s.Add(Tool{Name: "session_screenshot", Description: "The session's screen as a PNG (also saved in the session's screenshots). For finding and acting on elements, device_snapshot is cheaper when the backend has it.",
		Schema: Object(map[string]any{"session": sessionArg()}, "session"),
		Run: func(ctx context.Context, c Caller, a map[string]any) ([]Content, error) {
			id, err := own(c, a, true)
			if err != nil {
				return nil, err
			}
			p, err := m.Screenshot(ctx, who(c), id)
			if err != nil {
				return nil, err
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return nil, err
			}
			return []Content{{Type: "image", Data: base64.StdEncoding.EncodeToString(b), MimeType: "image/png"}, Text("saved: " + p)}, nil
		}})

	s.Add(Tool{Name: "session_apps", ReadOnly: true, Description: "Apps installed on the session's device (user apps first): bundle id (Android package name), name, version, type.",
		Schema: Object(map[string]any{"session": sessionArg()}, "session"),
		Run: func(ctx context.Context, c Caller, a map[string]any) ([]Content, error) {
			id, err := own(c, a, false)
			if err != nil {
				return nil, err
			}
			apps, err := m.Apps(ctx, id)
			if err != nil {
				return nil, err
			}
			return []Content{JSON(apps)}, nil
		}})

	s.Add(Tool{Name: "session_app", Destructive: true, Description: "Launch, terminate or uninstall an app on the session's device.",
		Schema: Object(map[string]any{"session": sessionArg(), "action": map[string]any{"type": "string", "enum": []string{"launch", "terminate", "uninstall"}},
			"bundle_id": P("string", "the app's iOS bundle identifier or Android package name")}, "session", "action", "bundle_id"),
		Run: func(ctx context.Context, c Caller, a map[string]any) ([]Content, error) {
			id, err := own(c, a, true)
			if err != nil {
				return nil, err
			}
			return nil, m.AppAction(ctx, who(c), id, Str(a, "action"), Str(a, "bundle_id"))
		}})

	s.Add(Tool{Name: "session_app_log", ReadOnly: true, Description: "The app's log (os_log on iOS, logcat on Android: every level, debug included) and the crash report of its last run, newest lines last. Without bundle_id: the log of the app in front on the device, however it was opened (a launch, a tap on its icon), named on the first line.",
		Schema: Object(map[string]any{"session": sessionArg(), "bundle_id": P("string", "the app's iOS bundle identifier or Android package name; leave it out for the app in front"), "lines": P("integer", "how many lines (default 200)")}, "session"),
		Run: func(ctx context.Context, c Caller, a map[string]any) ([]Content, error) {
			id, err := own(c, a, false)
			if err != nil {
				return nil, err
			}
			var buf bytes.Buffer
			lctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			defer cancel()
			bundle, head := Str(a, "bundle_id"), ""
			if bundle == "" {
				app, err := m.ForegroundApp(lctx, id)
				if err != nil {
					return nil, err
				}
				if app.ID == "" {
					return []Content{Text("No app is in front: the device shows its home screen. Pass bundle_id for an app's log.")}, nil
				}
				bundle, head = app.ID, "App in front: "+app.ID
				if app.PID > 0 {
					head += fmt.Sprintf(" (pid %d)", app.PID)
				}
				head += "\n"
			}
			if err := m.AppLog(lctx, id, bundle, clamp(Int(a, "lines", 200), 1, 5000), false, &buf); err != nil {
				return nil, err
			}
			return []Content{Text(head + tail(buf.String(), 60000))}, nil
		}})

	s.Add(Tool{Name: "session_timeline", ReadOnly: true, Description: "Everything that happened in a session, oldest first: Graftdeck's steps (who did each, how long it took) and the agents' device tool calls.",
		Schema: Object(map[string]any{"session": sessionArg(), "limit": P("integer", "only the last N entries (default 100)")}, "session"),
		Run: func(ctx context.Context, c Caller, a map[string]any) ([]Content, error) {
			id, err := own(c, a, false)
			if err != nil {
				return nil, err
			}
			tl, err := m.Timeline(ctx, id)
			if err != nil {
				return nil, err
			}
			if n := clamp(Int(a, "limit", 100), 1, 5000); len(tl) > n {
				tl = tl[len(tl)-n:]
			}
			return []Content{JSON(tl)}, nil
		}})

	s.Add(Tool{Name: "session_log", ReadOnly: true, Description: "Read one of a session's build or test logs on the server: its last lines, or with grep the last lines that contain a text (case-insensitive, with their line numbers). Logs are often many MB; the answer holds at most 60 KB. session_get lists the logs (urls: where your token can download them).",
		Schema: Object(map[string]any{"session": sessionArg(),
			"name": P("string", "the log's name as session_get lists it, e.g. build-184658.log (default: the newest build or test log)"),
			"grep": P("string", "only lines that contain this text, case-insensitive, e.g. error:"),
			"tail": P("integer", "at most this many lines, the last ones (default 200, at most 2000)")}, "session"),
		Run: func(ctx context.Context, c Caller, a map[string]any) ([]Content, error) {
			id, err := own(c, a, false)
			if err != nil {
				return nil, err
			}
			f, err := m.Log(id, Str(a, "name"))
			if err != nil {
				return nil, err
			}
			defer f.Close()
			info, err := f.Stat()
			if err != nil {
				return nil, err
			}
			name, grep := filepath.Base(f.Name()), Str(a, "grep")
			ex, err := logx.ReadExcerpt(f, grep, clamp(Int(a, "tail", 200), 1, 2000), sessionLogBytes)
			if err != nil {
				return nil, err
			}
			var b strings.Builder
			fmt.Fprintf(&b, "%s: %d bytes (GET %s)\n", name, info.Size(), fileURL(c, id, "logs", name))
			switch {
			case grep != "" && ex.Matched == 0:
				fmt.Fprintf(&b, "no line contains %q", grep)
			case grep != "":
				fmt.Fprintf(&b, "%d %s %q; the last %d:", ex.Matched, plural(ex.Matched, "line contains", "lines contain"), grep, len(ex.Lines))
			default:
				fmt.Fprintf(&b, "the last %d %s:", len(ex.Lines), plural(len(ex.Lines), "line", "lines"))
			}
			if ex.Cut {
				fmt.Fprintf(&b, " (the answer holds %d bytes: narrow it with grep or a smaller tail)", sessionLogBytes)
			}
			for _, line := range ex.Lines {
				b.WriteString("\n" + line)
			}
			return []Content{Text(b.String())}, nil
		}})

	s.Add(Tool{Name: "session_live_link", Description: "An expiring browser link to the session's live screen with touch and keys, for a person to watch or take over. Requires a backend with a live screen and a public relay URL.",
		Schema: Object(map[string]any{"session": sessionArg()}, "session"),
		Run: func(ctx context.Context, c Caller, a map[string]any) ([]Content, error) {
			id, err := own(c, a, true)
			if err != nil {
				return nil, err
			}
			x, err := m.Store.Get(id)
			if err != nil {
				return nil, err
			}
			b, err := m.Backend(x.Backend)
			if err != nil {
				return nil, err
			}
			base, viewer := cmp.Or(c.DeviceURL, d.DevicePublicURL), d.DeviceViewerPath
			if live, ok := b.(backend.SessionLiveRelay); ok {
				base, viewer = cmp.Or(live.LiveRelayBase(), c.PanelURL, d.PanelURL), ""
			}
			if base == "" {
				return nil, errors.New("no relay to the device UI is configured (panel.device_listen)")
			}
			l, err := m.LiveLink(ctx, who(c), id, c.P.Subject(), true)
			if err != nil {
				return nil, err
			}
			if _, err := backend.RelayURL(base, l.Path); err != nil {
				return nil, err
			}
			path := l.Path // the screen alone in Graftdeck's viewer, as the panel shows it, when the relay serves one
			if v, ok := relay.ViewerLink(viewer, l.Path); ok {
				path = v
			}
			u, err := backend.RelayURL(base, path)
			if err != nil {
				return nil, err
			}
			return []Content{JSON(map[string]any{"url": u, "expires": l.Expires})}, nil
		}})

	s.Add(Tool{Name: "session_record", Description: "Start or stop a screen recording of the session (MP4, at most 300 s); stop saves it in the session's recordings.",
		Schema: Object(map[string]any{"session": sessionArg(), "action": map[string]any{"type": "string", "enum": []string{"start", "stop"}},
			"max_secs": P("integer", "longest recording (default 300)")}, "session", "action"),
		Run: func(ctx context.Context, c Caller, a map[string]any) ([]Content, error) {
			id, err := own(c, a, true)
			if err != nil {
				return nil, err
			}
			switch action := Str(a, "action"); action {
			case "start":
				return nil, m.RecordStart(ctx, who(c), id, clamp(Int(a, "max_secs", 300), 1, 300))
			case "stop":
				p, err := m.RecordStop(ctx, who(c), id)
				if err != nil {
					return nil, err
				}
				return []Content{Text("saved: " + p)}, nil
			default:
				return nil, fmt.Errorf("unknown recording action %q (start, stop)", action)
			}
		}})

	s.Add(Tool{Name: "session_close", Destructive: true, Description: "Close a session: its simulator is released and the session archived (its timeline, logs and media stay readable).",
		Schema: Object(map[string]any{"session": sessionArg()}, "session"),
		Run: func(ctx context.Context, c Caller, a map[string]any) ([]Content, error) {
			id, err := own(c, a, true)
			if err != nil {
				return nil, err
			}
			return nil, m.Down(ctx, who(c), id, "closed by agent "+c.Client)
		}})

	s.Add(Tool{Name: "devices_models", ReadOnly: true, Description: "Device models a session can ask for, per backend.",
		Schema: Object(map[string]any{"backend": P("string", "one backend (default: all)")}),
		Run: func(ctx context.Context, c Caller, a map[string]any) ([]Content, error) {
			out := map[string]any{}
			for _, n := range m.Names() {
				if want := Str(a, "backend"); want != "" && want != n {
					continue
				}
				b, _ := m.Backend(n)
				if cat, ok := b.(backend.Catalog); ok {
					ms, err := cat.Models(ctx)
					if err != nil {
						out[n] = "error: " + err.Error()
					} else {
						out[n] = ms
					}
				}
			}
			return []Content{JSON(out)}, nil
		}})

	s.Add(Tool{Name: "devices_list", ReadOnly: true, Admin: true, Description: "Every backend's simulators: state, CPU, memory, and the session that owns each.",
		Schema: Object(map[string]any{}),
		Run: func(ctx context.Context, c Caller, a map[string]any) ([]Content, error) {
			owner := map[string]string{}
			if live, err := m.Store.List(true); err == nil {
				for _, x := range live {
					owner[x.Backend+"/"+x.Endpoints["device"]] = x.ID
				}
			}
			out := map[string]any{}
			for _, n := range m.Names() {
				b, _ := m.Backend(n)
				dl, ok := b.(backend.DeviceLister)
				if !ok {
					continue
				}
				ds, err := dl.Devices(ctx)
				if err != nil {
					out[n] = "error: " + err.Error()
					continue
				}
				var l []map[string]any
				for _, x := range ds {
					l = append(l, map[string]any{"device": x, "session": owner[n+"/"+x.ID]})
				}
				out[n] = l
			}
			return []Content{JSON(out)}, nil
		}})

	s.Add(Tool{Name: "device_power", Admin: true, Description: "Start or stop a simulator outside any session (devices_list names them). Stopping a session's device makes that session lost.",
		Schema: Object(map[string]any{"backend": P("string", "backend name"), "device": P("string", "device id from devices_list"),
			"action": map[string]any{"type": "string", "enum": []string{"start", "stop"}}}, "backend", "device", "action"),
		Run: func(ctx context.Context, c Caller, a map[string]any) ([]Content, error) {
			b, err := m.Backend(Str(a, "backend"))
			if err != nil {
				return nil, err
			}
			dc, ok := b.(backend.DeviceControl)
			if !ok {
				return nil, fmt.Errorf("%s cannot start or stop devices", b.Name())
			}
			switch action := Str(a, "action"); action {
			case "start":
				return nil, dc.StartDevice(ctx, Str(a, "device"))
			case "stop":
				return nil, dc.StopDevice(ctx, Str(a, "device"))
			default:
				return nil, fmt.Errorf("unknown device power action %q (start, stop)", action)
			}
		}})

	s.Add(Tool{Name: "hosted_screen", Admin: true, ReadOnly: true, Description: "The screen of the system a backend hosts (xnulinux: its macOS), as a picture. The pointer's image is not in it. The picture is renewed about once a second: after hosted_input, wait a second before looking.",
		Schema: Object(map[string]any{"backend": P("string", "backend name (backends lists them)")}, "backend"),
		Run: func(ctx context.Context, c Caller, a map[string]any) ([]Content, error) {
			b, err := m.Backend(Str(a, "backend"))
			if err != nil {
				return nil, err
			}
			var buf bytes.Buffer
			if f, ok := b.(backend.HostedFramer); ok {
				if err := f.HostedFrame(ctx, &buf, hostedFrameQuality); err != nil {
					return nil, err
				}
				return []Content{{Type: "image", Data: base64.StdEncoding.EncodeToString(buf.Bytes()), MimeType: "image/jpeg"}}, nil
			}
			h, ok := b.(backend.HostedOS)
			if !ok {
				return nil, fmt.Errorf("%s hosts no system with a screen", b.Name())
			}
			if err := h.HostedScreen(ctx, &buf); err != nil {
				return nil, err
			}
			return []Content{{Type: "image", Data: base64.StdEncoding.EncodeToString(buf.Bytes()), MimeType: "image/png"}}, nil
		}})

	s.Add(Tool{Name: "hosted_input", Admin: true, Description: "Mouse and keyboard into the system a backend hosts (xnulinux: its macOS), in order; one wrong event and nothing is sent. Points are pixels of hosted_screen's picture. Events: {type:\"click\",x,y,button?,count?} · {type:\"down\"|\"up\"|\"move\",x,y} (a drag is down, move, up) · {type:\"scroll\",dy} (one notch; positive shows what is further down) · {type:\"key\",keys:[\"cmd\",\"space\"]} (names or KeyboardEvent.code values, modifiers first) · {type:\"text\",text} (typed on a US layout).",
		Schema: Object(map[string]any{"backend": P("string", "backend name (backends lists them)"),
			"events": map[string]any{"type": "array", "minItems": 1, "items": map[string]any{"type": "object"}, "description": "the events, in order"}}, "backend", "events"),
		Run: func(ctx context.Context, c Caller, a map[string]any) ([]Content, error) {
			b, err := m.Backend(Str(a, "backend"))
			if err != nil {
				return nil, err
			}
			in, ok := b.(backend.HostedInput)
			if !ok {
				return nil, fmt.Errorf("%s hosts no system that takes mouse or keyboard input", b.Name())
			}
			raw, err := json.Marshal(a["events"])
			if err != nil {
				return nil, err
			}
			var events []backend.InputEvent
			if err := json.Unmarshal(raw, &events); err != nil {
				return nil, fmt.Errorf("events: %w", err)
			}
			if len(events) == 0 {
				return nil, errors.New("events: nothing to send")
			}
			if err := in.HostedInput(ctx, events); err != nil {
				return nil, err
			}
			return []Content{JSON(map[string]int{"sent": len(events)})}, nil
		}})

	s.Add(Tool{Name: "logs_query", ReadOnly: true, Admin: true, Description: "Graftdeck's own log (every component), newest first, filtered.",
		Schema: Object(map[string]any{"q": P("string", "text to find"), "level": P("string", "lowest level: DEBUG, INFO, WARN, ERROR"),
			"component": P("string", "e.g. session, panel, relay, mcp, backend.x86sim"), "session": P("string", "one session's lines"),
			"limit": P("integer", "at most N lines (default 100)")}),
		Run: func(ctx context.Context, c Caller, a map[string]any) ([]Content, error) {
			lines, err := logx.Query(filepath.Join(d.LogsDir, "graftdeck.jsonl"), Str(a, "q"), Str(a, "level"), Str(a, "component"), Str(a, "session"), clamp(Int(a, "limit", 100), 1, 2000))
			if err != nil {
				return nil, err
			}
			return []Content{Text(strings.Join(lines, "\n"))}, nil
		}})

	s.Add(Tool{Name: "config_get", ReadOnly: true, Admin: true, Description: "Graftdeck's configuration: the file's text (what config_set replaces) and the effective settings (defaults + file + GRAFTDECK_* environment).",
		Schema: Object(map[string]any{}),
		Run: func(ctx context.Context, c Caller, a map[string]any) ([]Content, error) {
			text, _ := os.ReadFile(d.ConfigFile)
			eff, err := config.Parse(text)
			out := map[string]any{"file": d.ConfigFile, "text": string(text), "effective": eff}
			if err != nil {
				out["error"] = err.Error()
			}
			return []Content{JSON(out)}, nil
		}})

	s.Add(Tool{Name: "config_set", Admin: true, Destructive: true, Description: "Replace Graftdeck's configuration file with text (JSON, // comment lines allowed). It is validated first and the old file kept as .bak; it takes effect after restart. dry_run only validates.",
		Schema: Object(map[string]any{"text": P("string", "the whole file"), "dry_run": P("boolean", "only check it")}, "text"),
		Run: func(ctx context.Context, c Caller, a map[string]any) ([]Content, error) {
			text, err := Need(a, "text")
			if err != nil {
				return nil, err
			}
			if Bool(a, "dry_run") {
				if _, err := config.Parse([]byte(text)); err != nil {
					return nil, err
				}
				return []Content{Text("valid")}, nil
			}
			if _, err := config.Save(d.ConfigFile, []byte(text)); err != nil {
				return nil, err
			}
			return []Content{Text("saved " + d.ConfigFile + " (previous: " + d.ConfigFile + ".bak); call restart to apply")}, nil
		}})

	if d.Restart != nil {
		s.Add(Tool{Name: "restart", Admin: true, Description: "Restart Graftdeck (panel, relay, MCP) with the saved configuration. Sessions survive; this connection drops for a few seconds.",
			Schema: Object(map[string]any{}),
			Run: func(ctx context.Context, c Caller, a map[string]any) ([]Content, error) {
				go func() { time.Sleep(500 * time.Millisecond); _ = d.Restart() }()
				return []Content{Text("restarting")}, nil
			}})
	}

	if d.AllowExec {
		s.Add(Tool{Name: "session_exec", Admin: true, Description: "Run one shell command in the session's backend (panel.allow_exec). The command and its exit code are recorded in the timeline.",
			Schema: Object(map[string]any{"session": sessionArg(), "cmd": P("string", "shell command")}, "session", "cmd"),
			Run: func(ctx context.Context, c Caller, a map[string]any) ([]Content, error) {
				id, err := own(c, a, true)
				if err != nil {
					return nil, err
				}
				var buf bytes.Buffer
				code, err := m.Exec(ctx, who(c), id, Str(a, "cmd"), &buf)
				if err != nil {
					return nil, err
				}
				return []Content{Text(fmt.Sprintf("exit %d\n%s", code, tail(buf.String(), 60000)))}, nil
			}})
	}

	registerReplay(s, d)
	registerWebDriver(s, d)         // tools_webdriver.go
	registerInspect(s, m, who, own) // tools_inspect.go

	// Device tools: the backends' own MCP tools that act on one device, bound to a session.
	s.Dynamic = func(ctx context.Context) []Tool {
		var out []Tool
		type toolSource struct {
			index   int
			android bool
			watch   map[string]bool // per engine: may a viewer use it on that engine's sessions
			reads   bool            // every engine's tool of this name only reads
		}
		seen := map[string]toolSource{}
		for _, n := range m.Names() {
			lctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defs, err := m.DeviceTools(lctx, n)
			cancel()
			if err != nil {
				continue
			}
			for _, def := range defs {
				name := "device_" + def.Name
				watch := map[string]bool{n: n != "android" && slices.Contains(s.WatchTools, def.Name)}
				var hint struct {
					ReadOnly bool `json:"readOnlyHint"`
				}
				_ = json.Unmarshal(def.Annotations, &hint)
				reads := watch[n] || n == "android" && hint.ReadOnly
				t := deviceTool(m, name, def, watch, who, own)
				if source, ok := seen[name]; ok {
					if n == "android" || source.android {
						// A name both engines have keeps each engine's rights, checked per call for the session's
						// engine: x86sim's watch tools stay a viewer's on iOS sessions when Android has a read-only
						// tool of that name, and Android's need drive rights. One whose Android tool acts on the
						// device is never read-only.
						first := out[source.index]
						first.Schema = map[string]any{"type": "object", "anyOf": []any{first.Schema, t.Schema}}
						first.Description += " " + t.Description
						source.watch[n] = watch[n]
						source.reads = source.reads && reads
						watched := false
						for _, w := range source.watch {
							watched = watched || w
						}
						first.ReadOnly = source.reads && watched
						seen[name] = source
						out[source.index] = first
					}
					continue
				}
				seen[name] = toolSource{len(out), n == "android", watch, reads}
				out = append(out, t)
			}
		}
		for _, def := range backend.NFCDeviceTools() {
			name := "device_" + def.Name
			if _, listed := seen[name]; !listed {
				out = append(out, deviceTool(m, name, def, nil, who, own))
			}
		}
		return out
	}
	registerSecrets(s, d) // tools_secrets.go
}

// deviceTool wraps a backend device tool: "phone" becomes "session" (Graftdeck fills in the session's device). watch
// says per engine whether a viewer may use it on that engine's sessions (only reads that change nothing).
func deviceTool(m *session.Manager, name string, def backend.ToolDef, watch map[string]bool, who func(Caller) store.Actor, own func(Caller, map[string]any, bool) (string, error)) Tool {
	var schema map[string]any
	_ = json.Unmarshal(def.InputSchema, &schema)
	if schema == nil {
		schema = map[string]any{"type": "object"}
	}
	props, _ := schema["properties"].(map[string]any)
	if props == nil {
		props = map[string]any{}
	}
	delete(props, "phone")
	props["session"] = sessionArg()
	schema["properties"] = props
	var req []any
	if r, ok := schema["required"].([]any); ok {
		for _, x := range r {
			if x != "phone" {
				req = append(req, x)
			}
		}
	}
	schema["required"] = append(req, "session")
	var ann struct {
		Destructive bool `json:"destructiveHint"`
	}
	_ = json.Unmarshal(def.Annotations, &ann)
	tool := def.Name
	readOnly := false
	for _, w := range watch {
		readOnly = readOnly || w
	}
	return Tool{Name: name, Description: "[device] " + def.Description, Schema: schema, ReadOnly: readOnly, Destructive: ann.Destructive,
		Raw: func(ctx context.Context, c Caller, a map[string]any) (json.RawMessage, error) {
			watchSafe := false
			if x, err := m.Store.Get(Str(a, "session")); err == nil {
				watchSafe = watch[x.Backend]
			}
			id, err := own(c, a, !watchSafe || deviceToolWrites(tool, a))
			if err != nil {
				return nil, err
			}
			args := map[string]any{}
			for k, v := range a {
				if k != "session" && k != "phone" {
					args[k] = v
				}
			}
			return m.CallDeviceTool(ctx, who(c), id, tool, args)
		}}
}

// These optional arguments turn a read into a change on the device or engine.
func deviceToolWrites(tool string, args map[string]any) bool {
	var key string
	switch tool {
	case "screenshot", "sim_screenshot":
		key = "path"
	case "app_logs":
		key = "relaunch"
	case "ax_audit":
		key = "dynamic_type"
	case "net_log":
		key = "clear"
	case "web_console", "web_network":
		key = "reload"
	default:
		return false
	}
	v, ok := args[key]
	if !ok {
		return false
	}
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x != ""
	}
	return true
}

func capList(b backend.Backend) []string {
	var out []string
	add := func(ok bool, s string) {
		if ok {
			out = append(out, s)
		}
	}
	_, apps := b.(backend.AppManager)
	add(apps, "apps")
	lv, live := b.(backend.LiveViewer)
	add(live && lv.DeviceUI() != "", "live-screen")
	_, dt := b.(backend.DeviceTools)
	add(dt, "device-tools")
	_, al := b.(backend.AppLogger)
	add(al, "app-log")
	_, rec := b.(backend.Recorder)
	add(rec, "recording")
	_, au := b.(backend.Auditor)
	add(au, "agent-audit")
	_, saved := b.(backend.StateSaver)
	add(saved, "saved-states")
	return out
}

func brief(l []*store.Session) []map[string]any {
	out := []map[string]any{}
	for _, x := range l {
		out = append(out, map[string]any{"session": x.ID, "state": x.State, "backend": x.Backend, "device": x.Device,
			"opened_by": x.Actor.Kind + ":" + x.Actor.Name, "created": x.Created, "reason": x.Reason, "project": x.Project})
	}
	return out
}

func projectPath(root, p string, confine bool) (string, error) {
	if p == "" {
		return "", nil
	}
	if !confine {
		if !filepath.IsAbs(p) {
			p = filepath.Join(root, p)
		}
		return filepath.EvalSymlinks(p)
	}
	return projects.ServerPath(root, p)
}

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func tail(s string, n int) string {
	if len(s) > n {
		return "…" + s[len(s)-n:]
	}
	return s
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// uploadExample is a POSIX shell line that sends a file to an upload: one PUT when it fits in a chunk, else a loop of
// PUTs of chunk bytes, each with its Upload-Offset (dd reads the chunk, curl sends it from stdin). The agent sets TOKEN.
func uploadExample(name, addr string, size, chunk int64) string {
	auth := `-H "Authorization: Bearer $TOKEN"`
	if size <= chunk {
		return "curl -sSf -X PUT --data-binary @" + shellQuote(name) + " -H 'Upload-Offset: 0' " + auth + " " + shellQuote(addr)
	}
	return fmt.Sprintf(`f=%s; u=%s; c=%d; s=$(($(wc -c < "$f"))); o=0; while [ "$o" -lt "$s" ]; do `+
		`dd if="$f" bs="$c" skip="$((o / c))" count=1 2>/dev/null | curl -sSf -X PUT --data-binary @- -H "Upload-Offset: $o" %s "$u" `+
		`|| { echo "upload stopped at byte $o: a GET of $u says where to resume" >&2; break; }; o=$((o + c)); done`,
		shellQuote(name), shellQuote(addr), chunk, auth)
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// knownModel refuses a device model the backend does not list, before a session is made for it: an unknown name
// ("iPad") failed only when the engine created the device, and the error that listed the models was cut before it
// reached the agent (a Windows 11 test PC, 13 Dec 2026). A backend that cannot list its models (or not in time) is not
// checked; names are compared without case.
func knownModel(ctx context.Context, m *session.Manager, engine, device string) error {
	b, err := m.Backend(engine)
	if err != nil {
		return nil // PrepareSource names the backend's problem
	}
	cat, ok := b.(backend.Catalog)
	if !ok {
		return nil
	}
	lctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	models, err := cat.Models(lctx)
	if err != nil || len(models) == 0 {
		return nil
	}
	var near []string
	for _, model := range models {
		if strings.EqualFold(model, device) {
			return nil
		}
		if strings.Contains(strings.ToLower(model), strings.ToLower(device)) {
			near = append(near, model)
		}
	}
	msg := fmt.Sprintf("unknown device model %q", device)
	if len(near) > 12 {
		near = append(near[:12], "…")
	}
	if len(near) > 0 {
		msg += "; models with that name: " + strings.Join(near, ", ")
	}
	return errors.New(msg + "; devices_models lists every model")
}

// flowEnv reads session_test's env object; a value that is not a string is kept as its text so the session's checks
// name it instead of silently dropping it.
func flowEnv(a map[string]any) map[string]string {
	raw, ok := a["env"].(map[string]any)
	if !ok || len(raw) == 0 {
		return nil
	}
	env := make(map[string]string, len(raw))
	for k, v := range raw {
		if s, ok := v.(string); ok {
			env[k] = s
		} else {
			env[k] = fmt.Sprint(v)
		}
	}
	return env
}
