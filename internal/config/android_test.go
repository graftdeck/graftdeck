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
	if a.Build != DefaultAndroidBuild || a.ADBPortBase != 6520 || a.MaxInstances != 8 || a.CVD[0] != "/usr/bin/cvd" ||
		a.Capacity != "auto" || a.ReserveMiB != 2048 || c.Session.RoomWait != "10m" || c.Panel.PoolMemory.AndroidMiB != 3584 ||
		a.SDKDir != "/opt/sdk" || a.DefaultModel != "Tablet" || a.LiveScreenURL != "https://relay.example/android" || a.Models["Tablet"] == "" ||
		a.LiveBitRate != 4000000 || a.CrosvmSandbox != "auto" || a.SystemdScope != "auto" || !a.KeepAwake || a.SnapshotReset != "on" {
		t.Fatalf("Android defaults and overrides: %+v", a)
	}
	if a.Pool.Size != 0 || a.PoolModel() != "Tablet" || a.Pool.ReserveMB != 3072 || a.Pool.CheckEvery != "30s" ||
		a.Pool.MeminfoPath != "/proc/meminfo" || a.SnapshotDir != "/data/local/tmp" || a.SnapshotBytes != 4<<20 ||
		a.SnapshotRefs != 2048 || a.SnapshotWait != "20s" {
		t.Fatalf("Android pool and snapshot defaults: %+v", a)
	}
}

func TestAndroidPoolAndSnapshotOverrides(t *testing.T) {
	c, err := Parse([]byte(`{"backend":{"kind":"android","android":{
		"pool":{"size":2,"model":"Tablet","reserve_mb":0,"check_every":"2m","meminfo_path":"/host/proc/meminfo"},
		"snapshot_dir":"/data/local/test","snapshot_max_bytes":8192,"snapshot_max_refs":42,"snapshot_timeout":"10s"
	}}}`))
	if err != nil {
		t.Fatal(err)
	}
	a := c.Backend.Android
	if a.Pool.Size != 2 || a.PoolModel() != "Tablet" || a.Pool.ReserveMB != 0 || a.Pool.CheckEvery != "2m" ||
		a.Pool.MeminfoPath != "/host/proc/meminfo" || a.SnapshotDir != "/data/local/test" || a.SnapshotBytes != 8192 ||
		a.SnapshotRefs != 42 || a.SnapshotWait != "10s" {
		t.Fatalf("Android pool and snapshot overrides: %+v", a)
	}
}

func TestRoomWaitAndDefaultAndroidPorts(t *testing.T) {
	c, err := Parse([]byte(`{"session":{"room_wait":"0"},"backend":{"kind":"android","android":{"engine":"emulator","capacity":"fixed","reserve_mib":0}},"panel":{"pool_memory":{"android_mib":4200}}}`))
	if err != nil {
		t.Fatal(err)
	}
	a := c.Backend.Android
	last := a.InstanceBase + a.MaxInstances - 1
	if c.Session.RoomWait != "0" || a.Capacity != "fixed" || a.ReserveMiB != 0 || c.Panel.PoolMemory.AndroidMiB != 4200 ||
		a.Emulator.ConsolePort(last) != 5568 || a.ADBPortBase+last-1 != 6527 {
		t.Fatalf("settings %+v, room wait %s, memory %+v", a, c.Session.RoomWait, c.Panel.PoolMemory)
	}
	for _, invalid := range []string{`"-1s"`, `"later"`} {
		if _, err := Parse([]byte(`{"session":{"room_wait":` + invalid + `}}`)); err == nil || !strings.Contains(err.Error(), "session.room_wait") {
			t.Fatalf("room_wait %s: %v", invalid, err)
		}
	}
}

func TestAndroidStreamLimitDefaultsAndOverrides(t *testing.T) {
	c, err := Parse(nil)
	if err != nil {
		t.Fatal(err)
	}
	if a := c.Backend.Android; a.LiveStreamsPerDevice != 3 || a.LiveStreamsPerDevice >= 2*a.MaxInstances {
		t.Fatalf("default streams per device = %d for %d instances", a.LiveStreamsPerDevice, a.MaxInstances)
	}
	t.Setenv("GRAFTDECK_BACKEND_ANDROID_LIVE_STREAMS_PER_DEVICE", "1")
	c, err = Parse(nil)
	if err != nil || c.Backend.Android.LiveStreamsPerDevice != 1 {
		t.Fatalf("stream cap override = %d (%v)", c.Backend.Android.LiveStreamsPerDevice, err)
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
		"live_bit_rate": `"live_bit_rate":5000`, "live_streams_per_device": `"live_streams_per_device":0`, "crosvm_sandbox": `"crosvm_sandbox":"maybe"`, "systemd_scope": `"systemd_scope":"always"`,
		"pool.size": `"pool":{"size":9}`, "pool.model": `"pool":{"model":"unknown"}`,
		"capacity": `"capacity":"unlimited"`, "reserve_mib": `"reserve_mib":-1`,
		"pool.reserve_mb": `"pool":{"reserve_mb":-1}`, "pool.check_every": `"pool":{"check_every":"0s"}`,
		"pool.meminfo_path": `"pool":{"meminfo_path":"proc/meminfo"}`, "snapshot_dir": `"snapshot_dir":"/data/../data"`,
		"snapshot_max_bytes": `"snapshot_max_bytes":0`, "snapshot_max_refs": `"snapshot_max_refs":65537`,
		"snapshot_timeout": `"snapshot_timeout":"later"`, "snapshot_reset": `"snapshot_reset":"auto"`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(`{"backend":{"kind":"android","android":{` + field + `}}}`))
			if err == nil || !strings.Contains(err.Error(), "backend.android."+name) {
				t.Fatalf("validation error for %s: %v", field, err)
			}
		})
	}
}

func TestAndroidSnapshotResetOverride(t *testing.T) {
	c, err := Parse([]byte(`{"backend":{"kind":"android","android":{"snapshot_reset":"off","pool":{"size":1}}}}`))
	if err != nil || c.Backend.Android.SnapshotReset != "off" {
		t.Fatalf("snapshot_reset override = %q (%v)", c.Backend.Android.SnapshotReset, err)
	}
	t.Setenv("GRAFTDECK_BACKEND_ANDROID_SNAPSHOT_RESET", "off")
	c, err = Parse(nil)
	if err != nil || c.Backend.Android.SnapshotReset != "off" {
		t.Fatalf("snapshot_reset environment override = %q (%v)", c.Backend.Android.SnapshotReset, err)
	}
}
