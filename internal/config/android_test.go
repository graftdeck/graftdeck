package config

import (
	"strings"
	"testing"
)

func TestAndroidConfigDefaultsAndOverrides(t *testing.T) {
	c, err := Parse([]byte(`{"backend":{"kind":"android","enabled":["android","x86sim"],"android":{"cvd":["/usr/bin/cvd"],"sdk_dir":"/opt/sdk","default_model":"Tablet","live_screen_url":"https://relay.example/android"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	a := c.Backend.Android
	if a.Build != DefaultAndroidBuild || a.ADBPortBase != 6520 || a.MaxInstances != 2 || a.CVD[0] != "/usr/bin/cvd" ||
		a.SDKDir != "/opt/sdk" || a.DefaultModel != "Tablet" || a.LiveScreenURL != "https://relay.example/android" || a.Models["Tablet"] == "" ||
		a.LiveBitRate != 4000000 || a.CrosvmSandbox != "auto" || a.SystemdScope != "auto" || !a.KeepAwake {
		t.Fatalf("Android defaults and overrides: %+v", a)
	}
}

func TestAndroidConfigRejectsInvalidValues(t *testing.T) {
	for name, field := range map[string]string{
		"cvd": `"cvd":[]`, "adb": `"adb":[""]`, "shell": `"shell":[]`,
		"image_dir": `"image_dir":"./relative"`, "workspace": `"workspace":"/"`, "sdk_dir": `"sdk_dir":"~/../sdk"`,
		"build": `"build":"bad build"`, "max_instances": `"max_instances":0`, "instance_base": `"instance_base":0`,
		"boot_timeout": `"boot_timeout":"0"`, "fetch_timeout": `"fetch_timeout":"later"`,
		"cpus": `"cpus":0`, "memory_mb": `"memory_mb":128`, "adb_host": `"adb_host":"host/path"`,
		"adb_port_base": `"adb_port_base":65535`, "live_screen_url": `"live_screen_url":"https://user:password@relay.example"`,
		"default_model": `"default_model":"none"`, "max_frame_bytes": `"max_frame_bytes":-1`,
		"live_bit_rate": `"live_bit_rate":5000`, "crosvm_sandbox": `"crosvm_sandbox":"maybe"`, "systemd_scope": `"systemd_scope":"always"`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(`{"backend":{"kind":"android","android":{` + field + `}}}`))
			if err == nil || !strings.Contains(err.Error(), "backend.android."+name) {
				t.Fatalf("validation error for %s: %v", field, err)
			}
		})
	}
}
