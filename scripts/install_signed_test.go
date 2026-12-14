package scripts_test

// Signed releases: install.sh installs a downloaded graftdeck only when the release's SHA256SUMS.sig is the release
// key's signature of SHA256SUMS (checked by the real ssh-keygen) and SHA256SUMS lists the binary's SHA-256, and
// release.sh writes that signature and the key into the installers.

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/graftdeck/graftdeck/internal/release"
)

// The fake release in internal/release/testdata/release: SHA256SUMS lists one stand-in binary under every release
// target's name, and SHA256SUMS.sig is ssh-keygen's signature of it with the test-only key (test-only-release.pub).
const releaseTestdata = "../internal/release/testdata"

func needSSHKeygen(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("no ssh-keygen (openssh-client)")
	}
}

func readTestdata(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(releaseTestdata, name))
	must(t, err)
	return b
}

// fakeRelease is the release's files by name.
func fakeRelease(t *testing.T) map[string][]byte {
	files := map[string][]byte{
		"VERSION":        readTestdata(t, "release/VERSION"),
		"SHA256SUMS":     readTestdata(t, "release/SHA256SUMS"),
		"SHA256SUMS.sig": readTestdata(t, "release/SHA256SUMS.sig"),
	}
	for _, target := range []string{"linux-amd64", "linux-arm64", "darwin-arm64", "darwin-amd64"} {
		files["graftdeck-"+target] = readTestdata(t, "release/graftdeck")
	}
	return files
}

func serveFiles(t *testing.T, files map[string][]byte) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, ok := files[strings.TrimPrefix(r.URL.Path, "/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(b)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// stampedInstaller is install.sh as release.sh writes it into a release, with key as its release key, outside any
// checkout.
func stampedInstaller(t *testing.T, key string) string {
	t.Helper()
	src, err := os.ReadFile("install.sh")
	must(t, err)
	line := `RELEASE_KEY=""` + "\n"
	if !strings.Contains(string(src), "\n"+line) {
		t.Fatal(`install.sh has no RELEASE_KEY="" line for release.sh to fill in`)
	}
	key = strings.Join(strings.Fields(key)[:2], " ")
	p := filepath.Join(t.TempDir(), "install.sh")
	must(t, os.WriteFile(p, []byte(strings.Replace(string(src), "\n"+line, "\n"+`RELEASE_KEY="`+key+`"`+"\n", 1)), 0o700))
	return p
}

// installFromURL runs script --url base into a temporary home and prefix, with no service and no checks at the end;
// path, when set, replaces the PATH the installer gets (after the curl wrapper that keeps it from asking a panel).
func installFromURL(t *testing.T, script, base, path string) install {
	t.Helper()
	curl, err := exec.LookPath("curl")
	if err != nil {
		t.Skip("no curl")
	}
	dir := t.TempDir()
	in := install{dir: dir, bin: filepath.Join(dir, "bin")}
	wrap := filepath.Join(dir, "wrap")
	must(t, os.MkdirAll(wrap, 0o700))
	must(t, os.WriteFile(filepath.Join(wrap, "curl"), []byte("#!/bin/sh\ncase \"$*\" in */healthz*|*/api/auth/state*) exit 7 ;; esac\nexec "+curl+" \"$@\"\n"), 0o700))
	if path == "" {
		path = os.Getenv("PATH")
	}
	cmd := exec.CommandContext(t.Context(), "bash", script, "--url", base, "--home", filepath.Join(dir, "home"), "--prefix", in.bin,
		"--backend", "none", "--no-service", "--no-check", "--listen", "127.0.0.1:9")
	cmd.Env = append(os.Environ(), "PATH="+wrap+":"+path, "HOME="+dir)
	b, err := cmd.CombinedOutput()
	in.out, in.err = string(b), err
	return in
}

func (in install) installed(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(in.bin, "graftdeck"))
	if os.IsNotExist(err) {
		return nil
	}
	must(t, err)
	return b
}

func TestInstallerInstallsASignedRelease(t *testing.T) {
	needSSHKeygen(t)
	in := installFromURL(t, stampedInstaller(t, string(readTestdata(t, "test-only-release.pub"))), serveFiles(t, fakeRelease(t)), "")
	if in.err != nil || string(in.installed(t)) != string(readTestdata(t, "release/graftdeck")) {
		t.Fatalf("not installed (%v):\n%s", in.err, in.out)
	}
}

func TestInstallerRefusesAReleaseItCannotProve(t *testing.T) {
	needSSHKeygen(t)
	testKey := string(readTestdata(t, "test-only-release.pub"))
	for _, tc := range []struct {
		name   string
		change func(map[string][]byte)
		want   string
	}{
		{"a signature by another key", func(f map[string][]byte) { f["SHA256SUMS.sig"] = readTestdata(t, "sigs/other-key.sig") },
			"/SHA256SUMS.sig is not the Graftdeck release key's signature of"},
		{"a signature in another namespace", func(f map[string][]byte) { f["SHA256SUMS.sig"] = readTestdata(t, "sigs/other-namespace.sig") },
			"is not the Graftdeck release key's signature"},
		{"a changed SHA256SUMS", func(f map[string][]byte) {
			f["SHA256SUMS"] = []byte(strings.ReplaceAll(string(f["SHA256SUMS"]), "306c", "406c"))
		}, "is not the Graftdeck release key's signature"},
		{"no signature (a release from before signing)", func(f map[string][]byte) { delete(f, "SHA256SUMS.sig") },
			"/SHA256SUMS.sig (curl says why above), so the download cannot be proven to be a Graftdeck release: nothing installed. Releases v0.9.0-rc.1 to v0.9.0-rc.7 were published before releases were signed and have none"},
		{"a binary that does not match", func(f map[string][]byte) {
			for name := range f {
				if strings.HasPrefix(name, "graftdeck-") {
					f[name] = []byte("#!/bin/sh\necho forged\n")
				}
			}
		}, "checksum mismatch for graftdeck-"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := fakeRelease(t)
			tc.change(files)
			in := installFromURL(t, stampedInstaller(t, testKey), serveFiles(t, files), "")
			if in.err == nil || !strings.Contains(in.out, tc.want) {
				t.Fatalf("got %v, want an error with %q:\n%s", in.err, tc.want, in.out)
			}
			if b := in.installed(t); b != nil {
				t.Fatalf("installed %q", b)
			}
		})
	}
}

// Run from a checkout, install.sh checks with the checkout's internal/release/release.pub; a copy that is neither
// stamped nor in a checkout has no key and installs nothing.
func TestInstallerTakesTheReleaseKeyFromTheCheckout(t *testing.T) {
	needSSHKeygen(t)
	base := serveFiles(t, fakeRelease(t))
	checkout := t.TempDir()
	must(t, os.MkdirAll(filepath.Join(checkout, "scripts"), 0o700))
	must(t, os.MkdirAll(filepath.Join(checkout, "internal", "release"), 0o700))
	src, err := os.ReadFile("install.sh")
	must(t, err)
	must(t, os.WriteFile(filepath.Join(checkout, "scripts", "install.sh"), src, 0o700))
	must(t, os.WriteFile(filepath.Join(checkout, "internal", "release", "release.pub"), readTestdata(t, "test-only-release.pub"), 0o600))
	if in := installFromURL(t, filepath.Join(checkout, "scripts", "install.sh"), base, ""); in.err != nil || in.installed(t) == nil {
		t.Fatalf("a checkout with the test key: %v\n%s", in.err, in.out)
	}
	// this checkout's own key did not sign the test release
	if in := installFromURL(t, "install.sh", base, ""); in.err == nil || !strings.Contains(in.out, "is not the Graftdeck release key's signature") || in.installed(t) != nil {
		t.Fatalf("the repository's key accepted the test release: %v\n%s", in.err, in.out)
	}
	alone := filepath.Join(t.TempDir(), "install.sh")
	must(t, os.WriteFile(alone, src, 0o700))
	if in := installFromURL(t, alone, base, ""); in.err == nil || !strings.Contains(in.out, "has no release key") || in.installed(t) != nil {
		t.Fatalf("an install.sh without a key: %v\n%s", in.err, in.out)
	}
}

// Without ssh-keygen a download cannot be checked: the installer stops before downloading and names the package.
func TestInstallerNeedsSSHKeygenForADownload(t *testing.T) {
	needSSHKeygen(t)
	// every command on PATH but ssh-keygen
	farm := t.TempDir()
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if e.Name() == "ssh-keygen" {
				continue
			}
			if _, err := os.Lstat(filepath.Join(farm, e.Name())); err == nil {
				continue
			}
			_ = os.Symlink(filepath.Join(dir, e.Name()), filepath.Join(farm, e.Name()))
		}
	}
	in := installFromURL(t, stampedInstaller(t, string(readTestdata(t, "test-only-release.pub"))), serveFiles(t, fakeRelease(t)), farm)
	if in.err == nil || !strings.Contains(in.out, "checking the release's signature needs ssh-keygen: install openssh-client") || in.installed(t) != nil {
		t.Fatalf("got %v:\n%s", in.err, in.out)
	}
	if strings.Contains(in.out, "downloading") || strings.Contains(in.out, "checking http") {
		t.Fatalf("downloaded before finding ssh-keygen missing:\n%s", in.out)
	}
}

// release.sh signs SHA256SUMS with RELEASE_SIGNING_KEY, checks the signature against internal/release/release.pub and
// writes that key into the installers; the release's own install.sh then installs from it. A key other than
// release.pub's signs nothing.
func TestReleaseSignsSHA256SUMS(t *testing.T) {
	needSSHKeygen(t)
	dir := t.TempDir()
	tree := filepath.Join(dir, "repo")
	must(t, os.MkdirAll(filepath.Join(tree, "scripts"), 0o700))
	must(t, os.MkdirAll(filepath.Join(tree, "internal", "release"), 0o700))
	for _, f := range []string{"release.sh", "install.sh", "install.ps1", "build-libimobiledevice.sh", "install-android.sh"} {
		b, err := os.ReadFile(f)
		must(t, err)
		must(t, os.WriteFile(filepath.Join(tree, "scripts", f), b, 0o700))
	}
	keys := filepath.Join(dir, "keys")
	must(t, os.MkdirAll(keys, 0o700))
	for _, k := range []string{"release", "other"} {
		if out, err := exec.CommandContext(t.Context(), "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "test-"+k, "-f", filepath.Join(keys, k)).CombinedOutput(); err != nil {
			t.Fatalf("ssh-keygen: %v %s", err, out)
		}
	}
	pub, err := os.ReadFile(filepath.Join(keys, "release.pub"))
	must(t, err)
	must(t, os.WriteFile(filepath.Join(tree, "internal", "release", "release.pub"), pub, 0o600))
	fakes := filepath.Join(dir, "fakes")
	must(t, os.MkdirAll(fakes, 0o700))
	// go build -o OUT: a stand-in binary the installer can run
	must(t, os.WriteFile(filepath.Join(fakes, "go"), []byte("#!/bin/sh\nwhile [ $# -gt 0 ]; do [ \"$1\" = -o ] && { printf '#!/bin/sh\\nexit 0\\n' > \"$2\"; exit 0; }; shift; done; exit 1\n"), 0o700))
	build := func(out, key string) (string, error) {
		cmd := exec.CommandContext(t.Context(), "bash", filepath.Join(tree, "scripts", "release.sh"), "1.2.3", out)
		cmd.Env = append(os.Environ(), "PATH="+fakes+":"+os.Getenv("PATH"), "REPO=someone/graftdeck", "RELEASE_SIGNING_KEY="+key)
		b, err := cmd.CombinedOutput()
		return string(b), err
	}

	out := filepath.Join(dir, "dist")
	if b, err := build(out, filepath.Join(keys, "release")); err != nil {
		t.Fatalf("release.sh: %v\n%s", err, b)
	}
	sums, err := os.ReadFile(filepath.Join(out, "SHA256SUMS"))
	must(t, err)
	sig, err := os.ReadFile(filepath.Join(out, "SHA256SUMS.sig"))
	must(t, err)
	if err := release.VerifySums(string(pub), sums, sig); err != nil {
		t.Fatalf("the Go check refuses release.sh's signature: %v", err)
	}
	version, err := os.ReadFile(filepath.Join(out, "VERSION"))
	must(t, err)
	if !strings.Contains(string(sums), sum(string(version))+"  VERSION\n") {
		t.Fatalf("SHA256SUMS does not list VERSION:\n%s", sums)
	}
	key := strings.Join(strings.Fields(string(pub))[:2], " ")
	sh, err := os.ReadFile(filepath.Join(out, "install.sh"))
	must(t, err)
	psBytes, err := os.ReadFile(filepath.Join(out, "install.ps1"))
	must(t, err)
	// A checkout keeps install.ps1 with CRLF (.gitattributes) or LF (an editor or a patch rewrote it): either is fine.
	ps := strings.ReplaceAll(string(psBytes), "\r\n", "\n")
	if !strings.Contains(string(sh), "\nRELEASE_KEY=\""+key+"\"\n") || !strings.Contains(ps, "\n$releaseKey = '"+key+"'\n") {
		t.Fatal("the release key was not written into the installers")
	}
	if strings.Contains(ps, "\n$releaseKey = ''") || strings.Contains(string(sh), "\nRELEASE_KEY=\"\"\n") {
		t.Fatal("an installer still has an empty release key")
	}
	srv := httptest.NewServer(http.FileServer(http.Dir(out)))
	t.Cleanup(srv.Close)
	if in := installFromURL(t, filepath.Join(out, "install.sh"), srv.URL, ""); in.err != nil || string(in.installed(t)) != "#!/bin/sh\nexit 0\n" {
		t.Fatalf("the release's install.sh did not install its release: %v\n%s", in.err, in.out)
	}

	wrong := filepath.Join(dir, "wrong")
	if b, err := build(wrong, filepath.Join(keys, "other")); err == nil || !strings.Contains(b, "RELEASE_SIGNING_KEY is not the release key in internal/release/release.pub") {
		t.Fatalf("signed with another key: %v\n%s", err, b)
	}
	if _, err := os.Stat(filepath.Join(wrong, "SHA256SUMS.sig")); !os.IsNotExist(err) {
		t.Fatalf("a signature by another key was left in the release: %v", err)
	}
	unsigned := filepath.Join(dir, "unsigned")
	if b, err := build(unsigned, ""); err != nil {
		t.Fatalf("release.sh without a key: %v\n%s", err, b)
	}
	if _, err := os.Stat(filepath.Join(unsigned, "SHA256SUMS.sig")); !os.IsNotExist(err) {
		t.Fatalf("SHA256SUMS.sig without a signing key: %v", err)
	}
}

// install.ps1 checks what it downloads the way install.sh checks the binary: the same principal and namespace (the
// one internal/release signs in), its release key inside the block a resumed run replays, and each download's SHA-256
// compared before the file is staged. PowerShell does not run here, so these are checks of the script's text.
func TestWindowsInstallerChecksTheReleaseSignature(t *testing.T) {
	ps, err := os.ReadFile("install.ps1")
	must(t, err)
	sh, err := os.ReadFile("install.sh")
	must(t, err)
	rel, err := os.ReadFile("release.sh")
	must(t, err)
	script := strings.ReplaceAll(string(ps), "\r\n", "\n")
	signers := `graftdeck namespaces="release@graftdeck" `
	verify := "-I graftdeck -n " + release.Namespace + " -s"
	for name, text := range map[string]string{"install.sh": string(sh), "release.sh": string(rel), "install.ps1": strings.ReplaceAll(script, "`\"", `"`)} {
		if !strings.Contains(text, signers) || !strings.Contains(text, verify) {
			t.Errorf("%s does not check signatures as %q with %q", name, signers, verify)
		}
	}
	block := strings.Index(script, "\n& {\nparam([hashtable]$settings, [switch]$Resuming)\n")
	key := strings.Index(script, "\n$releaseKey = ''\n")
	if block < 0 || key < block {
		t.Fatal("install.ps1's empty $releaseKey line is missing or outside the script block a resumed run replays")
	}
	stage := regexp.MustCompile(`(?s)\nfunction StageScript\(.*?\n}\n`).FindString(script)
	order := []string{"$expected = (Release-Sums)[$name]", "Downloading $address", "'sha256sum', '--', $source", "if ($got -ne $expected) { throw", "tr -d"}
	last := -1
	for _, s := range order {
		i := strings.Index(stage, s)
		if i < 0 || i < last {
			t.Fatalf("StageScript does not check a download before staging it (%q out of order):\n%s", s, stage)
		}
		last = i
	}
	// SHA256SUMS reaches ssh-keygen.exe as a file handle, never through a text writer that could add a byte-order mark
	if strings.Contains(script, "$process.StandardInput") || !strings.Contains(script, `RedirectStandardInput = "$dir\SHA256SUMS"`) {
		t.Error("install.ps1 does not hand SHA256SUMS to ssh-keygen.exe as its stdin file")
	}
	for _, want := range []string{`$env:SystemRoot\System32\OpenSSH`, `$env:SystemRoot\Sysnative\OpenSSH`, "$null = $process.Handle",
		"Could not download $release/SHA256SUMS.sig", "v0.9.0-rc.7", "if (-not $From) { $want += 'openssh-client' }"} {
		if !strings.Contains(script, want) {
			t.Errorf("install.ps1 lacks %s", want)
		}
	}
}
