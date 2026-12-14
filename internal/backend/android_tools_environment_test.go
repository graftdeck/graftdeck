package backend

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func checkAndroidEnvironmentCalls(t *testing.T, root string, before int, want ...string) {
	t.Helper()
	if got := androidCallLines(t, root)[before:]; !slices.Equal(got, want) {
		t.Fatalf("ADB commands\n got: %q\nwant: %q", got, want)
	}
}

func checkAndroidEnvironmentLease(t *testing.T, a *Android, d Device, root, tool string, args map[string]any) {
	t.Helper()
	// Keep the endpoint running while its session's lease is ending.
	if err := a.writeSpareRecords(androidSpares{d.ID: {
		Model: d.Name, Runtime: d.Runtime, Ready: true, Ending: true, Session: a.group("closing"),
	}}); err != nil {
		t.Fatal(err)
	}
	before := len(androidCallLines(t, root))
	ctx := WithLeaseSession(t.Context(), "closing")
	if _, err := callAndroidTool(t, ctx, a, d, tool, args); !errors.Is(err, errAndroidLeaseEnded) {
		t.Fatalf("%s reached the device after the lease ended: %v", tool, err)
	}
	// Exercise the transport guard as well as the dispatcher's preflight check.
	step, err := androidTools[tool].prepare(a, args)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := step.run(ctx, a, d); !errors.Is(err, errAndroidLeaseEnded) {
		t.Fatalf("%s transport for an ending lease: %v", tool, err)
	}
	checkAndroidEnvironmentCalls(t, root, before)
}

type androidEnvironmentRefusal struct {
	args map[string]any
	want string
}

func checkAndroidEnvironmentRefusals(t *testing.T, a *Android, d Device, root, tool string, refusals ...androidEnvironmentRefusal) {
	t.Helper()
	before := len(androidCallLines(t, root))
	for _, c := range refusals {
		if _, err := callAndroidTool(t, t.Context(), a, d, tool, c.args); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s %v: %v, want %q", tool, c.args, err, c.want)
		}
	}
	checkAndroidEnvironmentCalls(t, root, before)
}

func checkAndroidEnvironmentShell(t *testing.T, root string, before int, commands ...string) {
	t.Helper()
	want := []string{"adb devices -l", "adb -t 1 shell 'getprop' 'ro.serialno'"}
	for _, cmd := range commands {
		want = append(want, "adb -t 1 shell "+cmd)
	}
	checkAndroidEnvironmentCalls(t, root, before, want...)
}

func TestAndroidPhysicalEnvironmentIsReadOnly(t *testing.T) {
	a, root := physicalFixture(t, "PHONE device 11 PHONE o_a")
	ctx := WithLeaseSession(orgCtx(t, "o_a"), "physical-environment")
	d, err := a.Create(ctx, "physical-environment", Target{Device: "Pixel 8"})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Boot(ctx, d); err != nil {
		t.Fatal(err)
	}
	writeAndroidFile(t, filepath.Join(root, "scoped-permission-reset"), nil, 0o600)
	for _, c := range []struct {
		name, tool string
		args       map[string]any
	}{
		{"appearance", "sim_ui", map[string]any{"setting": "appearance", "value": "dark"}},
		{"content size", "sim_ui", map[string]any{"setting": "content_size", "value": "increment"}},
		{"reduce motion", "sim_ui", map[string]any{"setting": "reduce_motion", "value": "enabled"}},
		{"grant", "sim_privacy", map[string]any{"action": "grant", "service": "camera", "bundle_id": testPackage}},
		{"revoke", "sim_privacy", map[string]any{"action": "revoke", "service": "camera", "bundle_id": testPackage}},
		{"reset", "sim_privacy", map[string]any{"action": "reset", "bundle_id": testPackage}},
		{"locale", "sim_locale", map[string]any{"locale": "fr_CA"}},
		{"languages", "sim_locale", map[string]any{"languages": []any{"fr-CA", "en-US"}}},
		{"timezone", "sim_timezone", map[string]any{"zone": "Europe/Paris"}},
		{"shake", "sim_shake", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := len(androidCallLines(t, root))
			if _, err := callAndroidTool(t, ctx, a, d, c.tool, c.args); err == nil ||
				!strings.Contains(err.Error(), "physical Android phone") || !strings.Contains(err.Error(), "does not restore its settings on release") {
				t.Errorf("%s %v = %v, want physical phone refusal", c.tool, c.args, err)
			}
			checkAndroidEnvironmentCalls(t, root, before)
		})
	}
	for _, c := range []struct {
		tool, want string
		args       map[string]any
	}{
		{"sim_ui", "appearance: light\ncontent_size: font_scale=1\nreduce_motion: disabled", nil},
		{"sim_ui", "appearance: light", map[string]any{"setting": "appearance"}},
		{"sim_locale", "locale: en-US\nlanguages: en-US", nil},
		{"sim_timezone", "timezone: Etc/UTC", nil},
	} {
		if got, err := callAndroidTool(t, ctx, a, d, c.tool, c.args); err != nil || got.isErr || got.text != c.want {
			t.Errorf("%s %v = %+v, %v, want %q", c.tool, c.args, got, err, c.want)
		}
	}
}

func TestAndroidSimUI(t *testing.T) {
	a, root := androidFixture(t)
	d := startFakeAndroid(t, a, "ui-settings", "")
	call := func(args map[string]any, want string, commands ...string) {
		t.Helper()
		before := len(androidCallLines(t, root))
		if got := mustAndroidTool(t, a, d, "sim_ui", args); got.isErr || got.text != want {
			t.Fatalf("sim_ui %v = %+v, want %q", args, got, want)
		}
		checkAndroidEnvironmentShell(t, root, before, commands...)
	}
	call(nil, "appearance: light\ncontent_size: font_scale=1\nreduce_motion: disabled",
		"'cmd' 'uimode' 'night'", "'settings' 'get' 'system' 'font_scale'",
		"'settings' 'get' 'global' 'animator_duration_scale'", "'settings' 'get' 'global' 'transition_animation_scale'", "'settings' 'get' 'global' 'window_animation_scale'")
	for _, mode := range []struct{ name, cmd string }{{"dark", "yes"}, {"light", "no"}} {
		call(map[string]any{"setting": "appearance", "value": mode.name}, "appearance: "+mode.name, "'cmd' 'uimode' 'night' '"+mode.cmd+"'")
		call(map[string]any{"setting": "appearance"}, "appearance: "+mode.name, "'cmd' 'uimode' 'night'")
	}
	writeAndroidFile(t, filepath.Join(root, "night"), []byte("auto\n"), 0o600)
	call(map[string]any{"setting": "appearance"}, "appearance: auto", "'cmd' 'uimode' 'night'")
	for _, size := range []struct{ name, scale string }{
		{"extra-small", "0.85"}, {"small", "0.9"}, {"medium", "0.95"}, {"large", "1"},
		{"extra-large", "1.1"}, {"extra-extra-large", "1.2"}, {"extra-extra-extra-large", "1.3"},
		{"accessibility-medium", "1.4"}, {"accessibility-large", "1.5"}, {"accessibility-extra-large", "1.65"},
		{"accessibility-extra-extra-large", "1.8"}, {"accessibility-extra-extra-extra-large", "2"},
	} {
		call(map[string]any{"setting": "content_size", "value": size.name}, "content_size: "+size.scale,
			"'settings' 'put' 'system' 'font_scale' '"+size.scale+"'")
	}
	call(map[string]any{"setting": "content_size", "value": "increment"}, "content_size: 2",
		"'settings' 'get' 'system' 'font_scale'", "'settings' 'put' 'system' 'font_scale' '2'")
	writeAndroidFile(t, filepath.Join(root, "font_scale"), []byte("1.42\n"), 0o600)
	call(map[string]any{"setting": "content_size", "value": "increment"}, "content_size: 1.5",
		"'settings' 'get' 'system' 'font_scale'", "'settings' 'put' 'system' 'font_scale' '1.5'")
	call(map[string]any{"setting": "content_size", "value": "decrement"}, "content_size: 1.4",
		"'settings' 'get' 'system' 'font_scale'", "'settings' 'put' 'system' 'font_scale' '1.4'")
	call(map[string]any{"setting": "content_size"}, "content_size: font_scale=1.4", "'settings' 'get' 'system' 'font_scale'")
	animator := filepath.Join(root, "animator_duration_scale")
	transition := filepath.Join(root, "transition_animation_scale")
	writeAndroidFile(t, transition, []byte("1.5\n"), 0o600)
	writeAndroidFile(t, filepath.Join(root, "animation-scale-denied"), nil, 0o600)
	before := len(androidCallLines(t, root))
	if _, err := callAndroidTool(t, t.Context(), a, d, "sim_ui", map[string]any{"setting": "reduce_motion", "value": "enabled"}); err == nil || !strings.Contains(err.Error(), "Animation scale denied") {
		t.Fatalf("animation scale failure = %v", err)
	}
	checkAndroidEnvironmentShell(t, root, before,
		"'settings' 'get' 'global' 'animator_duration_scale'", "'settings' 'get' 'global' 'transition_animation_scale'", "'settings' 'get' 'global' 'window_animation_scale'",
		"'settings' 'put' 'global' 'animator_duration_scale' '0'", "'settings' 'put' 'global' 'transition_animation_scale' '0'",
		"'settings' 'put' 'global' 'transition_animation_scale' '1.5'", "'settings' 'delete' 'global' 'animator_duration_scale'")
	if _, err := os.Stat(animator); !os.IsNotExist(err) {
		t.Fatalf("failed write left the previously unset animator scale changed: %v", err)
	}
	if got := emulatorTestRead(t, transition); got != "1.5\n" {
		t.Fatalf("failed write left transition scale at %q", got)
	}
	if err := os.Remove(filepath.Join(root, "animation-scale-denied")); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []struct{ name, scale string }{{"enabled", "0"}, {"disabled", "1"}} {
		call(map[string]any{"setting": "reduce_motion", "value": mode.name}, "reduce_motion: "+mode.name,
			"'settings' 'get' 'global' 'animator_duration_scale'", "'settings' 'get' 'global' 'transition_animation_scale'", "'settings' 'get' 'global' 'window_animation_scale'",
			"'settings' 'put' 'global' 'animator_duration_scale' '"+mode.scale+"'",
			"'settings' 'put' 'global' 'transition_animation_scale' '"+mode.scale+"'",
			"'settings' 'put' 'global' 'window_animation_scale' '"+mode.scale+"'")
		call(map[string]any{"setting": "reduce_motion"}, "reduce_motion: "+mode.name,
			"'settings' 'get' 'global' 'animator_duration_scale'", "'settings' 'get' 'global' 'transition_animation_scale'", "'settings' 'get' 'global' 'window_animation_scale'")
	}
	checkAndroidEnvironmentRefusals(t, a, d, root, "sim_ui",
		androidEnvironmentRefusal{map[string]any{"value": "dark"}, "setting"},
		androidEnvironmentRefusal{map[string]any{"setting": "appearance", "value": "auto"}, "light or dark"},
		androidEnvironmentRefusal{map[string]any{"setting": "content_size", "value": "1.3"}, "content_size"},
		androidEnvironmentRefusal{map[string]any{"setting": "reduce_motion", "value": true}, "value must be a string"},
		androidEnvironmentRefusal{map[string]any{"setting": "increase_contrast"}, "increase_contrast"},
		androidEnvironmentRefusal{map[string]any{"setting": "reduce_transparency"}, "reduce_transparency"},
		androidEnvironmentRefusal{map[string]any{"appearance": "dark"}, "appearance argument"},
	)
	checkAndroidEnvironmentLease(t, a, d, root, "sim_ui", map[string]any{"setting": "appearance", "value": "dark"})
}

func TestAndroidSimPrivacy(t *testing.T) {
	a, root := androidFixture(t)
	d := startFakeAndroid(t, a, "privacy", "")
	for _, c := range []struct{ action, service, permission string }{
		{"grant", "camera", "CAMERA"}, {"revoke", "microphone", "RECORD_AUDIO"},
		{"grant", "location", "ACCESS_FINE_LOCATION"}, {"grant", "location-always", "ACCESS_BACKGROUND_LOCATION"},
		{"grant", "contacts", "READ_CONTACTS"}, {"grant", "photos", "READ_MEDIA_IMAGES"},
		{"grant", "calendar", "READ_CALENDAR"}, {"revoke", "media-library", "READ_MEDIA_AUDIO"},
		{"grant", "motion", "ACTIVITY_RECOGNITION"}, {"revoke", "bluetooth", "BLUETOOTH_CONNECT"},
		{"revoke", "android.permission.POST_NOTIFICATIONS", "POST_NOTIFICATIONS"},
	} {
		before := len(androidCallLines(t, root))
		permission := "android.permission." + c.permission
		args := map[string]any{"action": c.action, "service": c.service, "bundle_id": testPackage}
		if got := mustAndroidTool(t, a, d, "sim_privacy", args); got.isErr || got.text != c.action+" "+testPackage+" "+permission {
			t.Fatalf("sim_privacy %v = %+v", args, got)
		}
		checkAndroidEnvironmentShell(t, root, before, "'pm' '"+c.action+"' 'com.example.graftdeck' '"+permission+"'")
	}
	reset := map[string]any{"action": "reset", "service": "all", "bundle_id": testPackage}
	before := len(androidCallLines(t, root))
	if _, err := callAndroidTool(t, t.Context(), a, d, "sim_privacy", reset); err == nil || !strings.Contains(err.Error(), "package-scoped") {
		t.Fatalf("stock AOSP reset = %v", err)
	}
	checkAndroidEnvironmentShell(t, root, before, "'pm' 'help'")
	writeAndroidFile(t, filepath.Join(root, "scoped-permission-reset"), nil, 0o600)
	before = len(androidCallLines(t, root))
	if got := mustAndroidTool(t, a, d, "sim_privacy", reset); got.isErr || got.text != "reset-permissions "+testPackage {
		t.Fatalf("reset = %+v", got)
	}
	checkAndroidEnvironmentShell(t, root, before, "'pm' 'help'", "'pm' 'reset-permissions' 'com.example.graftdeck'")
	grant := map[string]any{"action": "grant", "service": "camera", "bundle_id": testPackage}
	writeAndroidFile(t, filepath.Join(root, "permission-denied"), nil, 0o600)
	before = len(androidCallLines(t, root))
	if _, err := callAndroidTool(t, t.Context(), a, d, "sim_privacy", grant); err == nil || !strings.Contains(err.Error(), "Permission not requested") {
		t.Fatalf("permission denial = %v", err)
	}
	checkAndroidEnvironmentShell(t, root, before, "'pm' 'grant' 'com.example.graftdeck' 'android.permission.CAMERA'")
	checkAndroidEnvironmentRefusals(t, a, d, root, "sim_privacy",
		androidEnvironmentRefusal{map[string]any{"action": "allow"}, "action"},
		androidEnvironmentRefusal{map[string]any{"action": "reset", "service": "all"}, "package name"},
		androidEnvironmentRefusal{map[string]any{"action": "reset", "service": "camera", "bundle_id": testPackage}, "camera"},
		androidEnvironmentRefusal{map[string]any{"action": "grant", "service": "camera", "bundle_id": "x; echo unsafe"}, "package name"},
		androidEnvironmentRefusal{map[string]any{"action": "grant", "service": "unknown", "bundle_id": testPackage}, "unknown"},
		androidEnvironmentRefusal{map[string]any{"action": "grant", "service": "android.permission.CAMERA;pwd", "bundle_id": testPackage}, "service"},
	)
	checkAndroidEnvironmentLease(t, a, d, root, "sim_privacy", grant)
}

func TestAndroidSimLocale(t *testing.T) {
	a, root := androidFixture(t)
	d := startFakeAndroid(t, a, "locale", "")
	writeAndroidFile(t, filepath.Join(root, "locale"), []byte("fr-CA\n"), 0o600)
	writeAndroidFile(t, filepath.Join(root, "system-locales"), []byte("fr-CA,en-US\n"), 0o600)
	before := len(androidCallLines(t, root))
	if got := mustAndroidTool(t, a, d, "sim_locale", nil); got.isErr || got.text != "locale: fr-CA\nlanguages: fr-CA,en-US" {
		t.Fatalf("system locale = %+v", got)
	}
	checkAndroidEnvironmentShell(t, root, before, "'getprop' 'persist.sys.locale'", "'settings' 'get' 'system' 'system_locales'")
	writeAndroidFile(t, filepath.Join(root, "locale"), nil, 0o600)
	if err := os.Remove(filepath.Join(root, "system-locales")); err != nil {
		t.Fatal(err)
	}
	before = len(androidCallLines(t, root))
	if got := mustAndroidTool(t, a, d, "sim_locale", nil); got.isErr || got.text != "locale: en-GB\nlanguages: en-GB" {
		t.Fatalf("default locale = %+v", got)
	}
	checkAndroidEnvironmentShell(t, root, before, "'getprop' 'persist.sys.locale'", "'getprop' 'ro.product.locale'", "'settings' 'get' 'system' 'system_locales'")
	checkAndroidEnvironmentRefusals(t, a, d, root, "sim_locale",
		androidEnvironmentRefusal{map[string]any{"locale": "fr_CA"}, "locale argument. ADB can report"},
		androidEnvironmentRefusal{map[string]any{"languages": []any{"fr-CA", "en"}}, "languages argument"},
		androidEnvironmentRefusal{map[string]any{"wait": false}, "wait argument"},
	)
	checkAndroidEnvironmentLease(t, a, d, root, "sim_locale", nil)
}

func TestAndroidSimTimezone(t *testing.T) {
	a, root := androidFixture(t)
	d := startFakeAndroid(t, a, "timezone", "")
	before := len(androidCallLines(t, root))
	if got := mustAndroidTool(t, a, d, "sim_timezone", nil); got.isErr || got.text != "timezone: Etc/UTC" {
		t.Fatalf("initial zone = %+v", got)
	}
	checkAndroidEnvironmentShell(t, root, before, "'getprop' 'persist.sys.timezone'")
	for _, mark := range []string{"supported", "unsupported", "missing"} {
		t.Run(mark, func(t *testing.T) {
			zone, command := "Europe/Paris", "'cmd' 'alarm' 'set-timezone' 'Europe/Paris'"
			if mark != "supported" {
				zone, command = "America/Argentina/Buenos_Aires", "'setprop' 'persist.sys.timezone' 'America/Argentina/Buenos_Aires'"
				writeAndroidFile(t, filepath.Join(root, "timezone"), []byte("Etc/UTC\n"), 0o600)
			}
			writeAndroidFile(t, filepath.Join(root, "alarm-mode"), []byte(mark+"\n"), 0o600)
			before := len(androidCallLines(t, root))
			if got := mustAndroidTool(t, a, d, "sim_timezone", map[string]any{"zone": zone}); got.isErr || got.text != "timezone: "+zone {
				t.Fatalf("set zone = %+v", got)
			}
			checkAndroidEnvironmentShell(t, root, before, "'cmd' 'alarm' 'help'", command, "'getprop' 'persist.sys.timezone'")
		})
	}
	paris := map[string]any{"zone": "Europe/Paris"}
	writeAndroidFile(t, filepath.Join(root, "alarm-mode"), []byte("denied\n"), 0o600)
	before = len(androidCallLines(t, root))
	if _, err := callAndroidTool(t, t.Context(), a, d, "sim_timezone", paris); err == nil || !strings.Contains(err.Error(), "Permission denied") {
		t.Fatalf("alarm denial = %v", err)
	}
	checkAndroidEnvironmentShell(t, root, before, "'cmd' 'alarm' 'help'", "'cmd' 'alarm' 'set-timezone' 'Europe/Paris'")
	writeAndroidFile(t, filepath.Join(root, "alarm-mode"), []byte("unsupported\n"), 0o600)
	writeAndroidFile(t, filepath.Join(root, "timezone-ignore"), nil, 0o600)
	before = len(androidCallLines(t, root))
	if _, err := callAndroidTool(t, t.Context(), a, d, "sim_timezone", paris); err == nil || !strings.Contains(err.Error(), "after requesting") {
		t.Fatalf("ignored timezone = %v", err)
	}
	checkAndroidEnvironmentShell(t, root, before, "'cmd' 'alarm' 'help'", "'setprop' 'persist.sys.timezone' 'Europe/Paris'", "'getprop' 'persist.sys.timezone'")
	checkAndroidEnvironmentRefusals(t, a, d, root, "sim_timezone",
		androidEnvironmentRefusal{map[string]any{"zone": "host"}, "host zone shortcut"},
		androidEnvironmentRefusal{map[string]any{"zone": "../Europe/Paris"}, "Olson/IANA"},
		androidEnvironmentRefusal{map[string]any{"zone": "UTC;pwd"}, "Olson/IANA"},
		androidEnvironmentRefusal{map[string]any{"zone": "Unknown/Zone"}, "unknown Olson/IANA"},
		androidEnvironmentRefusal{map[string]any{"zone": 5}, "zone must be a string"},
	)
	checkAndroidEnvironmentLease(t, a, d, root, "sim_timezone", paris)
}

func TestAndroidSimShake(t *testing.T) {
	cuttlefish, cvdRoot := androidFixture(t)
	phone := startFakeAndroid(t, cuttlefish, "shake-cuttlefish", "")
	checkAndroidEnvironmentRefusals(t, cuttlefish, phone, cvdRoot, "sim_shake",
		androidEnvironmentRefusal{nil, "Android Emulator engine only"})

	a, root := androidEmulatorFixture(t)
	d := startFakeAndroid(t, a, "shake-emulator", "")
	const adb = "adb -s emulator-5554 emu "
	const original = "1:8.5:-0.5"
	acceleration := filepath.Join(root, "acceleration")
	writeAndroidFile(t, acceleration, []byte(original+"\n"), 0o600)
	before := len(androidCallLines(t, root))
	if got := mustAndroidTool(t, a, d, "sim_shake", nil); got.isErr || !strings.Contains(got.text, "simulated a shake") {
		t.Fatalf("shake = %+v", got)
	}
	checkAndroidEnvironmentCalls(t, root, before, "adb devices -l", adb+"avd path", adb+"sensor get acceleration",
		adb+"sensor set acceleration 30:0:0", adb+"sensor set acceleration -30:0:0", adb+"sensor set acceleration 30:0:0",
		"adb devices -l", adb+"avd path", adb+"sensor set acceleration "+original)
	if got := emulatorTestRead(t, acceleration); got != original+"\n" {
		t.Fatalf("shake left acceleration at %q", got)
	}
	writeAndroidFile(t, filepath.Join(root, "sensor-ko"), nil, 0o600)
	before = len(androidCallLines(t, root))
	if _, err := callAndroidTool(t, t.Context(), a, d, "sim_shake", nil); err == nil || !strings.Contains(err.Error(), "acceleration unavailable") {
		t.Fatalf("interrupted shake: %v", err)
	}
	checkAndroidEnvironmentCalls(t, root, before, "adb devices -l", adb+"avd path", adb+"sensor get acceleration",
		adb+"sensor set acceleration 30:0:0", adb+"sensor set acceleration -30:0:0",
		"adb devices -l", adb+"avd path", adb+"sensor set acceleration "+original)
	if got := emulatorTestRead(t, acceleration); got != original+"\n" {
		t.Fatalf("interrupted shake left acceleration at %q", got)
	}
	checkAndroidEnvironmentRefusals(t, a, d, root, "sim_shake",
		androidEnvironmentRefusal{map[string]any{"strength": 5}, "strength argument"})
	checkAndroidEnvironmentLease(t, a, d, root, "sim_shake", nil)
}
