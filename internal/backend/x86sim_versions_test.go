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

// Installing Xcode sets up what a source build needs: the SDK from the .xip, then Swift Build and XcodeGen. A build
// tool that fails is named, and the .xip copy is removed either way.
func TestX86SimInstallXcodeSetsUpTheBuildTools(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	cli := filepath.Join(dir, "x86sim")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + shellQuote(calls) + "\n" +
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
	staged := filepath.Join(dir, "home", "graftdeck-xcode", "Xcode_27.2.xip")

	for fail, want := range map[string]string{"": "", "xcodegen": "the SDK is ready but xcodegen is not"} {
		_ = os.Remove(calls)
		t.Setenv("FAIL", fail)
		var out bytes.Buffer
		err := x.InstallXcode(t.Context(), xip, &out)
		if (want == "") != (err == nil) || (want != "" && !strings.Contains(err.Error(), want)) {
			t.Fatalf("FAIL=%q: err = %v, want %q", fail, err, want)
		}
		b, _ := os.ReadFile(calls)
		got := strings.Split(strings.TrimSpace(string(b)), "\n")
		wantCalls := []string{"dev setup sdk --xip " + staged, "dev setup swiftbuild", "dev setup xcodegen"}
		if strings.Join(got, "|") != strings.Join(wantCalls, "|") {
			t.Fatalf("FAIL=%q: x86sim calls %q, want %q", fail, got, wantCalls)
		}
		if _, err := os.Stat(staged); !os.IsNotExist(err) {
			t.Fatalf("FAIL=%q: the staged .xip is still there (%v)", fail, err)
		}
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
