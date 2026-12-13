package backend

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Every Metal client in the hosted macOS prints XnuCpuMetal/metal2vulkan lines on stderr; they must not push the real
// error ("Unable to lookup in current state: Shutdown") out of an error message.
func TestFilterLinesDropsConfiguredNoise(t *testing.T) {
	ignore := []*regexp.Regexp{regexp.MustCompile(`^XnuCpuMetal: `), regexp.MustCompile(`^metal2vulkan: `)}
	in := "XnuCpuMetal: xm2v_device_open failed (cache=/x): device open: Vulkan(VkResultCode(-3))\n" +
		"metal2vulkan: the device llvmpipe: its float multiply rounds\n" +
		"An error was encountered processing the command (domain=com.apple.CoreSimulator.SimError, code=405):\n" +
		"Unable to lookup in current state: Shutdown\n"
	want := "An error was encountered processing the command (domain=com.apple.CoreSimulator.SimError, code=405):\n" +
		"Unable to lookup in current state: Shutdown\n"
	if got := filterLines(in, ignore); got != want {
		t.Fatalf("filterLines =\n%q\nwant\n%q", got, want)
	}
}

func TestFilterLinesKeepsEverythingWithoutPatterns(t *testing.T) {
	in := "XnuCpuMetal: a\nreal error\n"
	if got := filterLines(in, nil); got != in {
		t.Fatalf("filterLines with no patterns changed the text: %q", got)
	}
	// a line that only contains the word elsewhere is not noise
	ignore := []*regexp.Regexp{regexp.MustCompile(`^XnuCpuMetal: `)}
	in = "simctl: XnuCpuMetal: failed to load\n"
	if got := filterLines(in, ignore); got != in {
		t.Fatalf("filterLines dropped a line that does not start with the pattern: %q", got)
	}
}

// The hosted Xcode builds a scheme as Xcode's Run does, with the scheme's own build configuration: no forced Debug,
// which apps such as one with Development and Production configurations do not have.
func TestXNULinuxBuildsWithTheSchemesConfiguration(t *testing.T) {
	bin, ws, project := t.TempDir(), t.TempDir(), t.TempDir()
	// the session's folder in the hosted macOS exists once its project is synced
	for _, dir := range []string{filepath.Join(project, "App.xcodeproj"), filepath.Join(ws, "s1")} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/bash\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// ssh runs the remote command here; the hosted macOS's PlistBuddy is faked on PATH
	write("ssh", `remote="${@: -1}"; exec bash -c "${remote//\/usr\/libexec\/PlistBuddy/PlistBuddy}"`)
	write("xcodebuild", `for a in "$@"; do [ "$a" = -configuration ] && { echo "a configuration was forced"; exit 4; }; done
while [ $# -gt 0 ]; do [ "$1" = -derivedDataPath ] && dd=$2; shift; done
mkdir -p "$dd/Build/Products/Development-iphonesimulator/App.app"`)
	write("PlistBuddy", `echo dev.app`)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	x := NewXNULinux("hosted", "root", "", "", ws)
	x.SSHBin = filepath.Join(bin, "ssh")
	var log strings.Builder
	res, err := x.Build(t.Context(), "s1", Device{}, project, "App", &log)
	if err != nil || !strings.HasSuffix(res.App, "/Development-iphonesimulator/App.app") || res.BundleID != "dev.app" {
		t.Fatalf("build: %+v, %v\n%s", res, err, log.String())
	}
}

// Health lists the hosted macOS's simulator runtimes; two with one name say their builds.
func TestXNULinuxHealthNamesRuntimesThatShareAName(t *testing.T) {
	bin := t.TempDir()
	ssh := `#!/bin/bash
printf '27.2\nXcode 27.2\n{"runtimes":[{"name":"iOS 27.2","buildversion":"24B91016s"},{"name":"iOS 27.2","buildversion":"24B8117"},{"name":"tvOS 27.2","buildversion":"24K150"}]}\nMach Virtual Memory Statistics:\n'
`
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(ssh), 0o755); err != nil {
		t.Fatal(err)
	}
	x := NewXNULinux("hosted", "root", "", "", t.TempDir())
	x.SSHBin = filepath.Join(bin, "ssh")
	h, err := x.Health(t.Context())
	if err != nil || h["macos"] != "27.2" || h["xcode"] != "Xcode 27.2" || h["runtimes"] != "iOS 27.2 (24B91016s), iOS 27.2 (24B8117), tvOS 27.2" {
		t.Fatalf("health: %v, %v", h, err)
	}
}

// A device that stopped after its boot (the hosted macOS ended its simulator processes) is booted again and the app
// installed; one that cannot be booted says why.
func TestXNULinuxInstallBootsADeviceThatStopped(t *testing.T) {
	for _, tc := range []struct {
		name, bootExit string
		wantErr        string
	}{
		{"boots again", "0", ""},
		{"boot fails", "3", "booting it again failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin, state := t.TempDir(), t.TempDir()
			calls := filepath.Join(state, "calls")
			// the remote command runs here; simctl fails an install until the device is booted
			ssh := `#!/bin/bash
remote="${@: -1}"; echo "$remote" >> ` + calls + `
case "$remote" in
*"simctl install"*) [ -f ` + state + `/booted ] && exit 0
  echo "An error was encountered processing the command (domain=com.apple.CoreSimulator.SimError, code=405):" >&2
  echo "Unable to lookup in current state: Shutdown" >&2; exit 149;;
*"simctl boot "*) [ ` + tc.bootExit + ` = 0 ] && touch ` + state + `/booted; exit ` + tc.bootExit + `;;
esac
`
			if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(ssh), 0o755); err != nil {
				t.Fatal(err)
			}
			x := NewXNULinux("hosted", "root", "", "", t.TempDir())
			x.SSHBin = filepath.Join(bin, "ssh")
			err := x.Install(t.Context(), Device{ID: "DEV-1"}, "/w/App.app")
			got, _ := os.ReadFile(calls)
			if tc.wantErr == "" {
				if err != nil || strings.Count(string(got), "simctl install") != 2 || !strings.Contains(string(got), "simctl boot 'DEV-1'") {
					t.Fatalf("install: %v\ncalls:\n%s", err, got)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) || !strings.Contains(err.Error(), "JetsamEvent") || strings.Count(string(got), "simctl install") != 1 {
				t.Fatalf("install with a failing boot: %v\ncalls:\n%s", err, got)
			}
		})
	}
}

// Other install failures are not retried.
func TestXNULinuxInstallDoesNotRetryOtherFailures(t *testing.T) {
	bin := t.TempDir()
	calls := filepath.Join(t.TempDir(), "calls")
	ssh := "#!/bin/bash\necho \"${@: -1}\" >> " + calls + "\necho 'The application bundle is missing its Info.plist' >&2; exit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(ssh), 0o755); err != nil {
		t.Fatal(err)
	}
	x := NewXNULinux("hosted", "root", "", "", t.TempDir())
	x.SSHBin = filepath.Join(bin, "ssh")
	err := x.Install(t.Context(), Device{ID: "DEV-1"}, "/w/App.app")
	got, _ := os.ReadFile(calls)
	if err == nil || !strings.Contains(err.Error(), "Info.plist") || strings.Count(string(got), "\n") != 1 {
		t.Fatalf("install: %v\ncalls:\n%s", err, got)
	}
}

// With simslim configured, a new simulator boots slim (simslim slims it while it is shut down and boots it); without
// it, simctl boots it stock.
func TestXNULinuxBootsSlimWhenSimslimIsSet(t *testing.T) {
	for _, tc := range []struct {
		name, simslim, want, notWant string
	}{
		{"slim", "/var/root/simslim", "'/var/root/simslim' on 'DEV-1' && xcrun simctl bootstatus 'DEV-1' -b", "simctl boot "},
		{"stock", "", "xcrun simctl boot 'DEV-1' && xcrun simctl bootstatus 'DEV-1' -b", "simslim"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin, state := t.TempDir(), t.TempDir()
			calls := filepath.Join(state, "calls")
			if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/bash\necho \"${@: -1}\" >> "+calls+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			x := NewXNULinux("hosted", "root", "", "", t.TempDir())
			x.SSHBin, x.Simslim = filepath.Join(bin, "ssh"), tc.simslim
			if err := x.Boot(t.Context(), Device{ID: "DEV-1"}); err != nil {
				t.Fatal(err)
			}
			got, _ := os.ReadFile(calls)
			if !strings.Contains(string(got), tc.want) || strings.Contains(string(got), tc.notWant) {
				t.Fatalf("boot ran %q, want %q", got, tc.want)
			}
		})
	}
}
