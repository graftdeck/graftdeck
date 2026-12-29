package scripts_test

// The installer's x86sim step and its download sources, run for real against a loopback mirror (plain HTTP is
// allowed only to this machine). curl is the real one, except the panel checks at the end, which a wrapper answers so
// no running panel on this machine is asked.

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
)

const appImage = "#!/bin/sh\necho x86sim test build\n"

// A direct install.sh run writes its log under XDG_STATE_HOME, else under HOME, and fetches XcodeGen's default build
// settings into XDG_DATA_HOME, else into HOME: every test that runs it sets HOME to a temporary folder, so none writes
// into the real home of whoever runs the tests.
func TestMain(m *testing.M) {
	os.Unsetenv("XDG_STATE_HOME")
	os.Unsetenv("XDG_DATA_HOME")
	os.Exit(m.Run())
}

func sum(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

// mirror serves SHA256SUMS and one AppImage, the way x86sim's GitHub releases do.
func mirror(t *testing.T, sums string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/SHA256SUMS":
			fmt.Fprint(w, sums)
		case "/x86sim-9.9.9-x86_64.AppImage":
			fmt.Fprint(w, appImage)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

type install struct {
	dir, bin, x86dir, app, cfg string
	out                        string
	err                        error
}

// runInstall runs install.sh with a fake graftdeck binary into a temporary home, prefix and x86sim folder.
func runInstall(t *testing.T, args ...string) install {
	t.Helper()
	return runInstallWithConfig(t, "", args...)
}

func runInstallWithConfig(t *testing.T, config string, args ...string) install {
	t.Helper()
	curl, err := exec.LookPath("curl")
	if err != nil {
		t.Skip("no curl")
	}
	dir := t.TempDir()
	in := install{dir: dir, bin: filepath.Join(dir, "bin"), x86dir: filepath.Join(dir, "engines", "x86sim")}
	in.app = filepath.Join(in.x86dir, "x86sim.AppImage")
	in.cfg = filepath.Join(dir, "home", "graftdeck.json")
	if config != "" {
		must(t, os.MkdirAll(filepath.Dir(in.cfg), 0o700))
		must(t, os.WriteFile(in.cfg, []byte(config), 0o600))
	}
	wrap := filepath.Join(dir, "wrap")
	must(t, os.MkdirAll(wrap, 0o700))
	must(t, os.WriteFile(filepath.Join(wrap, "curl"), []byte("#!/bin/sh\ncase \"$*\" in */healthz*) [ \"$HEALTH\" = down ] && exit 7; exit 0 ;; */api/auth/state*) exit 7 ;; esac\nexec "+curl+" \"$@\"\n"), 0o700))
	fake := filepath.Join(dir, "graftdeck-build")
	must(t, os.WriteFile(fake, []byte("#!/bin/sh\nexit 0\n"), 0o700))
	base := []string{"install.sh", "--from", fake, "--home", filepath.Join(dir, "home"), "--prefix", in.bin,
		"--x86sim-dir", in.x86dir, "--no-service", "--listen", "127.0.0.1:9"}
	cmd := exec.CommandContext(t.Context(), "bash", append(base, args...)...)
	cmd.Env = append(os.Environ(), "PATH="+wrap+":"+os.Getenv("PATH"), "HOME="+dir)
	b, err := cmd.CombinedOutput()
	in.out, in.err = string(b), err
	return in
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestInstallerInstallsX86SimFromAMirror(t *testing.T) {
	srv := mirror(t, sum(appImage)+"  x86sim-9.9.9-x86_64.AppImage\n"+sum("zsync")+"  x86sim-9.9.9-x86_64.AppImage.zsync\n")
	in := runInstall(t, "--backend", "x86sim", "--x86sim", "yes", "--x86sim-url", srv.URL)
	if in.err != nil {
		t.Fatalf("install failed: %v\n%s", in.err, in.out)
	}
	b, err := os.ReadFile(in.app)
	if err != nil || string(b) != appImage {
		t.Fatalf("installed AppImage %q, %v", b, err)
	}
	if fi, _ := os.Stat(in.app); fi.Mode().Perm() != 0o755 {
		t.Errorf("AppImage mode %v", fi.Mode().Perm())
	}
	if to, err := os.Readlink(filepath.Join(in.bin, "x86sim")); err != nil || to != in.app {
		t.Errorf("PREFIX/x86sim links to %q, %v", to, err)
	}
	if _, err := os.Stat(in.app + ".part"); !os.IsNotExist(err) {
		t.Errorf("partial file left: %v", err)
	}
	cfg, err := os.ReadFile(in.cfg)
	// read as JSON: the installer writes it compact and its pool step may write it again indented (a Linux runner)
	var parsed struct {
		Backend struct {
			X86Sim struct {
				Command  []string `json:"command"`
				ShellBin string   `json:"shell_bin"`
			} `json:"x86sim"`
		} `json:"backend"`
	}
	body := regexp.MustCompile(`(?m)^\s*//.*$`).ReplaceAll(cfg, nil)
	if err != nil || json.Unmarshal(body, &parsed) != nil || strings.Join(parsed.Backend.X86Sim.Command, " ") != in.app || parsed.Backend.X86Sim.ShellBin != in.app {
		t.Errorf("configuration does not name the AppImage for both command and shell_bin: %s, %v", cfg, err)
	}
	// a home other than ~/.graftdeck: the commands it prints carry it
	if !strings.Contains(in.out, "GRAFTDECK_HOME="+filepath.Join(in.dir, "home")+" GRAFTDECK_CONFIG="+in.cfg+" graftdeck backup") ||
		!strings.Contains(in.out, "its panel answers") {
		t.Errorf("maintenance commands without this home, or panel state missing:\n%s", in.out)
	}
	if !strings.Contains(in.out, "Check x86sim's Setup") || !strings.Contains(in.out, "http://127.0.0.1:7380/") || !strings.Contains(in.out, "Apple-branded") {
		t.Errorf("no next step or Apple terms note:\n%s", in.out)
	}
}

func TestInstallerRefusesABadX86SimDownload(t *testing.T) {
	for name, sums := range map[string]string{
		"checksum mismatch": sum("something else") + "  x86sim-9.9.9-x86_64.AppImage\n",
		"lists no x86sim":   sum(appImage) + "  ../x86sim-9.9.9-x86_64.AppImage\n" + sum(appImage) + "  x86sim-9.9.9-arm64.AppImage\n",
	} {
		srv := mirror(t, sums)
		in := runInstall(t, "--backend", "x86sim", "--x86sim", "yes", "--x86sim-url", srv.URL)
		if in.err == nil || !strings.Contains(in.out, name) {
			t.Errorf("%s: err %v\n%s", name, in.err, in.out)
		}
		if _, err := os.Stat(in.x86dir); !os.IsNotExist(err) {
			t.Errorf("%s: x86sim folder created: %v", name, err)
		}
	}
}

func TestInstallerChecksALocalX86SimAgainstItsSums(t *testing.T) {
	for _, good := range []bool{true, false} {
		src := t.TempDir()
		file := filepath.Join(src, "x86sim-9.9.9-x86_64.AppImage")
		must(t, os.WriteFile(file, []byte(appImage), 0o644))
		want := sum(appImage)
		if !good {
			want = sum("tampered")
		}
		must(t, os.WriteFile(filepath.Join(src, "SHA256SUMS"), []byte(want+" *x86sim-9.9.9-x86_64.AppImage\n"), 0o644))
		in := runInstall(t, "--backend", "x86sim", "--x86sim", "yes", "--x86sim-from", file)
		_, statErr := os.Stat(in.app)
		if good && (in.err != nil || statErr != nil) || !good && (in.err == nil || statErr == nil) {
			t.Errorf("sums match %v: err %v, installed %v\n%s", good, in.err, statErr == nil, in.out)
		}
	}
}

func TestInstallerX86SimSkips(t *testing.T) {
	in := runInstall(t, "--backend", "x86sim", "--x86sim", "no")
	if in.err != nil {
		t.Fatalf("%v\n%s", in.err, in.out)
	}
	cfg, _ := os.ReadFile(in.cfg)
	if _, err := os.Stat(in.x86dir); !os.IsNotExist(err) || strings.Contains(string(cfg), `"command"`) {
		t.Errorf("--x86sim no installed something: %v, %s", err, cfg)
	}
	if runtime.GOOS == "linux" && runtime.GOARCH == "amd64" {
		return // auto installs here; the mirror test covers that
	}
	in = runInstall(t, "--backend", "x86sim")
	if in.err != nil || !strings.Contains(in.out, "it runs on x86-64 Linux") {
		t.Errorf("auto on %s/%s: %v\n%s", runtime.GOOS, runtime.GOARCH, in.err, in.out)
	}
	if _, err := os.Stat(in.x86dir); !os.IsNotExist(err) {
		t.Errorf("auto installed x86sim on a host that cannot run it")
	}
}

func TestInstallerSetsTheX86SimServePort(t *testing.T) {
	app := filepath.Join(t.TempDir(), "x86sim.AppImage")
	must(t, os.WriteFile(app, []byte(appImage), 0o700))
	in := runInstall(t, "--backend", "x86sim", "--x86sim", "yes", "--x86sim-from", app, "--x86sim-serve-port", "8432")
	if in.err != nil {
		t.Fatalf("%v\n%s", in.err, in.out)
	}
	cfg, err := os.ReadFile(in.cfg)
	must(t, err)
	for _, want := range []string{`"url": "http://127.0.0.1:8432"`, `"listen": "127.0.0.1:8432"`} {
		if !strings.Contains(string(cfg), want) {
			t.Errorf("missing %s in %s", want, cfg)
		}
	}
	if !strings.Contains(in.out, "http://127.0.0.1:8432/") || !strings.Contains(in.out, "ssh -L 8432:127.0.0.1:8432") {
		t.Errorf("instructions use the wrong x86sim address:\n%s", in.out)
	}
}

func TestInstallerUpdatesPortsOnlyWhenAsked(t *testing.T) {
	const previous = `// local configuration
{
  "name": "My panel",
  "panel": {"listen": "127.0.0.1:7390", "public_url": "https://panel.example/"},
  "backend": {"x86sim": {"serve": {"url": "http://127.0.0.1:7380", "tokens_file": "~/engine.json"}}}
}
`
	args := []string{"--backend", "x86sim", "--x86sim", "no", "--listen", "127.0.0.1:8500",
		"--device-listen", "127.0.0.1:8501", "--x86sim-serve-port", "8502", "--no-check"}
	for _, tc := range []struct {
		name   string
		flags  []string
		update bool
	}{
		{name: "keep by default"},
		{name: "keep in dry run", flags: []string{"--update-ports", "--dry-run"}},
		{name: "update ports and pools", flags: []string{"--update-ports", "--pools", "off"}, update: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := runInstallWithConfig(t, previous, append(args, tc.flags...)...)
			if in.err != nil {
				t.Fatalf("%v\n%s", in.err, in.out)
			}
			cfg, err := os.ReadFile(in.cfg)
			must(t, err)
			backup, err := os.ReadFile(in.cfg + ".bak")
			if !tc.update {
				if string(cfg) != previous || !os.IsNotExist(err) {
					t.Fatalf("configuration changed: %s, backup %v", cfg, err)
				}
				return
			}
			must(t, err)
			if string(backup) != previous {
				t.Errorf("backup differs from original: %s", backup)
			}
			var updated struct {
				Name    string
				Panel   map[string]string
				Backend struct {
					X86Sim struct{ Serve map[string]string }
				}
			}
			must(t, json.Unmarshal(cfg, &updated))
			if updated.Name != "My panel" || updated.Panel["public_url"] != "https://panel.example/" ||
				updated.Panel["listen"] != "127.0.0.1:8500" || updated.Panel["device_listen"] != "127.0.0.1:8501" ||
				updated.Backend.X86Sim.Serve["listen"] != "127.0.0.1:8502" || updated.Backend.X86Sim.Serve["url"] != "http://127.0.0.1:8502" ||
				updated.Backend.X86Sim.Serve["tokens_file"] != "~/engine.json" {
				t.Errorf("bad port update: %s", cfg)
			}
		})
	}
}

func TestInstallerCanDeferReadinessChecks(t *testing.T) {
	t.Setenv("HEALTH", "down")
	in := runInstall(t, "--backend", "x86sim", "--x86sim", "no", "--no-check")
	if in.err != nil || strings.Contains(in.out, "graftdeck doctor") || strings.Contains(in.out, "panel does not answer") {
		t.Fatalf("%v\n%s", in.err, in.out)
	}
	if _, err := os.Stat(filepath.Join(in.bin, "graftdeck")); err != nil {
		t.Fatal(err)
	}
}

func fakeEngineHost(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	fakeCommand(t, dir, "uname", `case "$1" in -s) echo Linux ;; -m) echo x86_64 ;; *) exit 1 ;; esac`)
	fakeCommand(t, dir, "x86sim", "exit 0")
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	return dir
}

func fakeCommand(t *testing.T, dir, name, code string) {
	t.Helper()
	must(t, os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+code+"\n"), 0o700))
}

func TestInstallerPoolSizing(t *testing.T) {
	fakeEngineHost(t)
	meminfo := filepath.Join(t.TempDir(), "meminfo")
	t.Setenv("GRAFTDECK_POOL_MEMINFO_PATH", meminfo)
	t.Setenv("GRAFTDECK_POOLS", "")
	for _, tc := range []struct {
		name       string
		mem        int
		android    bool
		ios, spare int
	}{
		{"low memory", 8192, true, 0, 0},
		{"below iPhone threshold with both engines", 9216, true, 0, 0},
		{"single iPhone threshold", 9728, true, 1, 0},
		{"one each threshold", 13312, true, 1, 1},
		{"two iPhones and Android threshold", 16896, true, 2, 1},
		{"test PC under WSL", 16281, true, 1, 1},
		{"iOS only", 13312, false, 2, 0},
		{"missing MemTotal", 0, true, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := "MemAvailable: 999999999 kB\n"
			if tc.mem != 0 {
				s += fmt.Sprintf("MemTotal: %d kB\n", tc.mem*1024)
			}
			must(t, os.WriteFile(meminfo, []byte(s), 0o600))
			kept := ""
			if tc.android {
				kept = `{"backend":{"kind":"x86sim","enabled":["x86sim","android"]}}`
			}
			in := runInstallWithConfig(t, kept, "--no-check")
			assertPoolSizes(t, in, tc.ios, tc.spare)
			if !strings.Contains(in.out, fmt.Sprintf("MemTotal %d MiB", tc.mem)) {
				t.Fatalf("no explanation of memory choice:\n%s", in.out)
			}
		})
	}
}

func assertPoolSizes(t *testing.T, in install, ios, android int) {
	t.Helper()
	if in.err != nil {
		t.Fatalf("install: %v\n%s", in.err, in.out)
	}
	raw, err := os.ReadFile(in.cfg)
	must(t, err)
	cfg, err := config.Parse(raw)
	must(t, err)
	pool, _ := cfg.ResolvedX86SimPool()
	if pool.Size != ios || cfg.Backend.Android.Pool.Size != android {
		t.Fatalf("want pools %d/%d, got %d/%d\n%s", ios, android, pool.Size, cfg.Backend.Android.Pool.Size, in.out)
	}
}

func TestInstallerPoolFlags(t *testing.T) {
	fakeEngineHost(t)
	meminfo := filepath.Join(t.TempDir(), "meminfo")
	must(t, os.WriteFile(meminfo, []byte("MemTotal: 10485760 kB\n"), 0o600))
	t.Setenv("GRAFTDECK_POOL_MEMINFO_PATH", meminfo)
	const kept = `{"backend":{"kind":"x86sim","enabled":["x86sim","android"],"android":{"max_instances":3}},"session":{"warm_pool":1}}`
	t.Setenv("GRAFTDECK_POOLS", "ios=3,android=2")
	assertPoolSizes(t, runInstallWithConfig(t, kept, "--no-check"), 3, 2)
	assertPoolSizes(t, runInstallWithConfig(t, kept, "--no-check", "--pools", "off"), 0, 0)
	assertPoolSizes(t, runInstallWithConfig(t, kept, "--no-check", "--pools", "auto",
		"--pool-reserve-mib", "4096", "--pool-ios-mib", "2048", "--pool-android-mib", "2048"), 2, 1)
	t.Setenv("GRAFTDECK_POOLS", "")
	assertPoolSizes(t, runInstallWithConfig(t, kept, "--no-check"), 1, 0)
	off := `{"backend":{"kind":"x86sim","enabled":["x86sim","android"],"x86sim":{"pool":{"size":0}},"android":{"pool":{"size":0}}}}`
	assertPoolSizes(t, runInstallWithConfig(t, off, "--no-check"), 0, 0)
	for _, args := range [][]string{
		{"--pools"}, {"--pools", ""}, {"--pools", "ios=-1,android=1"}, {"--pools", "ios=2,android=1; false"},
		{"--pools", "android=1,ios=2"}, {"--ready-timeout-seconds", "-1"}, {"--pool-ios-mib", "0"},
		{"--pool-android-mib", "1.5"}, {"--pool-reserve-mib", "not-a-number"},
	} {
		if in := runInstall(t, args...); in.err == nil {
			t.Errorf("accepted %v:\n%s", args, in.out)
		}
	}
}

func TestWindowsInstallerPoolFlags(t *testing.T) {
	run := windowsInstallerDryRun(t)
	t.Setenv("GRAFTDECK_POOLS", "ios=2,android=1")
	t.Setenv("GRAFTDECK_READY_TIMEOUT_SECONDS", "60")
	for _, tc := range []struct {
		args []string
		want string
		fail bool
	}{
		{nil, "Device pools: ios=2,android=1", false},
		{[]string{"-Pools", "off", "-ReadyTimeoutSeconds", "0"}, "Device pools: off (engine-host MemTotal in auto mode). Readiness timeout: 0s.", false},
		{[]string{"-Pools", "invalid"}, "Use -Pools", true},
	} {
		out, err := run(tc.args...)
		if (err != nil) != tc.fail || !strings.Contains(out, tc.want) {
			t.Errorf("flags %v: %v\n%s", tc.args, err, out)
		}
	}
}

func windowsInstallerDryRun(t *testing.T) func(...string) (string, error) {
	t.Helper()
	if runtime.GOOS != "windows" {
		t.Skip("the PowerShell installer's dry run uses Windows paths and registry")
	}
	powershell, err := exec.LookPath("powershell.exe")
	if err != nil {
		t.Skip("Windows PowerShell not installed")
	}
	dir := t.TempDir()
	// LOCALAPPDATA is dir, where the installer keeps its graftdeck folder: the fake binary must not take that name.
	binary, xip := filepath.Join(dir, "bin", "graftdeck"), filepath.Join(dir, "Xcode.xip")
	must(t, os.MkdirAll(filepath.Dir(binary), 0o700))
	must(t, os.WriteFile(binary, nil, 0o600))
	must(t, os.WriteFile(xip, nil, 0o600))
	return func(flags ...string) (string, error) {
		args := []string{"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", "install.ps1", "-DryRun", "-From", binary, "-Xcode", xip}
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, powershell, append(args, flags...)...)
		cmd.Env = append(os.Environ(), "LOCALAPPDATA="+dir) // every run writes its transcript there
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
}

func TestWindowsInstallerAndroidDryRun(t *testing.T) {
	run := windowsInstallerDryRun(t)
	for _, tc := range []struct {
		name string
		args []string
		want []string
		fail bool
	}{
		{"emulator", []string{"-Android", "emulator", "-AcceptAndroidSdkLicense"},
			[]string{"this PC's WSL distro", "Android SDK licence these packages ask for", "backend.android.engine=emulator", "ready-device pool"}, false},
		{"cuttlefish", []string{"-Android", "cuttlefish"}, []string{"backend.android.engine=cuttlefish", "rerunning the installer"}, false},
		{"no", []string{"-Android", "no"}, []string{"Skip Android installation"}, false},
		{"yes", []string{"-Android", "yes"}, []string{"No Android SDK licence prompt", "backend.android.engine=cuttlefish"}, false},
		{"ask", []string{"-Android", "ask"}, []string{"Skip Android installation"}, false},
		{"auto", []string{"-Android", "auto"}, []string{"backend.android.engine=cuttlefish"}, false},
		{"refused", []string{"-Android", "emulator"},
			[]string{"requires -AcceptAndroidSdkLicense", "https://developer.android.com/studio/terms"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := run(tc.args...)
			if (err != nil) != tc.fail {
				t.Fatalf("%v\n%s", err, out)
			}
			for _, want := range tc.want {
				if !strings.Contains(out, want) {
					t.Errorf("missing %q in\n%s", want, out)
				}
			}
			if tc.name != "emulator" && strings.Contains(out, "these packages ask for") {
				t.Errorf("plans licence acceptance without consent:\n%s", out)
			}
			if strings.Contains(out, "sdkmanager --licenses") {
				t.Errorf("plans to accept every pending SDK licence:\n%s", out)
			}
		})
	}
}

func TestWindowsInstallerWiresAndroidConsentToWSL(t *testing.T) {
	raw, err := os.ReadFile("install.ps1")
	must(t, err)
	script := string(raw)
	for _, want := range []string{
		"[switch]$AcceptAndroidSdkLicense",
		"$settings.AcceptAndroidSdkLicense = [bool]$AcceptAndroidSdkLicense",
		"if ($Android -eq 'emulator' -and -not $androidInteractive -and -not $AcceptAndroidSdkLicense)",
		`if ((Read-Host "Accept Google's Android SDK licence and install the Emulator? [y/N]") -match '^\s*(y|yes|e|evet)\s*$') { return 'emulator' }`,
		"$argsSh += @('--android', $androidEngine)",
		"if ($androidEngine -eq 'emulator') { $argsSh += '--accept-android-sdk-license' }",
		"if ($androidEngine -eq 'emulator') { $androidHostArgs += '--emulator' }",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("missing %q in PowerShell installer", want)
		}
	}
	licence := strings.Index(script, "Full agreement: $androidSdkTerms")
	prompt := strings.Index(script, "Read-Host \"Accept Google's Android SDK licence")
	if strings.Count(script, "'--accept-android-sdk-license'") != 1 || licence < 0 || prompt <= licence {
		t.Fatal("PowerShell must show the licence before asking and pass consent to WSL only for the resolved Emulator choice")
	}
}

func fakeDeviceConfig(t *testing.T) (string, config.Config) {
	t.Helper()
	dir := fakeEngineHost(t)
	fakeCommand(t, dir, "graftdeck", `cat "$EFFECTIVE_CONFIG"`)
	t.Setenv("EFFECTIVE_CONFIG", filepath.Join(dir, "effective.json"))
	t.Setenv("GRAFTDECK_READY_POLL_SECONDS", "1")
	t.Setenv("GRAFTDECK_READY_PROBE_SECONDS", "2")
	t.Setenv("GRAFTDECK_READY_STALL_SECONDS", "10")
	cfg := config.Default()
	cfg.Paths.Home = dir
	cfg.Panel.TokenFile = filepath.Join(dir, "panel.token")
	cfg.Panel.Listen = "127.0.0.1:7390"
	cfg.Backend.X86Sim.Command = []string{filepath.Join(dir, "x86sim")}
	cfg.Backend.Enabled = []string{"x86sim", "android"}
	must(t, os.WriteFile(cfg.Panel.TokenFile, []byte("local-test-key\n"), 0o600))
	return dir, cfg
}

func writeEffectiveConfig(t *testing.T, cfg config.Config) {
	t.Helper()
	data, err := json.Marshal(cfg)
	must(t, err)
	must(t, os.WriteFile(os.Getenv("EFFECTIVE_CONFIG"), data, 0o600))
}

const xcodeDevStatus = `ok      iOS SDK  iPhoneSimulator27.2
ok      Swift Build  installed
ok      XcodeGen  xcodegen 2.49.0
ok      Apple's xcresulttool (from Xcode.xip, in a phone) Xcode 27.2 (27B52): xcresulttool
`

// The Xcode step also leaves XCTest's platform files where x86sim test looks for them: copied from the SDK it just
// built (a newer Xcode's replace an older copy), and on a rerun only when x86sim does not find them by itself.
func TestInstallerSkipsOnlyMatchingCompleteXcode(t *testing.T) {
	const status = xcodeDevStatus
	for _, tc := range []struct {
		name, before, archive string
		force, skip, fails    bool
		xctestThere           bool
	}{
		{name: "matching", before: status, skip: true},
		{name: "matching with XCTest files", before: status, skip: true, xctestThere: true},
		{name: "rebuilt over XCTest files", before: status, force: true, xctestThere: true},
		{name: "forced", before: status, force: true},
		{name: "other version", before: strings.ReplaceAll(status, "Xcode 27.2", "Xcode 27.20")},
		{name: "simulator parts missing", before: status + "missing Apple's simulator parts\n"},
		{name: "xcresulttool missing", before: strings.Replace(status, "ok      Apple's xcresulttool", "missing Apple's xcresulttool", 1)},
		{name: "SDK missing", before: strings.Replace(status, "ok      iOS SDK", "missing iOS SDK", 1)},
		{name: "Swift Build missing", before: strings.Replace(status, "ok      Swift Build", "missing Swift Build", 1)},
		{name: "XcodeGen missing", before: strings.Replace(status, "ok      XcodeGen", "missing XcodeGen", 1)},
		{name: "renamed archive", before: status, archive: "my Xcode.xip"},
		{name: "build fails", before: status, force: true, fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, cfg := fakeDeviceConfig(t)
			writeEffectiveConfig(t, cfg)
			archive := tc.archive
			if archive == "" {
				archive = "Xcode_27.2.xip"
			}
			archive = filepath.Join(dir, "archive with spaces", archive)
			must(t, os.MkdirAll(filepath.Dir(archive), 0o700))
			must(t, os.WriteFile(archive, nil, 0o600))
			fixture := filepath.Join(dir, "dev-status")
			must(t, os.WriteFile(fixture, []byte(tc.before), 0o600))
			must(t, os.WriteFile(fixture+".complete", []byte(status), 0o600))
			t.Setenv("XCODE_FIXTURE", fixture)
			t.Setenv("XCODE_ARCHIVE", archive)
			t.Setenv("XCODE_FAIL", fmt.Sprint(tc.fails))
			actions := filepath.Join(dir, "actions")
			t.Setenv("XCODE_ACTIONS", actions)
			// x86sim dev setup sdk registers the SDK where SwiftPM keeps it: ~/.swiftpm on a stock Ubuntu
			platforms := filepath.Join(dir, ".swiftpm", "swift-sdks", "darwin.artifactbundle", "Developer", "Platforms")
			must(t, os.MkdirAll(filepath.Join(platforms, "iPhoneSimulator.platform", "Developer", "Library", "Frameworks", "XCTest.framework"), 0o700))
			copied := filepath.Join(dir, "sdks-iPhoneSimulator")
			t.Setenv("XCTEST_COPY", copied)
			t.Setenv("X86SIM_XCTEST_PLATFORMS", "")
			t.Setenv("XDG_CONFIG_HOME", "")
			if tc.xctestThere {
				must(t, os.WriteFile(copied, nil, 0o600))
			}
			fakeCommand(t, dir, "timeout", `shift 2; exec "$@"`)
			fakeCommand(t, dir, "x86sim", `
case "$*" in
  'dev status') echo status >> "$XCODE_ACTIONS"; cat "$XCODE_FIXTURE" ;;
  'dev setup sdk --xip '*)
    [ "$#" -eq 5 ] && [ "$5" = "$XCODE_ARCHIVE" ] || exit 1
    echo sdk >> "$XCODE_ACTIONS"
    [ "$XCODE_FAIL" = false ] ;;
  'dev setup swiftbuild') echo swiftbuild >> "$XCODE_ACTIONS" ;;
  'dev setup xcodegen') echo xcodegen >> "$XCODE_ACTIONS"; cp "$XCODE_FIXTURE.complete" "$XCODE_FIXTURE" ;;
  'test fetch-platform ios')
    # x86sim 0.12.9 finds the files by itself only once they are in its sdks/ folder
    if [ -n "$X86SIM_XCTEST_PLATFORMS" ]; then echo "fetch $X86SIM_XCTEST_PLATFORMS" >> "$XCODE_ACTIONS"; : > "$XCTEST_COPY"
    else echo probe >> "$XCODE_ACTIONS"; [ -e "$XCTEST_COPY" ]; fi ;;
  *) exit 1 ;;
esac`)
			args := []string{"install.sh", "--from", filepath.Join(dir, "graftdeck"), "--prefix", filepath.Join(dir, "bin"),
				"--home", dir, "--xcode", archive, "--no-service", "--no-check", "--pools", "off"}
			if tc.force {
				args = append(args, "--rebuild-xcode")
			}
			cmd := exec.CommandContext(t.Context(), "bash", args...)
			cmd.Env = append(os.Environ(), "HOME="+dir)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("installation: %v\n%s", err, out)
			}
			fetch := "fetch " + platforms + "\n"
			wantEvents, wantMessage := "status\nsdk\nswiftbuild\nxcodegen\nstatus\n"+fetch, "Xcode 27.2 is set up."
			if tc.skip {
				wantEvents, wantMessage = "status\nprobe\n"+fetch, "Xcode 27.2 is already set up"
				if tc.xctestThere {
					wantEvents = "status\nprobe\n"
				}
			}
			if tc.fails {
				wantEvents, wantMessage = "status\nsdk\n", "Xcode setup failed. Check Platforms › iOS in the panel."
			}
			events, err := os.ReadFile(actions)
			must(t, err)
			if string(events) != wantEvents || !strings.Contains(string(out), wantMessage) {
				t.Fatalf("want %q and %q, got %q\n%s", wantEvents, wantMessage, events, out)
			}
			if !tc.fails && !strings.Contains(string(out), "XCTest platform files are") {
				t.Fatalf("no word on XCTest's platform files:\n%s", out)
			}
		})
	}
}

// x86sim's Linux build of XcodeGen leaves out its default build settings, so an app from a project.yml without
// PRODUCT_NAME builds with no name and fails. After the Xcode step the installer fetches them for the installed version
// next to the binary, on every run until they are there (a rerun repairs an earlier setup); a failed fetch is a
// warning that names the command, never a failed installation, and leaves nothing behind.
func TestInstallerFetchesXcodeGenSettings(t *testing.T) {
	dir, cfg := fakeDeviceConfig(t)
	writeEffectiveConfig(t, cfg)
	archive := filepath.Join(dir, "Xcode_27.2.xip")
	must(t, os.WriteFile(archive, nil, 0o600))
	// a space in the path: the line splits no path
	tool := filepath.Join(dir, "data dir", "omarchy-apple-dev", "xcodegen")
	version := filepath.Join(tool, "xcodegen-2.49.0")
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data dir"))
	fixture := filepath.Join(dir, "XcodeGen-2.49.0.tar.gz")
	writeTarGz(t, fixture, []string{"XcodeGen-2.49.0/", "XcodeGen-2.49.0/README.md", "XcodeGen-2.49.0/SettingPresets/",
		"XcodeGen-2.49.0/SettingPresets/base.yml", "XcodeGen-2.49.0/SettingPresets/Configs/", "XcodeGen-2.49.0/SettingPresets/Configs/debug.yml"})
	calls := filepath.Join(dir, "curl-calls")
	// the fixture's files are not XcodeGen's: the checksum the line checks is the fixture's until the mismatch below
	t.Setenv("GRAFTDECK_XCODEGEN_PRESETS_SHA256", presetsTreeSHA256(map[string]string{
		"base.yml": "XcodeGen-2.49.0/SettingPresets/base.yml", "Configs/debug.yml": "XcodeGen-2.49.0/SettingPresets/Configs/debug.yml"}))
	t.Setenv("XCODEGEN_TOOL", tool)
	t.Setenv("XCODEGEN_FIXTURE", fixture)
	t.Setenv("CURL_CALLS", calls)
	t.Setenv("CURL_FAILS", "false")
	t.Setenv("XCODE_STATUS_REPORT", xcodeDevStatus)
	fakeCommand(t, dir, "timeout", `shift 2; exec "$@"`)
	// x86sim dev setup xcodegen on Linux: the binary in its version's folder and a link to that folder, nothing else
	fakeCommand(t, dir, "x86sim", `
case "$*" in
  'dev status') printf '%s' "$XCODE_STATUS_REPORT" ;;
  'dev setup sdk --xip '*|'dev setup swiftbuild'|'test fetch-platform ios') ;;
  'dev setup xcodegen')
    mkdir -p "$XCODEGEN_TOOL/xcodegen-2.49.0" && printf '#!/bin/sh\n' > "$XCODEGEN_TOOL/xcodegen-2.49.0/xcodegen" &&
      chmod +x "$XCODEGEN_TOOL/xcodegen-2.49.0/xcodegen" && ln -sfn xcodegen-2.49.0 "$XCODEGEN_TOOL/current" ;;
  *) exit 1 ;;
esac`)
	fakeCommand(t, dir, "curl", `
echo "$*" >> "$CURL_CALLS"
while [ $# -gt 1 ]; do [ "$1" = -o ] && out=$2; shift; done
if [ "$CURL_FAILS" = false ] && [ "$1" = https://codeload.github.com/yonaskolb/XcodeGen/tar.gz/refs/tags/2.49.0 ]; then exec cp "$XCODEGEN_FIXTURE" "$out"; fi
echo 'curl: (6) Could not resolve host: codeload.github.com' >&2
exit 6`)
	b, err := os.ReadFile("install.sh")
	must(t, err)
	command := regexp.MustCompile(`(?m)^XCODEGEN_PRESETS='([^']+)'$`).FindStringSubmatch(string(b))
	if command == nil {
		t.Fatal("install.sh has no XCODEGEN_PRESETS line")
	}
	install := func(args ...string) string {
		t.Helper()
		base := []string{"install.sh", "--from", filepath.Join(dir, "graftdeck"), "--prefix", filepath.Join(dir, "bin"),
			"--home", dir, "--no-service", "--no-check", "--pools", "off"}
		cmd := exec.CommandContext(t.Context(), "bash", append(base, args...)...)
		cmd.Env = append(os.Environ(), "HOME="+dir)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("installation: %v\n%s", err, out)
		}
		return string(out)
	}
	fetches := func() int { // the scrcpy step asks curl too
		b, _ := os.ReadFile(calls)
		return strings.Count(string(b), "https://codeload.github.com/yonaskolb/XcodeGen/")
	}
	leftovers := func() []string {
		l, err := filepath.Glob(filepath.Join(version, ".SettingPresets.*"))
		must(t, err)
		return l
	}
	fetched := func(when, out string, want int) {
		t.Helper()
		base, _ := os.ReadFile(filepath.Join(version, "SettingPresets", "base.yml"))
		_, debug := os.Stat(filepath.Join(version, "SettingPresets", "Configs", "debug.yml"))
		_, readme := os.Stat(filepath.Join(version, "README.md"))
		if string(base) != "XcodeGen-2.49.0/SettingPresets/base.yml" || debug != nil || !os.IsNotExist(readme) || len(leftovers()) != 0 ||
			fetches() != want || strings.Contains(out, "XcodeGen has no default build settings") {
			t.Fatalf("%s: settings %q, %v, README %v, leftovers %v, %d fetches (want %d)\n%s", when, base, debug, readme, leftovers(), fetches(), want, out)
		}
	}

	out := install("--xcode", archive, "--rebuild-xcode")
	fetched("Xcode set up", out, 1)
	if !strings.Contains(out, "Added the default build settings of XcodeGen 2.49.0 to "+filepath.Join(version, "SettingPresets")) {
		t.Fatalf("no word on the fetched settings:\n%s", out)
	}
	fetched("rerun with the settings in place", install("--xcode", archive), 1)
	// a folder without base.yml (an earlier copy cut short) is replaced, also on a run without --xcode
	must(t, os.Remove(filepath.Join(version, "SettingPresets", "base.yml")))
	fetched("settings without base.yml", install(), 2)

	must(t, os.RemoveAll(filepath.Join(version, "SettingPresets")))
	t.Setenv("CURL_FAILS", "true")
	out = install("--xcode", archive)
	if _, err := os.Stat(filepath.Join(version, "SettingPresets")); !os.IsNotExist(err) || len(leftovers()) != 0 || fetches() != 3 ||
		!strings.Contains(out, "PRODUCT_NAME builds with no name and fails. To fetch them, run: "+command[1]) {
		t.Fatalf("failed fetch: settings %v, leftovers %v, %d fetches\n%s", err, leftovers(), fetches(), out)
	}

	// an entry that is not a file is refused even when the files match: a link XcodeGen would read is not in the checksum
	t.Setenv("CURL_FAILS", "false")
	linked := filepath.Join(dir, "XcodeGen-2.49.0-link.tar.gz")
	writeTarGz(t, linked, []string{"XcodeGen-2.49.0/", "XcodeGen-2.49.0/SettingPresets/", "XcodeGen-2.49.0/SettingPresets/base.yml",
		"XcodeGen-2.49.0/SettingPresets/Configs/", "XcodeGen-2.49.0/SettingPresets/Configs/debug.yml",
		"XcodeGen-2.49.0/SettingPresets/Platforms/ -> /etc"})
	t.Setenv("XCODEGEN_FIXTURE", linked)
	out = install("--xcode", archive)
	if _, err := os.Stat(filepath.Join(version, "SettingPresets")); !os.IsNotExist(err) || len(leftovers()) != 0 || fetches() != 4 ||
		!strings.Contains(out, "do not match their checksum") {
		t.Fatalf("settings with a link: %v, leftovers %v, %d fetches\n%s", err, leftovers(), fetches(), out)
	}
	t.Setenv("XCODEGEN_FIXTURE", fixture)

	// files that do not match the checksum Graftdeck knows for that version (XcodeGen's own, here) are not installed
	t.Setenv("GRAFTDECK_XCODEGEN_PRESETS_SHA256", "")
	out = install("--xcode", archive)
	if _, err := os.Stat(filepath.Join(version, "SettingPresets")); !os.IsNotExist(err) || len(leftovers()) != 0 || fetches() != 5 ||
		!strings.Contains(out, "The default build settings of XcodeGen 2.49.0 do not match their checksum") ||
		!strings.Contains(out, "PRODUCT_NAME builds with no name and fails") {
		t.Fatalf("settings that do not match: %v, leftovers %v, %d fetches\n%s", err, leftovers(), fetches(), out)
	}

	// no XcodeGen, nothing to fetch and nothing to say
	must(t, os.RemoveAll(tool))
	if out := install("--xcode", archive); fetches() != 5 || strings.Contains(out, "XcodeGen has no default build settings") {
		t.Fatalf("XcodeGen not installed: %d fetches\n%s", fetches(), out)
	}
}

// presetsTreeSHA256 is the checksum the XcodeGen settings line takes of a SettingPresets folder: sha256sum of each file
// (./path), the lines in byte order of their paths, and sha256sum of those lines.
func presetsTreeSHA256(files map[string]string) string {
	paths := slices.Sorted(maps.Keys(files))
	var lines strings.Builder
	for _, p := range paths {
		fmt.Fprintf(&lines, "%x  ./%s\n", sha256.Sum256([]byte(files[p])), p)
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(lines.String())))
}

// writeTarGz writes a .tar.gz of these folders (ending in /), links ("name -> target") and files, each file holding its
// own name.
func writeTarGz(t *testing.T, path string, names []string) {
	t.Helper()
	f, err := os.Create(path)
	must(t, err)
	defer f.Close()
	zw := gzip.NewWriter(f)
	tw := tar.NewWriter(zw)
	for _, name := range names {
		h := &tar.Header{Name: name, Mode: 0o644, Typeflag: tar.TypeReg, Size: int64(len(name))}
		if link, target, ok := strings.Cut(name, " -> "); ok {
			h.Name, h.Linkname, h.Typeflag, h.Size = strings.TrimSuffix(link, "/"), target, tar.TypeSymlink, 0
		} else if strings.HasSuffix(name, "/") {
			h.Mode, h.Typeflag, h.Size = 0o755, tar.TypeDir, 0
		}
		must(t, tw.WriteHeader(h))
		if h.Typeflag == tar.TypeReg {
			_, err := tw.Write([]byte(name))
			must(t, err)
		}
	}
	must(t, tw.Close())
	must(t, zw.Close())
}

// The Windows installer runs its own Xcode steps and then asks install.sh for the XCTest step: --xctest-platform
// always after it built the SDK, missing on a rerun. A failure exits nonzero with the command to run by hand, so the
// Windows side warns and goes on.
func TestInstallerSetsUpXCTestPlatformFilesForWindows(t *testing.T) {
	for _, tc := range []struct {
		name, when             string
		sdk, there, fetchFails bool
		wantEvents, wantOut    string
		fails                  bool
	}{
		{name: "rerun, files there", when: "missing", sdk: true, there: true, wantEvents: "probe\n", wantOut: "XCTest platform files are in place."},
		{name: "rerun, files missing", when: "missing", sdk: true, wantEvents: "probe\nfetch {platforms}\n", wantOut: "XCTest platform files are set up."},
		{name: "SDK just built", when: "always", sdk: true, there: true, wantEvents: "fetch {platforms}\n", wantOut: "XCTest platform files are set up."},
		{name: "copy fails", when: "always", sdk: true, fetchFails: true, wantEvents: "fetch {platforms}\n", fails: true,
			wantOut: "Run: X86SIM_XCTEST_PLATFORMS={platforms} {x86sim} test fetch-platform ios"},
		{name: "no SDK", when: "missing", wantEvents: "probe\n", fails: true,
			wantOut: "Run: X86SIM_XCTEST_PLATFORMS=<the Xcode SDK>/Developer/Platforms {x86sim} test fetch-platform ios"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, cfg := fakeDeviceConfig(t)
			writeEffectiveConfig(t, cfg)
			platforms := filepath.Join(dir, ".swiftpm", "swift-sdks", "darwin.artifactbundle", "Developer", "Platforms")
			if tc.sdk {
				must(t, os.MkdirAll(filepath.Join(platforms, "iPhoneSimulator.platform", "Developer", "Library", "Frameworks", "XCTest.framework"), 0o700))
			}
			copied, actions := filepath.Join(dir, "sdks-iPhoneSimulator"), filepath.Join(dir, "actions")
			if tc.there {
				must(t, os.WriteFile(copied, nil, 0o600))
			}
			t.Setenv("XCTEST_COPY", copied)
			t.Setenv("XCODE_ACTIONS", actions)
			t.Setenv("FETCH_FAILS", fmt.Sprint(tc.fetchFails))
			t.Setenv("X86SIM_XCTEST_PLATFORMS", "")
			t.Setenv("XDG_CONFIG_HOME", "")
			fakeCommand(t, dir, "timeout", `shift 2; exec "$@"`)
			fakeCommand(t, dir, "x86sim", `
[ "$*" = 'test fetch-platform ios' ] || exit 1
if [ -n "$X86SIM_XCTEST_PLATFORMS" ]; then
  echo "fetch $X86SIM_XCTEST_PLATFORMS" >> "$XCODE_ACTIONS"
  [ "$FETCH_FAILS" = false ] || { echo 'x86sim test: copy failed' >&2; exit 1; }
  : > "$XCTEST_COPY"
else
  echo probe >> "$XCODE_ACTIONS"; [ -e "$XCTEST_COPY" ]
fi`)
			cmd := exec.CommandContext(t.Context(), "bash", "install.sh", "--home", dir, "--prefix", dir, "--xctest-platform", tc.when)
			cmd.Env = append(os.Environ(), "HOME="+dir)
			out, err := cmd.CombinedOutput()
			events, _ := os.ReadFile(actions)
			want := strings.NewReplacer("{platforms}", platforms, "{x86sim}", filepath.Join(dir, "x86sim"))
			if (err != nil) != tc.fails || string(events) != want.Replace(tc.wantEvents) || !strings.Contains(string(out), want.Replace(tc.wantOut)) {
				t.Fatalf("err %v, events %q (want %q)\n%s", err, events, want.Replace(tc.wantEvents), out)
			}
			if _, err := os.Stat(filepath.Join(dir, ".local", "state", "graftdeck")); !os.IsNotExist(err) {
				t.Fatalf("a step for the Windows installer wrote a log of its own: %v", err)
			}
		})
	}
	cmd := exec.CommandContext(t.Context(), "bash", "install.sh", "--xctest-platform", "sometimes")
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("accepted --xctest-platform sometimes:\n%s", out)
	}
}

func TestInstallerReportsXcodeStatusToWindows(t *testing.T) {
	dir, cfg := fakeDeviceConfig(t)
	writeEffectiveConfig(t, cfg)
	t.Setenv("XCODE_STATUS_REPORT", xcodeDevStatus)
	fakeCommand(t, dir, "x86sim", `[ "$*" = 'dev status' ] && printf '%s' "$XCODE_STATUS_REPORT"`)
	cmd := exec.CommandContext(t.Context(), "bash", "install.sh", "--home", dir, "--prefix", dir,
		"--xcode-status", "--xcode", "Xcode_27.2.xip")
	out, err := cmd.CombinedOutput()
	must(t, err)
	var status struct {
		Version                              string
		AppleParts, Complete, MatchesArchive bool
	}
	must(t, json.Unmarshal(out, &status))
	if status.Version != "27.2" || !status.AppleParts || !status.Complete || !status.MatchesArchive {
		t.Fatalf("unexpected Xcode status for Windows: %s", out)
	}
}

func waitForDevices(t *testing.T, dir string, flags ...string) string {
	t.Helper()
	base := []string{"install.sh", "--wait-ready", "--prefix", dir, "--home", dir}
	cmd := exec.CommandContext(t.Context(), "bash", append(base, flags...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("wait: %v\n%s", err, out)
	}
	if strings.Contains(string(out), "local-test-key") {
		t.Fatalf("setup key in output:\n%s", out)
	}
	return string(out)
}

func TestInstallerWaitsForAOTAndBothPools(t *testing.T) {
	dir, cfg := fakeDeviceConfig(t)
	cfg.Backend.X86Sim.Pool.Size = 2
	cfg.Backend.Android.Pool.Size = 1
	cfg.Backend.Android.Scrcpy.Enabled = "off"
	writeEffectiveConfig(t, cfg)
	t.Setenv("AOT_REQUESTS", filepath.Join(dir, "aot-start"))
	t.Setenv("ANDROID_POLLS", filepath.Join(dir, "android-polls"))
	fakeCommand(t, dir, "x86sim", `
[ "$*" = 'aot status --device gdprobe-template' ] || exit 1
if [ -s "$AOT_REQUESTS" ]; then
  echo 'scope hot; 1427 chunks: 1427 up to date, 0 stale, 0 missing'
else
  echo 'scope hot; 1427 chunks: 1400 up to date, 20 stale, 7 missing'
fi`)
	fakeCommand(t, dir, "curl", `
[ "$(cat)" = 'Authorization: Bearer local-test-key' ] || exit 2
case "$*" in
  *POST*pretranslation/start) echo start >> "$AOT_REQUESTS"; echo '{"state":"running"}' ;;
  *GET*pretranslation) echo '{"state":"idle","device":"gdprobe-template","actions":["start"]}' ;;
  *GET*x86sim/overview) echo '{"pool":{"size":2,"ready":2}}' ;;
  *GET*android/overview)
    if [ -s "$ANDROID_POLLS" ]; then echo '{"pool":{"size":1,"ready":1}}'
    else echo '{"pool":{"size":1,"ready":0,"filling":1}}'; fi
    echo poll >> "$ANDROID_POLLS" ;;
  *) exit 3 ;;
esac`)
	out := waitForDevices(t, dir, "--ready-timeout-seconds", "5")
	for _, want := range []string{"1400/1427 chunks, 20 stale, 7 missing", "Android device pool 0/1 ready",
		"Ready: 2 iPhone(s) and 1 Android device(s) waiting."} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	requests, err := os.ReadFile(os.Getenv("AOT_REQUESTS"))
	must(t, err)
	if string(requests) != "start\n" {
		t.Fatalf("AOT starts: %q", requests)
	}
}

// A rerun (or an update) while a session holds a pool device: that device is there, in use, and the wait does not hold
// out for it (the Windows test PC, 14 Dec 2026: "iPhone pool 1/2 ready" until the wait gave up, one phone leased).
func TestInstallerCountsPoolDevicesInUse(t *testing.T) {
	dir, cfg := fakeDeviceConfig(t)
	cfg.Backend.X86Sim.Pool.Size = 2
	cfg.Backend.Android.Pool.Size = 1
	cfg.Backend.Android.Scrcpy.Enabled = "off"
	writeEffectiveConfig(t, cfg)
	fakeCommand(t, dir, "x86sim", `[ "$*" = 'aot status --device gdprobe-template' ] || exit 1; echo 'scope hot; 10 chunks: 10 up to date, 0 stale, 0 missing'`)
	fakeCommand(t, dir, "curl", `
[ "$(cat)" = 'Authorization: Bearer local-test-key' ] || exit 2
case "$*" in
  *GET*pretranslation) echo '{"state":"idle","device":"gdprobe-template","actions":["start"]}' ;;
  *GET*x86sim/overview) echo '{"pool":{"size":2,"ready":1,"leased":1}}' ;;
  *GET*android/overview) echo '{"pool":{"size":1,"ready":0,"leased":1}}' ;;
  *) exit 3 ;;
esac`)
	out := waitForDevices(t, dir, "--ready-timeout-seconds", "3")
	if !strings.Contains(out, "Ready: 1 iPhone(s) and 0 Android device(s) waiting, 2 more in use by open sessions.") {
		t.Fatalf("devices in use held the wait:\n%s", out)
	}
	if strings.Contains(out, "pool 1/2 ready") || strings.Contains(out, "made no progress") {
		t.Fatalf("waited for a device in use:\n%s", out)
	}
}

// A library the pool's phones load after the pre-translation run planned its chunks shows as missing until the
// deadline (x86sim 0.13.3 on a Windows 11 PC, 14 Dec 2026): once the wait has seen a run go and finish, it is
// translated as it runs and does not hold the install. Before any run was seen, a missing chunk still counts.
func TestInstallerAcceptsChunksMissingAfterAFinishedRun(t *testing.T) {
	for _, tc := range []struct {
		name      string
		state     string // pretranslation answers after the start request: "run" = running once, then idle
		limit     string // the wait ends as soon as all is ready, so only the case that is never ready takes its limit
		wantReady bool
	}{
		{name: "run seen and finished", state: "run", limit: "60", wantReady: true},
		{name: "no run seen", state: "idle", limit: "4", wantReady: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, cfg := fakeDeviceConfig(t)
			cfg.Backend.X86Sim.Pool.Size = 2
			cfg.Backend.Android.Pool.Size = 0
			cfg.Backend.Android.Scrcpy.Enabled = "off"
			writeEffectiveConfig(t, cfg)
			t.Setenv("AOT_REQUESTS", filepath.Join(dir, "aot-start"))
			t.Setenv("AOT_POLLS", filepath.Join(dir, "aot-polls"))
			t.Setenv("AOT_MODE", tc.state)
			fakeCommand(t, dir, "x86sim", `
[ "$*" = 'aot status --device gdprobe-template' ] || exit 1
if [ -s "$AOT_REQUESTS" ]; then echo 'scope hot; 1731 chunks: 1730 up to date, 0 stale, 1 missing'
else echo 'scope hot; 1731 chunks: 1100 up to date, 0 stale, 631 missing'; fi`)
			fakeCommand(t, dir, "curl", `
[ "$(cat)" = 'Authorization: Bearer local-test-key' ] || exit 2
case "$*" in
  *POST*pretranslation/start) echo start >> "$AOT_REQUESTS"; echo '{"state":"running"}' ;;
  *GET*pretranslation)
    if [ ! -s "$AOT_REQUESTS" ]; then echo '{"state":"idle","device":"gdprobe-template","actions":["start"]}'
    elif [ "$AOT_MODE" = run ] && [ ! -s "$AOT_POLLS" ]; then echo poll >> "$AOT_POLLS"; echo '{"state":"running","device":"gdprobe-template","chunks_done":3,"chunks_total":235}'
    else echo '{"state":"idle","device":"gdprobe-template","chunks_done":235,"chunks_total":235,"missing":1}'; fi ;;
  *GET*x86sim/overview) echo '{"pool":{"size":2,"ready":2}}' ;;
  *) exit 3 ;;
esac`)
			out := waitForDevices(t, dir, "--ready-timeout-seconds", tc.limit)
			ready := strings.Contains(out, "Ready: 2 iPhone(s) and 0 Android device(s) waiting.")
			if ready != tc.wantReady {
				t.Fatalf("ready = %v, want %v:\n%s", ready, tc.wantReady, out)
			}
			if tc.wantReady && !strings.Contains(out, "1 library chunk(s) the phones loaded since then are translated as they run") {
				t.Errorf("no note about the late chunk:\n%s", out)
			}
			if !tc.wantReady && !strings.Contains(out, "1730/1731 chunks, 0 stale, 1 missing") {
				t.Errorf("the wait did not name the missing chunk:\n%s", out)
			}
		})
	}
}

func TestInstallerReadinessTimeoutIsNonfatal(t *testing.T) {
	dir, cfg := fakeDeviceConfig(t)
	cfg.Backend.X86Sim.Pool.Size = 1
	cfg.Backend.Android.Pool.Size = 1
	cfg.Backend.Android.Scrcpy.Enabled = "off"
	writeEffectiveConfig(t, cfg)
	fakeCommand(t, dir, "x86sim", "echo '0 chunks: 0 up to date, 0 stale, 0 missing'")
	t.Setenv("AOT_REQUESTS", filepath.Join(dir, "aot-start"))
	fakeCommand(t, dir, "curl", `cat >/dev/null
case "$*" in
  *POST*) echo unexpected >> "$AOT_REQUESTS"; exit 1 ;;
  *pretranslation) echo '{"state":"running","device":"gdprobe-template","actions":["stop"]}' ;;
  *x86sim/overview) echo '{"pool":{"size":1,"ready":1}}' ;;
  *android/overview) echo '{"pool":{"size":1,"ready":"1"}}' ;;
esac`)
	out := waitForDevices(t, dir, "--ready-timeout-seconds", "2")
	for _, want := range []string{"timed out", "iOS pre-translation", "Android device pool 0/1 ready", "in the panel", "\niPhone pool 1/1 ready.\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Ready:") {
		t.Fatalf("reported ready: %s", out)
	}
	if _, err := os.Stat(os.Getenv("AOT_REQUESTS")); !os.IsNotExist(err) {
		t.Fatalf("started AOT while a run was active: %v", err)
	}
}

func TestInstallersWithholdIOSSuccessWithoutReadyPhone(t *testing.T) {
	dir, cfg := fakeDeviceConfig(t)
	cfg.Backend.X86Sim.Pool.Size = 2
	cfg.Backend.Android.Pool.Size = 0
	cfg.Backend.Android.Scrcpy.Enabled = "off"
	cfg.Paths.Logs = filepath.Join(dir, "engine logs")
	writeEffectiveConfig(t, cfg)
	fakeCommand(t, dir, "x86sim", `echo 'unexpected AOT' >> "$0.calls"; exit 1`)
	fakeCommand(t, dir, "curl", `cat >/dev/null
case "$*" in
  *POST*) echo unexpected >> "$0.calls"; exit 1 ;;
  *pretranslation) echo '{"state":"idle","message":"waiting for the iPhone pool","actions":[]}' ;;
  *x86sim/overview) echo '{"pool":{"size":2,"ready":0,"note":"up exited 1: x86sim pool: no iOS 27.2 runtime for iPhone 17 Pro"}}' ;;
esac`)
	out := waitForDevices(t, dir, "--ready-timeout-seconds", "1")
	for _, want := range []string{"iOS pre-translation waiting for the iPhone pool", "iPhone pool 0/2 ready",
		"up exited 1: x86sim pool: no iOS 27.2 runtime for iPhone 17 Pro", "panel under Engines",
		filepath.Join(cfg.Paths.Logs, "graftdeck.jsonl")} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Ready:") {
		t.Errorf("reported ready:\n%s", out)
	}
	for _, call := range []string{"x86sim.calls", "curl.calls"} {
		if _, err := os.Stat(filepath.Join(dir, call)); !os.IsNotExist(err) {
			t.Errorf("started AOT without a pool device: %s (%v)", call, err)
		}
	}
	// Check the shared ready line is the signal Windows consumes, and that its success message is gated on it.
	ps, err := os.ReadFile("install.ps1")
	must(t, err)
	for _, line := range []string{
		`$iPhoneReady = Select-String -LiteralPath $poolLog -Pattern '^(Ready: [1-9][0-9]* iPhone\(s\) and |iPhone pool [1-9][0-9]*/[1-9][0-9]* ready\.$)' -Quiet`,
		`if ($runtimeReady -and $appleParts -and $setupReady -and $engineSocket -and $iPhoneReady) { Say 'iOS is installed. Choose New simulator in the panel.' }`,
	} {
		if !strings.Contains(string(ps), line) {
			t.Errorf("Windows installer no longer gates iOS success on the readiness result: %s", line)
		}
	}
}

func TestInstallerReadinessBoundsAHungProbe(t *testing.T) {
	dir, cfg := fakeDeviceConfig(t)
	writeEffectiveConfig(t, cfg)
	fakeCommand(t, dir, "x86sim", "sleep 30")
	fakeCommand(t, dir, "curl", `cat >/dev/null; echo '{"state":"idle","device":"gdprobe-template"}'`)
	t.Setenv("GRAFTDECK_READY_TIMEOUT_SECONDS", "1")
	before := time.Now()
	out := waitForDevices(t, dir)
	if time.Since(before) > 5*time.Second || !strings.Contains(out, "timed out") {
		t.Fatalf("hung probe exceeded its wait budget or lacked timeout: %s", out)
	}
	if out := waitForDevices(t, dir, "--ready-timeout-seconds", "0"); !strings.Contains(out, "wait skipped") {
		t.Fatalf("timeout flag did not override the environment: %s", out)
	}
}

func TestInstallerVerifiesScrcpyForAnInstalledImage(t *testing.T) {
	dir, cfg := fakeDeviceConfig(t)
	const artifact = "test scrcpy server"
	cfg.Backend.Android.Scrcpy.SHA256 = sum(artifact)
	cfg.Backend.Android.Scrcpy.Server = "custom/scrcpy-{version}"
	writeEffectiveConfig(t, cfg)
	server := filepath.Join(dir, "android", "custom", "scrcpy-"+cfg.Backend.Android.Scrcpy.Version)
	t.Setenv("SCRCPY_CONTENT", artifact)
	fakeCommand(t, dir, "curl", `case "$*" in *--proto\ =https*--proto-redir\ =https*scrcpy-server*) printf '%s' "$SCRCPY_CONTENT" ;; *) exit 1 ;; esac`)
	for _, tc := range []struct {
		body, old string
		ok        bool
	}{
		{"tampered", "old corrupt file", false},
		{artifact, "old corrupt file", true},
		{"tampered", artifact, true},
	} {
		t.Setenv("SCRCPY_CONTENT", tc.body)
		must(t, os.MkdirAll(filepath.Dir(server), 0o700))
		must(t, os.WriteFile(server, []byte(tc.old), 0o600))
		source := filepath.Join(dir, "graftdeck")
		cmd := exec.CommandContext(t.Context(), "bash", "install.sh", "--from", source, "--backend", "none",
			"--android", "--no-service", "--no-check", "--prefix", filepath.Join(dir, "bin"), "--home", dir)
		cmd.Env = append(os.Environ(), "HOME="+dir)
		out, err := cmd.CombinedOutput()
		if err != nil || strings.Contains(string(out), "scrcpy server verified") != tc.ok {
			t.Fatalf("verified=%v: %v\n%s", tc.ok, err, out)
		}
		want := tc.old
		if tc.ok {
			want = artifact
		}
		got, err := os.ReadFile(server)
		must(t, err)
		if string(got) != want {
			t.Errorf("scrcpy file %q, want %q", got, want)
		}
	}
}

func TestInstallerAppliesPoolsAfterAndroidImageAndWaitsAfterRestart(t *testing.T) {
	for _, tc := range []struct {
		imageState, message, events string
	}{
		{"done", "Ready: 0 iPhone(s) and 1 Android device(s) waiting.", "start\nscrcpy\nsdk\nfetch\nimage-result\nrestart\npool\n"},
		{"failed", "Device pools remain paused", "start\nscrcpy\nsdk\nfetch\nimage-result\n"},
	} {
		t.Run(tc.imageState, func(t *testing.T) {
			dir, cfg := fakeDeviceConfig(t)
			cfg.Backend.Android.Pool.Size = 1
			cfg.Backend.Android.Scrcpy.SHA256 = sum("verified server")
			writeEffectiveConfig(t, cfg)
			must(t, os.WriteFile(filepath.Join(dir, "graftdeck.json"), []byte(`{"backend":{"kind":"x86sim","enabled":["x86sim","android"],"android":{"pool":{"size":2}}},"session":{"warm_pool":1}}`), 0o600))
			t.Setenv("IMAGE_STATE", tc.imageState)
			meminfo := filepath.Join(dir, "meminfo")
			must(t, os.WriteFile(meminfo, []byte("MemTotal: 16777216 kB\n"), 0o600))
			t.Setenv("GRAFTDECK_POOL_MEMINFO_PATH", meminfo)
			t.Setenv("DEVICE_ACTIONS", filepath.Join(dir, "actions"))
			t.Setenv("POOL_HOLD", filepath.Join(dir, ".config/systemd/user/graftdeck.service.d/99-graftdeck-installer-pools.conf"))
			archive := filepath.Join(dir, "Xcode_27.2.xip")
			must(t, os.WriteFile(archive, nil, 0o600))
			t.Setenv("XCODE_STATUS_REPORT", xcodeDevStatus)
			fakeCommand(t, dir, "timeout", `shift 2; exec "$@"`)
			fakeCommand(t, dir, "x86sim", `
case "$*" in
  'dev status') printf '%s' "$XCODE_STATUS_REPORT" ;;
  'dev setup sdk --xip '*) [ -f "$POOL_HOLD" ] && echo sdk >> "$DEVICE_ACTIONS" ;;
  'dev setup swiftbuild'|'dev setup xcodegen') exit 0 ;;
  *) exit 1 ;;
esac`)
			// Fake access to the device node so the native install can run without real KVM on the test host.
			bashEnv := filepath.Join(dir, "bash-env")
			must(t, os.WriteFile(bashEnv, []byte(`function [ {
		  case "$*" in "-r /dev/kvm ]"|"-w /dev/kvm ]") return 0 ;; esac
		  builtin [ "$@"
		}
		`), 0o600))
			t.Setenv("BASH_ENV", bashEnv)
			for _, name := range []string{"cvd", "adb", "loginctl"} {
				fakeCommand(t, dir, name, "exit 0")
			}
			fakeCommand(t, dir, "systemctl", `
		case "$*" in
		  '--user start graftdeck.service')
		    grep -qx 'Environment=GRAFTDECK_BACKEND_X86SIM_POOL_SIZE=0' "$POOL_HOLD" &&
		    grep -qx 'Environment=GRAFTDECK_BACKEND_ANDROID_POOL_SIZE=0' "$POOL_HOLD" &&
		    grep -qx 'Environment=GRAFTDECK_SESSION_WARM_POOL=0' "$POOL_HOLD" || exit 1
		    grep -Eq '"size":[[:space:]]*2' "$HOME/graftdeck.json" || exit 1
		    echo start >> "$DEVICE_ACTIONS" ;;
		  '--user restart graftdeck.service')
		    [ ! -e "$POOL_HOLD" ] && grep -q '"size": 1' "$HOME/graftdeck.json" || exit 1
		    echo restart >> "$DEVICE_ACTIONS" ;;
		esac
		exit 0`)
			fakeCommand(t, dir, "curl", `
		case "$*" in
		  *scrcpy-server*) echo scrcpy >> "$DEVICE_ACTIONS"; printf 'verified server' ;;
		  *POST*image/fetch) echo fetch >> "$DEVICE_ACTIONS"; echo '{"id":"j12-34"}' ;;
		  *GET*jobs/j12-34) echo image-result >> "$DEVICE_ACTIONS"; printf '{"state":"%s"}\n' "$IMAGE_STATE" ;;
		  *GET*android/overview)
		    if [ "$(tail -1 "$DEVICE_ACTIONS")" = restart ]; then
		      echo pool >> "$DEVICE_ACTIONS"
		      echo '{"pool":{"size":1,"ready":1}}'
		    else echo '{"health":{"facts":{"Android image":"missing"}}}'; fi ;;
		  */healthz) exit 0 ;;
		  *) exit 1 ;;
		esac`)
			cmd := exec.CommandContext(t.Context(), "bash", "install.sh", "--from", filepath.Join(dir, "graftdeck"), "--skip-ios-ready",
				"--xcode", archive, "--rebuild-xcode", "--android", "--pools", "ios=0,android=1",
				"--prefix", filepath.Join(dir, "bin"), "--home", dir, "--no-browser", "--ready-timeout-seconds", "5")
			cmd.Env = append(os.Environ(), "HOME="+dir)
			out, err := cmd.CombinedOutput()
			if err != nil || !strings.Contains(string(out), tc.message) {
				t.Fatalf("installation: %v\n%s", err, out)
			}
			events, err := os.ReadFile(os.Getenv("DEVICE_ACTIONS"))
			must(t, err)
			if string(events) != tc.events {
				t.Fatalf("installation order: %q", events)
			}
			_, err = os.Stat(os.Getenv("POOL_HOLD"))
			if tc.imageState == "done" && !os.IsNotExist(err) || tc.imageState == "failed" && err != nil {
				t.Fatalf("pool hold after image %s: %v", tc.imageState, err)
			}
		})
	}
}

func TestInstallerSourcesAreValidated(t *testing.T) {
	for _, args := range [][]string{
		{"--x86sim-repo", "a/b/c"}, {"--x86sim-repo", "../x"}, {"--x86sim-version", "../v1"}, {"--x86sim-version", "-v"},
		{"--x86sim-url", "http://remote.test"}, {"--x86sim-url", "file:///tmp"}, {"--x86sim", "maybe"},
		{"--repo", "owner"}, {"--version", "v1/../../x"},
		{"--x86sim-serve-port", "0"}, {"--x86sim-serve-port", "65536"}, {"--x86sim-serve-port", "8+1"},
	} {
		cmd := exec.CommandContext(t.Context(), "bash", append([]string{"install.sh", "--backend", "none", "--no-service", "--dry-run"}, args...)...)
		cmd.Env = append(os.Environ(), "HOME="+t.TempDir())
		if out, err := cmd.CombinedOutput(); err == nil {
			t.Errorf("accepted %v:\n%s", args, out)
		}
	}
}

// The binary comes with the release's SHA256SUMS and its signature, SHA256SUMS.sig; x86sim with x86sim's SHA256SUMS.
func TestInstallerDownloadsFromGitHubReleases(t *testing.T) {
	for version, want := range map[string]string{
		"latest": "https://github.com/someone/graftdeck/releases/latest/download/",
		"v1.2.3": "https://github.com/someone/graftdeck/releases/download/v1.2.3/",
	} {
		cmd := exec.CommandContext(t.Context(), "bash", "install.sh", "--repo", "someone/graftdeck", "--version", version,
			"--backend", "x86sim", "--x86sim", "yes", "--x86sim-version", "v0.12.9", "--no-service", "--dry-run")
		cmd.Env = append(os.Environ(), "HOME="+t.TempDir())
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), want+"graftdeck-") || !strings.Contains(string(out), want+"SHA256SUMS\n") ||
			!strings.Contains(string(out), want+"SHA256SUMS.sig") ||
			!strings.Contains(string(out), "https://github.com/x86sim/x86sim/releases/download/v0.12.9/SHA256SUMS") ||
			strings.Count(string(out), "--proto-redir =https") != 4 {
			t.Errorf("%s: %v\n%s", version, err, out)
		}
	}
}

// Without --x86sim-version the installer takes the x86sim release Graftdeck was tested with, not x86sim's newest:
// x86sim shipped six releases between 10 and 12 Dec 2026, and `latest` would install one nobody ran Graftdeck with.
func TestInstallerTakesTheTestedX86SimByDefault(t *testing.T) {
	src, err := os.ReadFile("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^X86SIM_TESTED=(v[0-9]+\.[0-9]+\.[0-9]+)$`).FindSubmatch(src)
	if m == nil {
		t.Fatal("install.sh names no X86SIM_TESTED=vX.Y.Z")
	}
	tested := string(m[1])
	run := func(env ...string) string {
		cmd := exec.CommandContext(t.Context(), "bash", "install.sh", "--repo", "someone/graftdeck", "--backend", "x86sim",
			"--x86sim", "yes", "--no-service", "--dry-run")
		cmd.Env = append(append(os.Environ(), "HOME="+t.TempDir()), env...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return string(out)
	}
	if out := run(); !strings.Contains(out, "https://github.com/x86sim/x86sim/releases/download/"+tested+"/SHA256SUMS") {
		t.Errorf("default is not the tested %s:\n%s", tested, out)
	}
	if out := run("GRAFTDECK_X86SIM_VERSION=latest"); !strings.Contains(out, "https://github.com/x86sim/x86sim/releases/latest/download/SHA256SUMS") {
		t.Errorf("latest is no longer one setting away:\n%s", out)
	}
}

func TestInstallerSaysWhenThePanelDoesNotAnswer(t *testing.T) {
	t.Setenv("HEALTH", "down")
	in := runInstall(t, "--backend", "none")
	if in.err != nil || !strings.Contains(in.out, "does not answer yet at http://127.0.0.1:9/") ||
		!strings.Contains(in.out, "start it with: GRAFTDECK_HOME=") || strings.Contains(in.out, "its panel answers") {
		t.Errorf("%v\n%s", in.err, in.out)
	}
}

// The user service is written with paths that systemd reads back unchanged: spaces, quotes, % and $ included.
func TestInstallerQuotesTheUserService(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the systemd user service is written on Linux only")
	}
	dir := t.TempDir()
	odd := filepath.Join(dir, `my "apps" 100% $HOME`)
	must(t, os.MkdirAll(odd, 0o700))
	fake := filepath.Join(dir, "graftdeck-build")
	must(t, os.WriteFile(fake, []byte("#!/bin/sh\nexit 0\n"), 0o700))
	bin := filepath.Join(dir, "fakes")
	must(t, os.MkdirAll(bin, 0o700))
	for _, name := range []string{"systemctl", "loginctl", "curl"} {
		must(t, os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nexit 0\n"), 0o700))
	}
	cmd := exec.CommandContext(t.Context(), "bash", "install.sh", "--from", fake, "--home", filepath.Join(odd, "home"),
		"--prefix", filepath.Join(odd, "bin"), "--backend", "none", "--listen", "127.0.0.1:9")
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "HOME="+dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	unit, err := os.ReadFile(filepath.Join(dir, ".config", "systemd", "user", "graftdeck.service"))
	if err != nil {
		t.Fatal(err)
	}
	esc := func(s string) string { return strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`).Replace(s) }
	for _, want := range []string{
		`Environment="GRAFTDECK_HOME=` + esc(filepath.Join(odd, "home")) + `"`,
		`ExecStart="` + strings.ReplaceAll(esc(filepath.Join(odd, "bin", "graftdeck")), "$", "$$") + `" serve`,
	} {
		if !strings.Contains(string(unit), want) {
			t.Errorf("unit lacks %s:\n%s", want, unit)
		}
	}
}

// A release carries the installers, with the repository it is published in as their default source.
func TestReleaseStampsTheRepository(t *testing.T) {
	dir := t.TempDir()
	fakes := filepath.Join(dir, "fakes")
	must(t, os.MkdirAll(fakes, 0o700))
	// go build -o OUT: write a stand-in binary
	must(t, os.WriteFile(filepath.Join(fakes, "go"), []byte("#!/bin/sh\nwhile [ $# -gt 0 ]; do [ \"$1\" = -o ] && { printf bin > \"$2\"; exit 0; }; shift; done; exit 1\n"), 0o700))
	out := filepath.Join(dir, "dist")
	cmd := exec.CommandContext(t.Context(), "bash", "release.sh", "1.0.0", out)
	cmd.Env = append(os.Environ(), "PATH="+fakes+":"+os.Getenv("PATH"), "REPO=someone/graftdeck")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	sh, _ := os.ReadFile(filepath.Join(out, "install.sh"))
	ps, _ := os.ReadFile(filepath.Join(out, "install.ps1"))
	sums, _ := os.ReadFile(filepath.Join(out, "SHA256SUMS"))
	if !strings.Contains(string(sh), `REPO="${GRAFTDECK_REPO:-someone/graftdeck}"`) || !strings.Contains(string(ps), `[string]$Repo = "someone/graftdeck"`) ||
		!strings.Contains(string(sums), "  install.sh\n") || !strings.Contains(string(sums), "  install.ps1\n") {
		t.Fatalf("installers not stamped or not listed:\n%s", sums)
	}
	for _, helper := range []string{"build-libimobiledevice.sh", "install-android.sh"} {
		published, err := os.ReadFile(filepath.Join(out, helper))
		must(t, err)
		original, err := os.ReadFile(helper)
		must(t, err)
		if string(published) != string(original) || !strings.Contains(string(sums), sum(string(published))+"  "+helper+"\n") {
			t.Fatalf("published %s differs or SHA256SUMS has the wrong checksum:\n%s", helper, sums)
		}
	}
	// the stamped installer downloads its own release from that repository, with no --repo or --version
	c := exec.CommandContext(t.Context(), "bash", filepath.Join(out, "install.sh"), "--backend", "none", "--no-service", "--dry-run")
	c.Env = append(os.Environ(), "HOME="+t.TempDir())
	if b, err := c.CombinedOutput(); err != nil || !strings.Contains(string(b), "https://github.com/someone/graftdeck/releases/download/v1.0.0/graftdeck-") {
		t.Errorf("stamped installer: %v\n%s", err, b)
	}
	cmd = exec.CommandContext(t.Context(), "bash", "release.sh", "1.0.0", filepath.Join(dir, "bad"))
	cmd.Env = append(os.Environ(), "PATH="+fakes+":"+os.Getenv("PATH"), "REPO=a/b/c")
	if err := cmd.Run(); err == nil {
		t.Error("accepted REPO=a/b/c")
	}
}

func TestInstallerNamesTheLibimobiledeviceBuildCommand(t *testing.T) {
	fakes := t.TempDir()
	for name, body := range map[string]string{
		"uname":      `case "$1" in -s) echo Linux;; -m) echo x86_64;; *) exit 1;; esac`,
		"pkg-config": `[ "$*" = '--atleast-version=1.4 libimobiledevice-1.0' ] && [ "$IMD" = current ]`,
		"sudo":       `echo 'unexpected sudo invocation'; exit 1`,
	} {
		must(t, os.WriteFile(filepath.Join(fakes, name), []byte("#!/bin/sh\n"+body+"\n"), 0o700))
	}
	t.Setenv("PATH", fakes+":"+os.Getenv("PATH"))
	app := filepath.Join(fakes, "x86sim.AppImage")
	must(t, os.WriteFile(app, []byte(appImage), 0o700))
	for _, version := range []string{"missing", "1.3.0", "current"} {
		t.Run(version, func(t *testing.T) {
			t.Setenv("IMD", version)
			in := runInstall(t, "--backend", "x86sim", "--x86sim", "yes", "--x86sim-from", app, "--no-check")
			if in.err != nil || strings.Contains(in.out, "sudo bash build-libimobiledevice.sh") != (version != "current") ||
				strings.Contains(in.out, "unexpected sudo invocation") {
				t.Errorf("%v\n%s", in.err, in.out)
			}
		})
	}
}

func TestBuildHelperSkipsWhenLibimobiledevice14Exists(t *testing.T) {
	fakes := t.TempDir()
	must(t, os.WriteFile(filepath.Join(fakes, "pkg-config"), []byte(`#!/bin/sh
case "$*" in
  '--atleast-version=1.4 libimobiledevice-1.0') exit 0 ;;
  '--modversion libimobiledevice-1.0') echo 1.4 ;;
  *) exit 1 ;;
esac
`), 0o700))
	must(t, os.WriteFile(filepath.Join(fakes, "curl"), []byte("#!/bin/sh\necho 'unexpected download' >&2\nexit 1\n"), 0o700))
	cmd := exec.CommandContext(t.Context(), "bash", "build-libimobiledevice.sh", filepath.Join(t.TempDir(), "local"))
	cmd.Env = append(os.Environ(), "PATH="+fakes+":"+os.Getenv("PATH"), "JOBS=1")
	if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "libimobiledevice 1.4 is there already") {
		t.Errorf("%v\n%s", err, out)
	}
}

// On a first install the setup page opens in this machine's browser with the code in its address (the page fills the
// field in and hides it); the code is then not printed. Not in an SSH session, and not with --no-browser.
func TestInstallerOpensTheSetupPage(t *testing.T) {
	for _, c := range []struct {
		name   string
		env    []string
		args   []string
		opened bool
	}{
		{"local", nil, nil, true},
		{"ssh session", []string{"SSH_CONNECTION=10.0.0.1 50000 10.0.0.2 22"}, nil, false},
		{"--no-browser", nil, []string{"--no-browser"}, false},
	} {
		dir := t.TempDir()
		put := func(name, s string) {
			t.Helper()
			must(t, os.WriteFile(filepath.Join(dir, name), []byte(s), 0o700))
		}
		put("curl", "#!/bin/sh\ncase \"$*\" in */api/auth/state*) printf '{\"setup_needed\":true}';; esac\n")
		for _, opener := range []string{"open", "xdg-open", "explorer.exe"} {
			put(opener, "#!/bin/sh\nprintf '%s\\n' \"$1\" >> \"$OPENER_LOG\"\n")
		}
		put("fake", "#!/bin/sh\nexit 0\n")
		put("panel.token", "code-for-this-test")
		opened := filepath.Join(dir, "opened")
		args := append([]string{"install.sh", "--from", filepath.Join(dir, "fake"), "--home", dir, "--prefix", filepath.Join(dir, "bin"),
			"--backend", "none", "--no-service"}, c.args...)
		cmd := exec.CommandContext(t.Context(), "bash", args...)
		cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "OPENER_LOG="+opened, "DISPLAY=:0", "HOME="+dir, "SSH_CONNECTION=", "SSH_TTY=")
		cmd.Env = append(cmd.Env, c.env...)
		out, err := cmd.CombinedOutput()
		got, _ := os.ReadFile(opened)
		wantURL := "http://127.0.0.1:7390/?setup=code-for-this-test#/setup"
		switch {
		case err != nil:
			t.Errorf("%s: %v\n%s", c.name, err, out)
		case c.opened && (strings.TrimSpace(string(got)) != wantURL || strings.Contains(string(out), "code-for-this-test\n") || !strings.Contains(string(out), "filled in")):
			t.Errorf("%s: opened %q\n%s", c.name, got, out)
		case !c.opened && (len(got) > 0 || !strings.Contains(string(out), "setup code: code-for-this-test")):
			t.Errorf("%s: opened %q, code printed %v\n%s", c.name, got, strings.Contains(string(out), "setup code: code-for-this-test"), out)
		}
	}
}

// On x86-64 Debian/Ubuntu the installer names, in one apt line, the packages x86sim's Xcode setup and builds need
// and this system lacks (it never runs sudo itself).
func TestInstallerNamesMissingPackages(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("the x86sim host checks run on x86-64 Linux only")
	}
	srv := mirror(t, sum(appImage)+"  x86sim-9.9.9-x86_64.AppImage\n")
	fakes := t.TempDir()
	// every package is installed except libc6-dev and libncurses6
	must(t, os.WriteFile(filepath.Join(fakes, "dpkg-query"), []byte("#!/bin/sh\nfor a; do p=$a; done\ncase $p in libc6-dev|libncurses6) exit 1;; esac\nprintf 'install ok installed'\n"), 0o700))
	t.Setenv("PATH", fakes+":"+os.Getenv("PATH"))
	t.Setenv("GRAFTDECK_X86SIM_PACKAGES", "libc6-dev zlib1g-dev libncurses6")
	in := runInstall(t, "--backend", "x86sim", "--x86sim", "yes", "--x86sim-url", srv.URL)
	if in.err != nil || !strings.Contains(in.out, "install them with: sudo apt install libc6-dev libncurses6") {
		t.Errorf("%v\n%s", in.err, in.out)
	}
}

// With KSM off the Linux installer names the root command that turns it on (Engines and install.ps1 use the same file).
func TestInstallerNamesTheKSMCommand(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("the x86sim host checks run on x86-64 Linux only")
	}
	srv := mirror(t, sum(appImage)+"  x86sim-9.9.9-x86_64.AppImage\n")
	ksm := t.TempDir()
	t.Setenv("GRAFTDECK_KSM_DIR", ksm)
	const command = `printf 'w /sys/kernel/mm/ksm/pages_to_scan - - - - 100\nw /sys/kernel/mm/ksm/run - - - - 1\n' | sudo tee /etc/tmpfiles.d/graftdeck-ksm.conf >/dev/null && sudo systemd-tmpfiles --create /etc/tmpfiles.d/graftdeck-ksm.conf`
	conf := filepath.Join(t.TempDir(), "graftdeck-ksm.conf")
	t.Setenv("GRAFTDECK_KSM_CONF", conf)
	for _, run := range []string{"0", "1"} {
		must(t, os.WriteFile(filepath.Join(ksm, "run"), []byte(run+"\n"), 0o644))
		in := runInstall(t, "--backend", "x86sim", "--x86sim", "yes", "--x86sim-url", srv.URL)
		if in.err != nil || strings.Contains(in.out, command) != (run == "0") {
			t.Errorf("KSM run=%s: %v\n%s", run, in.err, in.out)
		}
	}
	// an operator who turned KSM off with Engines' command keeps it off: no tip
	must(t, os.WriteFile(filepath.Join(ksm, "run"), []byte("0\n"), 0o644))
	must(t, os.WriteFile(conf, []byte("w /sys/kernel/mm/ksm/run - - - - 0\n"), 0o644))
	if in := runInstall(t, "--backend", "x86sim", "--x86sim", "yes", "--x86sim-url", srv.URL); in.err != nil || strings.Contains(in.out, command) {
		t.Errorf("KSM turned off by the operator: %v\n%s", in.err, in.out)
	}
}

// Below 1024 inotify instances the Linux installer names the root command that raises the limit (pool iPhones and an
// Android device used 91 of the default 128 on a Windows 11 test PC); a higher limit, or Graftdeck's file already
// there, gets no tip. The Windows installer writes the same file as root.
func TestInstallerNamesTheInotifyCommand(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("the x86sim host checks run on x86-64 Linux only")
	}
	srv := mirror(t, sum(appImage)+"  x86sim-9.9.9-x86_64.AppImage\n")
	const command = `printf 'fs.inotify.max_user_instances = 1024\n' | sudo tee /etc/sysctl.d/60-graftdeck-inotify.conf >/dev/null && sudo sysctl -q -p /etc/sysctl.d/60-graftdeck-inotify.conf`
	limit := filepath.Join(t.TempDir(), "max_user_instances")
	t.Setenv("GRAFTDECK_INOTIFY_FILE", limit)
	conf := filepath.Join(t.TempDir(), "60-graftdeck-inotify.conf")
	t.Setenv("GRAFTDECK_INOTIFY_CONF", conf)
	for _, n := range []string{"128", "8192"} {
		must(t, os.WriteFile(limit, []byte(n+"\n"), 0o644))
		in := runInstall(t, "--backend", "x86sim", "--x86sim", "yes", "--x86sim-url", srv.URL)
		if in.err != nil || strings.Contains(in.out, command) != (n == "128") {
			t.Errorf("inotify limit %s: %v\n%s", n, in.err, in.out)
		}
	}
	must(t, os.WriteFile(limit, []byte("128\n"), 0o644))
	must(t, os.WriteFile(conf, []byte("fs.inotify.max_user_instances = 1024\n"), 0o644))
	if in := runInstall(t, "--backend", "x86sim", "--x86sim", "yes", "--x86sim-url", srv.URL); in.err != nil || strings.Contains(in.out, command) {
		t.Errorf("Graftdeck's file already there (applied at the next boot): %v\n%s", in.err, in.out)
	}
	ps, err := os.ReadFile("install.ps1")
	must(t, err)
	if !strings.Contains(string(ps), `printf ''fs.inotify.max_user_instances = 1024\n'' > $c && sysctl -q -p $c`) ||
		!strings.Contains(string(ps), `c=/etc/sysctl.d/60-graftdeck-inotify.conf`) {
		t.Error("the Windows installer no longer raises the inotify limit as root")
	}
}

// A copy of the binary that fails keeps the installed one: install(1) removes its destination first, and an
// interrupted run on a Windows 11 test PC (12 Dec 2026) left no graftdeck, so the next run could not read its own settings.
func TestInstallerKeepsTheOldBinaryWhenTheCopyFails(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	must(t, os.MkdirAll(bin, 0o700))
	must(t, os.WriteFile(filepath.Join(bin, "graftdeck"), []byte("old build\n"), 0o700))
	wrap := filepath.Join(dir, "wrap")
	must(t, os.MkdirAll(wrap, 0o700))
	// like GNU install when it cannot read its source: the destination is gone, then it fails
	must(t, os.WriteFile(filepath.Join(wrap, "install"), []byte("#!/bin/sh\nfor a; do last=$a; done\nrm -f \"$last\"\necho \"install: cannot open source: Permission denied\" >&2\nexit 1\n"), 0o700))
	fake := filepath.Join(dir, "graftdeck-build")
	must(t, os.WriteFile(fake, []byte("#!/bin/sh\nexit 0\n"), 0o700))
	cmd := exec.CommandContext(t.Context(), "bash", "install.sh", "--from", fake, "--home", filepath.Join(dir, "home"),
		"--prefix", bin, "--backend", "none", "--no-service", "--listen", "127.0.0.1:9")
	cmd.Env = append(os.Environ(), "PATH="+wrap+":"+os.Getenv("PATH"), "HOME="+dir)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("a failed copy was reported as installed:\n%s", out)
	}
	if b, rerr := os.ReadFile(filepath.Join(bin, "graftdeck")); rerr != nil || string(b) != "old build\n" {
		t.Fatalf("the installed binary was lost (%v, %q):\n%s", rerr, b, out)
	}
}

// --android enables the android engine next to x86sim, in a new configuration and in a kept one, and names the root
// helper with this user when cvd, adb or /dev/kvm access is missing. Off Linux x86-64 it refuses.
func TestInstallerEnablesAndroid(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		in := runInstall(t, "--backend", "none", "--android")
		if in.err == nil || !strings.Contains(in.out, "x86-64 Linux") {
			t.Fatalf("--android on %s/%s: %v\n%s", runtime.GOOS, runtime.GOARCH, in.err, in.out)
		}
		return
	}
	for _, kept := range []string{"", "// kept\n{\"backend\": {\"kind\": \"x86sim\", \"enabled\": [\"x86sim\"]}, \"panel\": {\"listen\": \"127.0.0.1:9\"}}\n"} {
		in := runInstallWithConfig(t, kept, "--backend", "none", "--android")
		if in.err != nil {
			t.Fatalf("%v\n%s", in.err, in.out)
		}
		b, err := os.ReadFile(in.cfg)
		must(t, err)
		var cfg struct {
			Backend struct{ Enabled []string } `json:"backend"`
		}
		lines := []string{}
		for _, l := range strings.Split(string(b), "\n") {
			if !strings.HasPrefix(strings.TrimSpace(l), "//") {
				lines = append(lines, l)
			}
		}
		must(t, json.Unmarshal([]byte(strings.Join(lines, "\n")), &cfg))
		if strings.Join(cfg.Backend.Enabled, ",") != "x86sim,android" {
			t.Fatalf("kept=%v: enabled %v in\n%s", kept != "", cfg.Backend.Enabled, b)
		}
		if kept != "" && !strings.HasPrefix(string(b), "// kept\n") {
			t.Fatalf("the configuration's comment was lost:\n%s", b)
		}
		ready := strings.Contains(in.out, "cvd, adb and /dev/kvm are ready")
		named := strings.Contains(in.out, "sudo bash "+filepath.Join(mustAbs(t, "."), "install-android.sh")+" ")
		if ready == named {
			t.Fatalf("want either ready or the helper command:\n%s", in.out)
		}
	}
}

func mustAbs(t *testing.T, p string) string {
	t.Helper()
	a, err := filepath.Abs(p)
	must(t, err)
	return a
}

func TestInstallerAndroidDryRun(t *testing.T) {
	fakeEngineHost(t)
	defaultImage := config.Default().Backend.Android.Emulator.SystemImage
	for _, tc := range []struct {
		name string
		args []string
		want []string
		fail bool
	}{
		{"emulator", []string{"--android", "emulator", "--accept-android-sdk-license"},
			[]string{"on this engine host", "Android SDK licence that these packages ask for", defaultImage, "backend.android.engine=emulator", "ready-device pool"}, false},
		{"cuttlefish", []string{"--android", "cuttlefish"},
			[]string{"on this engine host", "backend.android.engine=cuttlefish", "rerunning the installer"}, false},
		{"no", []string{"--android", "no"}, []string{"Skip Android installation"}, false},
		{"legacy", []string{"--android"}, []string{"No Android SDK licence prompt", "backend.android.engine=cuttlefish"}, false},
		{"missing consent", []string{"--android", "emulator"},
			[]string{"--android emulator requires --accept-android-sdk-license", "https://developer.android.com/studio/terms"}, true},
		{"invalid", []string{"--android", "other"}, []string{"requires emulator, cuttlefish, no"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := runInstall(t, append([]string{"--backend", "none", "--dry-run"}, tc.args...)...)
			if (in.err != nil) != tc.fail {
				t.Fatalf("%v\n%s", in.err, in.out)
			}
			for _, want := range tc.want {
				if !strings.Contains(in.out, want) {
					t.Errorf("missing %q in\n%s", want, in.out)
				}
			}
			if tc.name != "emulator" && strings.Contains(in.out, "these packages ask for") {
				t.Errorf("plans licence acceptance without consent:\n%s", in.out)
			}
			if strings.Contains(in.out, "sdkmanager --licenses") {
				t.Errorf("plans to accept every pending SDK licence:\n%s", in.out)
			}
			if _, err := os.Stat(in.cfg); !os.IsNotExist(err) {
				t.Errorf("dry run changed the configuration: %v", err)
			}
		})
	}
}

func TestInstallerInstallsEmulatorOnlyAfterConsent(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	for _, tc := range []struct {
		name, answer, engine, events, message, extra string
		flags, accepted                              []string
		fresh, badChecksum, badProbe, fail, cli      bool
		classic                                      bool
	}{
		{name: "flag", engine: "emulator", flags: []string{"emulator", "--accept-android-sdk-license"},
			fresh: true, events: "download\nprobe\naccept android-sdk-license\ninstall\n"},
		{name: "interactive yes", answer: "yes", engine: "emulator", flags: []string{"yes"},
			events: "download\nprobe\naccept android-sdk-license\ninstall\n", message: "Accept Google's Android SDK licence"},
		{name: "licence accepted earlier", engine: "emulator", flags: []string{"emulator", "--accept-android-sdk-license"},
			accepted: []string{"android-sdk-license"}, events: "download\nprobe\ninstall\n"},
		// The consent is for Google's Android SDK licence. Another licence a package asks for stops the install,
		// unless this SDK already holds the user's own acceptance of it.
		{name: "image asks for another licence", flags: []string{"emulator", "--accept-android-sdk-license"},
			extra: "android-googletv-license", fail: true, events: "download\nprobe\n", message: "did not cover: android-googletv-license. Review and accept them yourself with "},
		{name: "other licence accepted earlier", engine: "emulator", flags: []string{"emulator", "--accept-android-sdk-license"},
			extra: "android-googletv-license", accepted: []string{"android-googletv-license"},
			events: "download\nprobe\naccept android-sdk-license\ninstall\n"},
		{name: "interactive decline", answer: "no", engine: "cuttlefish", flags: []string{"emulator"}, message: "Android SDK licence declined"},
		{name: "noninteractive refusal", flags: []string{"emulator"}, fail: true, message: "--android emulator requires --accept-android-sdk-license"},
		{name: "cuttlefish with licence flag", engine: "cuttlefish", flags: []string{"cuttlefish", "--accept-android-sdk-license"}},
		{name: "skip", flags: []string{"no"}},
		{name: "bad command-line tools checksum", flags: []string{"emulator", "--accept-android-sdk-license"},
			badChecksum: true, fail: true, events: "download\n", message: "Checksum mismatch"},
		// Command-line tools 24.0 are Google's Android CLI, which accepts licences without asking: the installer puts
		// the pinned 22.0 beside them (or uses one already there) and never asks the Android CLI to install.
		{name: "Android CLI tools", engine: "emulator", flags: []string{"emulator", "--accept-android-sdk-license"},
			cli: true, events: "download\nprobe\naccept android-sdk-license\ninstall\n", message: "Adding command-line tools 22.0 beside them"},
		{name: "Android CLI tools with 22.0 beside them", engine: "emulator", flags: []string{"emulator", "--accept-android-sdk-license"},
			cli: true, classic: true, events: "probe\naccept android-sdk-license\ninstall\n"},
		{name: "licence check fails", flags: []string{"emulator", "--accept-android-sdk-license"},
			badProbe: true, fail: true, events: "download\nprobe\n", message: "could not list the licences"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := fakeEngineHost(t)
			t.Setenv("CI", "")
			t.Setenv("SSH_CONNECTION", "")
			t.Setenv("SSH_TTY", "")
			t.Setenv("JAVA_HOME", "")
			t.Setenv("ANDROID_SDK_ROOT", "")
			t.Setenv("ANDROID_HOME", "")
			t.Setenv("GRAFTDECK_POOLS", "")
			meminfo := filepath.Join(dir, "meminfo")
			must(t, os.WriteFile(meminfo, []byte("MemTotal: 10485760 kB\n"), 0o600))
			t.Setenv("GRAFTDECK_POOL_MEMINFO_PATH", meminfo)
			bashEnv := filepath.Join(dir, "bash-env")
			must(t, os.WriteFile(bashEnv, []byte(`function [ {
  case "$*" in "-c /dev/kvm ]"|"-r /dev/kvm ]"|"-w /dev/kvm ]") return 0 ;; esac
  builtin [ "$@"
}
`), 0o600))
			t.Setenv("BASH_ENV", bashEnv)
			fakeCommand(t, dir, "java", `echo 'openjdk version "17.0.21"' >&2`)
			fakeCommand(t, dir, "timeout", `case "$1" in --kill-after=*) shift ;; esac; shift; exec "$@"`)
			fakeCommand(t, dir, "flock", "exit 0")
			fakeCommand(t, dir, "pasta", "exit 0")
			fakeCommand(t, dir, "curl", `
case "$*" in *https://dl.google.com/android/repository/commandlinetools-linux-*_latest.zip) ;; *) exit 1 ;; esac
echo download >> "$HOME/actions"
while [ "$#" -gt 0 ]; do
  if [ "$1" = -o ]; then printf archive > "$2"; break; fi
  shift
done`)
			t.Setenv("BAD_SDK_CHECKSUM", fmt.Sprint(tc.badChecksum))
			t.Setenv("BAD_SDK_PROBE", fmt.Sprint(tc.badProbe))
			t.Setenv("EXTRA_SDK_LICENCE", tc.extra)
			tools := filepath.Join(dir, "Android", "Sdk", "cmdline-tools")
			if tc.cli {
				must(t, os.MkdirAll(filepath.Join(tools, "latest", "bin"), 0o755))
				fakeCommand(t, filepath.Join(tools, "latest", "bin"), "sdkmanager", `
if [ "$1" = --version ]; then echo "1.1.17205650 (Android CLI)"; exit 0; fi
echo "android cli $*" >> "$HOME/actions"`)
			}
			if tc.classic {
				must(t, os.MkdirAll(filepath.Join(tools, "22.0", "bin"), 0o755))
				fakeCommand(t, filepath.Join(tools, "22.0", "bin"), "sdkmanager", `exec "$HOME/fake-sdkmanager" "$@"`)
			}
			for _, licence := range tc.accepted {
				must(t, os.MkdirAll(filepath.Join(dir, "Android", "Sdk", "licenses"), 0o755))
				must(t, os.WriteFile(filepath.Join(dir, "Android", "Sdk", "licenses", licence), nil, 0o644))
			}
			fakeCommand(t, dir, "sha256sum", `
if [ "$BAD_SDK_CHECKSUM" = true ]; then echo wrong; exit; fi
[ "$(cat "$1")" = archive ] || exit 1
echo '4e4c464f145a7512b57d088ac6c278c03c9eea610886b35a5e0804e74eedf583  archive.zip'`)
			fakeCommand(t, dir, "unzip", `
mkdir -p "$4/cmdline-tools/bin" && cp "$HOME/fake-sdkmanager" "$4/cmdline-tools/bin/sdkmanager"`)
			// Like sdkmanager 22.0: --install asks once for each licence its packages need that this SDK has not
			// accepted, after progress text on the same line, and exits 0 without installing when one is declined.
			fakeCommand(t, dir, "fake-sdkmanager", `
set -eu
# sdkmanager 22.0 warns about the Android CLI but is not it.
if [ "$1" = --version ]; then echo "WARNING: The SDK Manager CLI tool (sdkmanager) is deprecated. Use Android CLI instead." >&2; echo 22.0; exit 0; fi
sdk="${1#--sdk_root=}"
shift
[ "$1" = --install ] && [ "$#" = 4 ] && [ "$2" = emulator ] && [ "$3" = platform-tools ] && [ "$4" = "$DEFAULT_IMAGE" ] || {
  echo "unexpected sdkmanager $*" >> "$HOME/actions"; exit 1; }
if [ "$sdk" != "$HOME/Android/Sdk" ]; then
  [ -d "$sdk" ] && [ -z "$(ls -A "$sdk")" ] || exit 1
  echo probe >> "$HOME/actions"
  printf '%s\n' "$sdk" > "$HOME/probe-root"
  if [ "$BAD_SDK_PROBE" = true ]; then echo "Failed to fetch the repository" >&2; exit 42; fi
fi
declined=
for licence in android-sdk-license $EXTRA_SDK_LICENCE; do
  [ ! -f "$sdk/licenses/$licence" ] || continue
  printf 'Computing updates...   License %s:\n----\nTerms\n----\nAccept? (y/N): ' "$licence"
  read -r reply || reply=
  if [ "$reply" = y ]; then
    mkdir -p "$sdk/licenses" && touch "$sdk/licenses/$licence"
    echo "accept $licence" >> "$HOME/actions"
  else
    declined=1
  fi
done
if [ -n "$declined" ]; then echo "Skipping following packages as the license is not accepted"; exit 0; fi
[ "$sdk" = "$HOME/Android/Sdk" ] || exit 1
{
    image=$(printf '%s' "$4" | tr ';' /)
    mkdir -p "$sdk/emulator" "$sdk/platform-tools" "$sdk/$image"
    printf image > "$sdk/$image/system.img"
    printf ramdisk > "$sdk/$image/ramdisk.img"
    touch "$sdk/emulator/emulator" "$sdk/platform-tools/adb"
    chmod +x "$sdk/emulator/emulator" "$sdk/platform-tools/adb"
    echo install >> "$HOME/actions"
}`)
			cfg := config.Default()
			cfg.Backend.Android.Scrcpy.Enabled = "off"
			t.Setenv("DEFAULT_IMAGE", cfg.Backend.Android.Emulator.SystemImage)
			effective, err := json.Marshal(cfg)
			must(t, err)
			must(t, os.WriteFile(filepath.Join(dir, "effective.json"), effective, 0o600))
			fakeCommand(t, dir, "graftdeck-build", `cat "$HOME/effective.json"`)
			configFile := filepath.Join(dir, "graftdeck.json")
			const old = `{"backend":{"kind":"x86sim","enabled":["x86sim"],"android":{"pool":{"size":0}}}}`
			if !tc.fresh {
				must(t, os.WriteFile(configFile, []byte(old), 0o600))
			}
			args := append([]string{"bash", "install.sh", "--from", filepath.Join(dir, "graftdeck-build"), "--backend", "none",
				"--home", dir, "--prefix", filepath.Join(dir, "bin"), "--no-check", "--no-service", "--skip-ios-ready", "--android"}, tc.flags...)
			// Give interactive runs a real terminal on stdin. The unattended run gets an affirmative pipe instead.
			var cmd *exec.Cmd
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			if tc.answer != "" {
				const terminal = `
import os, pty, subprocess, sys
master, slave = pty.openpty()
os.write(master, (sys.argv[1] + "\n").encode())
child = subprocess.Popen(sys.argv[2:], stdin=slave)
os.close(slave)
sys.exit(child.wait(timeout=25))
`
				cmd = exec.CommandContext(ctx, "python3", append([]string{"-c", terminal, tc.answer}, args...)...)
			} else {
				cmd = exec.CommandContext(ctx, args[0], args[1:]...)
				cmd.Stdin = strings.NewReader("yes\n")
			}
			cmd.Env = append(os.Environ(), "HOME="+dir)
			out, err := cmd.CombinedOutput()
			if (err != nil) != tc.fail || !strings.Contains(string(out), tc.message) {
				t.Fatalf("%v\n%s", err, out)
			}
			if tc.answer != "" && !strings.Contains(string(out), "https://developer.android.com/studio/terms") {
				t.Errorf("interactive prompt omitted the licence link:\n%s", out)
			}
			events, err := os.ReadFile(filepath.Join(dir, "actions"))
			if err != nil && (tc.events != "" || !os.IsNotExist(err)) {
				t.Fatal(err)
			}
			if string(events) != tc.events {
				t.Fatalf("SDK actions = %q, want %q\n%s", events, tc.events, out)
			}
			if probe, err := os.ReadFile(filepath.Join(dir, "probe-root")); err == nil {
				if _, err := os.Stat(strings.TrimSpace(string(probe))); !os.IsNotExist(err) {
					t.Errorf("the licence check left its empty SDK root behind: %v", err)
				}
			}
			licences, _ := os.ReadDir(filepath.Join(dir, "Android", "Sdk", "licenses"))
			for _, licence := range licences {
				if name := licence.Name(); name != "android-sdk-license" && !slices.Contains(tc.accepted, name) {
					t.Errorf("the installer accepted %s\n%s", name, out)
				}
			}
			raw, err := os.ReadFile(configFile)
			must(t, err)
			if tc.engine == "" {
				if string(raw) != old {
					t.Fatalf("Android was skipped or failed but changed config:\n%s", raw)
				}
				return
			}
			saved, err := config.Parse(raw)
			must(t, err)
			if saved.Backend.Android.Engine != tc.engine || !slices.Contains(saved.Backend.Enabled, "android") {
				t.Fatalf("Android was not configured as %s:\n%s", tc.engine, raw)
			}
			if tc.engine == "emulator" && (saved.Backend.Android.Emulator.SDKRoot != filepath.Join(dir, "Android", "Sdk") ||
				saved.Backend.Android.Pool.Size != 1) {
				t.Fatalf("SDK and ready-device pool were not configured:\n%s", raw)
			}
		})
	}
}

// The Android helper changes nothing unless it runs as root for an existing user.
func TestAndroidHelperNeedsRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root")
	}
	out, err := exec.CommandContext(t.Context(), "bash", "install-android.sh", "nobody").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "run it as root") {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestAndroidHelperInstallsEmulatorHostPackages(t *testing.T) {
	dir := fakeEngineHost(t)
	events := filepath.Join(dir, "events")
	t.Setenv("HOST_ACTIONS", events)
	bashEnv := filepath.Join(dir, "bash-env")
	must(t, os.WriteFile(bashEnv, []byte(`function [ {
  case "$*" in "-c /dev/kvm ]") return 0 ;; esac
  builtin [ "$@"
}
`), 0o600))
	t.Setenv("BASH_ENV", bashEnv)
	fakeCommand(t, dir, "id", `case "$*" in -u) echo 0 ;; "-nG graft") echo graft kvm ;; graft) exit 0 ;; *) exit 1 ;; esac`)
	fakeCommand(t, dir, "apt-cache", `[ "$*" = "show openjdk-17-jre-headless" ]`)
	fakeCommand(t, dir, "apt-get", `printf 'apt %s\n' "$*" >> "$HOST_ACTIONS"`)
	for _, command := range []string{"groupadd", "usermod", "runuser"} {
		fakeCommand(t, dir, command, fmt.Sprintf(`printf '%s %%s\n' "$*" >> "$HOST_ACTIONS"`, command))
	}
	fakeCommand(t, dir, "stat", `echo "kvm 660"`)
	cmd := exec.CommandContext(t.Context(), "bash", "install-android.sh", "graft", "--emulator")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	raw, err := os.ReadFile(events)
	must(t, err)
	got := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(got) != 5 || !strings.HasSuffix(got[0], " update -qq") ||
		!strings.Contains(got[1], " install -y -qq ca-certificates curl unzip util-linux passt openjdk-17-jre-headless ") ||
		!slices.Equal(got[2:], []string{"groupadd -f kvm", "usermod -aG kvm graft",
			"runuser -u graft -- sh -c test -r /dev/kvm && test -w /dev/kvm"}) {
		t.Fatalf("unexpected root actions:\n%s", raw)
	}
}

// The Android helper takes one https address per setting and a custom key only with its fingerprints; these checks
// come before the root check, so they run as any user.
func TestAndroidHelperValidatesItsAddresses(t *testing.T) {
	for _, c := range []struct{ env, want string }{
		{"GRAFTDECK_CUTTLEFISH_APT=https://mirror.example/apt\ndeb https://evil.example/ x main", "one https:// address"},
		{"GRAFTDECK_CUTTLEFISH_APT=http://mirror.example/apt", "one https:// address"},
		{"GRAFTDECK_CUTTLEFISH_KEY=https://mirror.example/key.asc", "needs GRAFTDECK_CUTTLEFISH_KEY_FPR"},
	} {
		cmd := exec.CommandContext(t.Context(), "bash", "install-android.sh", "nobody")
		cmd.Env = append(os.Environ(), c.env)
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), c.want) {
			t.Errorf("%q: %v\n%s", c.env, err, out)
		}
	}
}

// Only a key with a pinned fingerprint is trusted for Cuttlefish's repository (testdata: the key served at
// us-apt.pkg.dev/doc/repo-signing-key.gpg on 12 Dec 2026, SHA-256 3ecc6392…b11f).
func TestAndroidHelperPinsTheRepositoryKey(t *testing.T) {
	if _, err := exec.LookPath("gpg"); err != nil {
		t.Skip("gpg is not installed")
	}
	key := filepath.Join("testdata", "artifact-registry-signer.asc")
	junk := filepath.Join(t.TempDir(), "junk.asc")
	must(t, os.WriteFile(junk, []byte("<html>not a key</html>\n"), 0o600))
	for _, c := range []struct {
		file, pin string
		ok        bool
	}{
		{key, "", true},
		{key, "0000000000000000000000000000000000000000", false},
		{junk, "", false},
	} {
		cmd := exec.CommandContext(t.Context(), "bash", "install-android.sh", "--check-key", c.file)
		cmd.Env = append(os.Environ(), "GNUPGHOME="+t.TempDir())
		if c.pin != "" {
			cmd.Env = append(cmd.Env, "GRAFTDECK_CUTTLEFISH_KEY_FPR="+c.pin)
		}
		out, err := cmd.CombinedOutput()
		if (err == nil) != c.ok {
			t.Errorf("%s with pin %q: %v\n%s", c.file, c.pin, err, out)
		}
	}
}

// An engine whose pre-translation has every chunk is ready although some are stale: x86sim refreshes them by itself
// (they grow while phones run). On the Windows 11 test PC 1-6 of 1421 stayed stale with 0.12.9 (12 Dec 2026) and
// 108-109 of 1730 with 0.13.2 and both pool phones up (13 Dec), and the wait ran into its deadline both times.
func TestInstallerTreatsAFewStaleChunksAsReady(t *testing.T) {
	for _, counts := range []string{"1421 chunks: 1415 up to date, 6 stale, 0 missing", "1730 chunks: 1621 up to date, 109 stale, 0 missing"} {
		t.Run(counts, func(t *testing.T) { staleChunksReady(t, counts) })
	}
}

func staleChunksReady(t *testing.T, counts string) {
	dir, cfg := fakeDeviceConfig(t)
	cfg.Backend.X86Sim.Pool.Size = 1
	cfg.Backend.Android.Pool.Size = 0
	cfg.Backend.Android.Scrcpy.Enabled = "off"
	writeEffectiveConfig(t, cfg)
	fakeCommand(t, dir, "x86sim", `[ "$*" = 'aot status --device gdprobe-template' ] && echo 'scope hot budget 1616 MB; `+counts+`'`)
	fakeCommand(t, dir, "curl", `
[ "$(cat)" = 'Authorization: Bearer local-test-key' ] || exit 2
case "$*" in
  *GET*pretranslation) echo '{"state":"idle","device":"gdprobe-template","actions":["start"]}' ;;
  *POST*pretranslation/start) echo '{"state":"running"}' ;;
  *GET*x86sim/overview) echo '{"pool":{"size":1,"ready":1}}' ;;
  *) exit 3 ;;
esac`)
	out := waitForDevices(t, dir, "--ready-timeout-seconds", "5")
	if !strings.Contains(out, "Ready: 1 iPhone(s)") || strings.Contains(out, "no progress") {
		t.Fatalf("a few stale chunks kept the install waiting:\n%s", out)
	}
}

// fakeLinuxHost makes install.sh see an x86-64 Linux host, so its Linux steps run on any test machine.
func fakeLinuxHost(t *testing.T) string {
	t.Helper()
	fakes := t.TempDir()
	fakeCommand(t, fakes, "uname", `case "$1" in -s) echo Linux ;; -m) echo x86_64 ;; *) exit 1 ;; esac`)
	t.Setenv("PATH", fakes+":"+os.Getenv("PATH"))
	return fakes
}

// x86sim's asset compiler converts SVG assets with rsvg-convert and HEIC assets with heif-convert, whose HEVC decoder
// Ubuntu 24.04 ships apart (libheif-plugin-libde265). A Windows 11 test PC (12 Dec 2026) had neither, and RevenueCatUI's
// own Media.xcassets failed: "rsvg-convert exited 127", then "heif-convert exited 1: ... Unsupported codec".
// React Native builds also need ninja. install.sh names missing packages and install.ps1 installs them.
func TestInstallersListTheAssetConverters(t *testing.T) {
	fakes := fakeLinuxHost(t)
	fakeCommand(t, fakes, "dpkg-query", "exit 1") // nothing is installed
	t.Setenv("GRAFTDECK_X86SIM_PACKAGES", "")
	app := filepath.Join(fakes, "x86sim.AppImage")
	must(t, os.WriteFile(app, []byte(appImage), 0o700))
	// A dry run still prints package advice and avoids writing an install log.
	in := runInstall(t, "--backend", "x86sim", "--x86sim", "yes", "--x86sim-from", app, "--no-check", "--dry-run")
	line := regexp.MustCompile(`install them with: sudo apt install( [^\n]*)`).FindStringSubmatch(in.out)
	if in.err != nil || line == nil {
		t.Fatalf("no apt line for the missing packages: %v\n%s", in.err, in.out)
	}
	for _, p := range []string{"librsvg2-bin", "libheif-examples", "libheif-plugin-libde265", "ninja-build"} {
		if !strings.Contains(line[1]+" ", " "+p+" ") {
			t.Errorf("install.sh does not name %s:%s", p, line[1])
		}
	}

	sh, err := os.ReadFile("install.sh")
	must(t, err)
	ps, err := os.ReadFile("install.ps1")
	must(t, err)
	shList := regexp.MustCompile(`X86SIM_PACKAGES="\$\{GRAFTDECK_X86SIM_PACKAGES:-([^}"]*)\}"`).FindSubmatch(sh)
	psList := regexp.MustCompile(`\[string\]\$Packages = "([^"]*)"`).FindSubmatch(ps)
	if shList == nil || psList == nil {
		t.Fatal("the default package lists were not found")
	}
	windows := map[string]bool{}
	for _, p := range strings.Fields(string(psList[1])) {
		windows[p] = true
	}
	for _, p := range strings.Fields(string(shList[1])) {
		if !windows[p] {
			t.Errorf("install.ps1's -Packages lacks %s from install.sh's list", p)
		}
	}
}

// Builds run as children of the service and get its open-file limit: under the user manager's default soft 1024, a
// large app's build on a Windows 11 test PC (12 Dec 2026) crashed Xcode's build service with "Too many open files
// (24)". The unit raises it, and a rerun over an older unit rewrites it and restarts the service with it.
func TestInstallerRaisesTheServiceOpenFileLimit(t *testing.T) {
	dir := t.TempDir()
	fakes := fakeLinuxHost(t)
	systemctl := filepath.Join(dir, "systemctl.log")
	fakeCommand(t, fakes, "systemctl", `echo "$*" >> "$SYSTEMCTL_LOG"`)
	fakeCommand(t, fakes, "loginctl", "exit 0")
	t.Setenv("GRAFTDECK_POOLS", "")
	unit := filepath.Join(dir, ".config", "systemd", "user", "graftdeck.service")
	must(t, os.MkdirAll(filepath.Dir(unit), 0o700))
	must(t, os.WriteFile(unit, []byte("[Service]\nExecStart=/old/graftdeck serve\n"), 0o600))
	fake := filepath.Join(dir, "graftdeck-build")
	must(t, os.WriteFile(fake, []byte("#!/bin/sh\nexit 0\n"), 0o700))
	cmd := exec.CommandContext(t.Context(), "bash", "install.sh", "--from", fake, "--home", filepath.Join(dir, "home"),
		"--prefix", filepath.Join(dir, "bin"), "--backend", "none", "--no-check", "--listen", "127.0.0.1:9")
	cmd.Env = append(os.Environ(), "HOME="+dir, "SYSTEMCTL_LOG="+systemctl)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	b, err := os.ReadFile(unit)
	must(t, err)
	section := ""
	limit := ""
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "[") {
			section = line
		} else if strings.HasPrefix(line, "LimitNOFILE=") {
			limit = section + line
		}
	}
	if limit != "[Service]LimitNOFILE=1048576" || strings.Contains(string(b), "/old/graftdeck") {
		t.Fatalf("the unit does not raise the open-file limit in [Service] (got %q):\n%s", limit, b)
	}
	calls, err := os.ReadFile(systemctl)
	must(t, err)
	reload := strings.Index(string(calls), "--user daemon-reload\n")
	restart := strings.LastIndex(string(calls), "--user restart graftdeck.service\n")
	if reload < 0 || restart < reload {
		t.Fatalf("the service was not reloaded and restarted with the new unit:\n%s", calls)
	}
}

// Every direct run keeps a log of all it printed (an SSH session that ends takes the output with it), private to the
// user because it holds the first-visit setup code. A dry run changes nothing, so it writes none.
func TestInstallerKeepsALogOfADirectRun(t *testing.T) {
	in := runInstall(t, "--backend", "none")
	logs, err := filepath.Glob(filepath.Join(in.dir, ".local", "state", "graftdeck", "install-*.log"))
	must(t, err)
	if in.err != nil || len(logs) != 1 || !regexp.MustCompile(`/install-[0-9]{8}-[0-9]{6}\.log$`).MatchString(logs[0]) {
		t.Fatalf("want one install-<date>-<time>.log, got %v (%v)\n%s", logs, in.err, in.out)
	}
	if first, _, _ := strings.Cut(in.out, "\n"); !strings.Contains(first, "log: "+logs[0]) {
		t.Fatalf("the first line does not name the log:\n%s", in.out)
	}
	b, err := os.ReadFile(logs[0])
	must(t, err)
	if string(b) != in.out || !strings.Contains(string(b), "is not on PATH") || !strings.Contains(string(b), "    config: ") {
		t.Fatalf("the log is not the whole run, warnings included:\n--- log\n%s\n--- output\n%s", b, in.out)
	}
	if fi, err := os.Stat(logs[0]); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("log mode %v, %v", fi.Mode().Perm(), err)
	}

	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	if in := runInstall(t, "--backend", "none", "--no-check"); in.err != nil || !strings.Contains(in.out, "log: "+filepath.Join(state, "graftdeck", "install-")) {
		t.Fatalf("XDG_STATE_HOME not used: %v\n%s", in.err, in.out)
	}
	t.Setenv("XDG_STATE_HOME", "")
	dry := runInstall(t, "--backend", "none", "--dry-run")
	if _, err := os.Stat(filepath.Join(dry.dir, ".local", "state")); dry.err != nil || !os.IsNotExist(err) || strings.Contains(dry.out, "log: ") {
		t.Fatalf("a dry run wrote a log (%v, %v):\n%s", dry.err, err, dry.out)
	}
}

func TestInstallerAddsDefaultBinToTheLinuxLoginPathOnce(t *testing.T) {
	dir := fakeEngineHost(t)
	profile := filepath.Join(dir, ".bash_profile")
	const existing = "export EXISTING_PROFILE_SETTING=kept\n"
	must(t, os.WriteFile(profile, []byte(existing), 0o600))
	fakeCommand(t, dir, "graftdeck-build", "exit 0")
	for range 2 {
		cmd := exec.CommandContext(t.Context(), "bash", "install.sh", "--from", filepath.Join(dir, "graftdeck-build"),
			"--backend", "none", "--x86sim", "no", "--android", "no", "--no-service", "--no-check", "--defer-pools")
		cmd.Env = append(os.Environ(), "HOME="+dir)
		if out, err := cmd.CombinedOutput(); err != nil || strings.Contains(string(out), "is not on PATH") {
			t.Fatalf("install: %v\n%s", err, out)
		}
	}
	text, err := os.ReadFile(profile)
	must(t, err)
	if !strings.HasPrefix(string(text), existing) || strings.Count(string(text), "# Graftdeck login PATH") != 1 {
		t.Fatalf("profile contents: %s", text)
	}
	cmd := exec.CommandContext(t.Context(), "bash", "-c", `source "$HOME/.bash_profile"; source "$HOME/.bash_profile"; command -v graftdeck; printf '%s\n' "$PATH"`)
	cmd.Env = append(os.Environ(), "HOME="+dir)
	out, err := cmd.CombinedOutput()
	bin := filepath.Join(dir, ".local", "bin")
	program, path, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	if err != nil || program != filepath.Join(bin, "graftdeck") || strings.Count(path, bin) != 1 {
		t.Fatalf("login PATH (%v): %s", err, out)
	}
}

// Windows PowerShell 5.1 reads a script without a byte order mark in the system's legacy code page.
func TestWindowsInstallerIsASCII(t *testing.T) {
	b, err := os.ReadFile("install.ps1")
	must(t, err)
	for i, c := range b {
		if c > 0x7f {
			line := strings.Count(string(b[:i]), "\n") + 1
			t.Fatalf("install.ps1 line %d has a non-ASCII byte %#x", line, c)
		}
	}
}

// Every Windows run writes a transcript and names it first: over SSH, a dropped connection leaves the installer
// running with nowhere to print (a Windows 11 test PC, 12 Dec 2026), and the transcript is the only way back in.
func TestWindowsInstallerWritesATranscript(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("the PowerShell installer runs on Windows")
	}
	powershell, err := exec.LookPath("powershell.exe")
	if err != nil {
		t.Skip("Windows PowerShell not installed")
	}
	dir := t.TempDir()
	binary := filepath.Join(dir, "bin", "graftdeck")
	must(t, os.MkdirAll(filepath.Dir(binary), 0o700))
	must(t, os.WriteFile(binary, nil, 0o600))
	cmd := exec.CommandContext(t.Context(), powershell, "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", "install.ps1", "-DryRun", "-From", binary)
	cmd.Env = append(os.Environ(), "LOCALAPPDATA="+dir)
	out, err := cmd.CombinedOutput()
	logs, _ := filepath.Glob(filepath.Join(dir, "graftdeck", "install-*.log"))
	if err != nil || len(logs) != 1 {
		t.Fatalf("want one transcript, got %v (%v)\n%s", logs, err, out)
	}
	if head := strings.Join(strings.SplitN(string(out), "\n", 4)[:3], "\n"); !strings.Contains(head, logs[0]) {
		t.Fatalf("the first lines do not name the transcript %s:\n%s", logs[0], out)
	}
	b, err := os.ReadFile(logs[0])
	if err != nil || !strings.Contains(string(b), "[1/8] WSL and Ubuntu") {
		t.Fatalf("the transcript lacks the run (%v):\n%s", err, b)
	}
}

// `--backend xnulinux` also tells whether this host can run xnulinux's vmapple mode: arm64 Linux with pointer
// authentication, read/write /dev/kvm and, from vmapple-cli probe, a 16 KiB granule.
func TestInstallerChecksAVMAppleHost(t *testing.T) {
	fake := t.TempDir()
	write := func(name, body string, mode os.FileMode) string {
		p := filepath.Join(fake, name)
		must(t, os.WriteFile(p, []byte(body), mode))
		return p
	}
	write("uname", "#!/bin/sh\ncase \"$1\" in -s) echo Linux;; -m) echo aarch64;; *) exec /usr/bin/uname \"$@\";; esac\n", 0o700)
	probe := write("probe-exit", "0\n", 0o600)
	write("vmapple-cli", "#!/bin/sh\n[ \"$1\" = probe ] && exit \"$(cat "+probe+")\"\nexit 64\n", 0o700)
	must(t, os.MkdirAll(filepath.Join(fake, "proc"), 0o700))
	cpuinfo := write("proc/cpuinfo", "Features\t: fp asimd evtstrm aes pmull sha1 sha2 crc32 atomics paca pacg\n", 0o600)
	t.Setenv("PATH", fake+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GRAFTDECK_PROC_ROOT", filepath.Join(fake, "proc"))
	t.Setenv("GRAFTDECK_KVM", write("kvm", "", 0o600))
	for _, tc := range []struct{ name, probe, cpu, want string }{
		{"capable", "0", "paca pacg", "vmapple: this host can run it"},
		{"probe fails", "1", "paca pacg", "vmapple: vmapple-cli probe failed on this host"},
		{"no PAC", "0", "atomics", "vmapple: not on this host"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			must(t, os.WriteFile(probe, []byte(tc.probe+"\n"), 0o600))
			must(t, os.WriteFile(cpuinfo, []byte("Features\t: fp asimd "+tc.cpu+"\n"), 0o600))
			in := runInstall(t, "--backend", "xnulinux", "--dry-run")
			if !strings.Contains(in.out, tc.want) {
				t.Fatalf("want %q:\n%s", tc.want, in.out)
			}
		})
	}
}
