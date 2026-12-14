package config

import (
	"fmt"
	"net/url"
	"path"
	"strings"
	"time"
)

const DefaultAndroidADBPort = 6520
const DefaultAndroidDeviceMiB = 3584

const DefaultAndroidBuild = "aosp-android-latest-release/aosp_cf_x86_64_only_phone-userdebug"

type Android struct {
	Engine        string          `json:"engine"`
	Emulator      AndroidEmulator `json:"emulator"`
	Scrcpy        AndroidScrcpy   `json:"scrcpy"`
	Automation    Automation      `json:"automation"`
	CVD           []string        `json:"cvd"`
	ADB           []string        `json:"adb"`
	Shell         []string        `json:"shell"`
	ImageDir      string          `json:"image_dir"`
	Build         string          `json:"build"`
	Workspace     string          `json:"workspace"`
	SDKDir        string          `json:"sdk_dir"`
	MaxInstances  int             `json:"max_instances"`
	Capacity      string          `json:"capacity"`
	ReserveMiB    int             `json:"reserve_mib"`
	InstanceBase  int             `json:"instance_base"`
	BootTimeout   string          `json:"boot_timeout"`
	FetchTimeout  string          `json:"fetch_timeout"`
	CPUs          int             `json:"cpus"`
	MemoryMB      int             `json:"memory_mb"`
	ADBHost       string          `json:"adb_host"`
	ADBPortBase   int             `json:"adb_port_base"`
	LiveScreenURL string          `json:"live_screen_url"`
	MaxFrameBytes int             `json:"max_frame_bytes"`

	LiveStreamsPerDevice int               `json:"live_streams_per_device"`
	LiveBitRate          int               `json:"live_bit_rate"`  // the live screen's H.264 bits per second (screenrecord)
	CrosvmSandbox        string            `json:"crosvm_sandbox"` // auto (off in WSL, where it cannot start), on or off
	SystemdScope         string            `json:"systemd_scope"`  // auto: devices start in a user systemd scope of their own (they outlive a restart of Graftdeck), or off
	KeepAwake            bool              `json:"keep_awake"`     // after boot: no lock screen, the screen always on
	SnapshotReset        string            `json:"snapshot_reset"` // on: a pool device comes back from a snapshot of its first boot on release (Cuttlefish, pool.size above 0), or off
	Models               map[string]string `json:"models"`         // model name → Cuttlefish --display0, or "" for image defaults
	DefaultModel         string            `json:"default_model"`
	Pool                 AndroidPool       `json:"pool"`
	Phones               []AndroidPhone    `json:"phones"` // physical engine: the phones on this host and the organization each belongs to
	SnapshotDir          string            `json:"snapshot_dir"`
	SnapshotBytes        int               `json:"snapshot_max_bytes"`
	SnapshotRefs         int               `json:"snapshot_max_refs"`
	SnapshotWait         string            `json:"snapshot_timeout"`
}

type AndroidPool struct {
	Size        int    `json:"size"`
	Model       string `json:"model"` // empty uses the engine's default model
	ReserveMB   int    `json:"reserve_mb"`
	CheckEvery  string `json:"check_every"`
	MeminfoPath string `json:"meminfo_path"`
}

func (a Android) PoolModel() string {
	if a.Pool.Model == "" {
		return a.DefaultModel
	}
	return a.Pool.Model
}

func defaultAndroid() Android {
	return Android{
		Engine: AndroidCuttlefish, Emulator: defaultAndroidEmulator(),
		Scrcpy: defaultAndroidScrcpy(), Automation: defaultUIA2(),
		CVD: []string{"cvd"}, ADB: []string{"adb"}, Shell: []string{"sh", "-c"},
		ImageDir: "~/.local/share/graftdeck/android", Build: DefaultAndroidBuild,
		Workspace: "~/.local/state/graftdeck/android", MaxInstances: 8, InstanceBase: 1,
		Capacity: "auto", ReserveMiB: 2048,
		BootTimeout: "10m", FetchTimeout: "2h", CPUs: 2, MemoryMB: 4096,
		ADBHost: "localhost", ADBPortBase: DefaultAndroidADBPort, MaxFrameBytes: 16 << 20, LiveStreamsPerDevice: 3, LiveBitRate: 4000000, CrosvmSandbox: "auto", SystemdScope: "auto", KeepAwake: true,
		// Off until a live run shows it: snapshot take, restore and the clock fix were measured by hand (restore 6.9–9.8 s
		// to boot_completed at 0.08–0.10 cores, against 39–41 s at ~2 cores; a Windows 11 test PC, 13 Dec 2026), but not
		// through Graftdeck's pool, and each snapshot keeps ~4.1 GB of disk per slot.
		SnapshotReset: "on",
		// Screen sizes on the one Android image: bigger screens draw more pixels and run slower without a GPU.
		Models: map[string]string{"Phone": "", "Phone (Full HD)": "width=1080,height=2400,dpi=420",
			"Foldable (open)": "width=2208,height=1840,dpi=420", "Tablet": "width=1600,height=1000,dpi=240"}, DefaultModel: "Phone",
		Pool:        AndroidPool{ReserveMB: 3072, CheckEvery: "30s", MeminfoPath: "/proc/meminfo"},
		SnapshotDir: "/data/local/tmp", SnapshotBytes: 4 << 20, SnapshotRefs: 2048, SnapshotWait: "20s",
	}
}

func (a Android) validate() []string {
	var errs []string
	add := func(key, problem string) { errs = append(errs, "backend.android."+key+" "+problem) }
	if a.Engine != AndroidCuttlefish && a.Engine != AndroidEmulatorEngine && a.Engine != AndroidPhysicalEngine {
		add("engine", "must be cuttlefish, emulator or physical")
	}
	a.androidEmulatorValidate(add)
	a.androidPhysicalValidate(add)
	for key, value := range map[string][]string{"cvd": a.CVD, "adb": a.ADB, "shell": a.Shell} {
		if len(value) == 0 || strings.TrimSpace(value[0]) == "" || strings.ContainsRune(strings.Join(value, ""), 0) {
			add(key, "must be a command argv array")
		}
	}
	for key, value := range map[string]string{"image_dir": a.ImageDir, "workspace": a.Workspace, "sdk_dir": a.SDKDir} {
		if key == "sdk_dir" && value == "" {
			continue
		}
		if (!path.IsAbs(value) && !strings.HasPrefix(value, "~/")) || path.Clean(value) == "/" || path.Clean(value) == "~" ||
			strings.ContainsAny(value, "\x00\r\n") || strings.Contains("/"+value+"/", "/../") {
			add(key, "must be an absolute engine path or a path below ~/")
		}
	}
	if strings.TrimSpace(a.Build) == "" || strings.ContainsAny(a.Build, " \t\r\n\x00") {
		add("build", "must be a Cuttlefish build spec (branch/target)")
	}
	for key, value := range map[string]string{"boot_timeout": a.BootTimeout, "fetch_timeout": a.FetchTimeout} {
		if d, err := time.ParseDuration(value); err != nil || d <= 0 {
			add(key, "must be a positive Go duration")
		}
	}
	for key, value := range map[string]string{"pool.check_every": a.Pool.CheckEvery, "snapshot_timeout": a.SnapshotWait} {
		if d, err := time.ParseDuration(value); err != nil || d <= 0 {
			add(key, "must be a positive Go duration")
		}
	}
	for key, value := range map[string]string{"pool.meminfo_path": a.Pool.MeminfoPath, "snapshot_dir": a.SnapshotDir} {
		if !path.IsAbs(value) || path.Clean(value) != value || value == "/" || strings.ContainsAny(value, "\x00\r\n") {
			add(key, "must be a clean absolute path below /")
		}
	}
	if a.MaxInstances < 1 || a.MaxInstances > 64 {
		add("max_instances", "must be between 1 and 64")
	}
	if a.Capacity != "auto" && a.Capacity != "fixed" {
		add("capacity", "must be auto or fixed")
	}
	if a.ReserveMiB < 0 {
		add("reserve_mib", "must be nonnegative")
	}
	if a.Pool.Size < 0 || a.Pool.Size > a.MaxInstances {
		add("pool.size", "must be between 0 and max_instances")
	}
	if a.Pool.ReserveMB < 0 {
		add("pool.reserve_mb", "must be nonnegative")
	}
	if a.Pool.Model != "" {
		if _, ok := a.Models[a.Pool.Model]; !ok {
			add("pool.model", "must name a model from models")
		}
	}
	if a.SnapshotBytes < 1 || a.SnapshotBytes > 64<<20 {
		add("snapshot_max_bytes", "must be between 1 and 67108864")
	}
	if a.SnapshotRefs < 1 || a.SnapshotRefs > 65536 {
		add("snapshot_max_refs", "must be between 1 and 65536")
	}
	if a.InstanceBase < 1 || a.InstanceBase > 65535 {
		add("instance_base", "must be between 1 and 65535")
	}
	if a.ADBPortBase < 1 || a.ADBPortBase > 65535 || int64(a.ADBPortBase)+int64(a.InstanceBase)+int64(a.MaxInstances)-2 > 65535 {
		add("adb_port_base", "must leave room for the configured instance range")
	}
	if a.ADBHost == "" || strings.ContainsAny(a.ADBHost, " /\\[]\t\r\n\x00") {
		add("adb_host", "must be an ADB hostname or IP address")
	}
	if a.CPUs < 1 || a.CPUs > 256 {
		add("cpus", "must be between 1 and 256")
	}
	if a.MemoryMB < 512 || a.MemoryMB > 1<<20 {
		add("memory_mb", "must be between 512 and 1048576")
	}
	if a.MaxFrameBytes < 1 || a.MaxFrameBytes > 64<<20 {
		add("max_frame_bytes", "must be between 1 and 67108864")
	}
	if a.LiveStreamsPerDevice < 1 || a.LiveStreamsPerDevice > 128 {
		add("live_streams_per_device", "must be between 1 and 128")
	}
	if a.LiveBitRate < 100000 || a.LiveBitRate > 100000000 {
		add("live_bit_rate", "must be between 100000 and 100000000")
	}
	switch a.CrosvmSandbox {
	case "auto", "on", "off":
	default:
		add("crosvm_sandbox", "must be auto, on or off")
	}
	if a.SystemdScope != "auto" && a.SystemdScope != "off" {
		add("systemd_scope", "must be auto or off")
	}
	if a.SnapshotReset != "on" && a.SnapshotReset != "off" {
		add("snapshot_reset", "must be on or off")
	}
	if _, ok := a.Models[a.DefaultModel]; a.DefaultModel == "" || !ok {
		add("default_model", "must name a model from models")
	}
	for name, display := range a.Models {
		if strings.TrimSpace(name) == "" || len(name) > 80 || strings.ContainsAny(name, "\x00\r\n") {
			add("models", fmt.Sprintf("contains an invalid model name %q", name))
		}
		if len(display) > 1024 || strings.ContainsAny(display, "\x00\r\n") {
			add("models", fmt.Sprintf("has an invalid display flag for %q", name))
		}
	}
	if a.LiveScreenURL != "" {
		u, err := url.Parse(a.LiveScreenURL)
		if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") ||
			u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.ContainsAny(a.LiveScreenURL, "#\\") {
			add("live_screen_url", "must be an HTTP(S) public relay base URL")
		}
	}
	a.Scrcpy.validate(add)
	a.Automation.validate(add)
	return errs
}
