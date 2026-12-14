package backend

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func androidBiometricFixture(t *testing.T) (*Android, string, Device) {
	t.Helper()
	fastAndroidPoll(t)
	old := androidBiometricTouchPause
	androidBiometricTouchPause = time.Millisecond
	t.Cleanup(func() { androidBiometricTouchPause = old })
	oldWait := androidWizardOpenWait
	androidWizardOpenWait = 300 * time.Millisecond
	t.Cleanup(func() { androidWizardOpenWait = oldWait })
	a, root := androidEmulatorFixture(t)
	a.cfg.SnapshotDir = root
	adbScript, err := os.ReadFile("testdata/android/adb.sh")
	if err != nil {
		t.Fatal(err)
	}
	// Extend the shared fake ADB for the scoped intent and for failure paths.
	script := strings.NewReplacer(
		`"'am' 'start' '-a' 'android.settings.FINGERPRINT_ENROLL'")`,
		`"'am' 'start' '-a' 'android.settings.FINGERPRINT_ENROLL' '-p' 'com.android.settings'")
        if [ -e "$root/biometric-fail-open" ]; then echo 'Error: Settings unavailable'; exit 1; fi`,
		`[ -e "$root/biometric-enrolled-$num" ]; then count=1;`,
		`[ -e "$root/biometric-enrolled-$num" ] && [ ! -e "$root/biometric-report-zero" ]; then count=1;`,
	).Replace(string(adbScript))
	path := filepath.Join(root, "biometric-adb.sh")
	writeAndroidFile(t, path, []byte(script), 0o600)
	writeAndroidFile(t, (emulatorVM{a}).adbPath(),
		[]byte("#!/bin/sh\nexec sh "+shellQuote(path)+" "+shellQuote(root)+" \"$@\"\n"), 0o700)

	d := startFakeAndroid(t, a, "biometric", "")
	for stage, nodes := range map[string]string{
		"pin":       `<node text="Re-enter your PIN"/><node text="Enter your PIN to continue"/><node class="android.widget.EditText" password="true"/>`,
		"more":      `<node text="Set up Pixel Imprint"/><node text="More" clickable="true" bounds="[10,20][50,40]"/>`,
		"agreement": `<node text="NOT NOW" clickable="true" bounds="[10,50][50,70]"/><node content-desc="i Agree" clickable="true" bounds="[10,80][50,100]"/>`,
		"sensor":    `<node text="Touch the sensor"/><node text="DO IT LATER" clickable="true" bounds="[10,110][50,130]"/>`,
		"finishing": `<node text="Finishing enrollment"/>`,
		"added":     `<node text="Fingerprint added"/><node text="Done" clickable="true" bounds="[10,140][50,160]"/>`,
	} {
		xml := `<hierarchy>` + strings.ReplaceAll(nodes, `<node `, `<node package="com.android.settings" `) + `</hierarchy>`
		writeAndroidFile(t, filepath.Join(root, "biometric-"+stage+".xml"), []byte(xml), 0o600)
	}
	return a, root, d
}

const androidFingerprintStartCommand = "'am' 'start' '-a' 'android.settings.FINGERPRINT_ENROLL' '-p' 'com.android.settings'"

func TestAndroidSimBiometricEnrollment(t *testing.T) {
	for _, countFirst := range []bool{false, true} {
		name := "UI completes immediately"
		if countFirst {
			name = "UI completion follows dumpsys"
		}
		t.Run(name, func(t *testing.T) {
			a, root, d := androidBiometricFixture(t)
			if countFirst {
				writeAndroidFile(t, filepath.Join(root, "biometric-count-first"), nil, 0o600)
			}
			const (
				tool   = "sim_biometric"
				status = "'dumpsys' 'fingerprint'"
				touch1 = "adb -s emulator-5554 emu finger touch 1"
				touch2 = "adb -s emulator-5554 emu finger touch 2"
			)
			call := func(action, want string, commands ...string) {
				t.Helper()
				before := len(androidCallLines(t, root))
				ans := mustAndroidTool(t, a, d, tool, map[string]any{"action": action, "kind": "touch"})
				if ans.isErr || ans.text != want {
					t.Fatalf("%s = %+v, want %q", action, ans, want)
				}
				checkAndroidBiometricCommands(t, root, before, commands...)
			}
			enrollCommands := []string{status, "'locksettings' 'set-pin' '1111'",
				androidFingerprintStartCommand, "'input' 'text' '1111'", "'input' 'keyevent' '66'",
				"'input' 'tap' '30' '30'", "'input' 'tap' '30' '90'", touch1, status, touch1, status, touch1, status}
			call("enroll", "fingerprint enrolled", append(enrollCommands, "'input' 'tap' '30' '150'")...)
			if got := emulatorTestRead(t, filepath.Join(root, "biometric-step-5554")); got != "done\n" {
				t.Fatalf("wizard stopped at %q", got)
			}
			call("enroll", "fingerprint already enrolled", status)
			call("match", "matching fingerprint sent", status, touch1)
			call("nomatch", "nonmatching fingerprint sent", touch2)
			call("unenroll", "fingerprint removed", "'locksettings' 'clear' '--old' '1111'")
			for _, file := range []string{"biometric-pin-5554", "biometric-enrolled-5554"} {
				if _, err := os.Stat(filepath.Join(root, file)); !os.IsNotExist(err) {
					t.Errorf("unenroll left %s: %v", file, err)
				}
			}
			before := len(androidCallLines(t, root))
			_, err := callAndroidTool(t, t.Context(), a, d, tool, map[string]any{"action": "match"})
			if err == nil || err.Error() != "no fingerprint enrolled: enroll first" {
				t.Fatalf("match after unenroll: %v", err)
			}
			checkAndroidBiometricCommands(t, root, before, status)
			before = len(androidCallLines(t, root))
			_, err = callAndroidTool(t, t.Context(), a, d, tool, map[string]any{"action": "unenroll"})
			if err == nil || !strings.Contains(err.Error(), "no Graftdeck-owned lock credential") {
				t.Fatalf("unenroll after forgetting PIN: %v", err)
			}
			checkAndroidBiometricCommands(t, root, before, "'locksettings' 'verify' '--old' '1111'")
		})
	}
}

func TestAndroidBiometricRejectsForeignWizard(t *testing.T) {
	a, root, d := androidBiometricFixture(t)
	writeAndroidFile(t, filepath.Join(root, "biometric-pin-5554"), []byte("1111\n"), 0o600)
	writeAndroidFile(t, filepath.Join(root, "biometric-pin.xml"), []byte(`<hierarchy>
<node package="com.example.app" bounds="[0,0][1080,2400]">
  <node package="com.example.app" text="Enter your PIN to continue"/>
</node>
<node package="com.android.settings" text="Re-enter your PIN"/>
</hierarchy>`), 0o600)
	before := len(androidCallLines(t, root))
	_, err := callAndroidTool(t, t.Context(), a, d, "sim_biometric", map[string]any{"action": "enroll"})
	if err == nil || !strings.Contains(err.Error(), `expected Settings in front, found package "com.example.app"`) {
		t.Fatalf("enroll with another app in front: %v", err)
	}
	checkAndroidBiometricCommands(t, root, before, "'dumpsys' 'fingerprint'", "'locksettings' 'set-pin' '1111'",
		"'locksettings' 'verify' '--old' '1111'", androidFingerprintStartCommand)
}

// Right after am start the app under test is still in front for a moment: the wizard waits for Settings, and only an
// app that stays in front stops it.
func TestAndroidBiometricWaitsForTheWizard(t *testing.T) {
	for _, tc := range []struct {
		dumps string
		ok    bool
	}{{"2", true}, {"1000", false}} {
		a, root, d := androidBiometricFixture(t)
		writeAndroidFile(t, filepath.Join(root, "biometric-app.xml"), []byte(`<hierarchy>
<node package="com.example.app" bounds="[0,0][1080,2400]"><node package="com.example.app" text="Unlock"/></node>
</hierarchy>`), 0o600)
		writeAndroidFile(t, filepath.Join(root, "biometric-app-first"), []byte(tc.dumps+"\n"), 0o600)
		ans, err := callAndroidTool(t, t.Context(), a, d, "sim_biometric", map[string]any{"action": "enroll", "kind": "touch"})
		if tc.ok && (err != nil || ans.isErr) {
			t.Fatalf("app in front for %s dumps: %+v %v", tc.dumps, ans, err)
		}
		if !tc.ok && (err == nil || !strings.Contains(err.Error(), `expected Settings in front, found package "com.example.app"`)) {
			t.Fatalf("app staying in front: %+v %v", ans, err)
		}
	}
}

// The app that was in front before the wizard comes back after the enrollment (a test enrolls, then taps its app).
func TestAndroidBiometricBringsTheAppBack(t *testing.T) {
	a, root, d := androidBiometricFixture(t)
	writeAndroidFile(t, filepath.Join(root, "front-app"), []byte("com.example.graftdeck\n"), 0o600)
	before := len(androidCallLines(t, root))
	ans := mustAndroidTool(t, a, d, "sim_biometric", map[string]any{"action": "enroll", "kind": "touch"})
	if ans.isErr || ans.text != "fingerprint enrolled" {
		t.Fatalf("enroll = %+v", ans)
	}
	var starts []string
	for _, line := range androidCallLines(t, root)[before:] {
		if command, ok := strings.CutPrefix(line, "adb -t 5554 shell "); ok && strings.HasPrefix(command, "'am' 'start'") {
			starts = append(starts, command)
		}
	}
	want := []string{androidFingerprintStartCommand, "'am' 'start' '-W' '-n' 'com.example.graftdeck/.MainActivity'"}
	if !slices.Equal(starts, want) {
		t.Fatalf("activity starts %q, want the wizard, then the app back %q", starts, want)
	}
}

func TestAndroidBiometricWizardUsesOnlySettingsNodes(t *testing.T) {
	screen, err := parseAndroidHierarchy(t.Context(), []byte(`<hierarchy>
<node text="Touch the sensor"/>
<node text="More" clickable="true" bounds="[0,0][50,50]"/>
<node package="com.example.app" displayed="false" text="Touch the sensor"/>
<node package="com.android.settings" text="Next" clickable="true" bounds="[0,50][50,100]"/>
</hierarchy>`), 10, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := androidFingerprintWizardPackage(screen); err != nil {
		t.Fatal(err)
	}
	if androidFingerprintPrompt(screen, "touch the sensor") {
		t.Fatal("wizard accepted a prompt outside visible Settings nodes")
	}
	if button, label := androidFingerprintButton(screen, "MORE", "NEXT"); label != "NEXT" || button.pkg != "com.android.settings" {
		t.Fatalf("wizard selected %q from package %q", label, button.pkg)
	}
}

func TestAndroidBiometricRequiresFingerprintCount(t *testing.T) {
	a, root, d := androidBiometricFixture(t)
	writeAndroidFile(t, filepath.Join(root, "biometric-report-zero"), nil, 0o600)
	_, err := callAndroidTool(t, t.Context(), a, d, "sim_biometric", map[string]any{"action": "enroll"})
	if err == nil || !strings.Contains(err.Error(), "Android did not add a fingerprint") {
		t.Fatalf("enroll when UI says added but the count is zero: %v", err)
	}
	if got := androidInputs(t, root); strings.Contains(got, "input tap 30 150") {
		t.Fatalf("tapped DONE without enrollment confirmation: %s", got)
	}
}

func TestAndroidBiometricRollsBackNewPIN(t *testing.T) {
	a, root, d := androidBiometricFixture(t)
	writeAndroidFile(t, filepath.Join(root, "biometric-fail-open"), nil, 0o600)
	before := len(androidCallLines(t, root))
	_, err := callAndroidTool(t, t.Context(), a, d, "sim_biometric", map[string]any{"action": "enroll"})
	if err == nil || !strings.Contains(err.Error(), "could not open fingerprint enrollment") {
		t.Fatalf("enrollment with unavailable Settings: %v", err)
	}
	checkAndroidBiometricCommands(t, root, before, "'dumpsys' 'fingerprint'", "'locksettings' 'set-pin' '1111'",
		androidFingerprintStartCommand, "'locksettings' 'clear' '--old' '1111'")
	if _, err := os.Stat(filepath.Join(root, "biometric-pin-5554")); !os.IsNotExist(err) {
		t.Fatalf("failed enrollment left a PIN: %v", err)
	}
}

func TestAndroidSimBiometricRefusals(t *testing.T) {
	const tool = "sim_biometric"
	args := map[string]any{"action": "enroll"}
	cuttlefish, cvdRoot := androidFixture(t)
	phone := startFakeAndroid(t, cuttlefish, "biometric-cuttlefish", "")
	checkAndroidEnvironmentRefusals(t, cuttlefish, phone, cvdRoot, tool,
		androidEnvironmentRefusal{args, "Android Emulator engine only"})

	a, root := androidEmulatorFixture(t)
	d := startFakeAndroid(t, a, "biometric-refusals", "")
	const unsupported = "the Android Emulator simulates a fingerprint sensor only; use kind touch"
	checkAndroidEnvironmentRefusals(t, a, d, root, tool,
		androidEnvironmentRefusal{map[string]any{"action": "enroll", "kind": "face"}, unsupported},
		androidEnvironmentRefusal{map[string]any{"action": "enroll", "kind": "optic"}, unsupported})
	pin := filepath.Join(root, "biometric-pin-5554")
	for _, external := range []string{"1234"} {
		writeAndroidFile(t, pin, []byte(external+"\n"), 0o600)
		before := len(androidCallLines(t, root))
		if _, err := callAndroidTool(t, t.Context(), a, d, tool, args); err == nil || !strings.Contains(err.Error(), "lock credential that Graftdeck did not set") {
			t.Fatalf("enroll with an externally set PIN: %v", err)
		}
		if _, err := callAndroidTool(t, t.Context(), a, d, tool, map[string]any{"action": "unenroll"}); err == nil || !strings.Contains(err.Error(), "lock credential that Graftdeck did not set") {
			t.Fatalf("unenroll with an externally set PIN: %v", err)
		}
		checkAndroidBiometricCommands(t, root, before, "'dumpsys' 'fingerprint'", "'locksettings' 'set-pin' '1111'",
			"'locksettings' 'verify' '--old' '1111'", "'locksettings' 'verify' '--old' '1111'")
		if got := emulatorTestRead(t, pin); got != external+"\n" {
			t.Fatalf("external PIN changed to %q", got)
		}
	}
}

func TestAndroidBiometricUnenrollAfterRestart(t *testing.T) {
	a, root, d := androidBiometricFixture(t)
	writeAndroidFile(t, filepath.Join(root, "biometric-pin-5554"), []byte("1111\n"), 0o600)
	writeAndroidFile(t, filepath.Join(root, "biometric-enrolled-5554"), nil, 0o600)
	restarted := NewAndroid(a.cfg, a.state, false, 0)
	before := len(androidCallLines(t, root))
	if ans := mustAndroidTool(t, restarted, d, "sim_biometric", map[string]any{"action": "unenroll"}); ans.isErr || ans.text != "fingerprint removed" {
		t.Fatalf("unenroll after restarting: %+v", ans)
	}
	checkAndroidBiometricCommands(t, root, before, "'locksettings' 'verify' '--old' '1111'", "'locksettings' 'clear' '--old' '1111'")
	for _, file := range []string{"biometric-pin-5554", "biometric-enrolled-5554"} {
		if _, err := os.Stat(filepath.Join(root, file)); !os.IsNotExist(err) {
			t.Errorf("unenroll left %s: %v", file, err)
		}
	}
}

func checkAndroidBiometricCommands(t *testing.T, root string, before int, want ...string) {
	t.Helper()
	var got []string
	for _, line := range androidCallLines(t, root)[before:] {
		if strings.HasPrefix(line, "adb -s emulator-5554 emu finger ") {
			got = append(got, line)
		}
		if command, ok := strings.CutPrefix(line, "adb -t 5554 shell "); ok {
			for _, prefix := range []string{"'locksettings'", "'dumpsys' 'fingerprint'", "'am' 'start'", "'input'"} {
				if strings.HasPrefix(command, prefix) {
					got = append(got, command)
					break
				}
			}
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("biometric adb commands\n got: %q\nwant: %q", got, want)
	}
}
