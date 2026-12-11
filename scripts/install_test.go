package scripts_test

// The installer's x86sim step and its download sources, run for real against a loopback mirror (plain HTTP is
// allowed only to this machine). curl is the real one, except the panel checks at the end, which a wrapper answers so
// no running panel on this machine is asked.

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const appImage = "#!/bin/sh\necho x86sim test build\n"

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
	curl, err := exec.LookPath("curl")
	if err != nil {
		t.Skip("no curl")
	}
	dir := t.TempDir()
	in := install{dir: dir, bin: filepath.Join(dir, "bin"), x86dir: filepath.Join(dir, "engines", "x86sim")}
	in.app = filepath.Join(in.x86dir, "x86sim.AppImage")
	in.cfg = filepath.Join(dir, "home", "graftdeck.json")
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
	if err != nil || !strings.Contains(string(cfg), `"command": ["`+in.app+`"]`) || !strings.Contains(string(cfg), `"shell_bin": "`+in.app+`"`) {
		t.Errorf("configuration does not name the AppImage for both command and shell_bin: %s, %v", cfg, err)
	}
	// a home other than ~/.graftdeck: the commands it prints carry it
	if !strings.Contains(in.out, "GRAFTDECK_HOME="+filepath.Join(in.dir, "home")+" GRAFTDECK_CONFIG="+in.cfg+" graftdeck backup") ||
		!strings.Contains(in.out, "its panel answers") {
		t.Errorf("maintenance commands without this home, or panel state missing:\n%s", in.out)
	}
	if !strings.Contains(in.out, "finish x86sim's Setup") || !strings.Contains(in.out, "http://127.0.0.1:7380/") || !strings.Contains(in.out, "Apple-branded") {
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

func TestInstallerSourcesAreValidated(t *testing.T) {
	for _, args := range [][]string{
		{"--x86sim-repo", "a/b/c"}, {"--x86sim-repo", "../x"}, {"--x86sim-version", "../v1"}, {"--x86sim-version", "-v"},
		{"--x86sim-url", "http://remote.test"}, {"--x86sim-url", "file:///tmp"}, {"--x86sim", "maybe"},
		{"--repo", "owner"}, {"--version", "v1/../../x"},
	} {
		cmd := exec.CommandContext(t.Context(), "bash", append([]string{"install.sh", "--backend", "none", "--no-service", "--dry-run"}, args...)...)
		cmd.Env = append(os.Environ(), "HOME="+t.TempDir())
		if out, err := cmd.CombinedOutput(); err == nil {
			t.Errorf("accepted %v:\n%s", args, out)
		}
	}
}

func TestInstallerDownloadsFromGitHubReleases(t *testing.T) {
	for version, want := range map[string]string{
		"latest": "https://github.com/someone/graftdeck/releases/latest/download/graftdeck-",
		"v1.2.3": "https://github.com/someone/graftdeck/releases/download/v1.2.3/graftdeck-",
	} {
		cmd := exec.CommandContext(t.Context(), "bash", "install.sh", "--repo", "someone/graftdeck", "--version", version,
			"--backend", "x86sim", "--x86sim", "yes", "--x86sim-version", "v0.12.9", "--no-service", "--dry-run")
		cmd.Env = append(os.Environ(), "HOME="+t.TempDir())
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), want) ||
			!strings.Contains(string(out), "https://github.com/x86sim/x86sim/releases/download/v0.12.9/SHA256SUMS") ||
			strings.Count(string(out), "--proto-redir =https") != 3 {
			t.Errorf("%s: %v\n%s", version, err, out)
		}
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
	// the stamped installer downloads from that repository with no --repo
	c := exec.CommandContext(t.Context(), "bash", filepath.Join(out, "install.sh"), "--backend", "none", "--no-service", "--dry-run")
	c.Env = append(os.Environ(), "HOME="+t.TempDir())
	if b, err := c.CombinedOutput(); err != nil || !strings.Contains(string(b), "https://github.com/someone/graftdeck/releases/latest/download/graftdeck-") {
		t.Errorf("stamped installer: %v\n%s", err, b)
	}
	cmd = exec.CommandContext(t.Context(), "bash", "release.sh", "1.0.0", filepath.Join(dir, "bad"))
	cmd.Env = append(os.Environ(), "PATH="+fakes+":"+os.Getenv("PATH"), "REPO=a/b/c")
	if err := cmd.Run(); err == nil {
		t.Error("accepted REPO=a/b/c")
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
