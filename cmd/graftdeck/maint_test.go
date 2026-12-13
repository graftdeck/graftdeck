package main

import (
	"archive/tar"
	"bytes"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/graftdeck/graftdeck/internal/config"
)

func TestBackupRoundTripLeavesOutDownloads(t *testing.T) {
	home := t.TempDir()
	write := func(p, s string) {
		os.MkdirAll(filepath.Dir(filepath.Join(home, p)), 0o700)
		os.WriteFile(filepath.Join(home, p), []byte(s), 0o600)
	}
	write("identity.json", `{"version":1}`)
	write("panel.token", "secret-setup-key")
	write("graftdeck.json", "{}")
	write("sessions/s1/session.json", "{}")
	write("sessions/s1/recordings/r.mp4", "video")
	write("xcodes/Xcode_27.2.xip", "big")
	write("uploads/o1/up_1/file", "big")
	write("identity.json.lock", "")
	var buf bytes.Buffer
	n, err := writeBackup(&buf, home, true)
	if err != nil || n != 4 {
		t.Fatalf("backup: %d files, %v", n, err)
	}
	dst := t.TempDir()
	m, err := readBackup(bytes.NewReader(buf.Bytes()), dst, false)
	if err != nil || m != 4 {
		t.Fatalf("restore: %d %v", m, err)
	}
	for p, want := range map[string]bool{"identity.json": true, "panel.token": true, "sessions/s1/session.json": true,
		"sessions/s1/recordings/r.mp4": false, "xcodes/Xcode_27.2.xip": false, "uploads/o1/up_1/file": false} {
		_, err := os.Stat(filepath.Join(dst, p))
		if (err == nil) != want {
			t.Errorf("%s restored=%v, want %v", p, err == nil, want)
		}
	}
	if fi, _ := os.Stat(filepath.Join(dst, "panel.token")); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
	if _, err := readBackup(strings.NewReader("not a backup"), dst, false); err == nil {
		t.Fatal("garbage restored")
	}
}

func TestBackupReportsOmittedConfiguredPaths(t *testing.T) {
	home, external := t.TempDir(), t.TempDir()
	old := configFlag
	configFlag = filepath.Join(external, "config.json")
	t.Cleanup(func() { configFlag = old })
	cfg := config.Config{}
	cfg.Paths.Home = home
	cfg.Paths.Sessions = filepath.Join(external, "sessions")
	cfg.Paths.Logs = filepath.Join(external, "logs")
	cfg.Paths.Uploads = filepath.Join(home, "large", "apps")
	cfg.Panel.TokenFile = filepath.Join(external, "setup")
	for _, p := range []string{configFlag, cfg.Panel.TokenFile, filepath.Join(cfg.Paths.Sessions, "one.json"),
		filepath.Join(cfg.Paths.Logs, "graftdeck.log"), filepath.Join(cfg.Paths.Uploads, "big.zip"), filepath.Join(home, "identity.json")} {
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("data"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(home, "backup.tar.gz")
	summary := commandOutput(t, cfg, cmdBackup, out)
	for name, p := range map[string]string{"configuration": configFlag, "setup key": cfg.Panel.TokenFile, "sessions": cfg.Paths.Sessions, "logs": cfg.Paths.Logs} {
		if !strings.Contains(summary, "Omitted "+name+` at "`+p+`"`) {
			t.Errorf("omission of %s (%s) missing from %s", name, p, summary)
		}
	}
	archive, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	if n, err := readBackup(archive, t.TempDir(), false); n != 1 || err != nil {
		t.Fatalf("want only the account database, got %d files: %v", n, err)
	}
}

func TestBackupCopiesTheSizeFromItsHeader(t *testing.T) {
	p := filepath.Join(t.TempDir(), "growing.log")
	if err := os.WriteFile(p, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("before and after"), 0600); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := writeBackupEntry(tw, p, info.Name(), info); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	r := tar.NewReader(&buf)
	if _, err := r.Next(); err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(r); err != nil || string(got) != "before" {
		t.Fatalf("archived %q, %v", got, err)
	}
}

func TestRestoreRequiresForceBeforeOverwritingAFile(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	const name = "panel.token"
	for dir, data := range map[string]string{src: "backup", dst: "current"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var archive bytes.Buffer
	if _, err := writeBackup(&archive, src, false); err != nil {
		t.Fatal(err)
	}
	if _, err := readBackup(bytes.NewReader(archive.Bytes()), dst, false); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("restore without force: %v", err)
	}
	p := filepath.Join(dst, name)
	if b, err := os.ReadFile(p); err != nil || string(b) != "current" {
		t.Fatalf("existing file changed: %q, %v", b, err)
	}
	if _, err := readBackup(bytes.NewReader(archive.Bytes()), dst, true); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != "backup" {
		t.Fatalf("restored file: %q, %v", b, err)
	}
}

func TestUpdateOnlyDownloadsNewerReleasesUnlessForced(t *testing.T) {
	oldTransport, oldVersion := http.DefaultTransport, version
	t.Cleanup(func() { http.DefaultTransport, version = oldTransport, oldVersion })
	for _, tc := range []struct {
		local, remote, flag string
		download, invalid   bool
	}{
		{local: "v1.10.0", remote: "v1.9.99"},
		{local: "1.10.0", remote: "v1.10.0"},
		{local: "v1.9.99", remote: "v1.10.0", download: true},
		{local: "v1.2.3", remote: "v1.2.3-rc.10"},
		{local: "v1.2.3-rc.2", remote: "v1.2.3-rc.10", download: true},
		{local: "v1.2.3-rc.10", remote: "v1.2.3", download: true},
		{local: "v1.2.3-alpha", remote: "v1.2.3-alpha.1", download: true},
		{local: "v1.2.3-1", remote: "v1.2.3-alpha", download: true},
		{local: "v1.2.3", remote: "v1.1.0", flag: "--force", download: true},
		{local: "v1.2.3", remote: "v1.2.3", flag: "--force", download: true},
		{local: "v1.2.3", remote: "v2.0.0", flag: "--check"},
		{local: "v1.2.3", remote: "latest", invalid: true},
		{local: "0.9.0-rc.4-dev+4f36185", remote: "0.9.0-rc.4"},
		{local: "0.9.0-rc.3+4f36185", remote: "0.9.0-rc.4", download: true},
		{local: "v1.2.3+build.1", remote: "v1.2.3+build.2"},
		{local: "a local build", remote: "v1.2.3", invalid: true},
		{local: "a local build", remote: "v1.2.3", flag: "--force", download: true},
		{local: "v1.2.3", remote: "v1.2.4+", invalid: true},
		{local: "v1.2.3", remote: "v1.2.3-rc.01", invalid: true},
	} {
		t.Run(tc.local+" to "+tc.remote+" "+tc.flag, func(t *testing.T) {
			version = tc.local
			downloaded := false
			http.DefaultTransport = updateTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/VERSION" {
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(tc.remote + "\n"))}, nil
				}
				downloaded = strings.HasSuffix(r.URL.Path, ".sha256")
				return &http.Response{StatusCode: 404, Status: "404 Not Found", Body: io.NopCloser(strings.NewReader(""))}, nil
			})
			args := []string{"--url", "https://updates.example.test"}
			if tc.flag != "" {
				args = append(args, tc.flag)
			}
			err := cmdUpdate(config.Config{}, args)
			switch {
			case tc.invalid:
				if err == nil || !strings.Contains(err.Error(), "invalid release version") {
					t.Errorf("invalid release accepted: %v", err)
				}
			case tc.download:
				if err == nil || !strings.Contains(err.Error(), "404 Not Found") {
					t.Errorf("update did not stop at the missing checksum: %v", err)
				}
			default:
				if err != nil {
					t.Errorf("update: %v", err)
				}
			}
			if downloaded != tc.download {
				t.Errorf("requested checksum = %v, want %v", downloaded, tc.download)
			}
		})
	}
}
