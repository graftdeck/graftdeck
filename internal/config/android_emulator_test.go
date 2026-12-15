package config

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestAndroidEmulatorConfigDefaults(t *testing.T) {
	t.Setenv("ANDROID_HOME", "")
	t.Setenv("ANDROID_SDK_ROOT", "")
	a := Default().Backend.Android
	e := a.Emulator
	if a.Engine != AndroidCuttlefish || a.IsEmulator() || e.SDKPath() != "~/Android/Sdk" ||
		e.AVDPath("/state/android") != filepath.Join("/state/android", "avd") ||
		e.SystemImage != "system-images;android-36;google_apis_playstore;x86_64" ||
		e.GPU != "lavapipe" || e.BootTimeout != "10m" || e.BootPoll != "1s" ||
		e.ProbeTimeout != "5s" || e.StopGrace != "10s" || e.LogMaxBytes != 32768 ||
		e.ConsolePort(1) != 5554 || e.ConsolePort(2) != 5556 || len(e.ExtraArgs) != 0 || !e.IsolateHostLoopback {
		t.Fatalf("Android Emulator defaults: engine %q, %+v", a.Engine, e)
	}
	if e.Profiles["Phone"] != (AndroidEmulatorProfile{"pixel_7", 1080, 2400, 420}) ||
		e.Profiles["Tablet"] != (AndroidEmulatorProfile{"pixel_tablet", 1600, 1000, 240}) {
		t.Fatalf("Default AVD profiles: %+v", e.Profiles)
	}
	t.Setenv("ANDROID_HOME", "/legacy/sdk")
	if got := e.SDKPath(); got != "/legacy/sdk" {
		t.Fatalf("ANDROID_HOME fallback = %q", got)
	}
	t.Setenv("ANDROID_SDK_ROOT", "/current/sdk")
	if got := e.SDKPath(); got != "/current/sdk" {
		t.Fatalf("ANDROID_SDK_ROOT precedence = %q", got)
	}
	e.SDKRoot = "/explicit/sdk"
	if got := e.SDKPath(); got != "/explicit/sdk" {
		t.Fatalf("explicit SDK path precedence = %q", got)
	}
}

func TestAndroidEmulatorConfigOverrides(t *testing.T) {
	t.Setenv("GRAFTDECK_BACKEND_ANDROID_EMULATOR_GPU", "lavapipe")
	c, err := Parse([]byte(`{"backend":{"android":{"engine":"emulator","models":{"Fold":""},"default_model":"Fold",
		"instance_base":4,
		"emulator":{
			"sdk_root":"/opt/android sdk","avd_home":"~/graftdeck/avds",
			"system_image":"system-images;android-35-ext14;google_apis;arm64-v8a",
			"gpu":"host","boot_timeout":"3m","boot_poll":"500ms","probe_timeout":"2s","stop_grace":"4s",
			"console_port_base":5560,"log_max_bytes":8192,"isolate_host_loopback":false,
			"profiles":{"Fold":{"device_name":"pixel_fold","width":1800,"height":2208,"density":420}},
			"extra_args":["-verbose","-feature","-Vulkan","-netdelay","10:20","-netspeed","lte"]
		}
	}}}`))
	if err != nil {
		t.Fatal(err)
	}
	a := c.Backend.Android
	e := a.Emulator
	if !a.IsEmulator() || a.DefaultModel != "Fold" || e.SDKPath() != "/opt/android sdk" ||
		e.AVDPath("/state") != "~/graftdeck/avds" || e.SystemImage != "system-images;android-35-ext14;google_apis;arm64-v8a" ||
		e.ConsolePort(a.InstanceBase) != 5566 || e.GPU != "lavapipe" || e.BootTimeout != "3m" || e.BootPoll != "500ms" ||
		e.ProbeTimeout != "2s" || e.StopGrace != "4s" || e.LogMaxBytes != 8192 || len(e.ExtraArgs) != 7 || e.IsolateHostLoopback ||
		e.Profiles["Fold"] != (AndroidEmulatorProfile{"pixel_fold", 1800, 2208, 420}) {
		t.Fatalf("Android Emulator overrides: %+v", a)
	}
}

func TestAndroidEmulatorConfigRejectsInvalidValues(t *testing.T) {
	t.Setenv("ANDROID_HOME", "")
	t.Setenv("ANDROID_SDK_ROOT", "")
	for _, tt := range []struct{ name, field, want string }{
		{"unknown engine", `"engine":"qemu"`, "engine"},
		{"remote shell", `"engine":"emulator","shell":["ssh","engine"]`, "shell"},
		{"unmapped model", `"engine":"emulator","models":{"Custom":""}`, "emulator.profiles"},
		{"missing width", `"emulator":{"profiles":{"Phone":{"device_name":"pixel","height":1000,"density":240}}}`, "emulator.profiles"},
		{"ini injection", `"emulator":{"profiles":{"Phone":{"device_name":"pixel\nfoo=bar","width":1000,"height":1000,"density":240}}}`, "emulator.profiles"},
		{"relative SDK", `"emulator":{"sdk_root":"relative"}`, "emulator.sdk_root"},
		{"personal AVD home", `"emulator":{"avd_home":"~/.android/avd/managed"}`, "emulator.avd_home"},
		{"unsafe AVD path", `"emulator":{"avd_home":"/android/../avd"}`, "emulator.avd_home"},
		{"package traversal", `"emulator":{"system_image":"system-images;android-36;..;x86_64"}`, "emulator.system_image"},
		{"unrecognized ABI", `"emulator":{"system_image":"system-images;android-36;google_apis;riscv64"}`, "emulator.system_image"},
		{"unsupported GPU", `"emulator":{"gpu":"unsupported"}`, "emulator.gpu"},
		{"missing boot deadline", `"emulator":{"boot_timeout":"0s"}`, "emulator.boot_timeout"},
		{"missing boot interval", `"emulator":{"boot_poll":"0s"}`, "emulator.boot_poll"},
		{"invalid probe deadline", `"emulator":{"probe_timeout":"later"}`, "emulator.probe_timeout"},
		{"invalid stop grace", `"emulator":{"stop_grace":"-1s"}`, "emulator.stop_grace"},
		{"odd port", `"emulator":{"console_port_base":5555}`, "emulator.console_port_base"},
		{"no room for instances", `"engine":"emulator","max_instances":2,"instance_base":2,"emulator":{"console_port_base":5680}`, "emulator.console_port_base"},
		{"unbounded log", `"emulator":{"log_max_bytes":0}`, "emulator.log_max_bytes"},
		{"shared userdata flag", `"emulator":{"extra_args":["-data","/tmp/users.img"]}`, "emulator.extra_args"},
		{"snapshot flag", `"emulator":{"extra_args":["-snapshot","last"]}`, "emulator.extra_args"},
		{"port override", `"emulator":{"extra_args":["-port","5554"]}`, "emulator.extra_args"},
		{"option injected as a value", `"emulator":{"extra_args":["-netspeed","-qemu"]}`, "emulator.extra_args"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse([]byte(`{"backend":{"android":{` + tt.field + `}}}`))
			if err == nil || !strings.Contains(err.Error(), "backend.android."+tt.want) {
				t.Fatalf("validation error for %s: %v", tt.field, err)
			}
		})
	}
}

// A file written before the screen sizes were added names only Phone and Tablet. The new models and their Emulator
// profiles come from the defaults, so such an installation still starts after an upgrade.
func TestAndroidEmulatorConfigFromBeforeTheScreenSizesStillParses(t *testing.T) {
	c, err := Parse([]byte(`{"backend":{"enabled":["android"],"kind":"android","android":{"engine":"emulator",
		"models":{"Phone":"","Tablet":"width=1600,height=1000,dpi=240"},
		"emulator":{"profiles":{
			"Phone":{"device_name":"pixel_7","width":1080,"height":2400,"density":420},
			"Tablet":{"device_name":"pixel_tablet","width":1600,"height":1000,"density":240}}}}}}`))
	if err != nil {
		t.Fatalf("an older Emulator configuration no longer parses: %v", err)
	}
	a := c.Backend.Android
	for _, model := range []string{"Phone", "Tablet", "Phone (Full HD)", "Foldable (open)"} {
		if _, ok := a.Models[model]; !ok {
			t.Errorf("model %q missing", model)
		}
		if _, ok := a.Emulator.Profiles[model]; !ok {
			t.Errorf("Emulator profile %q missing", model)
		}
	}
}

func TestValidAndroidSystemImagePackagePaths(t *testing.T) {
	for _, spec := range []string{"system-images;android-35;google_apis;x86_64", "system-images;android-35-ext14;google_apis;arm64-v8a"} {
		if !ValidAndroidSystemImage(spec) {
			t.Errorf("rejected SDK image package %q", spec)
		}
	}
	for _, spec := range []string{"--licenses", "system-images;android-35;..;x86_64", "system-images;android-34;../../x;x86_64",
		"system-images;android-34;google_apis;x86_64\n", "system-images;android-34;" + strings.Repeat("a", 200) + ";x86_64"} {
		if ValidAndroidSystemImage(spec) {
			t.Errorf("accepted invalid SDK image package %q", spec)
		}
	}
}
