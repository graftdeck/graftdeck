package config

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	AndroidCuttlefish     = "cuttlefish"
	AndroidEmulatorEngine = "emulator"
	// The Emulator's -port takes an even console port, followed by the ADB port.
	AndroidEmulatorFirstPort = 5554
	AndroidEmulatorLastPort  = 5682
)

var androidSystemImage = regexp.MustCompile(`^system-images;android-[A-Za-z0-9_][A-Za-z0-9_.-]*;[A-Za-z0-9_][A-Za-z0-9_.-]*;(x86|x86_64|arm64-v8a|armeabi-v7a)$`)
var androidAVDDeviceName = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_. -]{0,79}$`)

type AndroidEmulator struct {
	IsolateHostLoopback bool                              `json:"isolate_host_loopback"`
	SDKRoot             string                            `json:"sdk_root"`
	SystemImage         string                            `json:"system_image"` // default for sessions and the ready pool
	Profiles            map[string]AndroidEmulatorProfile `json:"profiles"`
	GPU                 string                            `json:"gpu"`
	BootTimeout         string                            `json:"boot_timeout"`
	BootPoll            string                            `json:"boot_poll"`
	ProbeTimeout        string                            `json:"probe_timeout"`
	StopGrace           string                            `json:"stop_grace"`
	ConsolePortBase     int                               `json:"console_port_base"`
	ExtraArgs           []string                          `json:"extra_args"`
	AVDHome             string                            `json:"avd_home"`
	LogMaxBytes         int                               `json:"log_max_bytes"`
}

type AndroidEmulatorProfile struct {
	DeviceName string `json:"device_name"`
	Width      int    `json:"width"`
	Height     int    `json:"height"`
	Density    int    `json:"density"`
}

func defaultAndroidEmulator() AndroidEmulator {
	return AndroidEmulator{
		IsolateHostLoopback: true,
		SystemImage:         "system-images;android-36;google_apis_playstore;x86_64",
		Profiles: map[string]AndroidEmulatorProfile{
			"Phone":           {DeviceName: "pixel_7", Width: 1080, Height: 2400, Density: 420},
			"Phone (Full HD)": {DeviceName: "pixel_7", Width: 1080, Height: 2400, Density: 420},
			"Foldable (open)": {DeviceName: "pixel_fold", Width: 2208, Height: 1840, Density: 420},
			"Tablet":          {DeviceName: "pixel_tablet", Width: 1600, Height: 1000, Density: 240},
		},
		GPU: "lavapipe", BootTimeout: "10m", BootPoll: "1s", ProbeTimeout: "5s", StopGrace: "10s",
		ConsolePortBase: AndroidEmulatorFirstPort, ExtraArgs: []string{}, LogMaxBytes: 32 << 10,
	}
}

func (e AndroidEmulator) SDKPath() string {
	for _, root := range []string{e.SDKRoot, os.Getenv("ANDROID_SDK_ROOT"), os.Getenv("ANDROID_HOME"), "~/Android/Sdk"} {
		if root != "" {
			return root
		}
	}
	return ""
}

func (e AndroidEmulator) AVDPath(state string) string {
	if e.AVDHome != "" {
		return e.AVDHome
	}
	return filepath.Join(state, "avd")
}

func (e AndroidEmulator) ConsolePort(slot int) int {
	return e.ConsolePortBase + 2*(slot-1)
}

func (a Android) IsEmulator() bool { return a.Engine == AndroidEmulatorEngine }

// ValidAndroidSystemImage accepts an SDK package path, including existing configured preview images and ABIs.
func ValidAndroidSystemImage(spec string) bool {
	return len(spec) <= 200 && androidSystemImage.MatchString(spec)
}

func (a Android) androidEmulatorValidate(add func(string, string)) {
	e := a.Emulator
	for key, value := range map[string]string{"sdk_root": e.SDKRoot, "avd_home": e.AVDHome} {
		if key == "sdk_root" && a.IsEmulator() {
			value = e.SDKPath()
		}
		if value == "" {
			continue
		}
		if (!path.IsAbs(value) && !strings.HasPrefix(value, "~/")) || path.Clean(value) == "/" || path.Clean(value) == "~" ||
			strings.TrimSpace(value) != value || strings.ContainsAny(value, "\x00\r\n") || strings.Contains("/"+value+"/", "/../") {
			add("emulator."+key, "must be an absolute local path or a path below ~/")
		}
	}
	home, _ := os.UserHomeDir()
	personal := filepath.Join(home, ".android", "avd")
	avds := e.AVDHome
	if strings.HasPrefix(avds, "~/") {
		avds = filepath.Join(home, avds[2:])
	}
	if clean := filepath.Clean(avds); clean == personal || strings.HasPrefix(clean, personal+string(filepath.Separator)) {
		add("emulator.avd_home", "must be separate from ~/.android/avd")
	}
	if !ValidAndroidSystemImage(e.SystemImage) {
		add("emulator.system_image", "must be an sdkmanager system-images;android-API;TAG;ABI package path")
	}
	switch e.GPU {
	case "auto", "host", "software", "lavapipe", "swiftshader", "swiftshader_indirect", "swangle":
	default:
		add("emulator.gpu", "must be auto, host, software, lavapipe, swiftshader, swiftshader_indirect or swangle")
	}
	for key, value := range map[string]string{"boot_timeout": e.BootTimeout, "boot_poll": e.BootPoll, "probe_timeout": e.ProbeTimeout, "stop_grace": e.StopGrace} {
		if d, err := time.ParseDuration(value); err != nil || d <= 0 {
			add("emulator."+key, "must be a positive Go duration")
		}
	}
	if e.ConsolePortBase < AndroidEmulatorFirstPort || e.ConsolePortBase > AndroidEmulatorLastPort || e.ConsolePortBase%2 != 0 ||
		(a.IsEmulator() && a.InstanceBase >= 1 && a.InstanceBase <= 65535 && a.MaxInstances >= 1 && a.MaxInstances <= 64 &&
			e.ConsolePort(a.InstanceBase+a.MaxInstances-1) > AndroidEmulatorLastPort) {
		add("emulator.console_port_base", fmt.Sprintf("must be even and leave all console ports between %d and %d", AndroidEmulatorFirstPort, AndroidEmulatorLastPort))
	}
	if e.LogMaxBytes < 1 || e.LogMaxBytes > 4<<20 {
		add("emulator.log_max_bytes", "must be between 1 and 4194304")
	}
	for name, profile := range e.Profiles {
		if !androidAVDDeviceName.MatchString(profile.DeviceName) || strings.TrimSpace(profile.DeviceName) != profile.DeviceName ||
			profile.Width < 100 || profile.Width > 8192 || profile.Height < 100 || profile.Height > 8192 ||
			profile.Density < 72 || profile.Density > 1000 {
			add("emulator.profiles", fmt.Sprintf("has an invalid device name, size (100–8192) or density (72–1000) for %q", name))
		}
	}
	if a.IsEmulator() {
		for name := range a.Models {
			if _, ok := e.Profiles[name]; !ok {
				add("emulator.profiles", fmt.Sprintf("must define a profile for model %q", name))
			}
		}
		if len(a.Shell) != 2 || path.Base(a.Shell[0]) != "sh" || a.Shell[1] != "-c" {
			add("shell", "must be a local sh -c for the Android Emulator")
		}
	}
	if !validAndroidEmulatorArgs(e.ExtraArgs) {
		add("emulator.extra_args", "supports -verbose, -no-skin, -feature -Vulkan, and -netdelay/-netspeed with a value")
	}
}

// Limit overrides to flags that cannot redirect the AVD, change its ports or persist session state.
func validAndroidEmulatorArgs(args []string) bool {
	if len(args) > 16 {
		return false
	}
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-verbose", "-no-skin":
		case "-feature", "-netdelay", "-netspeed":
			flag := args[i]
			i++
			if i == len(args) {
				return false
			}
			if flag == "-feature" {
				if args[i] != "-Vulkan" {
					return false
				}
			} else if !validAndroidNetworkArg(args[i]) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func validAndroidNetworkArg(s string) bool {
	switch s {
	case "none", "full", "gsm", "hscsd", "gprs", "edge", "umts", "hsdpa", "lte", "evdo":
		return true
	}
	first, second, pair := strings.Cut(s, ":")
	for _, value := range []string{first, second} {
		if value == "" && !pair && first != "" {
			continue
		}
		if _, err := strconv.ParseUint(value, 10, 31); err != nil {
			return false
		}
	}
	return true
}
