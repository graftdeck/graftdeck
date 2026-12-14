package backend

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestX86SimInstallXcodeChecksNameBeforeOpen(t *testing.T) {
	x := &X86Sim{}
	err := x.InstallXcode(t.Context(), filepath.Join(t.TempDir(), "other.zip"), &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "an Xcode file is named") {
		t.Fatalf("expected a filename error before filesystem access, got %v", err)
	}
}

// Installing Xcode sets up what a source build and a test run need: the SDK from the .xip, Swift Build and XcodeGen,
// then XCTest's platform files from the SDK it registered. A step that fails is named, and the .xip copy is removed
// either way.
func TestX86SimInstallXcodeSetsUpTheBuildTools(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	cli := filepath.Join(dir, "x86sim")
	script := "#!/bin/sh\nprintf '%s%s\\n' \"$*\" \"${X86SIM_XCTEST_PLATFORMS:+ from $X86SIM_XCTEST_PLATFORMS}\" >> " + shellQuote(calls) + "\n" +
		"if [ \"$3\" = \"$FAIL\" ]; then echo \"$3 broke\" >&2; exit 3; fi\nexit 0\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	xip := filepath.Join(dir, "Xcode_27.2.xip")
	if err := os.WriteFile(xip, []byte("not really an xip"), 0o600); err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(dir, "home", "ws")
	if err := os.MkdirAll(ws, 0o700); err != nil {
		t.Fatal(err)
	}
	x := NewX86Sim([]string{cli}, []string{"sh", "-c"}, ws, time.Minute)
	x.ShellBin = cli
	staged := filepath.Join(dir, "home", "graftdeck-xcode", "Xcode_27.2.xip")
	// where x86sim dev setup sdk registers the Darwin SDK (SwiftPM's folder), with XCTest for the simulator in it
	home := filepath.Join(dir, "home")
	platforms := filepath.Join(home, ".swiftpm", "swift-sdks", "darwin.artifactbundle", "Developer", "Platforms")
	if err := os.MkdirAll(filepath.Join(platforms, "iPhoneSimulator.platform", "Developer", "Library", "Frameworks", "XCTest.framework"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")

	for fail, want := range map[string]string{"": "", "xcodegen": "the SDK is ready but xcodegen is not", "ios": "the SDK is ready but XCTest's platform files are not"} {
		_ = os.Remove(calls)
		t.Setenv("FAIL", fail)
		var out bytes.Buffer
		err := x.InstallXcode(t.Context(), xip, &out)
		if (want == "") != (err == nil) || (want != "" && !strings.Contains(err.Error(), want)) {
			t.Fatalf("FAIL=%q: err = %v, want %q", fail, err, want)
		}
		b, _ := os.ReadFile(calls)
		got := strings.Split(strings.TrimSpace(string(b)), "\n")
		wantCalls := []string{"dev setup sdk --xip " + staged, "dev setup swiftbuild", "dev setup xcodegen", "test fetch-platform ios from " + platforms}
		if fail == "xcodegen" {
			wantCalls = wantCalls[:3]
		}
		if strings.Join(got, "|") != strings.Join(wantCalls, "|") {
			t.Fatalf("FAIL=%q: x86sim calls %q, want %q", fail, got, wantCalls)
		}
		if _, err := os.Stat(staged); !os.IsNotExist(err) {
			t.Fatalf("FAIL=%q: the staged .xip is still there (%v)", fail, err)
		}
	}

	// no registered SDK with XCTest in it: x86sim is asked to find the files itself
	if err := os.RemoveAll(filepath.Join(home, ".swiftpm")); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(calls)
	t.Setenv("FAIL", "")
	if err := x.InstallXcode(t.Context(), xip, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(calls); !strings.HasSuffix(string(b), "\ntest fetch-platform ios\n") {
		t.Fatalf("without a registered SDK: %q", b)
	}

	_ = os.Remove(calls)
	t.Setenv("FAIL", "sdk")
	if err := x.InstallXcode(t.Context(), xip, &bytes.Buffer{}); err == nil {
		t.Fatal("a failed SDK setup was reported as done")
	}
	if b, _ := os.ReadFile(calls); strings.Contains(string(b), "swiftbuild") {
		t.Fatalf("build tools were set up after the SDK failed: %q", b)
	}
}
