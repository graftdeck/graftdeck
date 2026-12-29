// Package config loads Graftdeck's single configuration: built-in defaults, then a JSON file, then GRAFTDECK_* environment
// overrides. Nothing else in Graftdeck hard-codes a version, path, port or limit; every package reads it from here.
package config

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/logx"
	"github.com/graftdeck/graftdeck/internal/relay"
)

// Component pins one piece of the toolchain image: its version, where it comes from and its checksum.
type Component struct {
	Version string `json:"version"`
	URL     string `json:"url,omitempty"`    // may contain {version}
	SHA256  string `json:"sha256,omitempty"` // empty = not checked (warned by doctor)
}

// X86SimPool configures the pool name reserved for this installation.
type X86SimPool struct {
	Size           int    `json:"size"`
	Name           string `json:"name"`
	Model          string `json:"model"`
	OS             string `json:"os"`
	Reset          string `json:"reset"`
	Lease          string `json:"lease"`
	RefillEvery    string `json:"refill_every"`
	CommandTimeout string `json:"command_timeout"`
	// TakeWait: when no member is free but one is being reset, a session waits this long for it instead of booting a
	// cold device (an apps reset takes about 3 s, a cold iPhone 110-200 s; a Windows 11 test PC, 12 Dec 2026). 0: never.
	TakeWait    string `json:"take_wait"`
	LockRetry   string `json:"lock_retry"`
	UpTimeout   string `json:"up_timeout"`
	OutputBytes int    `json:"output_bytes"`
	// ConfigurePool also initializes cold-device settings for serve and stdio.
	Saved X86SimSaved `json:"-"`
}

type X86SimSaved struct {
	MaxPerOrg      int    `json:"max_per_org"`
	MaxTotalGB     int64  `json:"max_total_gb"`
	MaxTitleBytes  int    `json:"max_title_bytes"`
	MetadataDir    string `json:"metadata_dir"`
	CommandTimeout string `json:"command_timeout"`
	CopyTimeout    string `json:"copy_timeout"`
}

func (c Config) resolvedX86SimSaved() X86SimSaved {
	s := c.Backend.X86Sim.Saved
	s.MetadataDir = expandHome(s.MetadataDir)
	if s.MetadataDir == "" {
		s.MetadataDir = filepath.Join(expandHome(c.Paths.Home), "saved-x86sim")
		if absolute, err := filepath.Abs(s.MetadataDir); err == nil {
			s.MetadataDir = absolute
		}
	}
	return s
}

func (s X86SimSaved) validate() []string {
	var errs []string
	const prefix = "backend.x86sim.saved."
	if s.MaxPerOrg <= 0 {
		errs = append(errs, prefix+"max_per_org must be positive")
	}
	if s.MaxTotalGB <= 0 || s.MaxTotalGB > math.MaxInt64/1_000_000_000 {
		errs = append(errs, prefix+"max_total_gb must be positive and fit in bytes")
	}
	if s.MaxTitleBytes <= 0 {
		errs = append(errs, prefix+"max_title_bytes must be positive")
	}
	if !filepath.IsAbs(s.MetadataDir) {
		errs = append(errs, prefix+"metadata_dir must be an absolute path")
	}
	for _, v := range []struct{ key, duration string }{
		{"command_timeout", s.CommandTimeout}, {"copy_timeout", s.CopyTimeout},
	} {
		if Dur(v.duration) <= 0 {
			errs = append(errs, prefix+v.key+" must be a positive duration")
		}
	}
	return errs
}

// ResolvedX86SimPool applies the session defaults after file and environment overrides.
func (c Config) ResolvedX86SimPool() (pool X86SimPool, legacySize bool) {
	pool = c.Backend.X86Sim.Pool
	pool.Saved = c.resolvedX86SimSaved()
	if pool.Name == "" {
		home := expandHome(c.Paths.Home)
		if absolute, err := filepath.Abs(home); err == nil {
			home = absolute
		}
		sum := sha256.Sum256([]byte(home))
		// x86sim takes pool names of 1-16 characters of a-z 0-9 - ("graftdeck-" + 12 hex digits was refused on the
		// Windows 11 test PC, 12 Dec 2026: "x86sim pool: pool name: 1-16 of a-z 0-9 -")
		pool.Name = fmt.Sprintf("gd%x", sum[:6])
	}
	if pool.Model == "" {
		pool.Model = c.Session.DefaultDevice
	}
	if pool.Size == 0 && c.Session.WarmPool > 0 {
		pool.Size = c.Session.WarmPool
		legacySize = true
	}
	return pool, legacySize
}

// X86SimPoolName reports whether a name is one x86sim accepts for a pool (0.13.0: "1-16 of a-z 0-9 -").
func X86SimPoolName(name string) bool { return x86simPoolName.MatchString(name) }

var (
	x86simPoolName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,15}$`)
	x86simPoolOS   = regexp.MustCompile(`^[0-9]+\.[0-9]+(\.[0-9]+)?$`)
)

func (c Config) validateX86SimPool() []string {
	p, _ := c.ResolvedX86SimPool()
	var errs []string
	const prefix = "backend.x86sim.pool."
	if c.Session.WarmPool < 0 {
		errs = append(errs, "session.warm_pool must be nonnegative")
	}
	if p.Size < 0 {
		errs = append(errs, prefix+"size must be nonnegative")
	}
	if !X86SimPoolName(p.Name) {
		errs = append(errs, prefix+"name must be 1–16 characters (a-z, 0-9 or hyphen) and start with a lowercase ASCII letter or digit")
	}
	if (p.Size > 0 && p.Model == "") || (p.Model != "" && (strings.TrimSpace(p.Model) != p.Model || strings.HasPrefix(p.Model, "-") || strings.ContainsAny(p.Model, "\x00\r\n"))) {
		errs = append(errs, prefix+"model must be a device model or use session.default_device")
	}
	if p.OS != "" && !x86simPoolOS.MatchString(p.OS) {
		errs = append(errs, prefix+"os must be empty or an iOS version such as 27.2")
	}
	switch p.Reset {
	case "erase", "apps", "restart":
	default:
		errs = append(errs, prefix+"reset must be erase, apps or restart (apps and restart are single-organization modes)")
	}
	for name, value := range map[string]string{
		"refill_every": p.RefillEvery, "command_timeout": p.CommandTimeout, "lock_retry": p.LockRetry, "up_timeout": p.UpTimeout,
	} {
		if d, err := time.ParseDuration(value); err != nil || d <= 0 {
			errs = append(errs, prefix+name+" must be a positive duration")
		}
	}
	if d, err := time.ParseDuration(p.TakeWait); err != nil || d < 0 || d > 10*time.Minute {
		errs = append(errs, prefix+"take_wait must be a duration from 0 to 10m")
	}
	if lease, err := time.ParseDuration(p.Lease); err != nil || lease < time.Second || lease%time.Second != 0 {
		errs = append(errs, prefix+"lease must be a positive whole number of seconds (e.g. 15m)")
	} else if check := Dur(c.Session.DeviceCheck); p.Size > 0 && (check <= 0 || lease <= check || lease-check <= Dur(p.CommandTimeout)) {
		errs = append(errs, prefix+"lease must exceed session.device_check plus command_timeout, with a positive device_check")
	}
	if p.OutputBytes <= 0 {
		errs = append(errs, prefix+"output_bytes must be positive")
	}
	return errs
}

// AndroidSettings adds installation policy to the two engines' shared settings.
type AndroidSettings struct {
	Android
	SourceBuilds        string `json:"source_builds"`
	LiveGrantRecheck    string `json:"live_grant_recheck"`
	MaxPasteSteps       int    `json:"max_paste_steps"`
	MaxCodecConfigBytes int    `json:"max_codec_config_bytes"`
	// Maestro is the maestro command on the engine host for session_test flows ("" = off). A flow's runScript and
	// http commands run there, so source_builds must permit it as for Gradle.
	Maestro string `json:"maestro"`
}

func (a AndroidSettings) validate() []string {
	errs := a.Android.validate()
	if strings.ContainsAny(a.Maestro, "\x00\r\n") {
		errs = append(errs, "backend.android.maestro must be one command path")
	}
	switch a.SourceBuilds {
	case "single-team", "on", "off":
	default:
		errs = append(errs, "backend.android.source_builds must be single-team, on or off")
	}
	if d, err := time.ParseDuration(a.LiveGrantRecheck); err != nil || d <= 0 {
		errs = append(errs, "backend.android.live_grant_recheck must be a positive Go duration")
	}
	if a.MaxPasteSteps < 1 || a.MaxPasteSteps > 1024 {
		errs = append(errs, "backend.android.max_paste_steps must be between 1 and 1024")
	}
	if a.MaxCodecConfigBytes < 1 || a.MaxCodecConfigBytes > 64<<20 {
		errs = append(errs, "backend.android.max_codec_config_bytes must be between 1 and 67108864")
	}
	return errs
}

// Config is the whole of Graftdeck's settings. Field names are the JSON keys; env overrides use
// GRAFTDECK_<SECTION>_<FIELD> in upper case (GRAFTDECK_PANEL_LISTEN, GRAFTDECK_SESSION_CPUS, ...).
type Config struct {
	Name string `json:"name"` // product/CLI name shown in the UI and logs (working title, changeable)

	Paths struct {
		Home      string `json:"home"`      // state root; everything below defaults to it
		Xcodes    string `json:"xcodes"`    // drop Xcode_*.xip files here
		Cache     string `json:"cache"`     // prepared Apple parts per Xcode build (never shipped)
		Sessions  string `json:"sessions"`  // live and archived sessions
		Logs      string `json:"logs"`      // Graftdeck's own logs
		Projects  string `json:"projects"`  // projects on the server a session can pick
		Uploads   string `json:"uploads"`   // apps and projects sent from browsers and agents
		Checkouts string `json:"checkouts"` // git repositories fetched for sessions
	} `json:"paths"`

	Engine struct {
		Runtime  string   `json:"runtime"`  // docker | nerdctl | podman
		Platform string   `json:"platform"` // linux/amd64 (x86sim is x86-64 only)
		Image    string   `json:"image"`    // toolchain image name, tag = versions.x86sim
		Security []string `json:"security_opts"`
	} `json:"engine"`

	Versions struct {
		Base             Component `json:"base"` // container base image (ubuntu:24.04 under Rosetta, see docs)
		X86Sim           Component `json:"x86sim"`
		Swift            Component `json:"swift"`
		LibPlist         Component `json:"libplist"`
		LibIMDGlue       Component `json:"libimobiledevice_glue"`
		LibUSBMuxd       Component `json:"libusbmuxd"`
		LibTatsu         Component `json:"libtatsu"`
		LibIMobileDevice Component `json:"libimobiledevice"`
	} `json:"versions"`

	Session struct {
		ProjectKeep      string `json:"project_keep"`       // idle lifetime of a reusable project workspace
		SyncGit          bool   `json:"sync_git"`           // also send .git to the build machine (trusted sources only)
		DefaultXcode     string `json:"default_xcode"`      // e.g. "27.2"; empty = newest ready
		DefaultDevice    string `json:"default_device"`     // e.g. "iPhone 17 Pro"
		DefaultPlatform  string `json:"default_platform"`   // empty follows backend.kind
		DefaultIOSEngine string `json:"default_ios_engine"` // empty follows backend.kind when it runs iOS
		CPUs             string `json:"cpus"`               // per-session CPU limit (container --cpus)
		Memory           string `json:"memory"`             // per-session memory limit (container --memory)
		IdleTimeout      string `json:"idle_timeout"`       // close a ready session unused this long; reap one stuck opening or closing (Go duration)
		MaxLifetime      string `json:"max_lifetime"`       // close a session open this long, busy or not between operations ("0": never)
		TakeOver         string `json:"takeover"`           // how long a person who takes a device over keeps agents from acting on it
		BuildTailBytes   int    `json:"build_tail_bytes"`
		// MaxConcurrent caps live sessions across the installation; 0 (the default) sets no cap of its own, so the
		// engines' room (x86sim's memory and load checks, Android's automatic capacity) and each organization's
		// live_sessions decide how many agents work at once.
		MaxConcurrent int    `json:"max_concurrent"`
		RoomWait      string `json:"room_wait"`
		WarmPool      int    `json:"warm_pool"` // legacy fallback for backend.x86sim.pool.size
		// Deadlines of one step each (Go durations): a step past its deadline fails the run with that step named,
		// instead of hanging (an install or launch on a dead simulator otherwise waits for ever).
		Timeouts struct {
			Sync       string `json:"sync"`
			Build      string `json:"build"`
			Install    string `json:"install"`
			Launch     string `json:"launch"`
			Screenshot string `json:"screenshot"`
			AppAction  string `json:"app_action"` // list, terminate, uninstall an app
			Release    string `json:"release"`
		} `json:"timeouts"`
		// DeviceCheck: how often a live session's device is checked (Go duration); a session whose device stopped
		// is marked lost, so neither an agent nor the panel waits on it.
		DeviceCheck string `json:"device_check"`
		LostClose   string `json:"lost_close"` // grace period before closing a lost session; empty or zero disables it
		// LaunchCheck: how long after a launch the engine is asked whether the app still runs (Go duration). An app
		// that closed by then is reported as a crash with its reason instead of "running". "0" turns the check off.
		LaunchCheck string `json:"launch_check"`
	} `json:"session"`

	// Backend selects and configures the machines that run simulators (see internal/backend).
	Backend struct {
		Kind string `json:"kind"` // the default for new sessions: xnulinux | x86sim | android
		// Enabled: every backend this installation runs (sessions pick one; the panel shows all). Default: [kind].
		Enabled  []string        `json:"enabled"`
		Android  AndroidSettings `json:"android"`
		XNULinux struct {
			Host    string `json:"host"`     // hosted macOS address on the Linux host's xnu0 network
			User    string `json:"user"`     // SSH user in the hosted macOS
			KeyFile string `json:"key_file"` // SSH private key
			Jump    string `json:"jump"`     // optional ssh -J hop (Graftdeck outside the Linux host)
			// SSHOptions: extra ssh arguments, e.g. ["-F", "<lima>/xnuhost/ssh.config"] so Jump can name a Lima VM
			SSHOptions []string `json:"ssh_options"`
			// The Linux host that runs the hosted macOS: its ssh target (default: jump), xnulinux's configuration file,
			// its tools/hosted folder (fb2png.py draws the screen) and its systemd unit ("" when it runs without one).
			LinuxHost     string `json:"linux_host"`
			InputCleanup  string `json:"input_cleanup"`   // time for an input command to exit
			MaxFrameBytes int    `json:"max_frame_bytes"` // largest raw hosted screen in bytes
			ConfFile      string `json:"conf_file"`
			ToolsDir      string `json:"tools_dir"`
			Service       string `json:"service"`
			Workspace     string `json:"workspace"` // session workspaces inside the hosted macOS
			// Simslim: path of simslim (github.com/MobAI-App/simslim) inside the hosted macOS; when set, every new
			// simulator boots slim, with about 170 background services off ("" = stock simulators)
			Simslim string `json:"simslim"`
			// StderrIgnore: regular expressions for stderr lines left out of error messages (lines every Metal
			// client prints in the hosted macOS would otherwise push the real error out of the message)
			StderrIgnore []string `json:"stderr_ignore"`
			// HostMode: how the hosted macOS runs on the Linux host: xnu (xnulinux's kernel module) or vmapple
			// (QEMU's vmapple machine under KVM, started and stopped by Graftdeck with vmapple-cli)
			HostMode string  `json:"host_mode"`
			VMApple  VMApple `json:"vmapple"`
		} `json:"xnulinux"`
		X86Sim struct {
			Command   []string `json:"command"`   // argv that runs x86sim (host or container)
			Shell     []string `json:"shell"`     // argv prefix that runs a shell command next to x86sim
			Workspace string   `json:"workspace"` // session workspaces as x86sim sees them
			BootWait  string   `json:"boot_wait"` // how long `x86sim start --wait` may take (Go duration)
			// BootOffGrace: a device that was starting and is then off for this long was given up by x86sim (its
			// watchdog stops a boot that stalls): opening fails at once with that reason instead of waiting out
			// boot_wait. "0" turns the check off.
			BootOffGrace string `json:"boot_off_grace"`
			// HomeReadyTimeout bounds the wait for labelled app icons after a cold device reaches its home screen.
			HomeReadyTimeout string `json:"home_ready_timeout"`
			HomeReadyPoll    string `json:"home_ready_poll"` // time between accessibility snapshots
			// RuntimeFetchMinFreeGB leaves room for parallel runtime extraction (default 12 GB, 0 disables the check).
			RuntimeFetchMinFreeGB int `json:"runtime_fetch_min_free_gb"`
			// Fidelity of the devices Graftdeck creates: "high" (x86sim's own default, native scale), "fast" (a 3x iPhone
			// drawn at 2x with Reduce Transparency and Reduce Motion), "auto" (fast when the engine renders on the CPU
			// only). Measured on a Windows 11 PC under WSL2 (CPU rendering), 12 Dec 2026, iPhone 17 Pro paging its home
			// screen, each after a restart and 90 s of rest, three runs each: high 17.5/25.0/24.2, fast 19.8/23.2/24.7,
			// high again 19.0/23.2/23.3 frames/s; a frame's copy 2.0-3.6 ms at high, 1.8-2.2 ms at fast. Same frame rate,
			// less work per frame: fast helps a host with many devices, not one device's smoothness. (A first single
			// run that showed 8.9 against 19.9 was taken 30 s after a cold boot with the boot's own work still running.)
			Fidelity string `json:"fidelity"`
			// ShellBin: x86sim as the shell (above) finds it. Boot and Build run through the shell with their output in a
			// file, so a process left running (under FEX: a FEXServer holding the caller's pipes, issue #21) cannot keep
			// the call from returning.
			ShellBin string `json:"shell_bin"`
			// DenyTools: x86sim MCP device tools Graftdeck does not pass on to agents (host-level or destructive ones, and
			// x86sim's own build pipeline: agents build with Graftdeck's session_run so the timeline stays whole).
			DenyTools     []string    `json:"deny_tools"`
			WatchTools    []string    `json:"watch_tools"`
			MCPEventBytes int         `json:"mcp_event_bytes"`
			Pool          X86SimPool  `json:"pool"`
			Saved         X86SimSaved `json:"saved"`
			Automation    Automation  `json:"automation"`
			// LaunchArgs: `x86sim launch` options (default: replace a running copy, record the app's os_log).
			LaunchArgs []string `json:"launch_args"`
			// Serve: x86sim's own server (live screen, touch, keys, MCP for agents, the audit of agent calls).
			Serve struct {
				URL        string `json:"url"`         // where Graftdeck reaches it, e.g. http://127.0.0.1:7381
				Listen     string `json:"listen"`      // where x86sim serve listens on its side (started by Graftdeck if down)
				TokensFile string `json:"tokens_file"` // x86sim's serve-tokens.json as the shell sees it
				LinkTTL    string `json:"link_ttl"`    // lifetime of a per-session screen link (Go duration)
				LogFile    string `json:"log_file"`    // x86sim serve's output, as the shell sees it
			} `json:"serve"`
		} `json:"x86sim"`
	} `json:"backend"`

	Retention struct {
		ArchiveDays  int `json:"archive_days"` // closed sessions kept this long
		MaxArchiveGB int `json:"max_archive_gb"`
	} `json:"retention"`

	Panel struct {
		Listen    string `json:"listen"`     // e.g. 127.0.0.1:7390
		TokenFile string `json:"token_file"` // bearer/cookie token for the panel and the MCP proxy
		// PublicURL: the panel's address as browsers open it (default http://<listen>); used for the Origin check of
		// actions and as the only page allowed to frame the device screen.
		PublicURL        string `json:"public_url"`
		PublicURLDefault bool   `json:"-"` // derived after file and environment overrides
		DeviceURLDefault bool   `json:"-"`
		// WebDriverCORSOrigins allows these exact browser origins on the WebDriver gateway. Empty disables CORS.
		WebDriverCORSOrigins []string `json:"webdriver_cors_origins,omitempty"`
		// DeviceListen: the relay to the backend's device UI (live screen, touch, MCP), e.g. 127.0.0.1:7391; empty
		// = no relay. DevicePublicURL: its address as browsers open it (default http://<device_listen>).
		RelayLogPathBytes  int    `json:"relay_log_path_bytes"`
		RelayErrorInterval string `json:"relay_error_interval"`
		RelayErrorKeys     int    `json:"relay_error_keys"`
		PasswordChecks     int    `json:"password_checks"` // password verifications at once
		StreamRecheck      string `json:"stream_recheck"`  // how often a stream checks the viewer's access
		ControlTTL         string `json:"control_ttl"`     // lifetime of an interactive panel frame
		DeviceListen       string `json:"device_listen"`
		DevicePublicURL    string `json:"device_public_url"`
		// DeviceViewerPath: where the relay serves Graftdeck's own device viewer (one device's screen and a bar of its
		// buttons, without the device server's own page around it): one path segment the device server does not use
		// itself. Empty = a session's live screen opens the device server's own page. DeviceViewerTimeout: how long
		// the relay waits for the device server to confirm a link before it shows the viewer.
		DeviceViewerPath    string `json:"device_viewer_path"`
		DeviceViewerTimeout string `json:"device_viewer_timeout"`
		// AllowExec: a command box in the panel that runs shell commands in the backend. Off by default.
		AllowExec bool `json:"allow_exec"`
		// Refresh: how often the page polls lists and metrics (Go duration).
		Refresh string `json:"refresh"`
		// HealthEvery: how often an engine's health check may run (it costs the engine CPU: x86sim check under
		// emulation takes seconds); pages read the last answer in between.
		HealthEvery string `json:"health_every"`
		// EngineTimeout: the longest an engine query in the background may take (health, toolchain, catalogues);
		// under emulation and with simulators running, x86sim's check can take minutes.
		EngineTimeout    string     `json:"engine_timeout"`
		EngineCheckBytes int        `json:"engine_check_bytes"` // maximum displayed bytes per setup check field
		PoolMemory       PoolMemory `json:"pool_memory"`
		RestartCommand   string     `json:"restart_command"` // operator command when the panel cannot restart
		// PretranslationStall: an engine's pre-translation that makes no progress for this long is shown as stuck
		// (it holds the engine's cache, so installs wait for it), with the way to stop it.
		PretranslationStall string `json:"pretranslation_stall"`
		// HostedTimeout: the longest wait for one picture of, or one batch of mouse and keyboard input to, the system
		// an engine hosts (xnulinux's macOS) from its page under Engines.
		HostedTimeout string `json:"hosted_timeout"`
		// TrustedProxies: reverse proxies (IPs or CIDRs) whose X-Forwarded-For names the visitor (sign-in throttling,
		// audit). Empty: the connection's address is the visitor's.
		TrustedProxies []string `json:"trusted_proxies"`
		// Metrics exposes Prometheus text metrics at GET /metrics: "off" (default), "local" (requests from this
		// machine only, not forwarded by a proxy), or "token" (bearer token of an installation admin).
		Metrics string `json:"metrics"`
	} `json:"panel"`

	// Agents: tokens the owner gives agents for Graftdeck's MCP (panel > Agents).
	Agents struct {
		ClientInfoBytes int    `json:"client_info_bytes"`
		MaxTTLDays      int    `json:"max_ttl_days"` // longest lifetime of a token or an MCP sign-in
		LegacyTTL       string `json:"legacy_ttl"`   // lifetime given to old tokens with no expiry
		OAuthAccess     string `json:"oauth_access"` // lifetime of an access token from the MCP sign-in (refreshed by the client)
		// CIAudience: the aud a GitHub Actions OIDC token must carry to sign in ("" = panel.public_url)
		CIAudience string `json:"ci_audience,omitempty"`
	} `json:"agents"`

	// Update: where `graftdeck update` finds releases (BASE/VERSION, BASE/graftdeck-<os>-<arch>, BASE/SHA256SUMS and
	// its signature BASE/SHA256SUMS.sig), https or a file:/// folder on this machine.
	Update struct {
		URL string `json:"url"`
	} `json:"update"`

	Uploads struct {
		MaxMB           int      `json:"max_mb"`                      // largest file one upload may be
		MaxUnpackedMB   int      `json:"max_unpacked_mb"`             // largest an upload may unpack to
		MaxFiles        int      `json:"max_files"`                   // most files an upload may unpack to
		CloneSizeCheck  string   `json:"clone_size_check"`            // how often to check a growing checkout
		ChunkIdle       string   `json:"chunk_idle"`                  // time without a byte from an upload
		CheckoutBytes   int64    `json:"checkout_bytes"`              // checkout size including .git
		MaxClones       int      `json:"max_clones"`                  // git checkouts at once
		GitAllowedHosts []string `json:"git_allowed_hosts,omitempty"` // exact DNS names or CIDRs allowed to reach restricted IPs
		InspectBytes    int      `json:"inspect_bytes"`               // most bytes read from one project file
		MaxXipMB        int      `json:"max_xip_mb"`                  // largest Xcode .xip the Xcode library takes
		KeepDays        int      `json:"keep_days"`                   // uploads and git checkouts are removed after this (unless a live session uses them)
	} `json:"uploads"`

	Log struct {
		MaxBytes  int    `json:"max_bytes"`
		KeepFiles int    `json:"keep_files"` // rotated copies, in addition to the active log
		Level     string `json:"level"`      // debug | info | warn | error
		Format    string `json:"format"`     // json | text
	} `json:"log"`
}

const (
	DefaultBuildTailBytes = 6000
	DefaultPasswordChecks = 4
	DefaultStreamRecheck  = "30s"
	DefaultControlTTL     = "15m"
	DefaultTakeOver       = "30m"
	DefaultChunkIdle      = "60s"
	DefaultLegacyTTL      = "720h"
	DefaultCloneSizeCheck = "1s"
	DefaultMaxClones      = 2
	DefaultCheckoutBytes  = 8 << 30
	DefaultInspectBytes   = 4 << 20
	DefaultMaxFrameBytes  = 64 << 20
	DefaultInputCleanup   = "1s"
)

const (
	DefaultMCPEventBytes    = 64 << 20
	DefaultHomeReadyTimeout = "20s"
	DefaultHomeReadyPoll    = "500ms"
)

// Default returns the built-in defaults; a config file only needs the keys it changes.
const DefaultProjectKeep = "168h"

func Default() Config {
	var c Config
	c.Name = "Graftdeck"
	home := os.Getenv("GRAFTDECK_HOME")
	if home == "" {
		if h, err := os.UserHomeDir(); err == nil {
			home = filepath.Join(h, ".graftdeck")
		}
	}
	c.Paths.Home = home
	c.Engine.Runtime = "docker"
	c.Engine.Platform = "linux/amd64"
	c.Engine.Image = "graftdeck/toolchain"
	c.Engine.Security = []string{"seccomp=unconfined", "apparmor=unconfined"}
	c.Versions.Base = Component{Version: "ubuntu:24.04"}
	c.Versions.X86Sim = Component{Version: "0.23.0", URL: "https://github.com/x86sim/x86sim/releases/download/v{version}/x86sim-{version}-x86_64.AppImage"}
	c.Versions.Swift = Component{Version: "6.4.3"}
	c.Versions.LibPlist = Component{Version: "2.8.1", URL: "https://github.com/libimobiledevice/libplist/releases/download/{version}/libplist-{version}.tar.bz2"}
	c.Versions.LibIMDGlue = Component{Version: "1.3.3", URL: "https://github.com/libimobiledevice/libimobiledevice-glue/releases/download/{version}/libimobiledevice-glue-{version}.tar.bz2"}
	c.Versions.LibUSBMuxd = Component{Version: "2.1.1", URL: "https://github.com/libimobiledevice/libusbmuxd/releases/download/{version}/libusbmuxd-{version}.tar.bz2"}
	c.Versions.LibTatsu = Component{Version: "1.1.1", URL: "https://github.com/libimobiledevice/libtatsu/releases/download/{version}/libtatsu-{version}.tar.bz2"}
	c.Versions.LibIMobileDevice = Component{Version: "1.4.0", URL: "https://github.com/libimobiledevice/libimobiledevice/releases/download/{version}/libimobiledevice-{version}.tar.bz2"}
	c.Session.DefaultDevice = "iPhone 17 Pro"
	c.Session.CPUs = "4"
	c.Session.Memory = "12g"
	c.Session.IdleTimeout = "2h"
	c.Session.ProjectKeep = DefaultProjectKeep
	c.Session.MaxLifetime = "12h"
	c.Session.TakeOver = DefaultTakeOver
	c.Session.MaxConcurrent = 0
	c.Session.RoomWait = "10m"
	c.Session.BuildTailBytes = DefaultBuildTailBytes
	c.Session.Timeouts.Sync = "5m"
	c.Session.Timeouts.Build = "45m"
	// a device build of a large app is converted at install, and x86sim may first wait for its own pre-translation
	// (seen 11 Dec: a 368 MB app waited on x86sim's AOT lock past a 5-minute deadline)
	c.Session.Timeouts.Install = "20m"
	c.Session.Timeouts.Launch = "3m"
	c.Session.Timeouts.Screenshot = "1m"
	c.Session.Timeouts.AppAction = "2m"
	c.Session.Timeouts.Release = "5m"
	c.Session.DeviceCheck = "15s"
	c.Session.LostClose = "10m"
	c.Session.LaunchCheck = "5s"
	c.Backend.Kind = "xnulinux"
	c.Backend.Android = AndroidSettings{Android: defaultAndroid(), SourceBuilds: "single-team", LiveGrantRecheck: "250ms", MaxPasteSteps: 64, MaxCodecConfigBytes: 64 << 10}
	c.Backend.XNULinux.Host = "192.168.77.37"
	c.Backend.XNULinux.InputCleanup = DefaultInputCleanup
	c.Backend.XNULinux.MaxFrameBytes = DefaultMaxFrameBytes
	c.Backend.XNULinux.User = "root"
	c.Backend.XNULinux.Workspace = "/var/root/graftdeck/sessions"
	c.Backend.XNULinux.StderrIgnore = []string{`^XnuCpuMetal: `, `^metal2vulkan: `}
	c.Backend.XNULinux.ConfFile = "/etc/xnulinux.conf"
	c.Backend.XNULinux.ToolsDir = "/usr/share/xnulinux/tools/hosted"
	c.Backend.XNULinux.Service = "xnulinux"
	c.Backend.XNULinux.HostMode = XNUHostModule
	c.Backend.XNULinux.VMApple = defaultVMApple()
	c.Backend.X86Sim.Command = []string{"x86sim"}
	c.Backend.X86Sim.Automation = DefaultWDA()
	c.Backend.X86Sim.ShellBin = "x86sim"
	c.Backend.X86Sim.Shell = []string{"bash", "-c"}
	c.Backend.X86Sim.Workspace = "~/.local/state/graftdeck/sessions"
	c.Backend.X86Sim.BootWait = "30m"
	c.Backend.X86Sim.BootOffGrace = "90s"
	c.Backend.X86Sim.HomeReadyTimeout = DefaultHomeReadyTimeout
	c.Backend.X86Sim.HomeReadyPoll = DefaultHomeReadyPoll
	c.Backend.X86Sim.RuntimeFetchMinFreeGB = 12
	c.Backend.X86Sim.Fidelity = "high"
	c.Backend.X86Sim.MCPEventBytes = DefaultMCPEventBytes
	c.Backend.X86Sim.Pool = X86SimPool{
		// apps (3 s) unless more than one organization: the pool then uses erase by itself (1.5-1.8 min, so a single
		// iPhone in the pool missed the next session; a Windows 11 test PC, 12 Dec 2026)
		Reset: "apps", Lease: "15m", RefillEvery: "2m", TakeWait: "20s",
		CommandTimeout: "5s", LockRetry: "25ms", UpTimeout: "10m", OutputBytes: 1 << 20,
	}
	c.Backend.X86Sim.Saved = X86SimSaved{
		MaxPerOrg: 10, MaxTotalGB: 60, MaxTitleBytes: 200,
		CommandTimeout: "30s", CopyTimeout: "10m",
	}
	// sim_diagnose collects host logs as well as device logs.
	c.Backend.X86Sim.WatchTools = []string{
		"aot_status", "app_list", "app_logs", "app_state", "ax_audit", "ax_inspect",
		"expect", "feature_get", "features_list", "net_log", "net_request", "screenshot",
		"sim_appinfo", "sim_getenv", "sim_processes", "sim_screenshot", "snapshot", "wait_for",
		"web_console", "web_dom", "web_network", "web_targets",
	}
	c.Backend.X86Sim.DenyTools = []string{"sim_start", "sim_stop", "sim_restart", "sim_erase", "sim_clone", "sim_delete", "sim_upgrade",
		"sim_fidelity", "sim_gpu", "sim_translator", "sim_pair", "feature_set", "features_preset", "share_start", "share_link",
		"phone_take", "phone_park", "phone_release", "pool_status", "dev_build", "dev_run", "sim_saved"}
	c.Backend.X86Sim.LaunchArgs = []string{"--terminate-running-process", "--oslog"}
	c.Backend.X86Sim.Serve.Listen = "127.0.0.1:7380"
	c.Backend.X86Sim.Serve.TokensFile = "~/.config/x86sim/serve-tokens.json"
	c.Backend.X86Sim.Serve.LinkTTL = "2h"
	c.Backend.X86Sim.Serve.LogFile = "~/.local/state/x86sim/graftdeck-serve.log"
	c.Retention.ArchiveDays = 30
	c.Retention.MaxArchiveGB = 50
	c.Panel.Listen = "127.0.0.1:7390"
	c.Panel.PasswordChecks = DefaultPasswordChecks
	c.Panel.StreamRecheck = DefaultStreamRecheck
	c.Panel.ControlTTL = DefaultControlTTL
	c.Panel.Refresh = "5s"
	c.Panel.HealthEvery = "2m"
	c.Panel.EngineTimeout = "3m"
	c.Panel.EngineCheckBytes = 4096
	c.Panel.PoolMemory = PoolMemory{IOSMiB: 3584, AndroidMiB: DefaultAndroidDeviceMiB, ReserveMiB: 6144}
	c.Panel.RestartCommand = "systemctl --user restart graftdeck"
	if runtime.GOOS == "darwin" {
		c.Panel.RestartCommand = "launchctl kickstart -k gui/$(id -u)/dev.graftdeck.serve"
	}
	c.Panel.PretranslationStall = "5m"
	c.Panel.HostedTimeout = "15s"
	c.Panel.DeviceViewerPath = "/graftdeck"
	c.Panel.DeviceViewerTimeout = "15s"
	c.Panel.RelayLogPathBytes = relay.DefaultLogPathBytes
	c.Panel.RelayErrorKeys = relay.DefaultErrorKeys
	c.Panel.RelayErrorInterval = relay.DefaultErrorInterval.String()
	c.Panel.Metrics = "off"
	c.Agents.ClientInfoBytes = 256
	c.Agents.LegacyTTL = DefaultLegacyTTL
	c.Agents.MaxTTLDays = 30
	c.Agents.OAuthAccess = "8h"
	c.Uploads.MaxMB = 4096
	c.Uploads.CloneSizeCheck = DefaultCloneSizeCheck
	c.Uploads.ChunkIdle = DefaultChunkIdle
	c.Uploads.CheckoutBytes = DefaultCheckoutBytes
	c.Uploads.MaxClones = DefaultMaxClones
	c.Uploads.InspectBytes = DefaultInspectBytes
	c.Uploads.MaxUnpackedMB = 8192
	c.Uploads.MaxFiles = 200000
	c.Uploads.MaxXipMB = 20480
	c.Uploads.KeepDays = 14
	c.Log.MaxBytes = logx.DefaultMaxBytes
	c.Log.KeepFiles = logx.DefaultKeepFiles
	c.Log.Level = "info"
	c.Log.Format = "json"
	return c
}

// Load reads defaults, then the file (if any), then env overrides, fills derived paths and validates.
// The file is the first that exists of: explicit path, $GRAFTDECK_CONFIG, <home>/graftdeck.json.
func Load(path string) (Config, string, error) {
	c := Default()
	path = Path(path)
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		c, err := Parse(nil)
		return c, "", err
	} else if err != nil {
		return c, path, err
	}
	c, err = Parse(b)
	if err != nil {
		return c, path, fmt.Errorf("config %s: %w", path, err)
	}
	return c, path, nil
}

// Path is the config file Load reads when given no explicit path (it may not exist yet).
func Path(explicit string) string {
	if explicit != "" {
		return explicit
	}
	if p := os.Getenv("GRAFTDECK_CONFIG"); p != "" {
		return p
	}
	return filepath.Join(Default().Paths.Home, "graftdeck.json")
}

// Parse builds the effective configuration from a config file's bytes (nil = none): defaults, the file, GRAFTDECK_*
// environment overrides, derived paths, then validation. The panel's settings page saves only what Parse accepts.
func Parse(file []byte) (Config, error) {
	c := Default()
	if len(file) > 0 {
		dec := json.NewDecoder(strings.NewReader(string(stripComments(file))))
		dec.DisallowUnknownFields() // a misspelt key is an error, not a setting silently ignored
		if err := dec.Decode(&c); err != nil {
			return c, err
		}
	}
	if err := applyEnv(reflect.ValueOf(&c).Elem(), "GRAFTDECK"); err != nil {
		return c, err
	}
	c.fillPaths()
	return c, c.Validate()
}

// Save writes a config file atomically after checking it with Parse; the previous file is kept as <path>.bak.
func Save(path string, file []byte) (Config, error) {
	return UpdateFile(path, func([]byte) ([]byte, error) { return file, nil })
}

func save(path string, file, old []byte) (Config, error) {
	c, err := Parse(file)
	if err != nil {
		return c, err
	}
	if old != nil {
		if err := replaceConfig(path+".bak", old); err != nil {
			return c, err
		}
	}
	return c, replaceConfig(path, file)
}

func replaceConfig(path string, contents []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".graftdeck-config-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, writeErr := tmp.Write(contents)
	if err := errors.Join(writeErr, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// expandHome turns a leading "~/" into the user's home directory.
func expandHome(p string) string {
	if strings.HasPrefix(p, "~/") || p == "~" {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}

func (c *Config) fillPaths() {
	// x86sim's native tool acts on an engine-wide catalog, including from a batch.
	if !slices.Contains(c.Backend.X86Sim.DenyTools, "sim_saved") {
		c.Backend.X86Sim.DenyTools = append(c.Backend.X86Sim.DenyTools, "sim_saved")
	}
	for _, p := range []*string{&c.Paths.Home, &c.Paths.Xcodes, &c.Paths.Cache, &c.Paths.Sessions, &c.Paths.Logs,
		&c.Paths.Projects, &c.Paths.Uploads, &c.Paths.Checkouts, &c.Panel.TokenFile, &c.Backend.XNULinux.KeyFile} {
		*p = expandHome(*p)
	}
	def := func(p *string, sub string) {
		if *p == "" {
			*p = filepath.Join(c.Paths.Home, sub)
		}
	}
	def(&c.Paths.Xcodes, "xcodes")
	def(&c.Paths.Cache, "cache")
	def(&c.Paths.Sessions, "sessions")
	def(&c.Paths.Logs, "logs")
	def(&c.Paths.Projects, "projects")
	def(&c.Paths.Uploads, "uploads")
	def(&c.Paths.Checkouts, "checkouts")
	def(&c.Panel.TokenFile, "panel.token")
	c.Panel.PublicURLDefault = c.Panel.PublicURL == ""
	c.Panel.DeviceURLDefault = c.Panel.DevicePublicURL == ""
	if c.Panel.PublicURLDefault {
		c.Panel.PublicURL = "http://" + c.Panel.Listen
	}
	if c.Panel.DevicePublicURL == "" && c.Panel.DeviceListen != "" {
		c.Panel.DevicePublicURL = "http://" + c.Panel.DeviceListen
	}
	c.Panel.PublicURL = strings.TrimRight(c.Panel.PublicURL, "/")
	if len(c.Backend.Enabled) == 0 {
		c.Backend.Enabled = []string{c.Backend.Kind}
	}
	c.Panel.DevicePublicURL = strings.TrimRight(c.Panel.DevicePublicURL, "/")
}

// Validate reports settings that would fail later, in one message.
func (c Config) Validate() error {
	var errs []string
	if c.Paths.Home == "" {
		errs = append(errs, "paths.home is empty (set GRAFTDECK_HOME)")
	}
	switch c.Engine.Runtime {
	case "docker", "nerdctl", "podman":
	default:
		errs = append(errs, fmt.Sprintf("engine.runtime %q: use docker, nerdctl or podman", c.Engine.Runtime))
	}
	known := map[string]bool{"xnulinux": true, "x86sim": true, "android": true}
	if !known[c.Backend.Kind] {
		errs = append(errs, fmt.Sprintf("backend.kind %q: use xnulinux, x86sim or android", c.Backend.Kind))
	}
	switch c.Backend.X86Sim.Fidelity {
	case "auto", "fast", "high":
	default:
		errs = append(errs, fmt.Sprintf("backend.x86sim.fidelity %q: use auto, fast or high", c.Backend.X86Sim.Fidelity))
	}
	if c.Backend.X86Sim.RuntimeFetchMinFreeGB < 0 {
		errs = append(errs, "backend.x86sim.runtime_fetch_min_free_gb must be non-negative")
	}
	kindOn := false
	for _, b := range c.Backend.Enabled {
		if !known[b] {
			errs = append(errs, fmt.Sprintf("backend.enabled: %q is not a backend (xnulinux, x86sim, android)", b))
		}
		kindOn = kindOn || b == c.Backend.Kind
	}
	if !kindOn {
		errs = append(errs, fmt.Sprintf("backend.kind %q must be one of backend.enabled %v", c.Backend.Kind, c.Backend.Enabled))
	}
	errs = append(errs, c.validatePanelDevices()...)
	errs = append(errs, c.Backend.Android.validate()...)
	c.Backend.X86Sim.Automation.validate(func(key, msg string) {
		errs = append(errs, "backend.x86sim."+key+" "+msg)
	})
	errs = append(errs, validateVMApple(c.Backend.XNULinux.HostMode, c.Backend.XNULinux.VMApple, c.Backend.XNULinux.LinuxHost, c.Backend.XNULinux.Jump)...)
	errs = append(errs, c.validateX86SimPool()...)
	errs = append(errs, c.resolvedX86SimSaved().validate()...)
	if c.Versions.X86Sim.Version == "" {
		errs = append(errs, "versions.x86sim.version is empty")
	}
	for name, n := range map[string]int{
		"backend.xnulinux.max_frame_bytes": c.Backend.XNULinux.MaxFrameBytes,
		"panel.password_checks":            c.Panel.PasswordChecks,
		"uploads.inspect_bytes":            c.Uploads.InspectBytes,
		"uploads.max_clones":               c.Uploads.MaxClones,
		"session.build_tail_bytes":         c.Session.BuildTailBytes, "backend.x86sim.mcp_event_bytes": c.Backend.X86Sim.MCPEventBytes,
		"agents.client_info_bytes": c.Agents.ClientInfoBytes, "log.max_bytes": c.Log.MaxBytes, "log.keep_files": c.Log.KeepFiles,
		"panel.relay_log_path_bytes": c.Panel.RelayLogPathBytes, "panel.relay_error_keys": c.Panel.RelayErrorKeys,
	} {
		if n <= 0 {
			errs = append(errs, name+" must be positive")
		}
	}
	if c.Uploads.CheckoutBytes <= 0 {
		errs = append(errs, "uploads.checkout_bytes must be positive")
	}
	for _, value := range c.Uploads.GitAllowedHosts {
		if _, ok := GitAllowedPrefix(value); !ok && GitDNSName(value) == "" {
			errs = append(errs, fmt.Sprintf("%s entry %q must be a DNS name or CIDR", GitAllowedHostsKey, value))
		}
	}
	if interval, err := time.ParseDuration(c.Panel.RelayErrorInterval); err != nil || interval <= 0 {
		errs = append(errs, "panel.relay_error_interval must be a positive duration")
	}
	if c.Backend.X86Sim.Workspace == "" {
		errs = append(errs, "backend.x86sim.workspace is empty")
	}
	for _, name := range c.Backend.X86Sim.WatchTools {
		if strings.TrimSpace(name) == "" {
			errs = append(errs, "backend.x86sim.watch_tools contains an empty tool name")
			break
		}
	}
	for name, value := range map[string]string{
		"backend.x86sim.home_ready_timeout": c.Backend.X86Sim.HomeReadyTimeout,
		"backend.x86sim.home_ready_poll":    c.Backend.X86Sim.HomeReadyPoll,

		"backend.xnulinux.input_cleanup": c.Backend.XNULinux.InputCleanup,
		"panel.control_ttl":              c.Panel.ControlTTL,
		"panel.stream_recheck":           c.Panel.StreamRecheck,
		"agents.legacy_ttl":              c.Agents.LegacyTTL,
		"uploads.chunk_idle":             c.Uploads.ChunkIdle,
		"uploads.clone_size_check":       c.Uploads.CloneSizeCheck,
	} {
		if d, err := time.ParseDuration(value); err != nil || d <= 0 {
			errs = append(errs, name+" must be a positive duration")
		} else if name == "panel.control_ttl" && d < time.Second {
			errs = append(errs, name+" must be at least one second")
		}
	}
	if c.Session.MaxConcurrent < 0 {
		errs = append(errs, "session.max_concurrent must be 0 (no cap) or more")
	}
	if d, err := time.ParseDuration(c.Session.RoomWait); err != nil || d < 0 {
		errs = append(errs, "session.room_wait must be a nonnegative duration")
	}
	if d, err := time.ParseDuration(c.Session.ProjectKeep); err != nil || d <= 0 {
		errs = append(errs, "session.project_keep must be a positive duration")
	}
	if value := c.Session.LostClose; value != "" {
		if d, err := time.ParseDuration(value); err != nil || d < 0 {
			errs = append(errs, "session.lost_close must be a nonnegative duration or empty")
		}
	}
	if d, err := time.ParseDuration(c.Session.MaxLifetime); err != nil || d < 0 {
		errs = append(errs, fmt.Sprintf("session.max_lifetime %q is not a duration (e.g. 12h; 0 never closes a session for its age)", c.Session.MaxLifetime))
	}
	if d, err := time.ParseDuration(c.Session.TakeOver); err != nil || d <= 0 {
		errs = append(errs, fmt.Sprintf("session.takeover %q must be a positive duration (e.g. 30m)", c.Session.TakeOver))
	}
	for name, d := range map[string]string{"session.idle_timeout": c.Session.IdleTimeout, "session.device_check": c.Session.DeviceCheck,
		"session.launch_check": c.Session.LaunchCheck, "panel.pretranslation_stall": c.Panel.PretranslationStall, "panel.hosted_timeout": c.Panel.HostedTimeout, "backend.x86sim.boot_off_grace": c.Backend.X86Sim.BootOffGrace,
		"session.timeouts.sync": c.Session.Timeouts.Sync, "session.timeouts.build": c.Session.Timeouts.Build,
		"session.timeouts.install": c.Session.Timeouts.Install, "session.timeouts.launch": c.Session.Timeouts.Launch,
		"session.timeouts.screenshot": c.Session.Timeouts.Screenshot, "session.timeouts.app_action": c.Session.Timeouts.AppAction,
		"session.timeouts.release": c.Session.Timeouts.Release, "panel.refresh": c.Panel.Refresh, "panel.health_every": c.Panel.HealthEvery, "panel.engine_timeout": c.Panel.EngineTimeout, "panel.device_viewer_timeout": c.Panel.DeviceViewerTimeout, "agents.oauth_access": c.Agents.OAuthAccess,
		"backend.x86sim.serve.link_ttl": c.Backend.X86Sim.Serve.LinkTTL} {
		if _, err := time.ParseDuration(d); err != nil {
			errs = append(errs, fmt.Sprintf("%s %q is not a duration (e.g. 90s, 5m, 2h)", name, d))
		}
	}
	if err := relay.CheckViewerPath(c.Panel.DeviceViewerPath); err != nil {
		errs = append(errs, "panel.device_viewer_path "+err.Error())
	}
	for _, origin := range c.Panel.WebDriverCORSOrigins {
		if !validWebDriverCORSOrigin(origin) {
			errs = append(errs, fmt.Sprintf("panel.webdriver_cors_origins: %q must be an exact http or https origin (scheme://host[:port])", origin))
		}
	}
	switch c.Panel.Metrics {
	case "off", "local", "token":
	default:
		errs = append(errs, fmt.Sprintf("panel.metrics %q: use off, local or token", c.Panel.Metrics))
	}
	if len(errs) > 0 {
		return errors.New("invalid config: " + strings.Join(errs, "; "))
	}
	return nil
}

var originHostname = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)

func validWebDriverCORSOrigin(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || origin != u.Scheme+"://"+u.Host || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if port := u.Port(); port != "" {
		if _, err := strconv.ParseUint(port, 10, 16); err != nil {
			return false
		}
	}
	host := u.Hostname()
	if strings.HasPrefix(u.Host, "[") {
		ip, err := netip.ParseAddr(host)
		return err == nil && ip.Is6() && ip.Zone() == ""
	}
	return originHostname.MatchString(host)
}

// URL expands {version} in a component's URL.
func (x Component) Expand() string { return strings.ReplaceAll(x.URL, "{version}", x.Version) }

// stripComments removes whole-line // comments so the JSON file can be documented.
func stripComments(b []byte) []byte {
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "//") {
			continue
		}
		out = append(out, l)
	}
	return []byte(strings.Join(out, "\n"))
}

// applyEnv walks the struct and sets string/int/[]string fields from PREFIX_SECTION_FIELD variables.
func applyEnv(v reflect.Value, prefix string) error {
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		key := strings.Split(f.Tag.Get("json"), ",")[0]
		if f.Anonymous && key == "" && f.Type.Kind() == reflect.Struct {
			if err := applyEnv(v.Field(i), prefix); err != nil {
				return err
			}
			continue
		}
		if key == "" || key == "-" {
			continue
		}
		name := prefix + "_" + strings.ToUpper(key)
		fv := v.Field(i)
		switch fv.Kind() {
		case reflect.Struct:
			if err := applyEnv(fv, name); err != nil {
				return err
			}
		case reflect.String:
			if s, ok := os.LookupEnv(name); ok {
				fv.SetString(s)
			}
		case reflect.Bool:
			if s, ok := os.LookupEnv(name); ok {
				b, err := strconv.ParseBool(s)
				if err != nil {
					return fmt.Errorf("%s=%q: %w", name, s, err)
				}
				fv.SetBool(b)
			}
		case reflect.Int, reflect.Int64:
			if s, ok := os.LookupEnv(name); ok {
				n, err := strconv.ParseInt(s, 10, fv.Type().Bits())
				if err != nil {
					return fmt.Errorf("%s=%q: %w", name, s, err)
				}
				fv.SetInt(n)
			}
		case reflect.Slice:
			if s, ok := os.LookupEnv(name); ok && fv.Type().Elem().Kind() == reflect.String {
				fv.Set(reflect.ValueOf(strings.Split(s, ",")))
			}
		}
	}
	return nil
}

// Dur parses a duration this config already validated; a zero means "no deadline".
func Dur(s string) time.Duration {
	d, _ := time.ParseDuration(s)
	return d
}
