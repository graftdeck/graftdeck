package main

import (
	"archive/tar"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/release"
)

// ---------- update ----------

// updateURLOK: releases come over https, from this machine over http (a local mirror), or from a folder on this machine
// (file://). Whatever the address, a release is installed only when its SHA256SUMS carries the release key's signature
// (fetchRelease); https still keeps what is fetched private and the address honest.
func updateURLOK(base string) error {
	u, err := url.Parse(base)
	if err == nil && u.Scheme == "file" {
		if (u.Host == "" || u.Host == "localhost") && path.IsAbs(u.Path) && u.RawQuery == "" && u.Fragment == "" {
			return nil
		}
		return fmt.Errorf("update address %q: a folder on this machine is file:///ABSOLUTE/PATH", base)
	}
	if err != nil || u.Host == "" {
		return fmt.Errorf("update address %q is not a URL", base)
	}
	if u.Scheme == "https" {
		return nil
	}
	if ip := net.ParseIP(u.Hostname()); u.Scheme == "http" && (u.Hostname() == "localhost" || ip != nil && ip.IsLoopback()) {
		return nil
	}
	return fmt.Errorf("update address %q: updates are fetched over https only (or from this machine)", base)
}

// Semantic Versioning's build metadata (+…) is accepted and, as the specification says, left out of the order: a build
// stamped 0.9.0-rc.4-dev+4f36185 could not update at all, not even with --force (Windows test PC, 13 Dec 2026).
var releaseVersion = regexp.MustCompile(`^v?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-([0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*))?(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$`)

func numericVersionPart(s string) bool { return strings.Trim(s, "0123456789") == "" }

func compareVersionNumber(a, b string) int {
	if n := cmp.Compare(len(a), len(b)); n != 0 {
		return n
	}
	return strings.Compare(a, b)
}

func parseReleaseVersion(v string) ([]string, []string, error) {
	parts := releaseVersion.FindStringSubmatch(v)
	if parts == nil {
		return nil, nil, fmt.Errorf("invalid release version %q: expected vMAJOR.MINOR.PATCH with an optional pre-release", v)
	}
	var pre []string
	if parts[4] != "" {
		pre = strings.Split(parts[4], ".")
		for _, p := range pre {
			if len(p) > 1 && p[0] == '0' && numericVersionPart(p) {
				return nil, nil, fmt.Errorf("invalid release version %q: leading zero in pre-release number", v)
			}
		}
	}
	return parts[1:4], pre, nil
}

func compareReleaseVersions(a, b string) (int, error) {
	an, ap, err := parseReleaseVersion(a)
	if err != nil {
		return 0, err
	}
	bn, bp, err := parseReleaseVersion(b)
	if err != nil {
		return 0, err
	}
	for i := range an {
		if n := compareVersionNumber(an[i], bn[i]); n != 0 {
			return n, nil
		}
	}
	if len(ap) == 0 || len(bp) == 0 {
		return cmp.Compare(len(bp), len(ap)), nil // a final release follows every pre-release
	}
	for i := 0; i < min(len(ap), len(bp)); i++ {
		x, y := ap[i], bp[i]
		xn, yn := numericVersionPart(x), numericVersionPart(y)
		var n int
		switch {
		case xn && yn:
			n = compareVersionNumber(x, y)
		case xn:
			n = -1
		case yn:
			n = 1
		default:
			n = strings.Compare(x, y)
		}
		if n != 0 {
			return n, nil
		}
	}
	return cmp.Compare(len(ap), len(bp)), nil
}

// cmdUpdate replaces this binary with the release at update.url (or --url): BASE/VERSION names the newest version,
// BASE/graftdeck-<os>-<arch> is the binary, BASE/SHA256SUMS lists the checksums of both and BASE/SHA256SUMS.sig is its
// signature with the release key (scripts/release.sh writes exactly these; fetchRelease checks them). The previous
// binary is kept next to it (.prev) for --rollback.
func cmdUpdate(cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	base := fs.String("url", cfg.Update.URL, "where releases are (BASE/VERSION, BASE/SHA256SUMS[.sig], BASE/graftdeck-<os>-<arch>), https or file:///FOLDER")
	check := fs.Bool("check", false, "only say whether a newer version exists")
	rollback := fs.Bool("rollback", false, "go back to the previous binary")
	force := fs.Bool("force", false, "install even when the available version is older or the same")
	if err := fs.Parse(args); err != nil {
		return err
	}
	exe, err := updateExecutable()
	if err != nil {
		return err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return err
	}
	if *rollback {
		prev := exe + ".prev"
		if _, err := os.Stat(prev); err != nil {
			return errors.New("no previous binary to go back to")
		}
		tmp := exe + ".swap"
		if err := os.Rename(exe, tmp); err != nil {
			return err
		}
		if err := os.Rename(prev, exe); err != nil {
			_ = os.Rename(tmp, exe)
			return err
		}
		if err := os.Rename(tmp, prev); err != nil {
			return err
		}
		fmt.Println("rolled back; restart Graftdeck to use it (" + restartHint() + ")")
		return nil
	}
	if *base == "" {
		return errors.New("no update address: set update.url in the configuration or pass --url BASE")
	}
	if err := updateURLOK(*base); err != nil {
		return err
	}
	newest, err := updateGet(*base+"/VERSION", 1<<10)
	if err != nil {
		return err
	}
	v := strings.TrimSpace(string(newest))
	if _, _, err := parseReleaseVersion(v); err != nil {
		return err
	}
	order, err := compareReleaseVersions(v, version)
	if err != nil && !*force {
		return fmt.Errorf("%w; --force installs the release anyway", err)
	}
	if order <= 0 && (!*force || *check) {
		fmt.Printf("no newer release (installed: %s, available: %s)\n", version, v)
		return nil
	}
	fmt.Printf("this: %s, newest: %s\n", version, v)
	if *check {
		return nil
	}
	bin, checked, err := fetchRelease(*base, fmt.Sprintf("graftdeck-%s-%s", runtime.GOOS, runtime.GOARCH), newest)
	if err != nil {
		return err
	}
	next := exe + ".new"
	if err := os.WriteFile(next, bin, 0o755); err != nil {
		return err
	}
	if err := os.Rename(exe, exe+".prev"); err != nil {
		_ = os.Remove(next)
		return err
	}
	if err := os.Rename(next, exe); err != nil {
		_ = os.Rename(exe+".prev", exe)
		return err
	}
	fmt.Printf("installed %s (%s); the previous one is %s.prev (graftdeck update --rollback)\nrestart Graftdeck: %s\n", v, checked, exe, restartHint())
	return nil
}

// releaseKey is the key a release's SHA256SUMS must be signed with: the embedded internal/release/release.pub (the
// tests put a test key here).
var releaseKey = release.PublicKey

// updateExecutable names the binary `graftdeck update` replaces (the tests point it at a copy).
var updateExecutable = os.Executable

var errNotFound = errors.New("404 Not Found")

// fetchRelease downloads base's SHA256SUMS, SHA256SUMS.sig and the binary called name, and returns the binary only when
// the signature is the release key's (internal/release) and SHA256SUMS lists the binary's SHA-256 and that of
// versionFile, the VERSION file the caller read. VERSION is checked because the caller decides from it whether the
// release is newer: unchecked, a mirror could offer an old signed release as a newer one (an unsigned local folder,
// such as one holding a release from before signing, whose SHA256SUMS has no VERSION, is checked only if it lists
// it). It also says what it checked.
func fetchRelease(base, name string, versionFile []byte) ([]byte, string, error) {
	sums, err := updateGet(base+"/SHA256SUMS", 64<<10)
	if err != nil {
		return nil, "", err
	}
	checked := "signature and checksum verified"
	sig, err := updateGet(base+"/SHA256SUMS.sig", 16<<10)
	switch {
	case errors.Is(err, errNotFound) && strings.HasPrefix(base, "file:"):
		// The one way to install an unsigned release, chosen over a flag such as --insecure-skip-signature: a flag
		// would also skip the check for a download, which is where a forged release comes from (a compromised mirror
		// or a network path), and a flag is easy to talk someone into. A folder on this machine holds files its
		// owner put there (their own scripts/release.sh build, or an unsigned release they chose to trust): installing
		// from it is what copying the binary into place by hand would do. A signature that is there is still checked.
		fmt.Printf("warning: %s has no SHA256SUMS.sig; installing from this machine's folder, checked against its SHA256SUMS only\n", base)
		checked = "unsigned local folder, checksum verified"
		if _, err := release.Sum(sums, "VERSION"); err != nil {
			versionFile = nil
		}
	case errors.Is(err, errNotFound):
		return nil, "", fmt.Errorf("%s has no SHA256SUMS.sig, so it cannot be proven to be a Graftdeck release: nothing installed. "+
			"Releases v0.9.0-rc.1 to v0.9.0-rc.7 were published before releases were signed; update to a signed release with "+
			"--url https://github.com/graftdeck/graftdeck/releases/download/vX.Y.Z (a release that lists SHA256SUMS.sig). "+
			"To install files you have checked yourself, put them in a folder and pass --url file:///PATH/TO/FOLDER", base)
	case err != nil:
		return nil, "", err
	default:
		if err := release.VerifySums(releaseKey, sums, sig); err != nil {
			return nil, "", fmt.Errorf("%s: %w; nothing installed", base, err)
		}
	}
	if versionFile != nil {
		if err := matchesSum(sums, "VERSION", versionFile); err != nil {
			return nil, "", err
		}
	}
	if _, err := release.Sum(sums, name); err != nil {
		return nil, "", err
	}
	bin, err := updateGet(base+"/"+name, 512<<20)
	if err != nil {
		return nil, "", err
	}
	if err := matchesSum(sums, name, bin); err != nil {
		return nil, "", err
	}
	return bin, checked, nil
}

func matchesSum(sums []byte, name string, b []byte) error {
	want, err := release.Sum(sums, name)
	if err != nil {
		return err
	}
	if got := sha256.Sum256(b); hex.EncodeToString(got[:]) != want {
		return fmt.Errorf("%s does not match its checksum in SHA256SUMS: not installed", name)
	}
	return nil
}

func updateGet(addr string, max int64) ([]byte, error) {
	if u, err := url.Parse(addr); err == nil && u.Scheme == "file" {
		f, err := os.Open(filepath.FromSlash(u.Path))
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%s: %w", addr, errNotFound)
		}
		if err != nil {
			return nil, err
		}
		defer f.Close()
		return readAtMost(addr, f, max)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, addr, nil)
	if err != nil {
		return nil, err
	}
	client := http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if req.URL.Scheme != "https" && req.URL.Scheme != "http" {
			return fmt.Errorf("redirected to %s", req.URL.Redacted())
		}
		return updateURLOK(req.URL.String())
	}}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("%s: %w", addr, errNotFound)
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("%s: %s", addr, resp.Status)
	}
	return readAtMost(addr, resp.Body, max)
}

func readAtMost(addr string, r io.Reader, max int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, max+1))
	if int64(len(b)) > max {
		return nil, fmt.Errorf("%s is larger than expected", addr)
	}
	return b, err
}

func restartHint() string {
	if runtime.GOOS == "darwin" {
		return "launchctl kickstart -k gui/$(id -u)/dev.graftdeck.serve, or stop and start graftdeck serve"
	}
	return "systemctl --user restart graftdeck, or stop and start graftdeck serve"
}

// ---------- backup and restore ----------

// backupSkip are the parts of the home a backup leaves out: big and downloadable again (Xcode files, uploads,
// checkouts, prepared caches). --small also leaves out session media.
var backupSkip = []string{"xcodes", "uploads", "checkouts", "cache"}

func cmdBackup(cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	small := fs.Bool("small", false, "leave out session screenshots and recordings")
	if err := fs.Parse(args); err != nil {
		return err
	}
	out := fs.Arg(0)
	if out == "" {
		out = fmt.Sprintf("graftdeck-backup-%s.tar.gz", time.Now().Format("20060102-150405"))
	}
	home, err := filepath.Abs(cfg.Paths.Home)
	if err != nil {
		return err
	}
	skip := append([]string(nil), backupSkip...)
	for _, p := range []string{cfg.Paths.Xcodes, cfg.Paths.Uploads, cfg.Paths.Checkouts, cfg.Paths.Cache} {
		if rel, ok := backupRelative(home, p); ok {
			skip = append(skip, rel)
		}
	}
	f, err := os.OpenFile(out, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	n, err := writeBackup(f, home, *small, skip...)
	if err = errors.Join(err, f.Close()); err != nil {
		_ = os.Remove(out)
		return err
	}
	fmt.Printf("%s: %d files from %s%s. Keep it private: it can hold the setup key and token hashes.\n",
		out, n, home, map[bool]string{true: " (without session media)", false: ""}[*small])
	for _, item := range []struct{ name, path string }{
		{"configuration", config.Path(configFlag)}, {"sessions", cfg.Paths.Sessions},
		{"setup key", cfg.Panel.TokenFile}, {"logs", cfg.Paths.Logs},
	} {
		rel, inside := backupRelative(home, item.path)
		if !inside || backupSkipped(rel, skip) || strings.HasSuffix(rel, ".lock") {
			fmt.Printf("Omitted %s at %q: outside the paths included in the archive. Back it up separately.\n", item.name, item.path)
		} else if resolvedHome, err := filepath.EvalSymlinks(home); err == nil {
			p := filepath.Join(resolvedHome, rel)
			if resolved, err := filepath.EvalSymlinks(p); err == nil && p != resolved {
				fmt.Printf("Omitted %s at %q: the archive skips symbolic links. Back it up separately.\n", item.name, item.path)
			}
		}
	}
	return nil
}

func backupRelative(home, p string) (string, bool) {
	abs, err := filepath.Abs(p)
	if err != nil || p == "" {
		return "", false
	}
	rel, err := filepath.Rel(home, abs)
	return filepath.ToSlash(rel), err == nil && rel != "." && filepath.IsLocal(rel)
}

func backupSkipped(rel string, skip []string) bool {
	for _, p := range skip {
		if rel == p || strings.HasPrefix(rel, p+"/") {
			return true
		}
	}
	return false
}

func writeBackup(w io.Writer, home string, small bool, skip ...string) (int, error) {
	home, err := filepath.EvalSymlinks(home)
	if err != nil {
		return 0, err
	}
	if len(skip) == 0 {
		skip = backupSkip
	}
	var dest os.FileInfo
	if f, ok := w.(*os.File); ok {
		dest, err = f.Stat()
		if err != nil {
			return 0, err
		}
	}
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	n := 0
	err = filepath.Walk(home, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(home, p)
		if rel == "." {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if backupSkipped(rel, skip) {
			if fi.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if small && fi.IsDir() && (fi.Name() == "recordings" || fi.Name() == "screenshots") {
			return filepath.SkipDir
		}
		if !fi.Mode().IsRegular() && !fi.IsDir() || strings.HasSuffix(p, ".lock") || dest != nil && os.SameFile(fi, dest) {
			return nil
		}
		if err := writeBackupEntry(tw, p, rel, fi); err != nil {
			return err
		}
		if fi.Mode().IsRegular() {
			n++
		}
		return nil
	})
	if err != nil {
		return n, err
	}
	if err := tw.Close(); err != nil {
		return n, err
	}
	return n, gz.Close()
}

func writeBackupEntry(tw *tar.Writer, path, name string, fi os.FileInfo) error {
	h, err := tar.FileInfoHeader(fi, "")
	if err != nil {
		return err
	}
	h.Name = name
	if fi.IsDir() {
		h.Name += "/"
		return tw.WriteHeader(h)
	}
	in, err := os.Open(path)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := tw.WriteHeader(h); err != nil {
		return err
	}
	if _, err := io.CopyN(tw, in, h.Size); err != nil {
		return fmt.Errorf("copy %s at its archived size: %w", path, err)
	}
	return nil
}

// cmdRestore unpacks a backup into the home. Graftdeck must be stopped (the panel's address must not answer), and an
// existing home is only overwritten with --force.
func cmdRestore(cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	force := fs.Bool("force", false, "overwrite an existing installation's files")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.Arg(0) == "" {
		return errors.New("usage: graftdeck restore [--force] BACKUP.tar.gz")
	}
	if c, err := net.DialTimeout("tcp", cfg.Panel.Listen, time.Second); err == nil {
		c.Close()
		return fmt.Errorf("Graftdeck is running (%s answers): stop it first", cfg.Panel.Listen)
	}
	if _, err := os.Stat(filepath.Join(cfg.Paths.Home, "identity.json")); err == nil && !*force {
		return fmt.Errorf("%s already has an installation: pass --force to overwrite its files", cfg.Paths.Home)
	}
	f, err := os.Open(fs.Arg(0))
	if err != nil {
		return err
	}
	defer f.Close()
	n, err := readBackup(f, cfg.Paths.Home, *force)
	if err != nil {
		return err
	}
	fmt.Printf("restored %d files into %s; start Graftdeck\n", n, cfg.Paths.Home)
	return nil
}

func readBackup(r io.Reader, home string, force bool) (int, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return 0, fmt.Errorf("not a backup: %w", err)
	}
	defer gz.Close()
	if err := os.MkdirAll(home, 0700); err != nil {
		return 0, err
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return 0, err
	}
	defer root.Close()
	tr := tar.NewReader(gz)
	flags := os.O_CREATE | os.O_WRONLY | os.O_EXCL
	if force {
		flags = os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	}
	n := 0
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return n, nil
		}
		if err != nil {
			return n, err
		}
		p := filepath.FromSlash(h.Name)
		if !filepath.IsLocal(p) {
			return n, fmt.Errorf("unsafe path %q in the backup", h.Name)
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(p, 0o700); err != nil {
				return n, err
			}
		case tar.TypeReg:
			if err := root.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				return n, err
			}
			out, err := root.OpenFile(p, flags, os.FileMode(h.Mode)&0o700|0o600)
			if errors.Is(err, os.ErrExist) && !force {
				return n, fmt.Errorf("%s already exists: pass --force to overwrite it", p)
			}
			if err != nil {
				return n, err
			}
			_, err = io.Copy(out, tr)
			err = errors.Join(err, out.Close())
			if err != nil {
				return n, err
			}
			n++
		}
	}
}
