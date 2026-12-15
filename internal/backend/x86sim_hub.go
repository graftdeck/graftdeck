package backend

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// What x86sim knows beyond devices and apps, read from its CLI and from `x86sim serve`'s owner API (/api/hub/*):
// whether a launched app still runs, device thumbnails, the pre-translation (AOT) run, device details and room.
// Shapes as x86sim 0.12.6 answers them (seen on the lab engine, 11 Dec 2026).

// AppState asks `x86sim app-state BUNDLE --json`: running or not, and how the last run ended (launchd's exit line
// and, for an abort, its reason).
func (x *X86Sim) AppState(ctx context.Context, d Device, bundleID string) (AppState, error) {
	if err := validBundleID(bundleID); err != nil {
		return AppState{}, err
	}
	if err := validBundleID(d.ID); err != nil {
		return AppState{}, fmt.Errorf("device %w", err)
	}
	out, err := x.deviceSim(ctx, d, "app-state", bundleID, "--json")
	if err != nil {
		return AppState{}, err
	}
	return parseAppState([]byte(out), bundleID)
}

func parseAppState(b []byte, bundleID string) (AppState, error) {
	i := strings.IndexByte(string(b), '{')
	if i < 0 {
		return AppState{}, fmt.Errorf("x86sim app-state answered no JSON: %s", truncate(strings.TrimSpace(string(b)), 200))
	}
	var r struct {
		Apps []struct {
			BundleID  string `json:"bundle_id"`
			Installed bool   `json:"installed"`
			Running   bool   `json:"running"`
			LastExit  *struct {
				When   string `json:"when"`
				How    string `json:"how"`
				Reason string `json:"reason"`
			} `json:"last_exit"`
		} `json:"apps"`
	}
	if err := json.Unmarshal(b[i:], &r); err != nil {
		return AppState{}, fmt.Errorf("x86sim app-state: %w", err)
	}
	for _, a := range r.Apps {
		if a.BundleID != bundleID {
			continue
		}
		st := AppState{Installed: a.Installed, Running: a.Running}
		if a.LastExit != nil {
			st.LastExit = &AppExit{When: a.LastExit.When, How: a.LastExit.How, Reason: strings.TrimSpace(a.LastExit.Reason)}
		}
		return st, nil
	}
	return AppState{}, nil // not installed and not running: x86sim lists nothing for it
}

// springBoard is iOS's home screen. x86sim lists it as running in the foreground at all times, beside the app a
// person opened (x86sim 0.13.3 on the Windows test PC, 14 Dec 2026: com.apple.springboard and com.wuwtv.dev both
// "foreground"), so it is in front only when no other app is.
const springBoard = "com.apple.springboard"

// ForegroundApp asks `x86sim app-state --json` (every running app) for the one whose process is in the foreground.
func (x *X86Sim) ForegroundApp(ctx context.Context, d Device) (ForegroundApp, error) {
	if err := validBundleID(d.ID); err != nil {
		return ForegroundApp{}, fmt.Errorf("device %w", err)
	}
	out, err := x.deviceSim(ctx, d, "app-state", "--json")
	if err != nil {
		return ForegroundApp{}, err
	}
	return parseForegroundApp([]byte(out))
}

func parseForegroundApp(b []byte) (ForegroundApp, error) {
	i := strings.IndexByte(string(b), '{')
	if i < 0 {
		return ForegroundApp{}, fmt.Errorf("x86sim app-state answered no JSON: %s", truncate(strings.TrimSpace(string(b)), 200))
	}
	var r struct {
		Apps []struct {
			BundleID  string `json:"bundle_id"`
			Name      string `json:"name"`
			System    bool   `json:"system"`
			Processes []struct {
				PID   int    `json:"pid"`
				State string `json:"state"`
			} `json:"processes"`
		} `json:"apps"`
	}
	if err := json.Unmarshal(b[i:], &r); err != nil {
		return ForegroundApp{}, fmt.Errorf("x86sim app-state: %w", err)
	}
	for _, a := range r.Apps {
		if a.System || a.BundleID == springBoard || validBundleID(a.BundleID) != nil {
			continue
		}
		for _, p := range a.Processes {
			// "foreground" or "foreground (inactive)": an alert or the app switcher over it still leaves it in front
			if strings.HasPrefix(p.State, "foreground") {
				return ForegroundApp{ID: a.BundleID, PID: p.PID, Name: a.Name}, nil
			}
		}
	}
	return ForegroundApp{}, nil
}

// raw does one GET with the control token and returns the body as it is (pictures); a 401 re-reads the token once.
func (x *X86Sim) raw(ctx context.Context, p string, limit int64) (status int, contentType string, body []byte, err error) {
	s, err := x.serve()
	if err != nil {
		return 0, "", nil, err
	}
	hc := &http.Client{Timeout: 30 * time.Second, CheckRedirect: refuseRedirect}
	for attempt := 0; attempt < 2; attempt++ {
		tok, err := x.serveToken(ctx, attempt > 0)
		if err != nil {
			return 0, "", nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(s.URL, "/")+p, nil)
		if err != nil {
			return 0, "", nil, err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := hc.Do(req)
		if err != nil {
			return 0, "", nil, fmt.Errorf("x86sim serve GET %s: %w", p, err)
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, limit))
		resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			continue
		}
		return resp.StatusCode, resp.Header.Get("Content-Type"), b, nil
	}
	return 0, "", nil, fmt.Errorf("x86sim serve GET %s: token refused", p)
}

// Thumbnail returns a small picture of a running device. Pooled leases need a fresh capture from x86sim.
func (x *X86Sim) Thumbnail(ctx context.Context, d Device) ([]byte, bool, error) {
	if err := validBundleID(d.ID); err != nil {
		return nil, false, fmt.Errorf("device %w", err)
	}
	reused := x.ReusesDeviceName(d.ID)
	if reused && leaseSession(ctx) == "" {
		// A reused name can refer to a different organization's phone by the time the thumbnail is fetched.
		return nil, false, nil
	}
	ctx, done, err := x.poolDeviceContext(ctx, d.ID)
	if err != nil {
		return nil, false, err
	}
	defer done()
	if reused {
		return x.freshThumbnail(ctx, d.ID)
	}
	code, ct, b, err := x.raw(ctx, "/api/phones/"+d.ID+"/thumb.jpg", 4<<20)
	if err != nil {
		return nil, false, err
	}
	switch {
	case code == http.StatusOK && len(b) > 0 && strings.HasPrefix(ct, "image/"):
		return b, true, nil
	case code == http.StatusOK, code == http.StatusNoContent, code == http.StatusNotFound, code == http.StatusConflict:
		return nil, false, nil // off, or no frame yet
	}
	return nil, false, fmt.Errorf("x86sim serve GET thumb.jpg of %s: %d %s", d.ID, code, truncate(strings.TrimSpace(string(b)), 200))
}

func (x *X86Sim) freshThumbnail(ctx context.Context, phone string) ([]byte, bool, error) {
	// x86sim 0.13.0 caches thumb.jpg by device name and width across leases. The MCP screenshot reads the current
	// frame and defaults to one pixel per point, so it stays small without using that cache.
	raw, err := x.mcpCall(ctx, "tools/call", map[string]any{"name": "screenshot", "arguments": map[string]any{
		"phone": phone, "format": "jpeg", "settle": false,
	}})
	if err != nil {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		return nil, false, errors.New("x86sim MCP screenshot failed")
	}
	var result struct {
		IsError bool
		Content []struct {
			Type, MIMEType, Data string
		}
	}
	if len(raw) > x.MCPEventBytes || json.Unmarshal(raw, &result) != nil {
		return nil, false, errors.New("x86sim returned an invalid screenshot result")
	}
	if result.IsError {
		return nil, false, nil
	}
	for _, item := range result.Content {
		if item.Type == "image" && item.MIMEType == "image/jpeg" {
			b, err := base64.StdEncoding.DecodeString(item.Data)
			if err != nil || len(b) < 2 || b[0] != 0xff || b[1] != 0xd8 {
				return nil, false, errors.New("x86sim returned an invalid JPEG thumbnail")
			}
			return b, true, nil
		}
	}
	return nil, false, nil
}

// hubAOT is /api/hub/aot/ (numbers arrive as integers or floats).
type hubAOT struct {
	Auto     bool            `json:"auto"`
	Building bool            `json:"building"`
	Paused   bool            `json:"paused"`
	Cores    float64         `json:"cores"`
	MaxCores float64         `json:"max_cores"`
	Message  string          `json:"message"`
	External json.RawMessage `json:"external"` // a run started outside the hub (the CLI), when there is one
	Progress *struct {
		State       string  `json:"state"`
		ChunksDone  float64 `json:"chunks_done"`
		ChunksTotal float64 `json:"chunks_total"`
		Blocks      float64 `json:"blocks"`
		MBWritten   float64 `json:"mb_written"`
		EtaMS       float64 `json:"eta_ms"`
		ElapsedMS   float64 `json:"elapsed_ms"`
		Workers     float64 `json:"workers"`
		Updated     float64 `json:"updated"` // unix seconds
		PID         float64 `json:"pid"`
		Message     string  `json:"message"`
	} `json:"progress"`
	Status *struct {
		Total    float64 `json:"total"`
		UpToDate float64 `json:"up_to_date"`
		Stale    float64 `json:"stale"`
		Missing  float64 `json:"missing"`
	} `json:"status"`
}

func (h hubAOT) running() bool {
	return h.Building || (len(h.External) > 0 && string(h.External) != "null")
}

func (h hubAOT) pid() int {
	if h.Progress == nil {
		return 0
	}
	return int(h.Progress.PID)
}

func (h hubAOT) status() Pretranslation {
	p := Pretranslation{State: "idle", Auto: h.Auto, Cores: int(h.Cores), MaxCores: int(h.MaxCores), Message: h.Message, Actions: []string{}}
	switch {
	case h.Paused:
		p.State = "paused"
	case h.running():
		p.State = "running"
	}
	if s := h.Status; s != nil {
		p.Total, p.UpToDate, p.Stale, p.Missing = int(s.Total), int(s.UpToDate), int(s.Stale), int(s.Missing)
	}
	if g := h.Progress; g != nil {
		p.ChunksDone, p.ChunksTotal, p.Workers = int(g.ChunksDone), int(g.ChunksTotal), int(g.Workers)
		p.EtaMS, p.ElapsedMS = int64(g.EtaMS), int64(g.ElapsedMS)
		if g.Updated > 0 {
			p.Updated = time.Unix(int64(g.Updated), 0).UTC()
		}
		if p.Message == "" && p.State == "running" {
			p.Message = g.Message
		}
		p.Mark = fmt.Sprintf("%d/%d/%.0f/%.1f", p.ChunksDone, p.ChunksTotal, g.Blocks, g.MBWritten)
	}
	if p.State != "running" { // the last run's leftovers are not this moment's progress
		p.EtaMS, p.Workers = 0, 0
	}
	switch p.State {
	case "running":
		if h.pid() > 0 {
			p.Actions = []string{"stop"}
		}
	case "idle":
		p.Actions = []string{"start"}
	}
	return p
}

func (x *X86Sim) hubAOT(ctx context.Context) (hubAOT, error) {
	var h hubAOT
	err := x.call(ctx, http.MethodGet, "/api/hub/aot/", nil, &h)
	return h, err
}

const waitingForAOTDevice = "waiting for the iPhone pool"

func (x *X86Sim) pretranslationDevice(ctx context.Context) (string, error) {
	if x.pool != nil && x.pool.Size > 0 {
		s, err := x.readPool(ctx)
		if err != nil || s.Template != "" {
			return s.Template, err
		}
		for _, m := range s.Members {
			if m.Phase != "missing" {
				return m.Phone, nil
			}
		}
		return "", nil
	}
	// With the pool disabled, a standalone iOS device can supply the runtime.
	devices, err := x.Devices(ctx)
	var device string
	for _, d := range devices {
		if d.ID != "" && (strings.HasPrefix(d.Model, "iPhone") || strings.HasPrefix(d.Model, "iPad")) {
			if d.Model == x.DefaultDevice() {
				return d.ID, nil
			}
			if device == "" {
				device = d.ID
			}
		}
	}
	return device, err
}

// Pretranslation reads x86sim's AOT state: whether a run holds the cache now, how far it is, what is stale.
func (x *X86Sim) Pretranslation(ctx context.Context) (Pretranslation, error) {
	h, err := x.hubAOT(ctx)
	if err != nil {
		return Pretranslation{}, err
	}
	p := h.status()
	p.Device, err = x.pretranslationDevice(ctx)
	if p.Device == "" && p.State == "idle" {
		p.Message, p.Actions = waitingForAOTDevice, []string{}
		if err != nil {
			p.Message = err.Error()
		}
	}
	return p, nil
}

// PretranslationAction starts an update (`x86sim aot update`: what changed, as x86sim runs it by itself) or stops
// the running one (TERM to the run's own process, after checking that the pid still is an x86sim aot run).
func (x *X86Sim) PretranslationAction(ctx context.Context, action string) error {
	h, err := x.hubAOT(ctx)
	if err != nil {
		return err
	}
	switch action {
	case "start":
		if h.running() {
			return errors.New("a pre-translation is already running")
		}
		device, err := x.pretranslationDevice(ctx)
		if err != nil {
			return err
		}
		if device == "" {
			return errors.New(waitingForAOTDevice)
		}
		ws, err := x.workspaceDir(ctx)
		if err != nil {
			return err
		}
		logf := shellQuote(filepath.Join(ws, ".pretranslation.log"))
		// The run outlives this shell (it keeps running inside the engine when the exec ends, as a boot does); its
		// output goes to a file. One that ends at once says why.
		cmd := fmt.Sprintf(`{ %s aot update --device %s > %s 2>&1 < /dev/null & p=$!; sleep 2; if kill -0 $p 2>/dev/null; then echo started; else wait $p; rc=$?; [ $rc -eq 0 ] && echo done || { tail -n 5 %s; exit $rc; }; fi; }`,
			shellQuote(x.shellBin()), shellQuote(device), logf, logf)
		sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		out, code, err := x.sh(sctx, cmd, nil, nil)
		if err == nil && code != 0 {
			err = fmt.Errorf("x86sim aot update ended at once (exit %d): %s", code, truncate(tailStr(strings.TrimSpace(out), 400), 400))
		}
		x.log.Info("pre-translation start", "event", "x86sim.aot.start", "err", errString(err))
		return err
	case "stop":
		pid := h.pid()
		if !h.running() || pid <= 0 {
			return errors.New("no pre-translation is running")
		}
		cmd := fmt.Sprintf(`p=%d; c=$(ps -o args= -p "$p" 2>/dev/null); case "$c" in "") echo gone ;; *x86sim*aot*) kill -TERM "$p" && echo stopped ;; *) echo "process $p is not a pre-translation: $c"; exit 3 ;; esac`, pid)
		sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		out, code, err := x.sh(sctx, cmd, nil, nil)
		if err == nil && code != 0 {
			err = fmt.Errorf("stopping the pre-translation: %s", truncate(strings.TrimSpace(out), 300))
		}
		x.log.Info("pre-translation stop", "event", "x86sim.aot.stop", "pid", pid, "err", errString(err))
		return err
	}
	return fmt.Errorf("x86sim's pre-translation has no action %q (start, stop)", action)
}

// DeviceDetails reads /api/phones with what DeviceState leaves out: home screen reached, OS build, a held start.
func (x *X86Sim) DeviceDetails(ctx context.Context) ([]DeviceDetail, error) {
	var raw json.RawMessage
	if err := x.call(ctx, http.MethodGet, "/api/phones", nil, &raw); err != nil {
		return nil, err
	}
	ds, err := parsePhoneDetails(raw)
	return slices.DeleteFunc(ds, func(d DeviceDetail) bool {
		_, _, template := poolNamespace(d.ID)
		return template
	}), err
}

func parsePhoneDetails(b []byte) ([]DeviceDetail, error) {
	states, err := parsePhones(b)
	if err != nil {
		return nil, err
	}
	var r struct {
		Phones []struct {
			Name         string          `json:"name"`
			Home         bool            `json:"home"`
			Build        string          `json:"build"`
			Hold         json.RawMessage `json:"hold"`
			NeedsRestart bool            `json:"needs_restart"`
		} `json:"phones"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	out := make([]DeviceDetail, 0, len(states))
	for i, st := range states {
		d := DeviceDetail{DeviceState: st}
		if i < len(r.Phones) && r.Phones[i].Name == st.ID {
			p := r.Phones[i]
			d.Home, d.Build, d.NeedsRestart, d.Waiting = p.Home, p.Build, p.NeedsRestart, words(p.Hold)
		}
		out = append(out, d)
	}
	return out, nil
}

// words turns a JSON value x86sim uses for "why" into text: a string as it is, an object's reason, else its JSON.
func words(v json.RawMessage) string {
	if len(v) == 0 || string(v) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(v, &s) == nil {
		return s
	}
	var m map[string]any
	if json.Unmarshal(v, &m) == nil {
		for _, k := range []string{"reason", "why", "message", "detail"} {
			if t, ok := m[k].(string); ok && t != "" {
				return t
			}
		}
	}
	return string(v)
}

// Capacity reads x86sim's limits (may one more device start, and why not) and, from its pool estimate, how many
// more devices fit in memory now.
func (x *X86Sim) Capacity(ctx context.Context) (Capacity, error) {
	var l struct {
		Status struct {
			CanBoot bool              `json:"can_boot"`
			Reasons []json.RawMessage `json:"reasons"`
			Waiting []json.RawMessage `json:"waiting"`
			Limits  struct {
				MaxDevices float64 `json:"max_devices"`
				MaxLoad    float64 `json:"max_load"`
				MinFreeMB  float64 `json:"min_free_mb"`
			} `json:"limits"`
			Usage struct {
				Load1          float64           `json:"load1"`
				MemAvailableMB float64           `json:"mem_available_mb"`
				NProc          float64           `json:"nproc"`
				Running        []json.RawMessage `json:"running"`
				Starting       []json.RawMessage `json:"starting"`
			} `json:"usage"`
		} `json:"status"`
	}
	if err := x.call(ctx, http.MethodGet, "/api/limits", nil, &l); err != nil {
		return Capacity{}, err
	}
	s := l.Status
	c := Capacity{CanStart: s.CanBoot, MaxDevices: int(s.Limits.MaxDevices), Running: len(s.Usage.Running), Starting: len(s.Usage.Starting),
		Waiting: len(s.Waiting), MemAvailableMB: s.Usage.MemAvailableMB, MinFreeMB: s.Limits.MinFreeMB, Load: s.Usage.Load1, MaxLoad: s.Limits.MaxLoad,
		CPUs: int(s.Usage.NProc)}
	for _, r := range s.Reasons {
		if w := words(r); w != "" {
			c.Reasons = append(c.Reasons, w)
		}
	}
	// the pool estimate knows what one more device costs; without it the room stays unknown (not zero)
	var pools []struct {
		RoomFor *float64 `json:"room_for"`
		CostMB  float64  `json:"cost_mb"`
	}
	if err := x.call(ctx, http.MethodGet, "/api/hub/pools", nil, &pools); err == nil && len(pools) > 0 {
		c.DeviceCostMB = pools[0].CostMB
		if pools[0].RoomFor != nil {
			n := int(*pools[0].RoomFor)
			c.RoomFor = &n
		}
	}
	return c, nil
}
