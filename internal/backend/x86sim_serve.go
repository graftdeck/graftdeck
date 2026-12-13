package backend

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/graftdeck/graftdeck/internal/store"
)

// X86SimServe is x86sim's own server (`x86sim serve`): the device UI (live screen with touch, keys and buttons), the MCP
// endpoint agents use, and the audit of their calls. Graftdeck talks to its HTTP API with the server's control token, read
// from the tokens file through the backend's shell (the token never leaves Graftdeck's memory and is never logged).
type X86SimServe struct {
	URL        string // e.g. http://127.0.0.1:7381 (as Graftdeck reaches it)
	Listen     string // e.g. 0.0.0.0:7380 (where it listens on x86sim's side; used to start it)
	TokensFile string // e.g. ~/.config/x86sim/serve-tokens.json (as the shell sees it)
	LogFile    string // where a serve Graftdeck started writes its output

	mu    sync.Mutex
	token string
}

func (x *X86Sim) serve() (*X86SimServe, error) {
	if x.Serve == nil || x.Serve.URL == "" {
		return nil, ErrUnsupported{Backend: "x86sim", Op: "reach x86sim serve", Why: "backend.x86sim.serve.url is not set"}
	}
	return x.Serve, nil
}

// Only the leading home directory expands in the engine shell.
func shellPath(p string) string {
	if suffix, ok := strings.CutPrefix(p, "~/"); ok {
		return `"${HOME:?}"/` + shellQuote(suffix)
	}
	return shellQuote(p)
}

func refuseRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func (x *X86Sim) serveToken(ctx context.Context, refresh bool) (string, error) {
	s, err := x.serve()
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.token != "" && !refresh {
		return s.token, nil
	}
	out, code, err := x.sh(ctx, "cat "+shellPath(s.TokensFile), nil, nil)
	if err == nil && code != 0 {
		err = fmt.Errorf("reading %s exited %d (is x86sim serve set up?)", s.TokensFile, code)
	}
	if err != nil {
		return "", err
	}
	tok, err := controlToken([]byte(out))
	if err != nil {
		return "", fmt.Errorf("%s: %w", s.TokensFile, err)
	}
	s.token = tok
	return tok, nil
}

// controlToken picks the control token out of serve-tokens.json: [{"token":..., "role":"control", "phone":null}, ...].
func controlToken(b []byte) (string, error) {
	var l []struct {
		Token string  `json:"token"`
		Role  string  `json:"role"`
		Phone *string `json:"phone"`
	}
	if err := json.Unmarshal(b, &l); err != nil {
		return "", fmt.Errorf("not the tokens list x86sim writes: %w", err)
	}
	for _, e := range l {
		if e.Role == "control" && e.Phone == nil && e.Token != "" {
			return e.Token, nil
		}
	}
	return "", errors.New("no control token in it")
}

// call does one API request with the control token; a 401 re-reads the token once (x86sim serve rotate).
func (x *X86Sim) call(ctx context.Context, method, p string, body any, out any) error {
	s, err := x.serve()
	if err != nil {
		return err
	}
	hc := http.Client{Timeout: 60 * time.Second, CheckRedirect: refuseRedirect}
	for attempt := 0; attempt < 2; attempt++ {
		tok, err := x.serveToken(ctx, attempt > 0)
		if err != nil {
			return err
		}
		var rd io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rd = bytes.NewReader(b)
		}
		req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(s.URL, "/")+p, rd)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		if method != http.MethodGet {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-X86sim", "1") // x86sim's guard for state-changing calls
		}
		resp, err := hc.Do(req)
		if err != nil {
			return fmt.Errorf("x86sim serve %s %s: %w", method, p, err)
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			continue
		}
		if resp.StatusCode/100 != 2 {
			return fmt.Errorf("x86sim serve %s %s: %d %s", method, p, resp.StatusCode, truncate(strings.TrimSpace(string(b)), 300))
		}
		if out != nil {
			if err := json.Unmarshal(b, out); err != nil {
				return fmt.Errorf("x86sim serve %s %s: %w", method, p, err)
			}
		}
		return nil
	}
	return fmt.Errorf("x86sim serve %s %s: token refused", method, p)
}

func (x *X86Sim) DeviceUI() string {
	if x.Serve == nil {
		return ""
	}
	return x.Serve.URL
}

// EnsureDeviceUI starts `x86sim serve` in the background when its API does not answer, and waits until it does.
func (x *X86Sim) EnsureDeviceUI(ctx context.Context) error {
	s, err := x.serve()
	if err != nil {
		return err
	}
	var me map[string]any
	if err := x.call(ctx, http.MethodGet, "/api/me", nil, &me); err == nil {
		return nil
	}
	// x86sim's own background mode detaches properly (a shell's `nohup … &` left the exec session open through
	// limactl). Under FEX its parent check reports "exited" although the server runs, so the answer of /api/me below
	// decides, not the exit code; the output goes to LogFile.
	logf := shellPath(s.LogFile)
	cmd := fmt.Sprintf(`mkdir -p "$(dirname %s)" && %s serve --bg --listen %s > %s 2>&1 < /dev/null; true`, logf, shellQuote(x.shellBin()), shellQuote(s.Listen), logf)
	sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	_, _, err = x.sh(sctx, cmd, nil, nil)
	cancel()
	x.log.Info("x86sim serve started", "event", "x86sim.serve.start", "listen", s.Listen, "err", errString(err))
	deadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
		if err := x.call(ctx, http.MethodGet, "/api/me", nil, &me); err == nil {
			return nil
		}
	}
	return fmt.Errorf("x86sim serve did not answer at %s within 45 s (its log: %s)", s.URL, s.LogFile)
}

type linkResp struct {
	Expires int64 `json:"expires"`
	URLs    []struct {
		Kind string `json:"kind"`
		URL  string `json:"url"`
	} `json:"urls"`
}

// LiveLink makes an expiring control link for one device (live screen, touch, keys), or for the whole device UI when
// d.ID is empty, labelled so it can be revoked.
func (x *X86Sim) LiveLink(ctx context.Context, d Device, label string, ttl time.Duration, control bool) (LiveLink, error) {
	ctx, done, err := x.poolDeviceContext(ctx, d.ID)
	if err != nil {
		return LiveLink{}, err
	}
	defer done()
	if deadline, pooled := ctx.Value(poolDeadlineKey{}).(time.Time); pooled {
		// The engine sets the expiry when it receives the request. Leave time
		// for that call so even a link from a crashed Graftdeck expires first.
		ttl = min(ttl, time.Until(deadline)-x.pool.quick)
		if ttl < time.Second {
			return LiveLink{}, errors.New("x86sim pool lease is too close to expiry for a live link")
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, x.pool.quick)
		defer cancel()
	}
	var r linkResp
	role := "view"
	if control {
		role = "control"
	}
	body := map[string]any{"role": role, "ttl_s": int(ttl.Seconds()), "label": label}
	if d.ID != "" { // no device: the whole device UI (x86sim's hub: every device, runtimes, pools, settings)
		body["phone"] = d.ID
	}
	if err := x.call(ctx, http.MethodPost, "/api/links", body, &r); err != nil {
		return LiveLink{}, err
	}
	return linkFrom(r)
}

func linkFrom(r linkResp) (LiveLink, error) {
	for _, u := range r.URLs {
		if u.Kind != "local" && len(r.URLs) > 1 {
			continue
		}
		pu, err := url.Parse(u.URL)
		if err != nil {
			return LiveLink{}, err
		}
		if pu.IsAbs() && pu.Host != "" && pu.Path == "" {
			pu.Path = "/"
		}
		if pu.IsAbs() && (pu.Host == "" || pu.Scheme != "http" && pu.Scheme != "https") ||
			pu.Host != "" && !pu.IsAbs() || pu.User != nil || strings.Contains(u.URL, "#") || !validLinkPath(pu.Path) {
			return LiveLink{}, errors.New("invalid engine link path")
		}
		p := pu.EscapedPath()
		if pu.RawQuery != "" {
			p += "?" + pu.RawQuery
		}
		return LiveLink{Path: p, Expires: time.Unix(r.Expires, 0).UTC()}, nil
	}
	return LiveLink{}, errors.New("x86sim serve returned no link")
}

// RevokeLinks ends every link of the device whose label is label or starts with label+"-" (x86sim stores it as
// "link:<label>").
func (x *X86Sim) RevokeLinks(ctx context.Context, d Device, label string) error {
	var links []struct {
		ID    string `json:"id"`
		Label string `json:"label"`
		Phone string `json:"phone"`
	}
	if err := x.call(ctx, http.MethodGet, "/api/links", nil, &links); err != nil {
		return err
	}
	var errs []string
	for _, l := range links {
		lb := strings.TrimPrefix(l.Label, "link:")
		if strings.TrimPrefix(l.Phone, "device-a64-") == strings.TrimPrefix(d.ID, "device-a64-") &&
			(lb == label || strings.HasPrefix(lb, label+"-")) {
			if err := x.RevokeLink(ctx, l.ID); err != nil {
				errs = append(errs, err.Error())
			}
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// Devices reads every phone x86sim has, with its state, CPU and memory.
func (x *X86Sim) Devices(ctx context.Context) ([]DeviceState, error) {
	var r json.RawMessage
	if err := x.call(ctx, http.MethodGet, "/api/phones", nil, &r); err != nil {
		return nil, err
	}
	ds, err := parsePhones(r)
	out := ds[:0]
	for _, d := range ds {
		if _, _, template := poolNamespace(d.ID); !template {
			out = append(out, d)
		}
	}
	return out, err
}

func parsePhones(b []byte) ([]DeviceState, error) {
	var r struct {
		Phones []struct {
			Name     string   `json:"name"`
			Model    string   `json:"model"`
			OS       string   `json:"os"`
			State    string   `json:"state"`
			CPUPct   float64  `json:"cpu_pct"`
			MemoryMB float64  `json:"memory_mb"`
			UptimeMS *float64 `json:"uptime_ms"`
			GPU      *struct {
				Name string `json:"name"`
			} `json:"gpu"`
		} `json:"phones"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	out := make([]DeviceState, 0, len(r.Phones))
	for _, p := range r.Phones {
		d := DeviceState{ID: p.Name, Model: p.Model, OS: p.OS, State: p.State, Running: p.State == "running",
			CPUPct: p.CPUPct, MemoryMB: p.MemoryMB}
		if p.UptimeMS != nil {
			d.UptimeMS = int64(*p.UptimeMS)
		}
		if p.GPU != nil {
			d.GPU = p.GPU.Name
		}
		out = append(out, d)
	}
	return out, nil
}

// Audit reads x86sim's record of MCP calls.
func (x *X86Sim) Audit(ctx context.Context) ([]AuditEntry, error) {
	var r json.RawMessage
	if err := x.call(ctx, http.MethodGet, "/api/mcp/audit", nil, &r); err != nil {
		return nil, err
	}
	return parseAudit(r)
}

func parseAudit(b []byte) ([]AuditEntry, error) {
	var r struct {
		Entries []struct {
			T       float64 `json:"t"`
			Tool    string  `json:"tool"`
			Event   string  `json:"event"`
			Phone   string  `json:"phone"`
			Who     string  `json:"who"`
			Session string  `json:"session"`
			Scope   string  `json:"scope"`
			OK      *bool   `json:"ok"`
			MS      int64   `json:"ms"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	out := make([]AuditEntry, 0, len(r.Entries))
	for _, e := range r.Entries {
		sec := int64(e.T)
		out = append(out, AuditEntry{Time: time.Unix(sec, int64((e.T-float64(sec))*1e9)).UTC(), Tool: e.Tool, Event: e.Event,
			Device: e.Phone, Who: e.Who, Session: e.Session, Scope: e.Scope, OK: e.OK, MS: e.MS})
	}
	return out, nil
}

// ListApps, Terminate and Uninstall use x86sim's simctl-like commands.
func (x *X86Sim) ListApps(ctx context.Context, d Device) ([]App, error) {
	out, err := x.deviceSim(ctx, d, "listapps", "--json")
	if err != nil {
		return nil, err
	}
	return parseListApps([]byte(out))
}

func (x *X86Sim) Terminate(ctx context.Context, d Device, bundleID string) error {
	if err := validBundleID(bundleID); err != nil {
		return err
	}
	_, err := x.deviceSim(ctx, d, "terminate", bundleID)
	return err
}

func (x *X86Sim) Uninstall(ctx context.Context, d Device, bundleID string) error {
	if err := validBundleID(bundleID); err != nil {
		return err
	}
	_, err := x.deviceSim(ctx, d, "uninstall", bundleID)
	return err
}

func (x *X86Sim) poolFollowContext(ctx context.Context, phone string) (context.Context, func(), error) {
	check := func() error {
		unlock, err := lockX86SimPoolDevice(x.poolReleaseLockPath(phone), false)
		if err == nil {
			unlock()
		}
		return err
	}
	if err := check(); err != nil {
		return ctx, nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		tick := time.NewTicker(x.pool.lockRetry)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if check() != nil {
					cancel()
					return
				}
			}
		}
	}()
	return ctx, cancel, nil
}

func (x *X86Sim) followPoolLog(ctx context.Context, line string, w io.Writer) (int, error) {
	argv := append(append([]string{}, x.Shell...), line)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.WaitDelay = x.pool.quick
	if w != nil {
		writer := &lockedWriter{w: w}
		cmd.Stdout, cmd.Stderr = writer, writer
	}
	configurePoolLogCancel(cmd)
	// Killing the command cannot interrupt a copy goroutine already in
	// ResponseWriter.Write. Join the interrupt before the handler returns.
	if stream, ok := w.(interface{ Interrupt() }); ok {
		done := make(chan struct{})
		stop := context.AfterFunc(ctx, func() { stream.Interrupt(); close(done) })
		defer func() {
			if !stop() {
				<-done
			}
		}()
	}
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), nil
	}
	return 0, err
}

// AppLog runs `x86sim logs BUNDLEID` (the app's os_log and its last crash report, symbolicated). With follow it keeps
// streaming; the shell side is bounded by LogFollow so an abandoned follower ends by itself even if the exec client
// (nerdctl exec) is killed without the process inside noticing.
func (x *X86Sim) AppLog(ctx context.Context, d Device, bundleID string, lines int, follow bool, w io.Writer) error {
	if err := validBundleID(bundleID); err != nil {
		return err
	}
	ctx, done, err := x.poolDeviceContext(ctx, d.ID)
	if err != nil {
		return err
	}
	defer done()
	args := fmt.Sprintf("%s --phone %s logs %s --lines %d", shellQuote(x.shellBin()), shellQuote(d.ID), shellQuote(bundleID), lines)
	run := func(ctx context.Context, line string, w io.Writer) (int, error) {
		_, code, err := x.sh(ctx, line, nil, w)
		return code, err
	}
	if follow {
		limit := int(x.LogFollow.Seconds())
		if limit <= 0 {
			limit = 600
		}
		timeout := "timeout"
		if deadline, pooled := ctx.Value(poolDeadlineKey{}).(time.Time); pooled {
			limit = min(limit, int(time.Until(deadline).Seconds()))
			if limit < 1 {
				return errors.New("x86sim pool lease is too close to expiry to follow app logs")
			}
			phone, _ := x.pooledPhone(d.ID)
			var finish func()
			ctx, finish, err = x.poolFollowContext(ctx, phone)
			if err != nil {
				return err
			}
			defer finish()
			run = x.followPoolLog
			// Keep the timeout and the follower in the group canceled by the backend.
			timeout = "timeout --foreground"
		}
		// coreutils timeout bounds a remote follower after its exec client exits.
		args = fmt.Sprintf("$(command -v timeout >/dev/null && echo %s %d) %s --follow", timeout, limit, args)
		if timeout != "timeout" {
			args = "exec " + args
		}
	}
	code, err := run(ctx, args+" 2>&1", w)
	if err == nil && code != 0 && code != 124 && ctx.Err() == nil { // 124: timeout ended the follow
		err = fmt.Errorf("x86sim logs %s exited %d", bundleID, code)
	}
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// RecordStart records the screen in the background into the session workspace; RecordStop stops it and streams the MP4.
func (x *X86Sim) RecordStart(ctx context.Context, d Device, maxSecs int) error {
	ctx, done, err := x.poolDeviceContext(ctx, d.ID)
	if err != nil {
		return err
	}
	defer done()
	if deadline, pooled := ctx.Value(poolDeadlineKey{}).(time.Time); pooled {
		limit := int((time.Until(deadline) - x.pool.quick).Seconds())
		if maxSecs <= 0 || maxSecs > limit {
			maxSecs = limit
		}
		if maxSecs < 1 {
			return errors.New("x86sim pool lease is too close to expiry to record")
		}
	}
	p, err := x.recordPath(ctx, d)
	if err != nil {
		return err
	}
	_, err = x.sim(ctx, nil, "--phone", d.ID, "record", "start", p, "--max", fmt.Sprint(maxSecs))
	return err
}

func (x *X86Sim) RecordStop(ctx context.Context, d Device, w io.Writer) error {
	ctx, done, err := x.poolDeviceContext(ctx, d.ID)
	if err != nil {
		return err
	}
	defer done()
	if _, err := x.sim(ctx, nil, "--phone", d.ID, "record", "stop"); err != nil {
		return err
	}
	p, err := x.recordPath(ctx, d)
	if err != nil {
		return err
	}
	// the encoder finishes the file after stop returns; wait until its size stops changing (at most 20 s)
	cmd := fmt.Sprintf(`p=%s; a=-1; for i in $(seq 1 40); do b=$(stat -c %%s "$p" 2>/dev/null || echo -1); [ "$b" -gt 0 ] && [ "$b" = "$a" ] && break; a=$b; sleep 0.5; done; cat "$p" && rm -f "$p"`, shellQuote(p))
	_, code, err := x.sh(ctx, cmd, nil, w)
	if err == nil && code != 0 {
		err = fmt.Errorf("reading the recording exited %d", code)
	}
	return err
}

func (x *X86Sim) recordPath(ctx context.Context, d Device) (string, error) {
	ws, err := x.workspaceDir(ctx)
	if err != nil {
		return "", err
	}
	key := d.ID
	if _, pooled := x.pooledPhone(d.ID); pooled {
		id := leaseSession(ctx)
		if !store.ValidID(id) {
			return "", errors.New("recording a pooled phone requires a valid session ID")
		}
		key = id
	}
	return path.Join(ws, ".record-"+key+".mp4"), nil
}

var (
	_ AppManager   = (*X86Sim)(nil)
	_ DeviceLister = (*X86Sim)(nil)
	_ LiveViewer   = (*X86Sim)(nil)
	_ Auditor      = (*X86Sim)(nil)
	_ AppLogger    = (*X86Sim)(nil)
	_ Recorder     = (*X86Sim)(nil)
)

func (x *X86Sim) Models(ctx context.Context) ([]string, error) {
	out, err := x.sim(ctx, nil, "device", "models")
	if err != nil {
		return nil, err
	}
	return parseModels(out), nil
}

func (x *X86Sim) StartDevice(ctx context.Context, id string) error {
	if err := validBundleID(id); err != nil {
		return fmt.Errorf("device %w", err)
	}
	return x.boot(ctx, Device{ID: id}, false)
}

func (x *X86Sim) StopDevice(ctx context.Context, id string) error {
	if err := validBundleID(id); err != nil {
		return fmt.Errorf("device %w", err)
	}
	_, err := x.sim(ctx, nil, "stop", id)
	return err
}

// Toolchain: x86sim's version and AOT image (serve's hub state), installed runtimes, and `x86sim dev status`.
func (x *X86Sim) Toolchain(ctx context.Context) (ToolchainInfo, error) {
	ti := ToolchainInfo{Runtimes: []Runtime{},
		XcodeSource: "x86sim builds its SDK from an Xcode .xip you download: x86sim dev setup sdk --xip Xcode_<version>.xip"}
	out, _ := x.sim(ctx, nil, "dev", "status")
	ti.Checks = parseDevStatus(out)
	if x.pool != nil {
		if _, recorded := x.poolOwner(); recorded || x.pool.Size > 0 {
			status, err := x.PoolStatus(ctx)
			if err != nil || strings.HasPrefix(status.Note, poolAdoption) {
				ti.Checks = append(ti.Checks, Check{Name: "Pool ownership", Status: "check", Detail: poolAdoption, Fix: "Verify engine access and the template before changing the ownership record."})
			}
		}
	}
	for _, c := range ti.Checks {
		// "Apple's xcresulttool (from Xcode.xip, in a phone) Xcode 27.2 (27B52): xcresulttool" names the Xcode the
		// SDK came from
		if m := xcodeRe.FindString(c.Name + " " + c.Detail); m != "" && ti.Xcode == "" {
			ti.Xcode = m
		}
	}
	for _, c := range ti.Checks {
		if c.Name == "iOS SDK" && c.Status == "ok" {
			ti.SDKReady = true
			if ti.Xcode == "" && c.Detail != "" {
				ti.Xcode = "SDK: " + c.Detail
			}
		}
	}
	if x.Serve != nil && x.Serve.URL != "" {
		var rt struct {
			Installed []struct {
				Title   string `json:"title"`
				Build   string `json:"build"`
				Devices int    `json:"devices"`
				Scope   string `json:"scope"`
			} `json:"installed"`
		}
		if err := x.call(ctx, http.MethodGet, "/api/hub/runtimes", nil, &rt); err == nil {
			for _, r := range rt.Installed {
				ti.Runtimes = append(ti.Runtimes, Runtime{Name: r.Title, Build: r.Build, Devices: r.Devices, Note: r.Scope})
			}
		}
		var st struct {
			MemoryMB float64 `json:"memory_mb"`
			Update   struct {
				Version string `json:"version"`
			} `json:"update"`
			AOT struct {
				Progress struct {
					State string `json:"state"`
				} `json:"progress"`
			} `json:"aot"`
		}
		if err := x.call(ctx, http.MethodGet, "/api/hub/state", nil, &st); err == nil {
			ti.Version = "x86sim " + st.Update.Version
			ti.Checks = append(ti.Checks, x.aotCheck(ctx, st.AOT.Progress.State))
		}
	}
	// x86sim's own checks do not cover what its screen recording needs (seen 11 Dec: "ffmpeg: No such file")
	if o, _, err := x.sh(ctx, `command -v ffmpeg || echo missing`, nil, nil); err == nil {
		if strings.TrimSpace(o) == "missing" {
			ti.Checks = append(ti.Checks, Check{Status: "missing", Name: "Screen recording", Detail: "ffmpeg is not installed: recordings fail",
				Fix: "sudo apt install ffmpeg"})
		} else {
			ti.Checks = append(ti.Checks, Check{Status: "ok", Name: "Screen recording", Detail: "ffmpeg " + strings.TrimSpace(o)})
		}
	}
	ti.Checks = mergeChecks(ti.Checks, x.buildToolChecks(ctx))
	if len(ti.Runtimes) == 0 {
		// x86sim serve is down: read the installed runtimes' folders (ios-27.2-24B8117-arm64)
		if o, _, err := x.sh(ctx, `ls -1 "$HOME/.local/share/x86sim/runtimes" 2>/dev/null`, nil, nil); err == nil {
			ti.Runtimes = append(ti.Runtimes, runtimesFromDirs(o)...)
		}
	}
	out, _, _ = x.sh(ctx, "nproc; awk '/MemTotal|MemAvailable/{print $2}' /proc/meminfo; . /etc/os-release && echo \"$PRETTY_NAME $(uname -m)\"", nil, nil)
	l := strings.Split(strings.TrimSpace(out), "\n")
	if len(l) >= 4 {
		fmt.Sscan(l[0], &ti.Host.CPUs)
		var tot, avail float64
		fmt.Sscan(l[1], &tot)
		fmt.Sscan(l[2], &avail)
		ti.Host.MemoryMB, ti.Host.FreeMB, ti.Host.OS = tot/1024, avail/1024, l[3]
	}
	return ti, nil
}

// App builds and tests need host tools and XCTest platform files beyond x86sim's own checks.
const x86BuildTools = `
if command -v rsvg-convert >/dev/null; then echo "svg ok"; else echo "svg missing"; fi
# x86sim's actool decodes HEIC with heif-convert. libheif 1.17 and newer (Ubuntu 24.04) decode HEVC only with the
# libde265 plugin; older ones without a plugins folder have the decoder built in.
lib=${GRAFTDECK_CHECK_LIBDIR:-/usr/lib}
found() { for f in "$@"; do [ -e "$f" ] && return 0; done; return 1; }
if ! command -v heif-convert >/dev/null; then echo "heic missing"
elif found "$lib"/*/libheif/plugins/libheif-libde265.so "$lib"/libheif/plugins/libheif-libde265.so; then echo "heic ok"
elif found "$lib"/*/libheif/plugins "$lib"/libheif/plugins; then echo "heic missing"
else echo "heic ok"; fi

react_native_status=optional
if command -v npm >/dev/null && command -v ninja >/dev/null && node_version=$(node --version 2>/dev/null); then
  node_major=${node_version#v}
  if [ "${node_major%%.*}" -ge 22 ] 2>/dev/null; then react_native_status=ok; fi
fi
echo "react-native $react_native_status"

flutter_status=optional
if { command -v flutter >/dev/null || [ -n "${FLUTTER:-}" ]; } && command -v rsync >/dev/null; then
  flutter_status=ok
  # Ubuntu 24.04 ships some LLVM tools under -18 names; x86sim expects unversioned names.
  for tool in llvm-strip llvm-otool llvm-install-name-tool llvm-ar; do
    if command -v "$tool" >/dev/null; then continue
    elif command -v "$tool-18" >/dev/null; then flutter_status=versioned
    else flutter_status=optional; break; fi
  done
  # Flutter on Linux has no iOS engine until flutter precache --ios (a build stopped at "No xcframework found")
  if [ "$flutter_status" != optional ]; then
    f=${FLUTTER:-$(command -v flutter)}
    f=$(readlink -f "$f" 2>/dev/null || echo "$f") # ~/.local/bin/flutter is often a link into the SDK
    root=${f%/*}; root=${root%/*}
    [ -d "$root/bin/cache/artifacts/engine/ios/Flutter.xcframework" ] || flutter_status=precache
  fi
fi
echo "flutter $flutter_status"

# x86sim's pool devices opt in to KSM, which shares their identical memory pages once root turns it on
ksm=${GRAFTDECK_CHECK_KSM:-/sys/kernel/mm/ksm}
if [ -r "$ksm/run" ] && read -r run < "$ksm/run"; then
  if [ "$run" = 1 ]; then
    sharing=0; [ -r "$ksm/pages_sharing" ] && read -r sharing < "$ksm/pages_sharing"
    page=$(getconf PAGESIZE 2>/dev/null || echo 4096)
    echo "ksm on $((sharing * page / 1048576))"
  else echo "ksm off"; fi
fi

# XcodeGen reads its default build settings (SettingPresets) from next to its binary or from a resource bundle there;
# x86sim's Linux build of it (XcodeGen 2.49.0) copies only bundles named .bundle, which SwiftPM on Linux does not make
xcodegen=${XDG_DATA_HOME:-$HOME/.local/share}/omarchy-apple-dev/xcodegen/current
if [ -x "$xcodegen/xcodegen" ] && [ ! -f "$xcodegen/SettingPresets/base.yml" ] &&
  [ ! -f "$xcodegen/XcodeGen_XcodeGenKit.bundle/SettingPresets/base.yml" ]; then echo "xcodegen presets missing"; fi

x=iPhoneSimulator.platform/Developer/Library/Frameworks/XCTest.framework
for d in "${X86SIM_XCTEST_PLATFORMS:-}" "$HOME/.local/share/x86sim/sdks" "$HOME/.swiftpm/swift-sdks/darwin.artifactbundle/Developer/Platforms" "$HOME/.config/swiftpm/swift-sdks/darwin.artifactbundle/Developer/Platforms"; do
  [ -n "$d" ] && [ -d "$d/$x" ] && { echo "xctest ok"; exit 0; }
done
echo "xctest missing"
`

func (x *X86Sim) buildToolChecks(ctx context.Context) []Check {
	out, _, err := x.sh(ctx, x86BuildTools, nil, nil)
	if err != nil {
		return nil
	}
	checks := parseBuildTools(out)
	// Merged pages are shared between the devices of every organization: one that writes to a page another's device
	// also has pays for a copy, so its code can time what the other device holds. As with the apps reset, only a
	// confirmed single organization keeps that within itself.
	if i := slices.IndexFunc(checks, func(c Check) bool { return c.Name == ksmCheck && c.Status == "ok" }); i >= 0 &&
		x.pool != nil && x.pool.singleOrganization != nil && x.pool.singleOrganization() == "" {
		checks[i].Status = "warn"
		checks[i].Detail += ". This installation has more than one organization (or cannot confirm one): their pool devices " +
			"share these pages, and one organization's code can learn by timing what another's device holds in memory"
		checks[i].Fix = ksmOffFix
	}
	return checks
}

const (
	ksmCheck = "Shared device memory (KSM)"
	// the name of x86sim's own XcodeGen row in dev status
	xcodegenCheck = "XcodeGen"
	// install.ps1 writes the same file; install.sh names this command. 100 pages a scan, x86sim's idle rate: at 1000,
	// cold launches in an Android Emulator on the same WSL took 1.7-3.7 s while KSM merged (1.4-2.2 s without it),
	// since the Emulator's QEMU offers its guest memory to KSM too; at 100 they took 1.5-2.1 s while it merged (a
	// Windows 11 test PC, 13 Dec 2026). Merging then starts later.
	ksmOnFix = `printf 'w /sys/kernel/mm/ksm/pages_to_scan - - - - 100\nw /sys/kernel/mm/ksm/run - - - - 1\n' | sudo tee /etc/tmpfiles.d/graftdeck-ksm.conf >/dev/null && sudo systemd-tmpfiles --create /etc/tmpfiles.d/graftdeck-ksm.conf`
	// writing run 0 into the file, rather than removing it, keeps it off when the installer runs again
	ksmOffFix = `printf 'w /sys/kernel/mm/ksm/run - - - - 0\n' | sudo tee /etc/tmpfiles.d/graftdeck-ksm.conf >/dev/null && echo 2 | sudo tee /sys/kernel/mm/ksm/run`
	// Without its default build settings XcodeGen warns `No "base" settings found` and gives a project.yml target no
	// PRODUCT_NAME: the build makes an unnamed .app and xcodebuild stops at "Multiple commands produce '.../.app'"
	// (exit 65; a Windows 11 test PC, 13 Dec 2026, where these 31 files from XcodeGen's own 2.49.0 sources fixed it).
	// This fetches them for the installed version (its folder is xcodegen-<version>) into a folder next to the binary,
	// moves them into place only once they are complete and match the checksum Graftdeck knows for that version (a
	// SettingPresets without base.yml is set aside; the checksum is of the files, since GitHub does not promise the same
	// archive bytes, and a tag can be moved) and does nothing when they are there or XcodeGen is not installed. install.sh and install.ps1 run the same line, so it has
	// no quotes (install.ps1 passes it to wsl.exe, which takes no double quotes) and splits no path (IFS= and set -f);
	// it runs in a subshell, so pasted into a terminal it does not exit the shell.
	xcodegenPresetsFix = `( IFS=; set -f; r=${XDG_DATA_HOME:-$HOME/.local/share}/omarchy-apple-dev/xcodegen; v=$(readlink $r/current); v=${v#xcodegen-}; d=$r/xcodegen-$v; case $(printf %s ${v:-x} | tr -d 0-9.) in ?*) exit 0;; esac; [ -x $d/xcodegen ] && [ ! -f $d/SettingPresets/base.yml ] && [ ! -f $d/XcodeGen_XcodeGenKit.bundle/SettingPresets/base.yml ] || exit 0; case $v in 2.49.0) h=bba12aa09bb01d0a2e47741124071b7ec166a55a936c2aa56398f85f5fb7012d;; *) h=;; esac; h=${GRAFTDECK_XCODEGEN_PRESETS_SHA256:-$h}; case $h in ?*) ;; *) echo Graftdeck has no checksum for the default build settings of XcodeGen $v: update Graftdeck >&2; exit 1;; esac; t=$(mktemp -d $d/.SettingPresets.XXXXXX) || exit 1; curl -q -fsSL --proto =https --max-time 300 -o $t/src.tar.gz https://codeload.github.com/yonaskolb/XcodeGen/tar.gz/refs/tags/$v && tar -xzf $t/src.tar.gz -C $t XcodeGen-$v/SettingPresets && [ -f $t/XcodeGen-$v/SettingPresets/base.yml ] && { c=$(cd $t/XcodeGen-$v/SettingPresets && find . ! -type f ! -type d | grep -q . && echo links; find . -type f -exec sha256sum {} + | LC_ALL=C sort -k2 | sha256sum); [ ${c%% *} = $h ] || { echo The default build settings of XcodeGen $v do not match their checksum >&2; false; }; } && { [ ! -e $d/SettingPresets ] || mv $d/SettingPresets $t/old; } && mv $t/XcodeGen-$v/SettingPresets $d/SettingPresets && echo Added the default build settings of XcodeGen $v to $d/SettingPresets; s=$?; rm -rf $t; exit $s )`
)

// mergeChecks appends more to checks, except the XcodeGen check: it takes the place of x86sim's own XcodeGen row
// from dev status, after that row's detail (the version there), so Engines lists XcodeGen once.
func mergeChecks(checks, more []Check) []Check {
	for _, c := range more {
		i := -1
		if c.Name == xcodegenCheck {
			i = slices.IndexFunc(checks, func(d Check) bool { return d.Name == xcodegenCheck })
		}
		if i < 0 {
			checks = append(checks, c)
			continue
		}
		if checks[i].Detail != "" {
			c.Detail = checks[i].Detail + ". " + c.Detail
		}
		checks[i] = c
	}
	return checks
}

func parseBuildTools(out string) []Check {
	const llvmLinkFix = "Link any -18 LLVM tools to their unversioned names in ~/.local/bin (see docs/INSTALL.md)."
	var checks []Check
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if mb, ok := strings.CutPrefix(line, "ksm on "); ok {
			// on or off is the operator's choice, so either state names the command for the other
			checks = append(checks, Check{Status: "ok", Name: ksmCheck, Detail: "On: the kernel shares " + mb + " MB of identical memory pages " +
				"between the programs that offer theirs (x86sim's pool devices; Google's Android Emulator does too). The pool devices of every " +
				"organization share them, so turn it off (this command, or the Windows installer's -Ksm off) when organizations that do not " +
				"trust each other use this host",
				Fix: ksmOffFix})
			continue
		}
		switch line {
		case "ksm off":
			// three idle iPhone 17 Pro used 3,229 MB without it and 2,407 MB after 7 minutes with it, at no CPU cost
			// that /proc/stat could tell from the devices' own (a Windows 11 test PC, 13 Dec 2026)
			checks = append(checks, Check{Status: "optional", Name: ksmCheck, Detail: "Off: each pool device keeps its own copy of the memory pages it has in common with the others " +
				"(with it on, three idle iPhones used 25 % less memory on a Windows 11 test PC). Leave it off for organizations that do not trust each other; " +
				"to turn it on, run this command or the Windows installer with -Ksm on.",
				Fix: ksmOnFix})
		case "svg ok":
			checks = append(checks, Check{Status: "ok", Name: "SVG assets", Detail: "rsvg-convert"})
		case "svg missing":
			checks = append(checks, Check{Status: "missing", Name: "SVG assets", Detail: "rsvg-convert is not installed: asset catalogs with SVG images fail to build (RevenueCat's paywalls have them)",
				Fix: "sudo apt install librsvg2-bin"})
		case "heic ok":
			checks = append(checks, Check{Status: "ok", Name: "HEIC assets", Detail: "libheif's HEVC decoder"})
		case "heic missing":
			checks = append(checks, Check{Status: "missing", Name: "HEIC assets", Detail: "libheif has no HEVC decoder: asset catalogs with HEIC images fail to build (\"Unsupported codec\")",
				Fix: "sudo apt install libheif-examples libheif-plugin-libde265"})
		case "react-native ok":
			checks = append(checks, Check{Status: "ok", Name: "React Native and Expo apps", Detail: "Node.js 22 or newer, npm and ninja"})
		case "react-native optional":
			checks = append(checks, Check{Status: "optional", Name: "React Native and Expo apps", Detail: "Source builds need Node.js 22 or newer, npm and ninja",
				Fix: "Put Node.js 22 or newer and its npm on PATH, then run sudo apt install ninja-build."})
		case "flutter ok":
			checks = append(checks, Check{Status: "ok", Name: "Flutter apps", Detail: "Flutter SDK, LLVM tools and rsync"})
		case "flutter versioned":
			// x86sim calls the unversioned names: until they are linked, Flutter builds fail
			checks = append(checks, Check{Status: "optional", Name: "Flutter apps", Detail: "Some LLVM tools are there only under -18 names", Fix: llvmLinkFix})
		case "flutter precache":
			checks = append(checks, Check{Status: "optional", Name: "Flutter apps", Detail: "Flutter has no iOS engine files yet: builds stop at \"No xcframework found\"",
				Fix: "flutter precache --ios"})
		case "flutter optional":
			checks = append(checks, Check{Status: "optional", Name: "Flutter apps", Detail: "Source builds need the Flutter SDK, LLVM tools and rsync",
				Fix: "Put flutter on PATH or set FLUTTER, then run sudo apt install llvm rsync. " + llvmLinkFix})
		case "xcodegen presets missing":
			checks = append(checks, Check{Status: "warn", Name: xcodegenCheck, Detail: "Its default build settings are missing: an app from a project.yml " +
				"that does not set PRODUCT_NAME builds as an app with no name, and the build fails", Fix: xcodegenPresetsFix})
		case "xctest ok":
			checks = append(checks, Check{Status: "ok", Name: "XCTest", Detail: "XCTest's platform files"})
		case "xctest missing":
			checks = append(checks, Check{Status: "missing", Name: "XCTest", Detail: "XCTest's platform files are not set up: tests cannot run",
				Fix: "Set up the iOS SDK from Xcode (Platforms › iOS), or run: x86sim test fetch-platform ios"})
		}
	}
	return checks
}

var (
	_ Catalog       = (*X86Sim)(nil)
	_ DeviceControl = (*X86Sim)(nil)
	_ Toolchain     = (*X86Sim)(nil)
)

// Extras: x86sim's host check (`check --json`), its limits and their settings, its access links and pools.
func (x *X86Sim) Extras(ctx context.Context) (map[string]any, error) {
	out := map[string]any{}
	var errs []string
	if s, err := x.sim(ctx, nil, "check", "--json"); err == nil || strings.HasPrefix(strings.TrimSpace(s), "{") {
		var v map[string]any
		i := strings.IndexByte(s, '{')
		if i < 0 {
			errs = append(errs, "x86sim check returned no JSON object")
		} else if err := json.Unmarshal([]byte(s[i:]), &v); err != nil {
			errs = append(errs, "x86sim check: "+err.Error())
		} else {
			delete(v, "phones")
			out["check"] = v
		}
	} else {
		errs = append(errs, "check: "+err.Error())
	}
	if x.Serve != nil && x.Serve.URL != "" {
		for key, p := range map[string]string{"limits": "/api/limits", "links": "/api/links", "pools": "/api/hub/pools", "state": "/api/hub/state"} {
			var v any
			if err := x.call(ctx, http.MethodGet, p, nil, &v); err == nil {
				if key == "links" {
					links, _ := v.([]any)
					valid := links[:0]
					for _, item := range links {
						link, _ := item.(map[string]any)
						id, _ := link["id"].(string)
						if ValidLinkID(id) {
							valid = append(valid, item)
						}
					}
					v = valid
				}
				out[key] = v
			} else {
				errs = append(errs, key+": "+err.Error())
			}
		}
	}
	if len(errs) > 0 {
		out["errors"] = errs
	}
	return out, nil
}

var linkIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

func ValidLinkID(id string) bool { return linkIDRe.MatchString(id) }

func (x *X86Sim) RevokeLink(ctx context.Context, id string) error {
	if !ValidLinkID(id) {
		return errors.New("invalid link id")
	}
	return x.call(ctx, http.MethodPost, "/api/links/revoke", map[string]string{"id": id}, nil)
}

var (
	_ Extras      = (*X86Sim)(nil)
	_ LinkManager = (*X86Sim)(nil)
)

var xcodeRe = regexp.MustCompile(`Xcode \d+(\.\d+)*( \([0-9A-Za-z]+\))?`)

// runtimesFromDirs reads x86sim's runtime folder names: <platform>-<version>-<build>-<arch>.
func runtimesFromDirs(ls string) []Runtime {
	var out []Runtime
	for _, d := range strings.Fields(ls) {
		p := strings.Split(d, "-")
		if len(p) < 3 {
			continue
		}
		plat := map[string]string{"ios": "iOS", "tvos": "tvOS", "watchos": "watchOS", "xros": "visionOS"}[p[0]]
		if plat == "" {
			continue
		}
		out = append(out, Runtime{Name: plat + " " + p[1], Build: p[2], Note: "installed (folder " + d + ")"})
	}
	return out
}

func (x *X86Sim) AppFingerprint(ctx context.Context, app string) (string, error) {
	out, code, err := x.sh(ctx, fingerprintCmd(app), nil, nil)
	if err == nil && code != 0 {
		err = fmt.Errorf("fingerprint of %s exited %d", app, code)
	}
	return strings.TrimSpace(out), err
}

var _ Fingerprinter = (*X86Sim)(nil)

func validLinkPath(p string) bool {
	for part := range strings.SplitSeq(p, "/") {
		if part == ".." || part == "." {
			return false
		}
	}
	return strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "//") && !strings.Contains(p, "\\")
}

// RelayURL takes only the path and query from an engine link.
func RelayURL(base, link string) (string, error) {
	origin, err := url.Parse(base)
	if err != nil || origin.Host == "" || origin.User != nil || (origin.Scheme != "http" && origin.Scheme != "https") {
		return "", errors.New("invalid relay URL")
	}
	ref, err := url.Parse(link)
	if err != nil || ref.IsAbs() || ref.Host != "" || strings.Contains(link, "#") || !strings.HasPrefix(link, "/") || !validLinkPath(ref.Path) {
		return "", errors.New("invalid relay link path")
	}
	// The reverse proxy may mount the relay below a path prefix.
	prefix := strings.TrimRight(origin.EscapedPath(), "/")
	origin.RawPath = prefix + ref.EscapedPath()
	origin.Path, _ = url.PathUnescape(origin.RawPath)
	origin.RawQuery, origin.ForceQuery = ref.RawQuery, ref.ForceQuery
	return origin.String(), nil
}

var aotChunksRe = regexp.MustCompile(`(\d+) chunks: (\d+) up to date, (\d+) stale, (\d+) missing`)

// aotCheck tells whether the pre-translated image is complete. The hub's progress state is only set once a
// pre-translation ran since `x86sim serve` started; with none it is empty although the image may be whole (seen on a
// Windows 11 test PC, 12 Dec 2026: "pre-translated code: " with `x86sim aot status` reporting 1427 of 1427 up to
// date). Then `x86sim aot status` decides. Devices run much slower without the image (each program is translated as
// it runs), so an incomplete one is worth a line on the Engines page.
func (x *X86Sim) aotCheck(ctx context.Context, state string) Check {
	c := Check{Name: "AOT image", Status: "check", Detail: "pre-translated code: " + state}
	if state == "done" {
		c.Status = "ok"
		return c
	}
	if state != "" {
		return c // building, paused or failed: the hub's own word
	}
	out, err := x.sim(ctx, nil, "aot", "status")
	m := aotChunksRe.FindStringSubmatch(out)
	if err != nil || m == nil {
		c.Detail = "pre-translated code: unknown (x86sim aot status gave no chunk counts)"
		return c
	}
	c.Detail = fmt.Sprintf("pre-translated code: %s of %s chunks up to date, %s stale, %s missing", m[2], m[1], m[3], m[4])
	if m[3] == "0" && m[4] == "0" {
		c.Status = "ok"
	} else {
		c.Fix = "x86sim aot build (or Engines › Pre-translation): devices run slower until it is complete"
	}
	return c
}
