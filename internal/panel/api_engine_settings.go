package panel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/store"
)

type engineKind struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Backend  string `json:"backend"`
	Platform string `json:"platform"`
	Enabled  bool   `json:"enabled"`
	Blocked  bool   `json:"blocked"`
}

var engineKinds = []engineKind{
	{ID: "x86sim", Label: "iOS · x86sim", Backend: "x86sim", Platform: "ios"},
	{ID: config.AndroidCuttlefish, Label: "Android · Cuttlefish", Backend: "android", Platform: "android"},
	{ID: config.AndroidEmulatorEngine, Label: "Android · Emulator", Backend: "android", Platform: "android"},
	{ID: config.AndroidPhysicalEngine, Label: "Android · Physical phones", Backend: "android", Platform: "android"},
	{ID: "xnulinux", Label: "macOS · xnulinux", Backend: "xnulinux", Platform: "ios"},
}

func (s *Server) activeConfig() config.Config {
	if s.ConfigJSON != nil {
		if c, ok := s.ConfigJSON().(config.Config); ok {
			return c
		}
	}
	return config.Default()
}

func kindForBackend(name string, c config.Config) engineKind {
	for _, kind := range engineKinds {
		if name == kind.Backend && (name != "android" || kind.ID == c.Backend.Android.Engine) {
			return kind
		}
	}
	return engineKind{Backend: name, Label: name, Platform: "ios"}
}

func (s *Server) engineSettings(w http.ResponseWriter, r *http.Request) {
	file, err := config.ReadFile(s.ConfigFile)
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	c, err := config.Parse(file)
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	kinds := slices.Clone(engineKinds)
	for i := range kinds {
		k := &kinds[i]
		k.Enabled = slices.Contains(c.Backend.Enabled, k.Backend) && kindForBackend(k.Backend, c).ID == k.ID
		k.Blocked = k.Backend == "android" && !k.Enabled && slices.Contains(c.Backend.Enabled, "android")
	}
	android := c.Backend.Android
	x := c.Backend.XNULinux
	p, _ := c.ResolvedX86SimPool()
	var pools []poolSetting
	if slices.Contains(c.Backend.Enabled, "x86sim") {
		pools = append(pools, poolSetting{"x86sim", kindForBackend("x86sim", c).Label, p.Size, 0})
	}
	if slices.Contains(c.Backend.Enabled, "android") {
		pools = append(pools, poolSetting{"android", kindForBackend("android", c).Label, android.Pool.Size, android.MaxInstances})
	}
	var memory float64
	if s.Host != nil {
		memory = s.Host.Read().MemTotalMB
	}
	open := map[string]int{}
	if live, err := s.Manager.Store.List(true); err == nil {
		for _, x := range live {
			open[x.Backend]++
		}
	}
	writeJSON(w, map[string]any{
		"kinds": kinds, "pools": pools, "pool_memory": c.Panel.PoolMemory, "host_memory_mib": memory,
		"host_os": runtime.GOOS, "host_arch": runtime.GOARCH, "open_devices": open,
		"cuttlefish":     map[string]string{"build": android.Build, "image_dir": android.ImageDir, "sdk_dir": android.SDKDir},
		"emulator":       map[string]string{"sdk_root": android.Emulator.SDKRoot, "system_image": android.Emulator.SystemImage, "sdk_dir": android.SDKDir},
		"xnulinux":       map[string]string{"host": x.Host, "user": x.User, "key_file": x.KeyFile, "jump": x.Jump, "linux_host": x.LinuxHost},
		"defaults":       map[string]string{"platform": c.Session.DefaultPlatform, "ios_engine": c.Session.DefaultIOSEngine, "ios_model": c.Session.DefaultDevice, "android_model": android.DefaultModel},
		"android_models": android.Models,
	})
}

type poolSetting struct {
	Backend string `json:"backend"`
	Label   string `json:"label"`
	Size    int    `json:"size"`
	Max     int    `json:"max,omitempty"`
}

type addEngineRequest struct {
	Kind        string  `json:"kind"`
	Switch      bool    `json:"switch"` // replace the other Android engine in the one Android slot
	Build       *string `json:"build"`
	ImageDir    *string `json:"image_dir"`
	SDKDir      *string `json:"sdk_dir"`
	SDKRoot     *string `json:"sdk_root"`
	SystemImage *string `json:"system_image"`
	Host        *string `json:"host"`
	User        *string `json:"user"`
	KeyFile     *string `json:"key_file"`
	Jump        *string `json:"jump"`
	LinuxHost   *string `json:"linux_host"`

	// hostMemoryMiB is this host's memory, when known: an Android engine switch turns the pool back on with it
	hostMemoryMiB float64
}

// poolFits is true when one ready Android device fits in this host's memory beside the iOS pool, by the installer's
// estimate (panel.pool_memory); unknown memory never fits.
func (req addEngineRequest) poolFits(c config.Config) bool {
	m := c.Panel.PoolMemory
	ios, _ := c.ResolvedX86SimPool()
	need := float64(m.ReserveMiB + m.AndroidMiB)
	if slices.Contains(c.Backend.Enabled, "x86sim") {
		need += float64(ios.Size * m.IOSMiB)
	}
	return req.hostMemoryMiB > 0 && need <= req.hostMemoryMiB
}

type setting struct {
	key   string
	value any
}

func editSettings(file []byte, changes ...setting) ([]byte, error) {
	for _, change := range changes {
		env := "GRAFTDECK_" + strings.ToUpper(strings.ReplaceAll(change.key, ".", "_"))
		if _, ok := os.LookupEnv(env); ok {
			return nil, fmt.Errorf("%s is managed by the service environment; change %s there", change.key, env)
		}
		var err error
		file, err = config.SetFileField(file, change.key, change.value)
		if err != nil {
			return nil, err
		}
	}
	return file, nil
}

var sshName = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]*$`)

func validSSHHost(value string) bool { return net.ParseIP(value) != nil || sshName.MatchString(value) }

func validSSHTarget(value string, allowPort bool) bool {
	if value == "" {
		return true
	}
	if user, host, ok := strings.Cut(value, "@"); ok {
		if !sshName.MatchString(user) {
			return false
		}
		value = host
	}
	if allowPort {
		if host, port, err := net.SplitHostPort(value); err == nil {
			p, err := strconv.ParseUint(port, 10, 16)
			return err == nil && p > 0 && validSSHHost(host)
		}
	}
	return validSSHHost(value)
}

func (req addEngineRequest) engine() (engineKind, error) {
	i := slices.IndexFunc(engineKinds, func(k engineKind) bool { return k.ID == req.Kind })
	if i == -1 {
		return engineKind{}, errors.New("choose x86sim, cuttlefish, emulator, physical or xnulinux")
	}
	return engineKinds[i], nil
}

// inUse says whether the request names an engine this installation already runs: then it changes that engine's
// settings. The panel had no way to do that, so an Emulator enabled without its SDK root (a Windows PC, 13 Dec 2026)
// could only be fixed by editing graftdeck.json by hand.
func (req addEngineRequest) inUse(file []byte) bool {
	kind, err := req.engine()
	if err != nil {
		return false
	}
	c, err := config.Parse(file)
	return err == nil && slices.Contains(c.Backend.Enabled, kind.Backend) && kindForBackend(kind.Backend, c).ID == kind.ID
}

func (req addEngineRequest) apply(file []byte) ([]byte, error) {
	kind, err := req.engine()
	if err != nil {
		return nil, err
	}
	current, err := config.Parse(file)
	if err != nil {
		return nil, err
	}
	var changes []setting
	update := false
	switch {
	case !slices.Contains(current.Backend.Enabled, kind.Backend):
		// Without a file list, Parse supplies backend.kind. editSettings rejects environment-managed lists.
		changes = append(changes, setting{"backend.enabled", append(current.Backend.Enabled, kind.Backend)})
	case kind.Backend == "android" && kindForBackend("android", current).ID != kind.ID:
		if !req.Switch {
			return nil, errors.New("this installation has one Android engine slot, and it is in use: switch the Android engine instead")
		}
	default:
		update = true
	}
	if req.Switch && kind.Backend != "android" {
		return nil, errors.New("only the Android engine can be switched")
	}
	for _, field := range []struct {
		kind, key string
		value     *string
	}{
		{config.AndroidCuttlefish, "backend.android.build", req.Build},
		{config.AndroidCuttlefish, "backend.android.image_dir", req.ImageDir},
		{"android", "backend.android.sdk_dir", req.SDKDir},
		{config.AndroidEmulatorEngine, "backend.android.emulator.sdk_root", req.SDKRoot},
		{config.AndroidEmulatorEngine, "backend.android.emulator.system_image", req.SystemImage},
		{"xnulinux", "backend.xnulinux.host", req.Host},
		{"xnulinux", "backend.xnulinux.user", req.User},
		{"xnulinux", "backend.xnulinux.key_file", req.KeyFile},
		{"xnulinux", "backend.xnulinux.jump", req.Jump},
		{"xnulinux", "backend.xnulinux.linux_host", req.LinuxHost},
	} {
		if field.value == nil {
			continue
		}
		if field.kind != kind.ID && field.kind != kind.Backend {
			return nil, fmt.Errorf("%s does not apply to %s", field.key, kind.Label)
		}
		changes = append(changes, setting{field.key, *field.value})
	}
	if kind.Backend == "android" {
		changes = append(changes, setting{"backend.android.engine", kind.ID})
	}
	if req.Switch && kind.Backend == "android" && kind.ID != config.AndroidPhysicalEngine && current.Backend.Android.Pool.Size == 0 && req.poolFits(current) {
		// A switch needs the pool at 0 first and nothing turned it back on, so every session on the new engine booted
		// its device (31-37 s on the Emulator on the test PC, 13 Dec 2026, against 0.19 s from a ready one). Keep one
		// ready device when the installer's memory estimate leaves room for it.
		changes = append(changes, setting{"backend.android.pool.size", 1})
	}
	if kind.ID == "x86sim" && current.Panel.DeviceListen != "" && current.Backend.X86Sim.Serve.URL == "" {
		// Use the configured local listener so the relay can start x86sim and connect its live screen.
		if host, port, err := net.SplitHostPort(current.Backend.X86Sim.Serve.Listen); err == nil {
			if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
				changes = append(changes, setting{"backend.x86sim.serve.url", "http://" + net.JoinHostPort(host, port)})
			}
		}
	}
	file, err = editSettings(file, changes...)
	if err != nil {
		return nil, err
	}
	c, err := config.Parse(file)
	if err != nil {
		return nil, err
	}
	if update && reflect.DeepEqual(c, current) {
		return nil, errors.New("this engine is already enabled with these settings")
	}
	if kind.ID == "xnulinux" {
		x := c.Backend.XNULinux
		if !validSSHHost(x.Host) || !sshName.MatchString(x.User) || (req.Jump != nil && !validSSHTarget(x.Jump, true)) ||
			(req.LinuxHost != nil && !validSSHTarget(x.LinuxHost, false)) ||
			strings.ContainsAny(x.KeyFile, "\x00\r\n") || (x.KeyFile != "" && !filepath.IsAbs(x.KeyFile)) {
			return nil, errors.New("use a hostname, SSH alias or IP address, an SSH user name, and an absolute private-key path if provided")
		}
		for _, pattern := range x.StderrIgnore {
			if _, err := regexp.Compile(pattern); err != nil {
				return nil, fmt.Errorf("backend.xnulinux.stderr_ignore: %w", err)
			}
		}
	}
	if kind.ID == "x86sim" {
		if _, err := time.ParseDuration(c.Backend.X86Sim.BootWait); err != nil {
			return nil, fmt.Errorf("backend.x86sim.boot_wait: %w", err)
		}
	}
	return file, nil
}

func decodeSettings(w http.ResponseWriter, r *http.Request, v any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, panelJSONBytes))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		badRequest(w, "body: "+err.Error())
		return false
	}
	if err := d.Decode(new(any)); err != io.EOF {
		badRequest(w, "body must contain one JSON object")
		return false
	}
	return true
}

// settingsProbe uses the same read-only methods as Engines and Platforms. It does not start
// engines, fetch images, or run any of the returned remediation commands.
func settingsProbe(ctx context.Context, c config.Config, kind string) []backend.Check {
	var checks []backend.Check
	var b interface {
		Health(context.Context) (map[string]string, error)
		Toolchain(context.Context) (backend.ToolchainInfo, error)
	}
	switch kind {
	case config.AndroidCuttlefish, config.AndroidEmulatorEngine, config.AndroidPhysicalEngine:
		b = backend.NewAndroid(c.Backend.Android, filepath.Join(c.Paths.Home, "android"), c.Session.SyncGit, int64(c.Uploads.InspectBytes))
	case "x86sim":
		x := c.Backend.X86Sim
		sim := backend.NewX86Sim(x.Command, x.Shell, x.Workspace, config.Dur(x.BootWait))
		sim.ShellBin = x.ShellBin
		b = sim
	case "xnulinux":
		x := c.Backend.XNULinux
		host := backend.NewXNULinux(x.Host, x.User, x.KeyFile, x.Jump, x.Workspace)
		host.SSHOpts = x.SSHOptions
		host.LinuxHost, host.ConfFile, host.Service = x.LinuxHost, x.ConfFile, x.Service
		if x.HostMode == config.XNUHostVMApple {
			host.VMApple = backend.NewVMApple(x.VMApple) // its Toolchain checks run vmapple-cli doctor and probe
		} else if x.LinuxHost != "" || x.Jump != "" {
			check := backend.Check{Name: "xnulinux kernel module", Status: "ok"}
			if state, err := host.HostedStatus(ctx); err != nil {
				check.Status, check.Detail = "missing", err.Error()
			} else if !state.ModuleLoaded {
				check.Status, check.Detail = "missing", "The Linux host answered over SSH. Load the xnu module after configuring the macOS disk and memory carve-out."
			} else {
				check.Detail = "The xnu module is loaded on the Linux host."
			}
			checks = append(checks, check)
		}
		b = host
	}
	if kind == "x86sim" {
		check := backend.Check{Name: "x86sim host", Status: "ok", Fix: "x86sim check"}
		if _, err := b.Health(ctx); err != nil {
			check.Status, check.Detail = "missing", err.Error()
		}
		checks = append(checks, check, backend.Check{Name: "Darling setup", Status: "check", Fix: "x86sim aot setup check\nx86sim aot setup install-darling"},
			backend.Check{Name: "iOS SDK", Status: "check", Detail: "Use an Xcode archive you already downloaded. Replace the archive name with its path.", Fix: "x86sim dev setup sdk --xip Xcode.xip"})
	}
	if kind == "xnulinux" && c.Backend.XNULinux.HostMode != config.XNUHostVMApple {
		checks = append(checks, backend.Check{Name: "Linux host requirements", Status: "check",
			Detail: "On the xnulinux Linux host, verify arm64, pointer authentication, 4 KiB pages and at least 16 GiB RAM. Set up the kernel module and macOS system disk before connecting.",
			Fix:    "uname -m; grep -w paca /proc/cpuinfo; getconf PAGESIZE; free -h"})
		checks = append(checks, backend.Check{Name: "Hosted macOS Xcode", Status: "check",
			Detail: "Run on the hosted macOS over SSH as the configured user.", Fix: "xcodebuild -version; xcrun simctl list runtimes"})
	}
	ti, err := b.Toolchain(ctx)
	if err != nil {
		checks = append(checks, backend.Check{Name: "Toolchain", Status: "missing", Detail: err.Error()})
	}
	if kind == "xnulinux" && err == nil {
		checks = append(checks, backend.Check{Name: "Hosted macOS", Status: "ok", Detail: ti.Xcode})
	}
	return append(checks, ti.Checks...)
}

func (s *Server) checkEngineSettings(w http.ResponseWriter, r *http.Request) {
	var req addEngineRequest
	if !decodeSettings(w, r, &req) {
		return
	}
	file, err := config.ReadFile(s.ConfigFile)
	if err == nil {
		file, err = req.apply(file)
	}
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	c, err := config.Parse(file)
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), config.Dur(c.Panel.EngineTimeout))
	defer cancel()
	checks := settingsProbe(ctx, c, req.Kind)
	for i := range checks {
		check := &checks[i]
		check.Name = check.Name[:min(len(check.Name), c.Panel.EngineCheckBytes)]
		check.Detail = check.Detail[:min(len(check.Detail), c.Panel.EngineCheckBytes)]
		if len(check.Fix) > c.Panel.EngineCheckBytes {
			check.Fix = "" // a partial command would be misleading
		}
	}
	writeJSON(w, map[string]any{"checks": checks})
}

func (s *Server) saveEngineSettings(w http.ResponseWriter, r *http.Request, action, target string, detail map[string]string, edit func([]byte) ([]byte, error)) {
	c, err := config.UpdateFile(s.ConfigFile, edit)
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	s.audit(r, principalOf(r), "", action, target, detail)
	s.log.Info("engine settings saved", "event", action, "target", target)
	writeJSON(w, map[string]any{"saved": true, "restart_required": true, "can_restart": s.Restart != nil, "restart_command": c.Panel.RestartCommand})
}

func (s *Server) addEngine(w http.ResponseWriter, r *http.Request) {
	var req addEngineRequest
	if !decodeSettings(w, r, &req) {
		return
	}
	if s.Host != nil {
		req.hostMemoryMiB = s.Host.Read().MemTotalMB
	}
	file, err := config.ReadFile(s.ConfigFile)
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	action, doing := "config.engine.add", ""
	switch {
	case req.inUse(file):
		// Devices made under the old settings would be left to an engine that no longer matches them.
		action, doing = "config.engine.update", "changing the settings of"
	case req.Switch:
		action, doing = "config.engine.switch", "switching"
	}
	if doing != "" {
		_, err = req.apply(file) // a request that cannot apply says why before anything is checked
		if err == nil {
			kind, _ := req.engine()
			err = s.engineIdle(r.Context(), kind.Backend, doing)
		}
		if err != nil {
			badRequest(w, err.Error())
			return
		}
	}
	s.saveEngineSettings(w, r, action, req.Kind, nil, req.apply)
}

// engineIdle refuses to change an engine that still has devices: after the restart nothing would own them. The pool
// size is read from the file, so turning ready devices off and restarting comes first.
func (s *Server) engineIdle(ctx context.Context, name, doing string) error {
	file, err := config.ReadFile(s.ConfigFile)
	if err != nil {
		return err
	}
	c, err := config.Parse(file)
	if err != nil {
		return err
	}
	label := kindForBackend(name, c).Label
	if live, err := s.Manager.Store.List(true); err != nil {
		return err
	} else if n := len(slices.DeleteFunc(live, func(x *store.Session) bool { return x.Backend != name })); n > 0 {
		return fmt.Errorf("close the %d open %s device(s) before %s this engine", n, label, doing)
	}
	size := 0
	switch name {
	case "android":
		size = c.Backend.Android.Pool.Size
	case "x86sim":
		p, _ := c.ResolvedX86SimPool()
		size = p.Size
	}
	if size > 0 {
		return fmt.Errorf("turn off ready devices for %s first: set Pool size to 0, restart Graftdeck, then come back", label)
	}
	if name != "android" {
		return nil
	}
	b, err := s.Manager.Backend(name)
	lister, ok := b.(backend.DeviceLister)
	if err != nil || !ok {
		return nil // not running in this process: nothing of it is left to stop
	}
	ctx, cancel := context.WithTimeout(ctx, config.Dur(c.Panel.EngineTimeout))
	defer cancel()
	devices, err := lister.Devices(ctx)
	if err != nil {
		return fmt.Errorf("could not list %s devices: %w", label, err)
	}
	if len(devices) > 0 {
		return fmt.Errorf("%d %s device(s) still run. A ready device stops a minute or so after a restart with Pool size 0; try again then", len(devices), label)
	}
	return nil
}

func (s *Server) removeEngine(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Backend string `json:"backend"`
	}
	if !decodeSettings(w, r, &req) {
		return
	}
	file, err := config.ReadFile(s.ConfigFile)
	if err == nil {
		_, err = removeEngineSettings(file, req.Backend)
	}
	if err == nil {
		err = s.engineIdle(r.Context(), req.Backend, "removing")
	}
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	s.saveEngineSettings(w, r, "config.engine.remove", req.Backend, nil, func(file []byte) ([]byte, error) { return removeEngineSettings(file, req.Backend) })
}

// removeEngineSettings takes an engine out of backend.enabled and moves the defaults that named it to what is left.
func removeEngineSettings(file []byte, name string) ([]byte, error) {
	c, err := config.Parse(file)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(c.Backend.Enabled, name) {
		return nil, errors.New("this engine is not enabled")
	}
	left := slices.DeleteFunc(slices.Clone(c.Backend.Enabled), func(b string) bool { return b == name })
	if len(left) == 0 {
		return nil, errors.New("keep at least one engine: add another engine before removing this one")
	}
	changes := []setting{{"backend.enabled", left}}
	if c.Backend.Kind == name {
		changes = append(changes, setting{"backend.kind", left[0]})
	}
	if c.Session.DefaultIOSEngine == name {
		changes = append(changes, setting{"session.default_ios_engine", ""})
	}
	ios := slices.ContainsFunc(left, func(b string) bool { return b != "android" })
	if p := c.Session.DefaultPlatform; (p == "android" && name == "android") || (p == "ios" && !ios) {
		changes = append(changes, setting{"session.default_platform", ""})
	}
	return editSettings(file, changes...)
}

func (s *Server) setPoolSize(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Backend string `json:"backend"`
		Size    *int   `json:"size"`
	}
	if !decodeSettings(w, r, &req) {
		return
	}
	if req.Size == nil || (req.Backend != "x86sim" && req.Backend != "android") {
		badRequest(w, "choose an engine with a pool and enter its size")
		return
	}
	s.saveEngineSettings(w, r, "config.pool.set", req.Backend, map[string]string{"size": strconv.Itoa(*req.Size)}, func(file []byte) ([]byte, error) {
		c, err := config.Parse(file)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(c.Backend.Enabled, req.Backend) {
			return nil, errors.New("the engine is not enabled")
		}
		changes := []setting{{"backend." + req.Backend + ".pool.size", *req.Size}}
		if req.Backend == "x86sim" && *req.Size == 0 && c.Session.WarmPool > 0 {
			changes = append(changes, setting{"session.warm_pool", 0})
		}
		return editSettings(file, changes...)
	})
}

func (s *Server) setDeviceDefaults(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Platform     *string `json:"platform"`
		IOSEngine    *string `json:"ios_engine"`
		IOSModel     *string `json:"ios_model"`
		AndroidModel *string `json:"android_model"`
	}
	if !decodeSettings(w, r, &req) {
		return
	}
	var changes []setting
	for _, field := range []struct {
		key   string
		value *string
	}{
		{"session.default_platform", req.Platform},
		{"session.default_ios_engine", req.IOSEngine},
		{"session.default_device", req.IOSModel},
		{"backend.android.default_model", req.AndroidModel},
	} {
		if field.value != nil {
			changes = append(changes, setting{field.key, *field.value})
		}
	}
	if len(changes) == 0 {
		badRequest(w, "enter at least one device default")
		return
	}
	s.saveEngineSettings(w, r, "config.device.defaults", "session", nil, func(file []byte) ([]byte, error) {
		return editSettings(file, changes...)
	})
}
