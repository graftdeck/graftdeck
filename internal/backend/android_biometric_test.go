package backend

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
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

const (
	androidFingerprintStartCommand = "'am' 'start' '--user' '0' '-a' 'android.settings.FINGERPRINT_ENROLL' '-p' 'com.android.settings'"
	androidFingerprintCheckEmpty   = "'locksettings' 'verify' '--user' '0'"
	androidFingerprintSetPIN       = "'locksettings' 'set-pin' '--user' '0' '1111'"
	androidFingerprintVerifyPIN    = "'locksettings' 'verify' '--user' '0' '--old' '1111'"
	androidFingerprintClearPIN     = "'locksettings' 'clear' '--user' '0' '--old' '1111'"
)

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
			enrollCommands := []string{status, androidFingerprintCheckEmpty, androidFingerprintSetPIN,
				androidFingerprintStartCommand, "'input' 'text' '1111'", "'input' 'keyevent' '66'",
				"'input' 'tap' '30' '30'", "'input' 'tap' '30' '90'", touch1, status, touch1, status, touch1, status}
			call("enroll", "fingerprint enrolled", append(enrollCommands, "'input' 'tap' '30' '150'")...)
			if got := emulatorTestRead(t, filepath.Join(root, "biometric-step-5554")); got != "done\n" {
				t.Fatalf("wizard stopped at %q", got)
			}
			call("enroll", "fingerprint already enrolled", status)
			call("match", "matching fingerprint sent", status, touch1)
			call("nomatch", "nonmatching fingerprint sent", touch2)
			call("unenroll", "fingerprint removed", androidFingerprintVerifyPIN, androidFingerprintClearPIN)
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
			checkAndroidBiometricCommands(t, root, before)
		})
	}
}

func TestAndroidBiometricRejectsForeignWizard(t *testing.T) {
	a, root, d := androidBiometricFixture(t)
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
	checkAndroidBiometricCommands(t, root, before, "'dumpsys' 'fingerprint'", androidFingerprintCheckEmpty, androidFingerprintSetPIN,
		androidFingerprintStartCommand, androidFingerprintVerifyPIN, androidFingerprintClearPIN)
}

func TestAndroidBiometricStopsWhenFocusedWindowChanges(t *testing.T) {
	const touch = "adb -s emulator-5554 emu finger touch 1"
	for _, tc := range []struct {
		stage, touches string
		allowed        []string
	}{
		{stage: "pin"},
		{stage: "pin-entered", allowed: []string{"'input' 'text' '1111'"}},
		{stage: "more", allowed: []string{"'input' 'text' '1111'", "'input' 'keyevent' '66'"}},
		{stage: "sensor", allowed: []string{"'input' 'text' '1111'", "'input' 'keyevent' '66'", "'input' 'tap' '30' '30'", "'input' 'tap' '30' '90'"}},
		{stage: "sensor", touches: "1", allowed: []string{"'input' 'text' '1111'", "'input' 'keyevent' '66'", "'input' 'tap' '30' '30'", "'input' 'tap' '30' '90'", touch}},
		{stage: "added", touches: "3", allowed: []string{"'input' 'text' '1111'", "'input' 'keyevent' '66'", "'input' 'tap' '30' '30'", "'input' 'tap' '30' '90'", touch, touch, touch}},
	} {
		t.Run(tc.stage+tc.touches, func(t *testing.T) {
			a, root, d := androidBiometricFixture(t)
			writeAndroidFile(t, filepath.Join(root, "biometric-steal-focus"), []byte(tc.stage), 0o600)
			if tc.touches != "" {
				writeAndroidFile(t, filepath.Join(root, "biometric-steal-after-touches"), []byte(tc.touches), 0o600)
			}
			before := len(androidCallLines(t, root))
			_, err := callAndroidTool(t, t.Context(), a, d, "sim_biometric", map[string]any{"action": "enroll"})
			if err == nil || !strings.Contains(err.Error(), `lost Settings focus for user 0: focused package "com.example.app"`) {
				t.Fatalf("enroll after focus changes: %v", err)
			}
			lines := androidCallLines(t, root)[before:]
			var actions []string
			for i, line := range lines {
				input, _ := strings.CutPrefix(line, "adb -t 5554 shell ")
				if strings.HasPrefix(input, "'input'") || line == touch {
					if i == 0 || lines[i-1] != "adb -t 5554 shell 'dumpsys' 'window'" {
						t.Fatalf("input without immediately preceding focus check: %s", line)
					}
					if line == touch {
						input = line
					}
					actions = append(actions, input)
				}
			}
			if !slices.Equal(actions, tc.allowed) {
				t.Fatalf("inputs = %q, want %q", actions, tc.allowed)
			}
			checkAndroidFingerprintRecords(t, a, "")
			if _, err := os.Stat(filepath.Join(root, "biometric-pin-5554")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("focus loss left a PIN: %v", err)
			}
		})
	}
}

func TestAndroidBiometricRejectsSettingsWindowWithForeignUID(t *testing.T) {
	a, root, d := androidBiometricFixture(t)
	writeAndroidFile(t, filepath.Join(root, "biometric-steal-focus"), []byte("pin"), 0600)
	writeAndroidFile(t, filepath.Join(root, "biometric-spoof-package"), nil, 0600)
	before := len(androidCallLines(t, root))
	_, err := callAndroidTool(t, t.Context(), a, d, "sim_biometric", map[string]any{"action": "enroll"})
	if err == nil || !strings.Contains(err.Error(), "focused UID 10002 differs from Settings UID 10001") {
		t.Fatalf("foreign Settings-lookalike window: %v", err)
	}
	for _, line := range androidCallLines(t, root)[before:] {
		if strings.Contains(line, "'input'") || strings.Contains(line, "emu finger touch") {
			t.Fatalf("wizard sent input to the foreign window: %q", line)
		}
	}
}

func TestAndroidBiometricFocusedWindowParsing(t *testing.T) {
	const focus = "mCurrentFocus=Window{a4f u10 any title}"
	const settings = focus + "\n Window #0 Window{a4f u10 any title}:\n  mOwnerUid=1010123 showForAllUsers=false package=com.android.settings appop=NONE"
	for _, tc := range []struct {
		name, dump, pkg, user string
	}{
		{"owner", "  " + settings + "\r\n", "com.android.settings", "10"},
		{"other package", strings.Replace(settings, "package=com.android.settings", "package=com.android.settings.extra", 1), "com.android.settings.extra", "10"},
		{"other user", strings.Replace(settings, "mOwnerUid=1010123", "mOwnerUid=10123", 1), "com.android.settings", "0"},
		{"activity only", "mFocusedApp=ActivityRecord{abc u10 com.android.settings/.Biometrics t3}", "", ""},
		{"no focus", "mCurrentFocus=null\n" + settings, "", ""},
		{"title alone", "mCurrentFocus=Window{a4f u10 com.android.settings/.Biometrics}", "", ""},
		{"unrelated window owner", strings.Replace(settings, "Window #0 Window{a4f", "Window #0 Window{a5f", 1), "", ""},
		{"multiple displays", settings + "\n" + settings, "", ""},
		{"secondary display", settings + "\nmTopFocusedDisplayId=1", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if pkg, user, _ := androidFingerprintFocusedWindow(tc.dump); pkg != tc.pkg || user != tc.user {
				t.Fatalf("focus = %q user %q, want %q user %q", pkg, user, tc.pkg, tc.user)
			}
		})
	}
}

func TestAndroidBiometricDeviceFileLock(t *testing.T) {
	if state := os.Getenv("GRAFTDECK_TEST_BIOMETRIC_LOCK_STATE"); state != "" {
		holder := &Android{state: state}
		unlock, err := holder.lock(t.Context(), os.Getenv("GRAFTDECK_TEST_BIOMETRIC_LOCK_DEVICE"), false)
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		if _, err := fmt.Fprintln(os.Stdout, "locked"); err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
			t.Fatal(err)
		}
		return
	}
	a, root, d := androidBiometricFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAndroidBiometricDeviceFileLock$")
	child.Env = append(os.Environ(), "GRAFTDECK_TEST_BIOMETRIC_LOCK_STATE="+a.state, "GRAFTDECK_TEST_BIOMETRIC_LOCK_DEVICE="+d.ID)
	child.Stderr = os.Stderr
	in, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	waited := false
	defer func() {
		in.Close()
		if !waited {
			child.Wait()
		}
	}()
	if line, err := bufio.NewReader(out).ReadString('\n'); line != "locked\n" || err != nil {
		t.Fatalf("subprocess lock = %q, %v", line, err)
	}
	otherProcess := NewAndroid(a.cfg, a.state, false, 0)
	before := len(androidCallLines(t, root))
	for _, action := range []string{"enroll", "unenroll"} {
		blocked, cancel := context.WithTimeout(ctx, 180*time.Millisecond)
		_, err := callAndroidTool(t, blocked, otherProcess, d, "sim_biometric", map[string]any{"action": action})
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("%s while another process holds the device lock: %v", action, err)
		}
	}
	if after := len(androidCallLines(t, root)); after != before {
		t.Fatalf("biometrics reached adb while locked: %q", androidCallLines(t, root)[before:])
	}
	in.Close()
	err = child.Wait()
	waited = true
	if err != nil {
		t.Fatal(err)
	}
	if got := mustAndroidTool(t, otherProcess, d, "sim_biometric", map[string]any{"action": "enroll"}); got.text != "fingerprint enrolled" {
		t.Fatalf("enroll after lock release: %+v", got)
	}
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
	checkAndroidBiometricCommands(t, root, before, "'dumpsys' 'fingerprint'", androidFingerprintCheckEmpty, androidFingerprintSetPIN,
		androidFingerprintStartCommand, androidFingerprintVerifyPIN, androidFingerprintClearPIN)
	if _, err := os.Stat(filepath.Join(root, "biometric-pin-5554")); !os.IsNotExist(err) {
		t.Fatalf("failed enrollment left a PIN: %v", err)
	}
}

func TestAndroidBiometricReconcilesAmbiguousSetPIN(t *testing.T) {
	for _, mode := range []string{"interrupted", "error", "unexpected", "uncommitted"} {
		t.Run(mode, func(t *testing.T) {
			a, root, d := androidBiometricFixture(t)
			writeAndroidFile(t, filepath.Join(root, "biometric-set-pin-mode"), []byte(mode), 0o600)
			writeAndroidFile(t, filepath.Join(root, "biometric-check-pending"), nil, 0o600)
			before := len(androidCallLines(t, root))
			ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
			defer cancel()
			pin := filepath.Join(root, "biometric-pin-5554")
			if mode == "interrupted" {
				done := make(chan struct{})
				defer func() { cancel(); <-done }()
				go func() {
					defer close(done)
					poll := time.NewTicker(10 * time.Millisecond)
					defer poll.Stop()
					for {
						select {
						case <-ctx.Done():
							return
						case <-poll.C:
							if _, err := os.Stat(pin); err == nil {
								cancel()
								return
							}
						}
					}
				}()
			}
			_, err := callAndroidTool(t, ctx, a, d, "sim_biometric", map[string]any{"action": "enroll"})
			if err == nil || (mode == "interrupted" && !errors.Is(err, context.Canceled)) {
				t.Fatalf("enroll after %s set-pin: %v", mode, err)
			}
			if _, err := os.Stat(filepath.Join(root, "biometric-no-pending")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("set-pin started without durable pending ownership: %v", err)
			}
			if _, err := os.Stat(pin); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("ambiguous set-pin left a PIN: %v", err)
			}
			want := []string{"'dumpsys' 'fingerprint'", androidFingerprintCheckEmpty, androidFingerprintSetPIN, androidFingerprintVerifyPIN}
			if mode != "uncommitted" {
				want = append(want, androidFingerprintClearPIN)
			}
			checkAndroidBiometricCommands(t, root, before, want...)
			checkAndroidFingerprintRecords(t, a, "")
		})
	}
}

func TestAndroidBiometricDoesNotClaimPINSetAfterPreflight(t *testing.T) {
	a, root, d := androidBiometricFixture(t)
	writeAndroidFile(t, filepath.Join(root, "biometric-foreign-at-set"), nil, 0o600)
	before := len(androidCallLines(t, root))
	_, err := callAndroidTool(t, t.Context(), a, d, "sim_biometric", map[string]any{"action": "enroll"})
	if !errors.Is(err, errAndroidForeignCredential) {
		t.Fatalf("enroll on a rejected set-pin: %v", err)
	}
	checkAndroidBiometricCommands(t, root, before, "'dumpsys' 'fingerprint'", androidFingerprintCheckEmpty, androidFingerprintSetPIN)
	checkAndroidFingerprintRecords(t, a, "")
	if got := emulatorTestRead(t, filepath.Join(root, "biometric-pin-5554")); got != "1111\n" {
		t.Fatalf("external PIN changed to %q", got)
	}
}

func TestAndroidBiometricReportsPendingPINAfterRestart(t *testing.T) {
	a, root, d := androidBiometricFixture(t)
	writeAndroidFile(t, filepath.Join(root, "biometric-set-pin-mode"), []byte("unexpected"), 0o600)
	failVerify := filepath.Join(root, "biometric-fail-verify")
	writeAndroidFile(t, failVerify, nil, 0o600)
	_, err := callAndroidTool(t, t.Context(), a, d, "sim_biometric", map[string]any{"action": "enroll"})
	if err == nil || !strings.Contains(err.Error(), "rolling back the Android fingerprint PIN") {
		t.Fatalf("enroll with unresolved set-pin: %v", err)
	}
	checkAndroidFingerprintRecords(t, a, androidPINPending)

	if err := os.Remove(failVerify); err != nil {
		t.Fatal(err)
	}
	restarted := NewAndroid(a.cfg, a.state, false, 0)
	before := len(androidCallLines(t, root))
	for _, action := range []string{"enroll", "unenroll"} {
		_, err := callAndroidTool(t, t.Context(), restarted, d, "sim_biometric", map[string]any{"action": action})
		if err == nil || !strings.Contains(err.Error(), "screen lock manually in Android Settings") {
			t.Fatalf("%s with pending ownership after restart: %v", action, err)
		}
		checkAndroidFingerprintRecords(t, restarted, androidPINPending)
	}
	checkAndroidBiometricCommands(t, root, before, "'dumpsys' 'fingerprint'")
	if got := emulatorTestRead(t, filepath.Join(root, "biometric-pin-5554")); got != "1111\n" {
		t.Fatalf("restart changed the ambiguous PIN to %q", got)
	}
}

func TestAndroidBiometricOwnershipRequiresSameUserAndLease(t *testing.T) {
	a, root, d := androidBiometricFixture(t)
	spares := androidSpares{d.ID: {Model: d.Name, Runtime: d.Runtime, Session: a.group("first"), Ready: true}}
	if err := a.writeSpareRecords(spares); err != nil {
		t.Fatal(err)
	}
	first := WithLeaseSession(t.Context(), "first")
	if ans, err := callAndroidTool(t, first, a, d, "sim_biometric", map[string]any{"action": "enroll"}); err != nil || ans.text != "fingerprint enrolled" {
		t.Fatalf("enroll on a leased device: %+v %v", ans, err)
	}
	checkAndroidFingerprintRecords(t, a, androidPINConfirmed)
	restarted := NewAndroid(a.cfg, a.state, false, 0)

	user := filepath.Join(root, "biometric-user-5554")
	pin10 := filepath.Join(root, "biometric-pin-5554-u10")
	writeAndroidFile(t, user, []byte("10"), 0o600)
	writeAndroidFile(t, pin10, []byte("1111\n"), 0o600)
	refuse := func(ctx context.Context) {
		t.Helper()
		before := len(androidCallLines(t, root))
		_, err := callAndroidTool(t, ctx, restarted, d, "sim_biometric", map[string]any{"action": "unenroll"})
		if err == nil || !strings.Contains(err.Error(), "no Graftdeck-owned lock credential") {
			t.Fatalf("unenroll outside the recorded user and lease: %v", err)
		}
		checkAndroidBiometricCommands(t, root, before)
	}
	refuse(first)
	if got := emulatorTestRead(t, pin10); got != "1111\n" {
		t.Fatalf("another Android user's PIN changed to %q", got)
	}
	writeAndroidFile(t, user, []byte("0"), 0o600)
	spare := spares[d.ID]
	spare.Session = a.group("second")
	spares[d.ID] = spare
	if err := a.writeSpareRecords(spares); err != nil {
		t.Fatal(err)
	}
	refuse(WithLeaseSession(t.Context(), "second"))
	if got := emulatorTestRead(t, filepath.Join(root, "biometric-pin-5554")); got != "1111\n" {
		t.Fatalf("another lease's PIN changed to %q", got)
	}
	checkAndroidFingerprintRecords(t, restarted, androidPINConfirmed)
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
	for _, external := range []string{"1111", "1234"} {
		writeAndroidFile(t, pin, []byte(external+"\n"), 0o600)
		before := len(androidCallLines(t, root))
		if _, err := callAndroidTool(t, t.Context(), a, d, tool, args); err == nil || !strings.Contains(err.Error(), "lock credential that Graftdeck did not set") {
			t.Fatalf("enroll with an externally set PIN: %v", err)
		}
		restarted := NewAndroid(a.cfg, a.state, false, 0)
		if _, err := callAndroidTool(t, t.Context(), restarted, d, tool, map[string]any{"action": "unenroll"}); err == nil || !strings.Contains(err.Error(), "no Graftdeck-owned lock credential") {
			t.Fatalf("unenroll with an externally set PIN: %v", err)
		}
		checkAndroidBiometricCommands(t, root, before, "'dumpsys' 'fingerprint'", androidFingerprintCheckEmpty)
		if got := emulatorTestRead(t, pin); got != external+"\n" {
			t.Fatalf("external PIN changed to %q", got)
		}
		checkAndroidFingerprintRecords(t, a, "")
	}
}

func TestAndroidBiometricUnenrollAfterRestart(t *testing.T) {
	a, root, d := androidBiometricFixture(t)
	mustAndroidTool(t, a, d, "sim_biometric", map[string]any{"action": "enroll"})
	checkAndroidFingerprintRecords(t, a, androidPINConfirmed)
	restarted := NewAndroid(a.cfg, a.state, false, 0)
	before := len(androidCallLines(t, root))
	if ans := mustAndroidTool(t, restarted, d, "sim_biometric", map[string]any{"action": "unenroll"}); ans.isErr || ans.text != "fingerprint removed" {
		t.Fatalf("unenroll after restarting: %+v", ans)
	}
	checkAndroidBiometricCommands(t, root, before, androidFingerprintVerifyPIN, androidFingerprintClearPIN)
	checkAndroidFingerprintRecords(t, restarted, "")
	for _, file := range []string{"biometric-pin-5554", "biometric-enrolled-5554"} {
		if _, err := os.Stat(filepath.Join(root, file)); !os.IsNotExist(err) {
			t.Errorf("unenroll left %s: %v", file, err)
		}
	}
}

func TestAndroidBiometricDiscardsRecordsWithTheAVD(t *testing.T) {
	a, _, d := androidBiometricFixture(t)
	mustAndroidTool(t, a, d, "sim_biometric", map[string]any{"action": "enroll"})
	checkAndroidFingerprintRecords(t, a, androidPINConfirmed)
	if err := a.Release(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	checkAndroidFingerprintRecords(t, a, "")
}

func checkAndroidFingerprintRecords(t *testing.T, a *Android, state string) {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(a.state, "*.fingerprint-pins", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if state == "" {
		if len(paths) != 0 {
			t.Fatalf("found biometric PIN records after cleanup: %q", paths)
		}
		return
	}
	if len(paths) != 1 || !strings.Contains(emulatorTestRead(t, paths[0]), `"state":"`+state+`"`) {
		t.Fatalf("want one %q biometric PIN record, found %q", state, paths)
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

// A read right after a sensor touch can fail while the wizard's page animates (Windows test PC, 15 Dec 2026 10:44:
// "could not read the UiAutomator2 hierarchy: HTTP 500" after the first touch): the enrollment reads again, up to
// androidWizardReadRetries times, and stops when the screen stays unreadable, logging the retries and first error.
func TestAndroidBiometricRereadsTheScreenAfterATouch(t *testing.T) {
	for _, tc := range []struct {
		failing string
		ok      bool
	}{{"2", true}, {"100", false}} {
		logs := androidSnapshotLogs(t)
		a, root, d := androidBiometricFixture(t)
		writeAndroidFile(t, filepath.Join(root, "biometric-dump-fail-after-touch"), []byte(tc.failing+"\n"), 0o600)
		ans, err := callAndroidTool(t, t.Context(), a, d, "sim_biometric", map[string]any{"action": "enroll", "kind": "touch"})
		if tc.ok && (err != nil || ans.isErr || ans.text != "fingerprint enrolled") {
			t.Fatalf("%s failed reads after each touch: %+v %v", tc.failing, ans, err)
		}
		if rescued := logs("android.biometric.reread"); tc.ok && (len(rescued) == 0 || rescued[0]["retries"] != float64(2) || rescued[0]["first_err"] == "") {
			t.Fatalf("a rescued read is not logged with its retries and first error: %v", rescued)
		}
		if !tc.ok && err == nil {
			t.Fatalf("an unreadable screen after a touch was taken for progress: %+v", ans)
		}
		if failed := logs("android.biometric.reread_failed"); !tc.ok && (len(failed) == 0 || failed[0]["retries"] != float64(androidWizardReadRetries) || failed[0]["first_err"] == "") {
			t.Fatalf("reads that stay failed after a touch are not logged with their retries and first error: %v", failed)
		}
		if failed := logs("android.biometric.reread_failed"); tc.ok && len(failed) != 0 {
			t.Fatalf("a rescued read is logged as failed: %v", failed)
		}
	}
}

// No focused window right after a sensor touch (a page of the wizard changing; Windows test PC, 15 Dec 2026 11:19)
// is read again before the enrollment gives up; it stops when the focus stays unknown.
func TestAndroidBiometricRereadsAnUnknownFocus(t *testing.T) {
	for _, tc := range []struct {
		nulls string
		ok    bool
	}{{"2", true}, {"100", false}} {
		logs := androidSnapshotLogs(t)
		a, root, d := androidBiometricFixture(t)
		writeAndroidFile(t, filepath.Join(root, "biometric-focus-null"), []byte(tc.nulls+"\n"), 0o600)
		ans, err := callAndroidTool(t, t.Context(), a, d, "sim_biometric", map[string]any{"action": "enroll", "kind": "touch"})
		if tc.ok && (err != nil || ans.isErr || ans.text != "fingerprint enrolled") {
			t.Fatalf("%s dumps without a focus: %+v %v", tc.nulls, ans, err)
		}
		if rescued := logs("android.biometric.focus_reread"); tc.ok && (len(rescued) == 0 || rescued[0]["retries"] != float64(2) ||
			!strings.Contains(fmt.Sprint(rescued[0]["first_focus"]), "mCurrentFocus=null")) {
			t.Fatalf("a rescued focus check is not logged with its retries and first dump: %v", rescued)
		}
		if unknown := logs("android.biometric.focus_unknown"); !tc.ok && (len(unknown) == 0 || !strings.Contains(fmt.Sprint(unknown[0]["focus"]), "mCurrentFocus=null")) {
			t.Fatalf("an unknown focus is not logged with the dump's focus lines: %v", unknown)
		}
		if !tc.ok && (err == nil || !strings.Contains(err.Error(), "could not confirm Settings owns the focused window")) {
			t.Fatalf("a focus that stays unknown: %+v %v", ans, err)
		}
	}
}
