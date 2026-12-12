package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestUpdateCheckReportsAvailabilityWithoutDownloading(t *testing.T) {
	cfg := cliTestConfig(t)
	cfg.Update.URL = "https://releases.example.test"
	oldTransport, oldVersion := http.DefaultTransport, version
	t.Cleanup(func() { http.DefaultTransport, version = oldTransport, oldVersion })
	version = "v1.2.3"
	for _, tc := range []struct {
		name, remote, want string
	}{
		{"newer", "v1.3.0", "this: v1.2.3, newest: v1.3.0\n"},
		{"older", "v1.2.2", "no newer release (installed: v1.2.3, available: v1.2.2)\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests []string
			http.DefaultTransport = updateTransport(func(r *http.Request) (*http.Response, error) {
				requests = append(requests, r.Method+" "+r.URL.String())
				if r.URL.Path != "/VERSION" {
					return nil, fmt.Errorf("unexpected download: %s", r.URL)
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(tc.remote + "\n"))}, nil
			})
			out := commandOutput(t, cfg, cmdUpdate, "--check", "--force")
			if out != tc.want || !slices.Equal(requests, []string{"GET " + cfg.Update.URL + "/VERSION"}) {
				t.Fatalf("update --check: stdout=%q requests=%v", out, requests)
			}
		})
	}
}

func TestUpdateRollbackSwapsTheExecutableAndPreviousRelease(t *testing.T) {
	copyPath, existing := copyCLIExecutable(t)
	previous := copyPath + ".prev"
	writeCLIFixture(t, previous, "previous release", 0700)
	out, diagnostics, status := runCLI(t, copyPath, filepath.Dir(copyPath), "", nil, "update", "--rollback")
	restart := "systemctl --user restart graftdeck"
	if runtime.GOOS == "darwin" {
		restart = "launchctl kickstart"
	}
	if status != 0 || !strings.Contains(out, "rolled back; restart Graftdeck") || !strings.Contains(out, restart) {
		t.Fatalf("rollback: status=%d stdout=%q diagnostics=%q", status, out, diagnostics)
	}
	assertCLIFile(t, copyPath, "previous release")
	if got, err := os.ReadFile(previous); err != nil || !bytes.Equal(got, existing) {
		t.Fatalf("rollback did not preserve the original executable in .prev: %v", err)
	}
	if _, err := os.Stat(copyPath + ".swap"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rollback left a swap file: %v", err)
	}
}

func TestUpdateRollbackRequiresPreviousRelease(t *testing.T) {
	path, binary := copyCLIExecutable(t)
	out, diagnostics, status := runCLI(t, path, filepath.Dir(path), "", nil, "update", "--rollback")
	if status != 1 || out != "" || !strings.Contains(diagnostics, "no previous binary to go back to") {
		t.Fatalf("rollback: status=%d stdout=%q diagnostics=%q", status, out, diagnostics)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, binary) {
		t.Fatalf("failed rollback changed the current binary: %v", err)
	}
}

// Rollback must only rename the child executable in the temporary directory.
func copyCLIExecutable(t *testing.T) (string, []byte) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "graftdeck")
	if err := os.WriteFile(path, binary, 0700); err != nil {
		t.Fatal(err)
	}
	return path, binary
}

func TestBackupSmallAndRestoreRoundTrip(t *testing.T) {
	src, dst := cliTestConfig(t), cliTestConfig(t)
	const record = `{"id":"one","state":"closed"}`
	writeCLIFixture(t, filepath.Join(src.Paths.Sessions, "one", "session.json"), record, 0600)
	writeCLIFixture(t, filepath.Join(src.Paths.Sessions, "one", "screenshots", "screen.png"), "screen", 0600)
	writeCLIFixture(t, filepath.Join(src.Paths.Home, "identity.json"), "archived accounts", 0600)
	archive := filepath.Join(src.Paths.Home, "archive.tar.gz")
	out := commandOutput(t, src, cmdBackup, "--small", archive)
	if !strings.Contains(out, "2 files from") || !strings.Contains(out, "without session media") {
		t.Fatalf("backup summary = %q", out)
	}
	info, err := os.Stat(archive)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("backup permissions = %v, want 0600", info.Mode().Perm())
	}

	// An invalid port fails during address parsing, without a network connection.
	dst.Panel.Listen = "127.0.0.1:-1"
	out = commandOutput(t, dst, cmdRestore, archive)
	if !strings.Contains(out, "restored 2 files into "+dst.Paths.Home) {
		t.Fatalf("restore summary = %q", out)
	}
	assertCLIFile(t, filepath.Join(dst.Paths.Sessions, "one", "session.json"), record)
	assertCLIFile(t, filepath.Join(dst.Paths.Home, "identity.json"), "archived accounts")
	for _, p := range []string{
		filepath.Join(dst.Paths.Sessions, "one", "screenshots", "screen.png"),
		filepath.Join(dst.Paths.Home, filepath.Base(archive)),
	} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s was included in the backup: %v", p, err)
		}
	}
}

func TestBackupRefusesToOverwriteAnArchive(t *testing.T) {
	cfg := cliTestConfig(t)
	archive := filepath.Join(cfg.Paths.Home, "archive.tar.gz")
	writeCLIFixture(t, archive, "existing archive", 0600)
	if err := cmdBackup(cfg, []string{archive}); !errors.Is(err, os.ErrExist) {
		t.Fatalf("backup over existing archive = %v, want file exists", err)
	}
	assertCLIFile(t, archive, "existing archive")
}

func TestRestoreRequiresForceToReplaceAnInstallation(t *testing.T) {
	src, dst := cliTestConfig(t), cliTestConfig(t)
	writeCLIFixture(t, filepath.Join(src.Paths.Home, "identity.json"), "archived accounts", 0600)
	archive := filepath.Join(t.TempDir(), "archive.tar.gz")
	commandOutput(t, src, cmdBackup, archive)
	current := filepath.Join(dst.Paths.Home, "identity.json")
	writeCLIFixture(t, current, "current accounts", 0600)
	dst.Panel.Listen = "127.0.0.1:-1"
	requireCLIError(t, cmdRestore(dst, nil), "usage: graftdeck restore")
	requireCLIError(t, cmdRestore(dst, []string{archive}), "already has an installation: pass --force")
	assertCLIFile(t, current, "current accounts")
	commandOutput(t, dst, cmdRestore, "--force", archive)
	assertCLIFile(t, current, "archived accounts")
}

func TestRestoreReportsMissingAndInvalidArchives(t *testing.T) {
	cfg := cliTestConfig(t)
	cfg.Panel.Listen = "127.0.0.1:-1"
	archive := filepath.Join(t.TempDir(), "backup.tar.gz")
	if err := cmdRestore(cfg, []string{archive}); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("restore missing archive = %v, want file missing", err)
	}
	writeCLIFixture(t, archive, "not a tar.gz archive", 0600)
	requireCLIError(t, cmdRestore(cfg, []string{archive}), "not a backup")
	if _, err := os.Stat(filepath.Join(cfg.Paths.Home, "identity.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid restore left an installation: %v", err)
	}
}

func assertCLIFile(t *testing.T, path, want string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil || string(b) != want {
		t.Fatalf("%s = %q, %v; want %q", path, b, err, want)
	}
}
