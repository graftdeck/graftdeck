package panel

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/logx"
	"github.com/graftdeck/graftdeck/internal/store"
	"github.com/graftdeck/graftdeck/internal/xcodes"
)

// cache keeps the last answer of a slow backend query (health, toolchain) and refreshes it in the background, so a
// page load never waits on a remote check.
type cache struct {
	mu   sync.Mutex
	vals map[string]*cached
}

type cached struct {
	Val      any       `json:"value"`
	Err      string    `json:"error,omitempty"`
	At       time.Time `json:"checked"`
	Checking bool      `json:"checking"`
}

var slow cache

func (c *cache) get(key string, ttl time.Duration, fn func(ctx context.Context) (any, error)) cached {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.vals == nil {
		c.vals = map[string]*cached{}
	}
	v := c.vals[key]
	if v == nil {
		v = &cached{}
		c.vals[key] = v
	}
	if time.Since(v.At) > ttl && !v.Checking {
		v.Checking = true
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), engineTimeout)
			defer cancel()
			val, err := fn(ctx)
			c.mu.Lock()
			defer c.mu.Unlock()
			v.Val, v.At, v.Checking, v.Err = val, time.Now().UTC(), false, ""
			if err != nil {
				v.Err = err.Error()
			}
		}()
	}
	return *v
}

func (c *cache) forget(prefix string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, v := range c.vals {
		if strings.HasPrefix(k, prefix) && !v.Checking {
			delete(c.vals, k)
		}
	}
}

func (s *Server) backendHealth(name string, b backend.Backend) cached {
	every := s.HealthEvery
	if every <= 0 {
		every = defaultHealthEvery
	}
	return slow.get("health/"+name, every, func(ctx context.Context) (any, error) { return b.Health(ctx) })
}

func (s *Server) backendToolchain(name string, b backend.Backend) cached {
	tc, ok := b.(backend.Toolchain)
	if !ok {
		return cached{Err: "not available on this backend"}
	}
	return slow.get("toolchain/"+name, 2*time.Minute, func(ctx context.Context) (any, error) { return tc.Toolchain(ctx) })
}

func (s *Server) info(w http.ResponseWriter, r *http.Request) {
	var bs []map[string]any
	for _, n := range s.Manager.Names() {
		b, _ := s.Manager.Backend(n)
		bs = append(bs, map[string]any{"name": n, "default": n == s.Manager.Default, "caps": caps(b), "health": s.backendHealth(n, b)})
	}
	counts := map[string]int{}
	p := principalOf(r)
	if all, err := s.Manager.Store.List(false); err == nil {
		for _, x := range all {
			if s.sessionOrg(x.Org) != p.Org {
				continue
			}
			counts[string(x.State)]++
			counts["total"]++
			if x.State.Live() {
				counts["live"]++
			}
		}
	}
	var host any
	if s.Host != nil {
		host = s.Host.Read()
	}
	writeJSON(w, map[string]any{"name": s.Name, "version": s.Version, "backends": bs, "host": host, "counts": counts,
		"started":    s.started,
		"refresh_ms": s.Refresh.Milliseconds(), "device_ui": s.DevicePublicURL != "", "allow_exec": s.AllowExec && p.InstanceAdmin, "extra": extraFor(p, s.Extra, s.base(r)),
		"jobs": s.visibleJobs(r, s.jobs.snapshot(""))})
}

// options feeds the new-session form: backends with their device models, the projects folder's projects.
func (s *Server) options(w http.ResponseWriter, r *http.Request) {
	var bs []map[string]any
	canUse := principalOf(r).Can(identity.PermUse)
	readyOnly := r.URL.Query().Get("ready") == "1"
	c := s.activeConfig()
	platform := c.Session.DefaultPlatform
	if platform == "" {
		platform = kindForBackend(s.Manager.Default, c).Platform
	}
	for _, n := range s.Manager.Names() {
		kind := kindForBackend(n, c)
		e := map[string]any{"name": n, "platform": kind.Platform, "label": kind.Label}
		b, _ := s.Manager.Backend(n)
		s.addPool(e, r, n, b)
		// Devices shows it too: while the engine is still being prepared its list is empty, for viewers as well
		if p := s.Manager.EnginePreparing(r.Context(), n); p != nil {
			e["preparing"] = p
		}
		if readyOnly {
			bs = append(bs, e)
			continue
		}
		if !canUse {
			// A viewer can read progress without receiving the app sources or device choices used to open a session.
			bs = append(bs, e)
			continue
		}
		e["default"], e["default_device"] = n == s.Manager.Default, s.Manager.DeviceDefault(n, s.DefaultDev)
		e["platform_default"] = n == c.Session.DefaultIOSEngine
		_, e["saved_states"] = b.(backend.StateSaver)
		e["models"], e["runtimes"] = []string{}, []any{}
		if dr, ok := b.(backend.DeviceBuildRunner); ok && dr.RunsDeviceBuilds() {
			e["device_builds"] = true // it installs apps built for a real iPhone (the dialog picks it for one)
		}
		tc := s.backendToolchain(n, b)
		switch v, ok := tc.Val.(backend.ToolchainInfo); {
		case tc.Err != "":
			e["runtime_error"] = tc.Err
		case ok:
			var installed []string
			var choices []backend.Runtime
			for _, rt := range v.Runtimes {
				if (strings.HasPrefix(rt.Name, "iOS ") || rt.Name == "Android") && rt.Note != "not available" {
					label := rt.Name
					switch {
					case rt.Name == "Android" && rt.Label != "":
						label = rt.Label // "Android 17 · security patch 2026-12-05"
					case rt.Name == "Android" && rt.Build != "":
						label = rt.Build
					}
					installed = append(installed, label)
					if b.Name() == "x86sim" && rt.Build != "" {
						choices = append(choices, rt)
					}
				}
			}
			if len(choices) > 0 {
				e["runtimes"] = choices
			}
			e["runtime_note"] = strings.Join(installed, ", ")
			e["runtime_missing"] = len(installed) == 0
		default:
			e["runtime_checking"] = tc.Checking
		}
		if c, ok := b.(backend.Catalog); ok {
			v := slow.get("models/"+n, 10*time.Minute, func(ctx context.Context) (any, error) { return c.Models(ctx) })
			if v.Val != nil {
				e["models"] = v.Val
			}
			e["models_error"], e["models_checking"] = v.Err, v.Checking
		}
		if n, ok := b.(backend.ModelNoter); ok {
			e["model_notes"] = n.ModelNotes()
		}
		bs = append(bs, e)
	}
	if readyOnly || !canUse {
		writeJSON(w, map[string]any{"backends": bs})
		return
	}
	projects := []string{}
	if ents, err := os.ReadDir(s.ProjectsDir); err == nil {
		for _, e := range ents {
			if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
				projects = append(projects, e.Name())
			}
		}
	}
	writeJSON(w, map[string]any{"backends": bs, "projects": projects, "projects_dir": s.ProjectsDir, "default_device": s.DefaultDev, "default_platform": platform,
		"sources": s.appSources(len(projects) > 0)})
}

// devices lists every backend's simulators with the session (if any) that owns each.
func (s *Server) devices(w http.ResponseWriter, r *http.Request) {
	owner := map[string]*store.Session{}
	if live, err := s.Manager.Store.List(true); err == nil {
		for _, x := range live {
			owner[x.Backend+"/"+x.Endpoints["device"]] = x
		}
	}
	out := []map[string]any{}
	for _, n := range s.Manager.Names() {
		b, _ := s.Manager.Backend(n)
		e := map[string]any{"backend": n, "caps": caps(b), "devices": []any{}}
		dl, ok := b.(backend.DeviceLister)
		if !ok {
			e["error"] = "this backend cannot list its devices"
			out = append(out, e)
			continue
		}
		v := slow.get("devices/"+n, 4*time.Second, func(ctx context.Context) (any, error) { return dl.Devices(ctx) })
		e["checked"], e["checking"] = v.At, v.Checking
		if v.Err != "" {
			e["error"] = v.Err
		}
		if ds, ok := v.Val.([]backend.DeviceState); ok {
			var list []any
			for _, d := range ds {
				m := map[string]any{"device": d}
				if x := owner[n+"/"+d.ID]; x != nil {
					m["session"] = map[string]any{"id": x.ID, "state": x.State, "actor": x.Actor}
				}
				list = append(list, m)
			}
			if list != nil {
				e["devices"] = list
			}
		}
		out = append(out, e)
	}
	writeJSON(w, out)
}

func (s *Server) deviceAction(w http.ResponseWriter, r *http.Request) {
	n, id, action := r.PathValue("backend"), r.PathValue("id"), r.PathValue("action")
	b, err := s.Manager.Backend(n)
	if err != nil {
		fail(w, err)
		return
	}
	dc, ok := b.(backend.DeviceControl)
	if !ok {
		fail(w, backend.ErrUnsupported{Backend: n, Op: action + " a device", Why: "no device control"})
		return
	}
	if action != "start" && action != "stop" {
		badRequest(w, "start or stop")
		return
	}
	who := actor(r)
	jb := s.jobs.start("device."+action, "", fmt.Sprintf("%s %s on %s", strings.Title(action), id, n), 45*time.Minute, func(ctx context.Context, _ *job) (any, error) {
		s.log.Info("device "+action, "event", "device."+action, "backend", n, "device", id, "actor", who.Kind+":"+who.Name)
		var err error
		if action == "start" {
			err = dc.StartDevice(ctx, id)
		} else {
			err = dc.StopDevice(ctx, id)
		}
		slow.forget("devices/" + n)
		return nil, err
	})
	writeJSONStatus(w, http.StatusAccepted, jb)
}

// agents summarises who called the backends' MCP servers (from their audits) and lists the latest calls.
func (s *Server) agents(w http.ResponseWriter, r *http.Request) {
	type summary struct {
		Who      string         `json:"who"`
		Backend  string         `json:"backend"`
		Calls    int            `json:"calls"`
		Failed   int            `json:"failed"`
		First    time.Time      `json:"first"`
		Last     time.Time      `json:"last"`
		Tools    map[string]int `json:"tools"`
		Devices  []string       `json:"devices"`
		Sessions int            `json:"mcp_sessions"`
	}
	type call struct {
		backend.AuditEntry
		Backend string `json:"backend"`
		Session string `json:"session_id,omitempty"`
	}
	devOwner := map[string]string{}
	if all, err := s.Manager.Store.List(false); err == nil {
		for _, x := range all {
			devOwner[x.Backend+"/"+x.Endpoints["device"]] = x.ID
		}
	}
	sums := map[string]*summary{}
	var calls []call
	var errs []string
	mcpURL := ""
	for _, n := range s.Manager.Names() {
		b, _ := s.Manager.Backend(n)
		if lv, ok := b.(backend.LiveViewer); ok && lv.DeviceUI() != "" && s.DevicePublicURL != "" {
			mcpURL = s.deviceBase(r) + "/mcp"
		}
		au, ok := b.(backend.Auditor)
		if !ok {
			continue
		}
		v := slow.get("audit/"+n, 3*time.Second, func(ctx context.Context) (any, error) { return au.Audit(ctx) })
		if v.Err != "" {
			errs = append(errs, n+": "+v.Err)
		}
		es, _ := v.Val.([]backend.AuditEntry)
		mcpSessions := map[string]map[string]bool{}
		for _, e := range es {
			k := n + "/" + e.Who
			sm := sums[k]
			if sm == nil {
				sm = &summary{Who: e.Who, Backend: n, Tools: map[string]int{}, First: e.Time}
				sums[k] = sm
				mcpSessions[k] = map[string]bool{}
			}
			if e.Session != "" {
				mcpSessions[k][e.Session] = true
			}
			if e.Time.After(sm.Last) {
				sm.Last = e.Time
			}
			if e.Tool == "" {
				continue
			}
			sm.Calls++
			sm.Tools[e.Tool]++
			if e.OK != nil && !*e.OK {
				sm.Failed++
			}
			if e.Device != "" && !contains(sm.Devices, e.Device) {
				sm.Devices = append(sm.Devices, e.Device)
			}
			calls = append(calls, call{AuditEntry: e, Backend: n, Session: devOwner[n+"/"+e.Device]})
		}
		for k, m := range mcpSessions {
			sums[k].Sessions = len(m)
		}
	}
	list := []*summary{}
	for _, v := range sums {
		list = append(list, v)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Last.After(list[j].Last) })
	sort.Slice(calls, func(i, j int) bool { return calls[i].Time.After(calls[j].Time) })
	if len(calls) > 300 {
		calls = calls[:300]
	}
	if calls == nil {
		calls = []call{}
	}
	// people and agents that opened sessions through Graftdeck itself (CLI, panel)
	actors := map[string]map[string]int{}
	if all, err := s.Manager.Store.List(false); err == nil {
		for _, x := range all {
			k := x.Actor.Kind + ":" + x.Actor.Name
			if actors[k] == nil {
				actors[k] = map[string]int{}
			}
			actors[k]["sessions"]++
			if x.State.Live() {
				actors[k]["live"]++
			}
		}
	}
	writeJSON(w, map[string]any{"agents": list, "calls": calls, "actors": actors, "mcp_url": mcpURL, "errors": errs})
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func (s *Server) xcodes(w http.ResponseWriter, r *http.Request) {
	xs, err := xcodes.Scan(s.XcodesDir, s.CacheDir)
	resp := map[string]any{"folder": s.XcodesDir, "xips": xs, "backends": []any{}}
	if err != nil {
		resp["error"] = err.Error()
	}
	if xs == nil {
		resp["xips"] = []any{}
	}
	var bs []any
	for _, n := range s.Manager.Names() {
		b, _ := s.Manager.Backend(n)
		_, inst := b.(backend.XcodeInstaller)
		_, acct := b.(backend.AppleAccount)
		_, rts := b.(backend.RuntimeManager)
		bs = append(bs, map[string]any{"backend": n, "toolchain": s.backendToolchain(n, b),
			"can": map[string]bool{"install_xcode": inst, "apple_account": acct, "runtimes": rts}})
	}
	resp["backends"] = bs
	resp["max_xip_mb"] = s.MaxXipBytes >> 20
	writeJSON(w, resp)
}

func (s *Server) backends(w http.ResponseWriter, r *http.Request) {
	c := s.activeConfig()
	var out []any
	for _, n := range s.Manager.Names() {
		b, _ := s.Manager.Backend(n)
		e := map[string]any{"name": n, "label": kindForBackend(n, c).Label, "default": n == s.Manager.Default, "caps": caps(b), "health": s.backendHealth(n, b),
			"toolchain": s.backendToolchain(n, b)}
		s.addPool(e, r, n, b)
		if lv, ok := b.(backend.LiveViewer); ok && lv.DeviceUI() != "" {
			if _, local := b.(backend.SessionLiveRelay); !local {
				e["device_ui"] = lv.DeviceUI()
			}
		}
		out = append(out, e)
	}
	if r.URL.Query().Get("refresh") == "1" {
		slow.forget("health/")
		slow.forget("toolchain/")
	}
	writeJSON(w, out)
}

// backendUI opens a backend's own device UI (x86sim's hub: every device, runtimes, pools, its settings) through the
// relay, with an expiring control link.
func (s *Server) backendUI(w http.ResponseWriter, r *http.Request) {
	n := r.PathValue("name")
	b, err := s.Manager.Backend(n)
	if err != nil {
		fail(w, err)
		return
	}
	lv, ok := b.(backend.LiveViewer)
	if !ok || lv.DeviceUI() == "" || s.DevicePublicURL == "" {
		fail(w, backend.ErrUnsupported{Backend: n, Op: "open its own panel", Why: "it has none, or panel.device_listen is not set"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	if err := lv.EnsureDeviceUI(ctx); err != nil {
		fail(w, err)
		return
	}
	_ = lv.RevokeLinks(ctx, backend.Device{}, "graftdeck-panel") // the previous page's link ends with this one
	l, err := lv.LiveLink(ctx, backend.Device{}, "graftdeck-panel", s.Manager.LinkTTL, true)
	if err != nil {
		fail(w, err)
		return
	}
	s.log.Info("backend panel opened", "event", "backend.ui", "backend", n, "actor", "human:"+actor(r).Name)
	u, err := backend.RelayURL(s.deviceBase(r), l.Path)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, map[string]any{"url": u, "expires": l.Expires})
}

func (s *Server) getConfig(w http.ResponseWriter, r *http.Request) {
	text, err := os.ReadFile(s.ConfigFile)
	exists := err == nil
	var env []string
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "GRAFTDECK_") {
			env = append(env, k)
		}
	}
	sort.Strings(env)
	var eff any
	if s.ConfigJSON != nil {
		eff = s.ConfigJSON()
	}
	writeJSON(w, map[string]any{"file": s.ConfigFile, "exists": exists, "text": string(text), "effective": eff,
		"defaults": config.Default(), "env_overrides": env})
}

// putConfig validates and saves the config file (the old one is kept as .bak). It takes effect after a restart.
func (s *Server) putConfig(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Text    string `json:"text"`
		DryRun  bool   `json:"dry_run"`
		Restart bool   `json:"restart"`
	}
	if err := decode(r, &req); err != nil {
		badRequest(w, "body: "+err.Error())
		return
	}
	if req.DryRun {
		c, err := config.Parse([]byte(req.Text))
		if err != nil {
			badRequest(w, err.Error())
			return
		}
		writeJSON(w, map[string]any{"ok": true, "effective": c})
		return
	}
	c, err := config.Save(s.ConfigFile, []byte(req.Text))
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	s.log.Info("configuration saved", "event", "config.saved", "file", s.ConfigFile, "actor", "human:"+actor(r).Name)
	resp := map[string]any{"saved": true, "file": s.ConfigFile, "backup": s.ConfigFile + ".bak", "effective": c, "restart_required": true}
	writeJSON(w, resp)
	if req.Restart {
		s.restartSoon()
	}
}

func (s *Server) restart(w http.ResponseWriter, r *http.Request) {
	if s.Restart == nil {
		fail(w, fmt.Errorf("restart is not wired in this build"))
		return
	}
	s.log.Info("restart requested", "event", "panel.restart", "actor", "human:"+actor(r).Name)
	writeJSON(w, map[string]any{"restarting": true, "started": s.started})
	s.restartSoon()
}

func (s *Server) restartSoon() {
	if s.Restart == nil {
		return
	}
	go func() {
		time.Sleep(500 * time.Millisecond)
		if err := s.Restart(); err != nil {
			s.log.Error("restart failed", "event", "panel.restart", "err", err.Error())
		}
	}()
}

// graftdeckLog returns the newest lines of Graftdeck's own log (all components), filtered by text, level, component and
// session.
func (s *Server) graftdeckLog(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 5000 {
		limit = 500
	}
	lines, err := logx.Query(filepath.Join(s.LogsDir, "graftdeck.jsonl"), q.Get("q"), q.Get("level"), q.Get("component"), q.Get("session"), limit)
	if err != nil {
		fail(w, err)
		return
	}
	out := make([]json.RawMessage, 0, len(lines))
	for _, l := range lines {
		out = append(out, json.RawMessage(l))
	}
	writeJSON(w, out)
}

func (s *Server) backendExtras(w http.ResponseWriter, r *http.Request) {
	n := r.PathValue("name")
	b, err := s.Manager.Backend(n)
	if err != nil {
		fail(w, err)
		return
	}
	ex, ok := b.(backend.Extras)
	if !ok {
		writeJSON(w, map[string]any{})
		return
	}
	v := slow.get("extras/"+n, 10*time.Second, func(ctx context.Context) (any, error) { return ex.Extras(ctx) })
	writeJSON(w, map[string]any{"value": v.Val, "error": v.Err, "checked": v.At, "checking": v.Checking})
}

// hostedScreen is the hosted system's screen (xnulinux: the macOS framebuffer) as a PNG.
func (s *Server) hostedScreen(w http.ResponseWriter, r *http.Request) {
	b, err := s.Manager.Backend(r.PathValue("name"))
	if err != nil {
		fail(w, err)
		return
	}
	h, ok := b.(backend.HostedOS)
	if !ok {
		fail(w, backend.ErrUnsupported{Backend: b.Name(), Op: "show a hosted screen", Why: "it runs no hosted system"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var buf bytes.Buffer
	if err := h.HostedScreen(ctx, &buf); err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(buf.Bytes())
}

func (s *Server) revokeBackendLink(w http.ResponseWriter, r *http.Request) {
	b, err := s.Manager.Backend(r.PathValue("name"))
	if err != nil {
		fail(w, err)
		return
	}
	lm, ok := b.(backend.LinkManager)
	if !ok {
		fail(w, backend.ErrUnsupported{Backend: b.Name(), Op: "revoke links", Why: "it has none"})
		return
	}
	if !backend.ValidLinkID(r.PathValue("id")) {
		badRequest(w, "invalid link id")
		return
	}
	if err := lm.RevokeLink(r.Context(), r.PathValue("id")); err != nil {
		fail(w, err)
		return
	}
	slow.forget("extras/" + b.Name())
	s.log.Info("backend link revoked", "event", "backend.link.revoke", "backend", b.Name(), "id", r.PathValue("id"), "actor", "human:"+actor(r).Name)
	writeJSON(w, map[string]string{"ok": "revoked"})
}

// extraFor shows the installation's paths and versions to its admins only.
func extraFor(p identity.Principal, extra map[string]string, base string) map[string]string {
	if !p.InstanceAdmin {
		return map[string]string{}
	}
	out := map[string]string{}
	maps.Copy(out, extra)
	out["mcp"] = base + "/mcp"
	return out
}

// hostedLog is the hosted system's kernel log lines (and its service journal).
func (s *Server) hostedLog(w http.ResponseWriter, r *http.Request) {
	b, err := s.Manager.Backend(r.PathValue("name"))
	if err != nil {
		fail(w, err)
		return
	}
	h, ok := b.(backend.HostedOS)
	if !ok {
		fail(w, backend.ErrUnsupported{Backend: b.Name(), Op: "show a hosted system's log", Why: "it runs no hosted system"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	n, _ := strconv.Atoi(r.URL.Query().Get("lines"))
	out, err := h.HostedLog(ctx, n)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, map[string]any{"log": out})
}

// engineTimeout bounds one background query of an engine (health, toolchain, catalogues): panel.engine_timeout.
var engineTimeout = 3 * time.Minute
