package backend

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAndroidSimBiometricEnrollment(t *testing.T) {
	for _, countFirst := range []bool{false, true} {
		name := "screen confirmation"
		if countFirst {
			name = "dumpsys confirmation"
		}
		t.Run(name, func(t *testing.T) {
			fastAndroidPoll(t)
			old := androidBiometricTouchPause
			androidBiometricTouchPause = time.Millisecond
			t.Cleanup(func() { androidBiometricTouchPause = old })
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
				writeAndroidFile(t, filepath.Join(root, "biometric-"+stage+".xml"), []byte("<hierarchy>"+nodes+"</hierarchy>"), 0o600)
			}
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
				"'am' 'start' '-a' 'android.settings.FINGERPRINT_ENROLL'", "'input' 'text' '1111'", "'input' 'keyevent' '66'",
				"'input' 'tap' '30' '30'", "'input' 'tap' '30' '90'", touch1, status, touch1, status, touch1}
			if countFirst {
				enrollCommands = append(enrollCommands, status)
			}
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
			checkAndroidBiometricCommands(t, root, before)
		})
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
		if _, err := callAndroidTool(t, t.Context(), a, d, tool, map[string]any{"action": "unenroll"}); err == nil || !strings.Contains(err.Error(), "no Graftdeck-owned lock credential") {
			t.Fatalf("unenroll with an externally set PIN: %v", err)
		}
		checkAndroidBiometricCommands(t, root, before, "'dumpsys' 'fingerprint'", "'locksettings' 'set-pin' '1111'",
			"'locksettings' 'verify' '--old' '1111'")
		if got := emulatorTestRead(t, pin); got != external+"\n" {
			t.Fatalf("external PIN changed to %q", got)
		}
	}
	// Graftdeck's own PIN from before a restart (ownership is kept in memory only) is found by verifying it, and its
	// unenroll still works.
	writeAndroidFile(t, pin, []byte("1111\n"), 0o600)
	a.biometricPINs.Delete(d.ID)
	before := len(androidCallLines(t, root))
	if _, err := callAndroidTool(t, t.Context(), a, d, tool, map[string]any{"action": "unenroll"}); err == nil {
		t.Fatal("unenroll before Graftdeck knows its PIN again succeeded")
	}
	if err := a.ensureAndroidFingerprintPIN(t.Context(), d, "5554"); err != nil {
		t.Fatalf("Graftdeck's PIN after a restart: %v", err)
	}
	checkAndroidBiometricCommands(t, root, before, "'locksettings' 'set-pin' '1111'", "'locksettings' 'verify' '--old' '1111'")
	if _, err := callAndroidTool(t, t.Context(), a, d, tool, map[string]any{"action": "unenroll"}); err != nil {
		t.Fatalf("unenroll after finding the PIN: %v", err)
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
