package backend

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
)

type automationHTTPFunc func(*http.Request) (*http.Response, error)

func (f automationHTTPFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func automationResponse(status int, body io.Reader) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(body)}
}

type automationTarEntry struct {
	name, body, link string
}

func automationTarball(t *testing.T, entries ...automationTarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tarball := tar.NewWriter(gz)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Mode: 0o644, Size: int64(len(e.body)), Typeflag: tar.TypeReg}
		if e.link != "" {
			h.Typeflag, h.Linkname = tar.TypeSymlink, e.link
		}
		if err := tarball.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tarball, e.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(tarball.Close(), gz.Close()); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func automationFixtureConfig(data []byte) config.Automation {
	cfg := config.DefaultWDA()
	cfg.URL = "https://npm.invalid/pinned-{version}.tgz"
	cfg.StartTimeout = "8s"
	sum := sha512.Sum512(data)
	cfg.Integrity = "sha512-" + base64.StdEncoding.EncodeToString(sum[:])
	return cfg
}

func TestExtractAutomationArchiveLimits(t *testing.T) {
	t.Run("entries include skipped files", func(t *testing.T) {
		entries := make([]automationTarEntry, 20001)
		for i := range entries {
			entries[i].name = "package/unused.js"
		}
		for _, n := range []int{20000, 20001} {
			raw := automationTarball(t, entries[:n]...)
			err := extractAutomationPackage(t.Context(), bytes.NewReader(raw), t.TempDir(), 16<<20, func(string) bool { return false })
			if n == 20000 && err != nil || n > 20000 && (err == nil || !strings.Contains(err.Error(), "20000 entries")) {
				t.Fatalf("%d entries: %v", n, err)
			}
		}
	})
	for _, format := range []tar.Format{tar.FormatPAX, tar.FormatGNU} {
		t.Run(format.String()+" metadata", func(t *testing.T) {
			name := "package/" + strings.Repeat("long", 30) + ".txt"
			var raw bytes.Buffer
			tw := tar.NewWriter(&raw)
			if err := tw.WriteHeader(&tar.Header{Name: "package/skipped", Size: 40 << 10}); err != nil {
				t.Fatal(err)
			}
			if _, err := tw.Write(make([]byte, 40<<10)); err != nil {
				t.Fatal(err)
			}
			start := raw.Len()
			if err := tw.WriteHeader(&tar.Header{Name: name, Size: 2, Format: format}); err != nil {
				t.Fatal(err)
			}
			if _, err := tw.Write([]byte("ok")); err != nil {
				t.Fatal(err)
			}
			if err := tw.Close(); err != nil {
				t.Fatal(err)
			}
			for _, copies := range []int{1, 64} {
				var compressed bytes.Buffer
				gz := gzip.NewWriter(&compressed)
				// Both writers emit a 512-byte extension header followed by
				// its payload and padding. Repeat that record before the file.
				data := raw.Bytes()
				for _, part := range [][]byte{data[:start], bytes.Repeat(data[start:start+1024], copies), data[start+1024:]} {
					if _, err := gz.Write(part); err != nil {
						t.Fatal(err)
					}
				}
				if err := gz.Close(); err != nil {
					t.Fatal(err)
				}
				dir := t.TempDir()
				err := extractAutomationPackage(t.Context(), &compressed, dir, 1<<20, func(rel string) bool { return rel != "skipped" })
				if copies == 1 {
					body, readErr := os.ReadFile(filepath.Join(dir, filepath.Base(name)))
					if err != nil || readErr != nil || string(body) != "ok" {
						t.Fatalf("one extension: extract %v, read %v, body %q", err, readErr, body)
					}
				} else if err == nil || !strings.Contains(err.Error(), "headers exceed") {
					t.Fatalf("%d metadata records before one file: %v", copies, err)
				}
			}
		})
	}
	t.Run("sparse metadata in a skipped file", func(t *testing.T) {
		var raw, compressed bytes.Buffer
		tw := tar.NewWriter(&raw)
		h := &tar.Header{Name: "package/skipped", Size: 2, Format: tar.FormatPAX,
			PAXRecords: map[string]string{"GNA.sparse.size": "10", "GNA.sparse.numblocks": "1", "GNA.sparse.map": "0,2"}}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte("ok")); err != nil {
			t.Fatal(err)
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		gz := gzip.NewWriter(&compressed)
		// tar.Writer reserves GNU sparse keys. Change the same-length keys in
		// the extension payload after writing it to exercise the reader.
		if _, err := gz.Write(bytes.ReplaceAll(raw.Bytes(), []byte("GNA.sparse."), []byte("GNU.sparse."))); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		err := extractAutomationPackage(t.Context(), &compressed, t.TempDir(), 1<<20, func(string) bool { return false })
		if err == nil || !strings.Contains(err.Error(), "unsupported sparse automation archive entry") {
			t.Fatalf("sparse entry: %v", err)
		}
	})
	t.Run("depth includes skipped paths", func(t *testing.T) {
		for _, n := range []int{32, 33} {
			name := "package/" + strings.Repeat("dir/", n-2) + "unused.js"
			raw := automationTarball(t, automationTarEntry{name: name})
			err := extractAutomationPackage(t.Context(), bytes.NewReader(raw), t.TempDir(), 1<<20, func(string) bool { return false })
			if n == 32 && err != nil || n > 32 && (err == nil || !strings.Contains(err.Error(), "32 levels")) {
				t.Fatalf("%d levels: %v", n, err)
			}
		}
	})
}

func TestAutomationPackageCache(t *testing.T) {
	wanted := automationTarEntry{name: "package/server.apk", body: "valid APK contents"}
	tests := []struct {
		name, want string
		next       automationTarEntry
		wrongPin   bool
		limit      int64
	}{
		{name: "verified", next: automationTarEntry{name: "package/unused.js", body: "unused"}},
		{name: "integrity before extraction", want: "integrity mismatch", wrongPin: true, next: automationTarEntry{name: "package/../outside", body: "bad"}},
		{name: "traversal even in unselected entry", want: "unsafe automation archive path", next: automationTarEntry{name: "package/apks/../../outside", body: "bad"}},
		{name: "absolute", want: "unsafe automation archive path", next: automationTarEntry{name: "/outside", body: "bad"}},
		{name: "symlink", want: "unsupported automation archive entry", next: automationTarEntry{name: "package/outside", link: "../../outside"}},
		{name: "expanded limit", want: "expanded automation package exceeds size limit", next: automationTarEntry{name: "package/unused.js", body: strings.Repeat("a", 4096)}, limit: 2048},
		{name: "compressed limit", want: "download size is out of bounds", next: automationTarEntry{name: "package/unused.js", body: "unused"}, limit: 32},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			data := automationTarball(t, wanted, tc.next)
			cfg := automationFixtureConfig(data)
			if tc.wrongPin {
				cfg.Integrity = config.DefaultWDA().Integrity
			}
			if tc.limit != 0 {
				cfg.MaxBytes = tc.limit
			}
			var downloads int
			httpTransport := automationHTTPFunc(func(req *http.Request) (*http.Response, error) {
				downloads++
				if req.Method != http.MethodGet || req.URL.String() != cfg.DownloadURL() {
					t.Errorf("unexpected request %s %s", req.Method, req.URL)
				}
				return automationResponse(http.StatusOK, bytes.NewReader(data)), nil
			})
			root := t.TempDir()
			keep := func(path string) bool { return path == "server.apk" }
			got, err := cacheAutomationPackage(ctx, root, cfg, httpTransport, keep, "server.apk")
			entries, readErr := os.ReadDir(root)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) || got != "" {
					t.Fatalf("cache = %q, err = %v, want %q", got, err, tc.want)
				}
				for _, entry := range entries {
					if !strings.HasSuffix(entry.Name(), ".lock") {
						t.Fatalf("failed download left cache or staging file %s", entry.Name())
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			files, err := os.ReadDir(got)
			if err != nil || len(files) != 1 || files[0].Name() != "server.apk" {
				t.Fatalf("published files = %v, err = %v", files, err)
			}
			content, err := os.ReadFile(filepath.Join(got, "server.apk"))
			if err != nil || string(content) != wanted.body {
				t.Fatalf("cached APK = %q, err = %v", content, err)
			}
			cached, err := cacheAutomationPackage(ctx, root, cfg, httpTransport, keep, "server.apk")
			if err != nil || cached != got || downloads != 1 {
				t.Fatalf("cache reuse = %q, %v, downloads = %d", cached, err, downloads)
			}
		})
	}
}

func TestAutomationStatusDeadline(t *testing.T) {
	process := runAutomationProcess(t.Context(), func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	})
	t.Cleanup(func() { process.cancel(); <-process.done })
	calls := 0
	rt := automationHTTPFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.URL.Path != "/status" || req.Method != http.MethodGet {
			t.Errorf("unexpected probe %s %s", req.Method, req.URL)
		}
		return automationResponse(http.StatusOK, strings.NewReader(`{"value":{"ready":false}}`)), nil
	})
	ctx, cancel := context.WithTimeout(t.Context(), 600*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := waitAutomation(ctx, process, rt, automationURL(8123))
	if !errors.Is(err, context.DeadlineExceeded) || calls < 2 || time.Since(start) > 2*time.Second {
		t.Fatalf("polling err = %v, calls = %d, took %s", err, calls, time.Since(start))
	}
}

func TestAutomationStatusLoopback(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
		t.Skipf("sandbox denied loopback bind: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/status" {
			http.NotFound(w, req)
			return
		}
		if requests.Add(1) < 2 {
			io.WriteString(w, `{"value":{"ready":false}}`)
			return
		}
		io.WriteString(w, `{"value":{"ready":true}}`)
	})}}
	server.Start()
	defer server.Close()
	process := runAutomationProcess(t.Context(), func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() })
	defer process.cancel()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if _, err := waitAutomation(ctx, process, nil, server.URL); err != nil {
		t.Fatal(err)
	}
	if requests.Load() < 2 {
		t.Fatal("claimed ready on the first status response")
	}
}

// A UiAutomator2 server that answers only under /wd/hub (as some versions do) is found there, and its base is the one
// the gateway proxies to.
func TestAutomationStatusFindsTheBasePath(t *testing.T) {
	process := runAutomationProcess(t.Context(), func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() })
	t.Cleanup(func() { process.cancel(); <-process.done })
	rt := automationHTTPFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/wd/hub/status" {
			return automationResponse(http.StatusOK, strings.NewReader(`{"value":{"ready":true}}`)), nil
		}
		return automationResponse(http.StatusNotFound, strings.NewReader(`{"value":{"error":"unknown command"}}`)), nil
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	base := automationURL(8123)
	got, err := waitAutomation(ctx, process, rt, base, base+"/wd/hub")
	if err != nil || got != base+"/wd/hub" {
		t.Fatalf("base = %q, %v", got, err)
	}
}

// TestPinnedAutomationArchives checks real registry bytes supplied by the release check.
func TestPinnedAutomationArchives(t *testing.T) {
	cfg := config.Default()
	uia2 := cfg.Backend.Android.Automation
	apks := []string{"apks/appium-uiautomator2-server-v" + uia2.Version + ".apk", "apks/appium-uiautomator2-server-debug-androidTest.apk"}
	for _, tc := range []struct {
		env      string
		cfg      config.Automation
		keep     func(string) bool
		required []string
	}{
		{"GRAFTDECK_CHECK_WDA_TGZ", cfg.Backend.X86Sim.Automation, wdaSourceFile,
			[]string{"WebDriverAgent.xcodeproj/project.pbxproj", wdaScheme}},
		{"GRAFTDECK_CHECK_UIA2_TGZ", uia2, func(name string) bool { return name == apks[0] || name == apks[1] }, apks},
	} {
		t.Run(tc.cfg.Version, func(t *testing.T) {
			path := os.Getenv(tc.env)
			if path == "" {
				t.Skipf("set %s to the pinned npm tarball", tc.env)
			}
			transport := automationHTTPFunc(func(*http.Request) (*http.Response, error) {
				f, err := os.Open(path)
				if err != nil {
					return nil, err
				}
				return &http.Response{StatusCode: http.StatusOK, Body: f}, nil
			})
			if _, err := cacheAutomationPackage(t.Context(), t.TempDir(), tc.cfg, transport, tc.keep, tc.required...); err != nil {
				t.Fatal(err)
			}
		})
	}
}
