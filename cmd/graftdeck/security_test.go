package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/store"
)

func commandOutput(t *testing.T, cfg config.Config, run func(config.Config, []string) error, args ...string) string {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "output")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	old := os.Stdout
	os.Stdout = f
	defer func() { os.Stdout = old }()
	if err := run(cfg, args); err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestSessionsEscapeTerminalFields(t *testing.T) {
	cfg, err := config.Parse(nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Paths.Sessions = t.TempDir()
	st, err := store.New(cfg.Paths.Sessions)
	if err != nil {
		t.Fatal(err)
	}
	device := "phone\tname\u009b"
	if err := st.Create(&store.Session{ID: "sample", Actor: store.Actor{Name: "Jo\x1b[2J\r\nUser"}, Device: device}); err != nil {
		t.Fatal(err)
	}
	out := commandOutput(t, cfg, cmdSessions)
	if strings.ContainsAny(out, "\x1b\r\u009b") || strings.Count(out, "\n") != 2 || !strings.Contains(out, "phone?name?") {
		t.Fatalf("output %q", out)
	}
	raw := commandOutput(t, cfg, cmdSessions, "--json")
	var rows []store.Session
	if strings.ContainsRune(raw, '\u009b') || json.Unmarshal([]byte(raw), &rows) != nil || len(rows) != 1 || rows[0].Device != device {
		t.Fatalf("JSON output %q", raw)
	}
}

func TestDevicesAndUsersEscapeTerminalFields(t *testing.T) {
	cfg, err := config.Parse(nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cfg.Paths.Home, cfg.Paths.Sessions = dir, filepath.Join(dir, "sessions")
	cfg.Backend.Kind = "x86sim"
	cfg.Backend.Enabled = []string{"x86sim"}
	cfg.Backend.X86Sim.Serve.URL = "http://engine.test"
	cfg.Backend.X86Sim.Serve.TokensFile = filepath.Join(dir, "tokens")
	if err := os.WriteFile(cfg.Backend.X86Sim.Serve.TokensFile, []byte(`[{"role":"control","token":"test"}]`), 0600); err != nil {
		t.Fatal(err)
	}
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	http.DefaultTransport = updateTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"phones":[{"name":"dev\nice","model":"M\u001bX","os":"O\rS","state":"s\tt"}]}`))}, nil
	})
	out := commandOutput(t, cfg, cmdDevices)
	for _, field := range []string{"dev?ice", "M?X", "O?S", "s?t"} {
		if !strings.Contains(out, field) {
			t.Errorf("devices: %q missing from %q", field, out)
		}
	}
	const accounts = `{"users":[{"id":"u","name":"A\nB","email":"a\u001bb"}],"orgs":[{"id":"o","name":"o\trg"}],"members":[{"org":"o","user":"u","role":"owner"}]}`
	if err := os.WriteFile(filepath.Join(dir, "identity.json"), []byte(accounts), 0600); err != nil {
		t.Fatal(err)
	}
	out = commandOutput(t, cfg, cmdUsers, "list")
	for _, field := range []string{"A?B", "a?b", "o?rg"} {
		if !strings.Contains(out, field) {
			t.Errorf("users: %q missing from %q", field, out)
		}
	}
}

type updateTransport func(*http.Request) (*http.Response, error)

func (f updateTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestUpdateValidatesEveryRedirect(t *testing.T) {
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	var paths []string
	http.DefaultTransport = updateTransport(func(r *http.Request) (*http.Response, error) {
		paths = append(paths, r.URL.Host)
		next := "http://localhost/binary"
		if r.URL.Host == "localhost" {
			next = "http://remote.test/binary"
		} else if r.URL.Host != "release.test" {
			return nil, errors.New("reached remote http")
		}
		return &http.Response{StatusCode: 302, Header: http.Header{"Location": {next}}, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	_, err := updateGet("https://release.test/VERSION", 1024)
	if err == nil || strings.Join(paths, ",") != "release.test,localhost" {
		t.Fatalf("redirects %v, error %v", paths, err)
	}
}

func TestRestoreConfinesSymlinks(t *testing.T) {
	for _, dirLink := range []bool{false, true} {
		src, dst, outside := t.TempDir(), t.TempDir(), t.TempDir()
		if err := os.Mkdir(filepath.Join(src, "sub"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(src, "sub", "data"), []byte("archive"), 0600); err != nil {
			t.Fatal(err)
		}
		var archive bytes.Buffer
		if _, err := writeBackup(&archive, src, false); err != nil {
			t.Fatal(err)
		}
		sentinel := filepath.Join(outside, "data")
		if err := os.WriteFile(sentinel, []byte("original"), 0600); err != nil {
			t.Fatal(err)
		}
		target, link := outside, filepath.Join(dst, "sub")
		if !dirLink {
			if err := os.Mkdir(link, 0700); err != nil {
				t.Fatal(err)
			}
			target, link = sentinel, filepath.Join(link, "data")
		}
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		if _, err := readBackup(&archive, dst, true); err == nil {
			t.Errorf("restored through %s", link)
		}
		if b, err := os.ReadFile(sentinel); err != nil || string(b) != "original" {
			t.Errorf("outside file %q, %v", b, err)
		}
	}
}

func TestInstallerDownloadPolicy(t *testing.T) {
	script := "../../scripts/install.sh"
	for _, base := range []string{"http://remote.test", "http://localhost@remote.test", "file:///tmp", "http://127.0.0.1.example"} {
		cmd := exec.CommandContext(t.Context(), "bash", script, "--backend", "none", "--no-service", "--dry-run", "--url", base)
		if err := cmd.Run(); err == nil {
			t.Errorf("accepted %s", base)
		}
	}
	for _, base := range []string{"http://localhost:8000", "http://127.1.2.3", "http://[::1]:8080", "https://example.test"} {
		cmd := exec.CommandContext(t.Context(), "bash", script, "--backend", "none", "--no-service", "--dry-run", "--url", base)
		out, err := cmd.CombinedOutput()
		// SHA256SUMS, its signature SHA256SUMS.sig and the binary
		if err != nil || strings.Count(string(out), "--proto-redir =https") != 3 {
			t.Errorf("%s: %v; missing HTTPS redirect policy on downloads", base, err)
		}
	}
}

func TestInstallerOnlyPrintsFirstAccountCode(t *testing.T) {
	for _, state := range []string{`{"setup_needed":true}`, `{"setup_needed":false}`, `{"description":"setup_needed","other":true}`, "broken"} {
		dir := t.TempDir()
		put := func(name, s string) {
			t.Helper()
			if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0700); err != nil {
				t.Fatal(err)
			}
		}
		put("curl", "#!/bin/sh\ncase \"$*\" in */api/auth/state*) printf '%s' \"$STATE\";; esac\n")
		put("fake", "#!/bin/sh\nexit 0\n")
		put("panel.token", "code-for-this-test")
		cmd := exec.CommandContext(t.Context(), "bash", "../../scripts/install.sh", "--from", filepath.Join(dir, "fake"), "--home", dir, "--prefix", filepath.Join(dir, "bin"), "--backend", "none", "--no-service", "--no-browser")
		cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "STATE="+state)
		out, err := cmd.CombinedOutput()
		first := state == `{"setup_needed":true}`
		if err != nil || strings.Contains(string(out), "code-for-this-test") != first || !first && !strings.Contains(string(out), "panel.token") {
			t.Errorf("state %q, code printed %v, err %v", state, strings.Contains(string(out), "code-for-this-test"), err)
		}
	}
}

func TestInstallSecurityGuidance(t *testing.T) {
	b, err := os.ReadFile("../../docs/INSTALL.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, found := strings.Cut(string(b), "## Security\n")
	if !found {
		t.Fatal("missing Security section")
	}
	section, _, _ = strings.Cut(section, "\n## ")
	for _, topic := range []string{"OS account", "backend.x86sim.command", "backend.x86sim.shell", "cookies", "hostname", "backend.x86sim.serve.url", "loopback", "authenticated"} {
		if !strings.Contains(section, topic) {
			t.Errorf("Security section is missing %q", topic)
		}
	}
}

func TestLocalReleaseConfirmation(t *testing.T) {
	cfg := config.Default()
	cfg.Paths.Sessions = t.TempDir()
	st, _ := store.New(cfg.Paths.Sessions)
	x := &store.Session{ID: "s", State: store.Releasing, AfterRelease: store.Closed, Backend: "removed", PendingDevice: "gone"}
	if err := st.Create(x); err != nil {
		t.Fatal(err)
	}
	if err := cmdDown(cfg, []string{"s", "--confirm-released", "other"}); err == nil {
		t.Error("accepted wrong device")
	}
	if err := cmdDown(cfg, []string{"s", "--confirm-released", "gone"}); err != nil {
		t.Fatal(err)
	}
	got, err := st.Get("s")
	if err != nil || got.State.Live() || got.PendingDevice != "" || got.Stats["release_confirmed_locally"] != true {
		t.Fatal(got, err)
	}
	if err := cmdDown(cfg, []string{"s", "--confirm-released", "gone"}); err == nil {
		t.Error("confirmed twice")
	}
}

func TestSyncGitWiring(t *testing.T) {
	cfg, err := config.Parse([]byte(`{"session":{"sync_git":true}}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"xnulinux", "x86sim"} {
		b, err := newBackend(cfg, kind)
		if err != nil {
			t.Fatal(err)
		}
		switch v := b.(type) {
		case *backend.X86Sim:
			if !v.SyncGit {
				t.Fatal(kind)
			}
		case *backend.XNULinux:
			if !v.SyncGit {
				t.Fatal(kind)
			}
		}
	}
}
