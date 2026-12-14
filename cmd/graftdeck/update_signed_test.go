package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/graftdeck/graftdeck/internal/config"
)

// The fake release in internal/release/testdata/release: VERSION 9.9.9, one stand-in binary listed under every
// release target's name, SHA256SUMS of both, and SHA256SUMS.sig made with the test-only key by ssh-keygen.
const releaseFixtures = "../../internal/release/testdata"

var updateBinaryName = "graftdeck-" + runtime.GOOS + "-" + runtime.GOARCH

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(releaseFixtures, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// releaseFiles are the files of the fake release as a release folder holds them.
func releaseFiles(t *testing.T) map[string][]byte {
	return map[string][]byte{
		"VERSION":        fixture(t, "release/VERSION"),
		"SHA256SUMS":     fixture(t, "release/SHA256SUMS"),
		"SHA256SUMS.sig": fixture(t, "release/SHA256SUMS.sig"),
		updateBinaryName: fixture(t, "release/graftdeck"),
	}
}

// serveRelease publishes files on a loopback server, as a release mirror would; asked lists what was asked for.
func serveRelease(t *testing.T, files map[string][]byte) (base string, asked func() []string) {
	t.Helper()
	var mu sync.Mutex
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, strings.TrimPrefix(r.URL.Path, "/"))
		mu.Unlock()
		b, ok := files[strings.TrimPrefix(r.URL.Path, "/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(b)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(paths)
	}
}

// updateTarget points `graftdeck update` at a stand-in for the installed binary, trusts key, and installs as v1.0.0.
func updateTarget(t *testing.T, key string) string {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "graftdeck")
	if err := os.WriteFile(exe, []byte("installed v1.0.0"), 0o755); err != nil {
		t.Fatal(err)
	}
	oldExe, oldKey, oldVersion := updateExecutable, releaseKey, version
	t.Cleanup(func() { updateExecutable, releaseKey, version = oldExe, oldKey, oldVersion })
	updateExecutable = func() (string, error) { return exe, nil }
	version = "v1.0.0"
	if key != "" {
		releaseKey = key
	}
	return exe
}

func assertNotInstalled(t *testing.T, exe string) {
	t.Helper()
	if b, err := os.ReadFile(exe); err != nil || string(b) != "installed v1.0.0" {
		t.Fatalf("the installed binary changed: %q, %v", b, err)
	}
	if _, err := os.Stat(exe + ".prev"); err == nil {
		t.Fatal("a refused update left a .prev")
	}
}

func TestUpdateInstallsASignedRelease(t *testing.T) {
	exe := updateTarget(t, string(fixture(t, "test-only-release.pub")))
	base, asked := serveRelease(t, releaseFiles(t))
	out := commandOutput(t, config.Config{}, cmdUpdate, "--url", base)
	if !strings.Contains(out, "installed 9.9.9 (signature and checksum verified)") {
		t.Fatalf("output: %q", out)
	}
	if b, _ := os.ReadFile(exe); !bytes.Equal(b, fixture(t, "release/graftdeck")) {
		t.Fatalf("installed %q, want the release's binary", b)
	}
	if b, _ := os.ReadFile(exe + ".prev"); string(b) != "installed v1.0.0" {
		t.Fatalf(".prev holds %q", b)
	}
	if want := []string{"VERSION", "SHA256SUMS", "SHA256SUMS.sig", updateBinaryName}; !slices.Equal(asked(), want) {
		t.Fatalf("asked for %v, want %v", asked(), want)
	}
}

func TestUpdateRefusesAReleaseItCannotProve(t *testing.T) {
	testKey := string(fixture(t, "test-only-release.pub"))
	for _, tc := range []struct {
		name   string
		key    string // "" keeps the embedded release key
		change func(map[string][]byte)
		want   string
		binary bool // whether the binary was downloaded before the refusal
	}{
		{"no signature (a release from before signing)", testKey, func(f map[string][]byte) { delete(f, "SHA256SUMS.sig") },
			"has no SHA256SUMS.sig, so it cannot be proven to be a Graftdeck release: nothing installed. Releases v0.9.0-rc.1 to v0.9.0-rc.7", false},
		{"a signature by another key", testKey, func(f map[string][]byte) { f["SHA256SUMS.sig"] = fixture(t, "sigs/other-key.sig") },
			"SHA256SUMS.sig: signed by a different key; nothing installed", false},
		{"a release signed with the test key, checked with the embedded key", "", nil, "signed by a different key", false},
		{"a signature in another namespace", testKey, func(f map[string][]byte) { f["SHA256SUMS.sig"] = fixture(t, "sigs/other-namespace.sig") },
			`signature namespace "file"`, false},
		{"a garbled signature", testKey, func(f map[string][]byte) { f["SHA256SUMS.sig"] = []byte("-----BEGIN SSH SIGNATURE-----\nAAAA\n") },
			"missing footer", false},
		{"a changed SHA256SUMS", testKey, func(f map[string][]byte) {
			f["SHA256SUMS"] = bytes.Replace(f["SHA256SUMS"], []byte("306c"), []byte("406c"), -1)
		}, "the signature does not match the file", false},
		{"a VERSION the signed SHA256SUMS does not list", testKey, func(f map[string][]byte) { f["VERSION"] = []byte("9.9.10\n") },
			"VERSION does not match its checksum in SHA256SUMS", false},
		{"a binary that does not match", testKey, func(f map[string][]byte) { f[updateBinaryName] = []byte("#!/bin/sh\nexit 1\n") },
			updateBinaryName + " does not match its checksum in SHA256SUMS: not installed", true},
		{"no SHA256SUMS", testKey, func(f map[string][]byte) { delete(f, "SHA256SUMS") }, "/SHA256SUMS: 404 Not Found", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exe := updateTarget(t, tc.key)
			files := releaseFiles(t)
			if tc.change != nil {
				tc.change(files)
			}
			base, asked := serveRelease(t, files)
			err := cmdUpdate(config.Config{}, []string{"--url", base})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want an error with %q", err, tc.want)
			}
			assertNotInstalled(t, exe)
			if got := slices.Contains(asked(), updateBinaryName); got != tc.binary {
				t.Fatalf("downloaded the binary: %v, want %v (asked for %v)", got, tc.binary, asked())
			}
		})
	}
}

// A folder on this machine (file://) is the one place an unsigned release installs from; a signature that is there
// is still checked.
func TestUpdateFromALocalFolder(t *testing.T) {
	testKey := string(fixture(t, "test-only-release.pub"))
	folder := func(t *testing.T, change func(map[string][]byte)) string {
		dir := t.TempDir()
		files := releaseFiles(t)
		if change != nil {
			change(files)
		}
		for name, b := range files {
			if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return (&url.URL{Scheme: "file", Path: filepath.ToSlash(dir)}).String()
	}
	t.Run("signed", func(t *testing.T) {
		exe := updateTarget(t, testKey)
		out := commandOutput(t, config.Config{}, cmdUpdate, "--url", folder(t, nil))
		if !strings.Contains(out, "(signature and checksum verified)") || strings.Contains(out, "warning") {
			t.Fatalf("output: %q", out)
		}
		if b, _ := os.ReadFile(exe); !bytes.Equal(b, fixture(t, "release/graftdeck")) {
			t.Fatalf("installed %q", b)
		}
	})
	// like a release from before signing: no SHA256SUMS.sig, and VERSION not in SHA256SUMS
	t.Run("unsigned", func(t *testing.T) {
		exe := updateTarget(t, testKey)
		out := commandOutput(t, config.Config{}, cmdUpdate, "--url", folder(t, func(f map[string][]byte) {
			delete(f, "SHA256SUMS.sig")
			f["SHA256SUMS"] = regexp.MustCompile(`(?m)^[0-9a-f]{64}  VERSION\n`).ReplaceAll(f["SHA256SUMS"], nil)
		}))
		if !strings.Contains(out, "warning: file://") || !strings.Contains(out, "has no SHA256SUMS.sig; installing from this machine's folder") ||
			!strings.Contains(out, "(unsigned local folder, checksum verified)") {
			t.Fatalf("output: %q", out)
		}
		if b, _ := os.ReadFile(exe); !bytes.Equal(b, fixture(t, "release/graftdeck")) {
			t.Fatalf("installed %q", b)
		}
	})
	for name, change := range map[string]func(map[string][]byte){
		"a signature by another key": func(f map[string][]byte) { f["SHA256SUMS.sig"] = fixture(t, "sigs/other-key.sig") },
		"unsigned, binary changed": func(f map[string][]byte) {
			delete(f, "SHA256SUMS.sig")
			f[updateBinaryName] = []byte("changed")
		},
		"unsigned, VERSION listed but changed": func(f map[string][]byte) {
			delete(f, "SHA256SUMS.sig")
			f["VERSION"] = []byte("9.9.10\n")
		},
	} {
		t.Run(name, func(t *testing.T) {
			exe := updateTarget(t, testKey)
			if err := cmdUpdate(config.Config{}, []string{"--url", folder(t, change)}); err == nil {
				t.Fatal("installed")
			}
			assertNotInstalled(t, exe)
		})
	}
}

func TestUpdateAddressMayBeALocalFolder(t *testing.T) {
	for u, ok := range map[string]bool{"file:///srv/graftdeck/dist": true, "file://localhost/srv/dist": true,
		"file://otherhost/srv/dist": false, "file:dist": false, "file:///srv/dist?x=1": false, "file://": false} {
		if err := updateURLOK(u); (err == nil) != ok {
			t.Errorf("%s: %v", u, err)
		}
	}
}
