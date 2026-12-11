package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"graftdeck/internal/config"
)

// ---------- update ----------

// updateURLOK: releases come over https, or from this machine itself. The checksum is fetched from the same address
// as the binary, so over plain http whoever is on the path could replace both.
func updateURLOK(base string) error {
	u, err := url.Parse(base)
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

// cmdUpdate replaces this binary with the release at update.url (or --url): BASE/VERSION names the newest version,
// BASE/graftdeck-<os>-<arch> is the binary and BASE/graftdeck-<os>-<arch>.sha256 its checksum (scripts/release.sh
// writes exactly these). The previous binary is kept next to it (.prev) for --rollback.
func cmdUpdate(cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	base := fs.String("url", cfg.Update.URL, "where releases are (BASE/VERSION, BASE/graftdeck-<os>-<arch>[.sha256])")
	check := fs.Bool("check", false, "only say whether a newer version exists")
	rollback := fs.Bool("rollback", false, "go back to the previous binary")
	force := fs.Bool("force", false, "install even when the version is the same")
	if err := fs.Parse(args); err != nil {
		return err
	}
	exe, err := os.Executable()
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
	if v == version && !*force {
		fmt.Printf("up to date (%s)\n", version)
		return nil
	}
	fmt.Printf("this: %s, newest: %s\n", version, v)
	if *check {
		return nil
	}
	name := fmt.Sprintf("graftdeck-%s-%s", runtime.GOOS, runtime.GOARCH)
	sum, err := updateGet(*base+"/"+name+".sha256", 1<<10)
	if err != nil {
		return err
	}
	want := strings.Fields(string(sum))
	if len(want) == 0 || len(want[0]) != 64 {
		return errors.New(name + ".sha256 is not a SHA-256")
	}
	bin, err := updateGet(*base+"/"+name, 512<<20)
	if err != nil {
		return err
	}
	got := sha256.Sum256(bin)
	if hex.EncodeToString(got[:]) != strings.ToLower(want[0]) {
		return fmt.Errorf("%s does not match its checksum: not installed", name)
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
	fmt.Printf("installed %s (checksum verified); the previous one is %s.prev (graftdeck update --rollback)\nrestart Graftdeck: %s\n", v, exe, restartHint())
	return nil
}

func updateGet(url string, max int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	client := http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return updateURLOK(req.URL.String())
	}}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("%s: %s", url, resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if int64(len(b)) > max {
		return nil, fmt.Errorf("%s is larger than expected", url)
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
	f, err := os.OpenFile(out, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	n, err := writeBackup(f, cfg.Paths.Home, *small)
	if err != nil {
		_ = os.Remove(out)
		return err
	}
	fmt.Printf("%s: %d files (accounts, configuration, setup key, sessions%s, audit and logs). Keep it private: it holds the setup key and every token's hash.\n",
		out, n, map[bool]string{true: " without media", false: ""}[*small])
	return nil
}

func writeBackup(w io.Writer, home string, small bool) (int, error) {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	n := 0
	err := filepath.Walk(home, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(home, p)
		if rel == "." {
			return nil
		}
		top := strings.Split(filepath.ToSlash(rel), "/")[0]
		for _, s := range backupSkip {
			if top == s {
				if fi.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
		}
		if small && fi.IsDir() && (fi.Name() == "recordings" || fi.Name() == "screenshots") {
			return filepath.SkipDir
		}
		if !fi.Mode().IsRegular() && !fi.IsDir() || strings.HasSuffix(p, ".lock") {
			return nil
		}
		h, err := tar.FileInfoHeader(fi, "")
		if err != nil {
			return err
		}
		h.Name = filepath.ToSlash(rel)
		if fi.IsDir() {
			h.Name += "/"
		}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if fi.IsDir() {
			return nil
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		n++
		_, err = io.Copy(tw, in)
		return err
	})
	if err != nil {
		return n, err
	}
	if err := tw.Close(); err != nil {
		return n, err
	}
	return n, gz.Close()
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
	n, err := readBackup(f, cfg.Paths.Home)
	if err != nil {
		return err
	}
	fmt.Printf("restored %d files into %s; start Graftdeck\n", n, cfg.Paths.Home)
	return nil
}

func readBackup(r io.Reader, home string) (int, error) {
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
			out, err := root.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(h.Mode)&0o700|0o600)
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
