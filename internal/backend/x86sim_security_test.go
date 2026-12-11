package backend

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestBuildStreamsLargeLog(t *testing.T) {
	ws := t.TempDir()
	x := NewX86Sim(nil, []string{"sh", "-c"}, ws, time.Minute)
	if err := os.Mkdir(filepath.Join(ws, "s"), 0700); err != nil {
		t.Fatal(err)
	}
	x.ShellBin = filepath.Join(ws, "build")
	if err := os.WriteFile(x.ShellBin, []byte("#!/bin/sh\nhead -c 8388608 /dev/zero\nprintf 'last diagnostic\\n'\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := x.Build(t.Context(), "s", Device{}, ws, "", io.Discard)
	runtime.ReadMemStats(&after)
	if err == nil || !strings.Contains(err.Error(), "last diagnostic") || after.TotalAlloc-before.TotalAlloc > 4<<20 {
		t.Fatalf("8 MiB log allocated %d bytes, diagnostic retained %v", after.TotalAlloc-before.TotalAlloc, err != nil && strings.Contains(err.Error(), "last diagnostic"))
	}
}

func TestMCPRejectsOversizedMultilineEvent(t *testing.T) {
	line := "data: " + strings.Repeat(" ", 64) + "\n"
	var parts []io.Reader
	for range 6 {
		parts = append(parts, strings.NewReader(line))
	}
	parts = append(parts, strings.NewReader("data: {\"id\":1,\"result\":true}\n\n"))
	resp := &http.Response{Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(io.MultiReader(parts...))}
	if _, err := readRPCResult(resp, 1, 256); err == nil || !strings.Contains(err.Error(), "exceeds 256") {
		t.Fatalf("oversized event: %v", err)
	}
	resp.Body = io.NopCloser(strings.NewReader(strings.Repeat(line+"\n", 8) + "data: {\"id\":1,\ndata: \"result\":true}\n\n"))
	if result, err := readRPCResult(resp, 1, 256); err != nil || string(result) != "true" {
		t.Fatalf("separate short events: %s, %v", result, err)
	}
}

type engineTransport func(*http.Request) (*http.Response, error)

func (f engineTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestEngineRefusesRedirects(t *testing.T) {
	x := NewX86Sim(nil, nil, "", time.Minute)
	x.Serve = &X86SimServe{URL: "http://engine.test", token: "test"}
	calls := 0
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	http.DefaultTransport = engineTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Path == "/target" {
			return nil, errors.New("redirect target contacted")
		}
		return &http.Response{StatusCode: 307, Header: http.Header{"Location": {"/target"}}, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	ctx := context.Background()
	for _, call := range []func(){func() { _ = x.call(ctx, "GET", "/api/me", nil, nil) }, func() { _, _, _, _ = x.raw(ctx, "/thumb", 100) }, func() { _, _ = x.rpc(ctx, "initialize", nil, 1) }} {
		calls = 0
		call()
		if calls != 1 {
			t.Errorf("made %d requests on redirect", calls)
		}
	}
}

func TestBuildRejectsProductOutsideSession(t *testing.T) {
	ws := t.TempDir()
	session := filepath.Join(ws, "s")
	if err := os.Mkdir(session, 0700); err != nil {
		t.Fatal(err)
	}
	x := NewX86Sim(nil, []string{"sh", "-c"}, ws, time.Minute)
	x.ShellBin = filepath.Join(ws, "engine")
	if err := os.WriteFile(x.ShellBin, []byte("#!/bin/sh\nprintf 'product: %s\\n' \"$3\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	res, err := x.Build(t.Context(), "s", Device{}, session+"/../s2/Other.app", "", io.Discard)
	if err == nil || res.App != "" || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("outside product returned: %+v %v", res, err)
	}
}

func TestWorkspaceUsesPrivateEngineHome(t *testing.T) {
	home := filepath.Join(t.TempDir(), "engine's home")
	shell := []string{"env", "HOME=" + home, "sh", "-c", `cd "$1" && exec sh -c "$2"`, "engine", t.TempDir()}
	x := NewX86Sim(nil, shell, "~/sessions", time.Minute)
	src := t.TempDir()
	got, err := x.Sync(t.Context(), "one", src)
	want := filepath.Join(home, "sessions")
	if err != nil || got != filepath.Join(want, "one", filepath.Base(src)) {
		t.Fatalf("sync returned %q, %v", got, err)
	}
	fi, err := os.Stat(want)
	if err != nil || fi.Mode().Perm() != 0700 {
		t.Fatalf("workspace %v, %v", fi, err)
	}
	x.Shell[1] = "HOME=" + t.TempDir()
	if got, err := x.Sync(t.Context(), "two", src); err != nil || !strings.HasPrefix(got, want+"/two/") {
		t.Fatalf("engine home resolved again: %q, %v", got, err)
	}
	if err := os.Chmod(want, 0770); err != nil {
		t.Fatal(err)
	}
	if _, err := x.Sync(t.Context(), "two", src); err == nil || !strings.Contains(err.Error(), "workspace") || !strings.Contains(err.Error(), "chmod go-w") {
		t.Fatalf("unsafe workspace: %v", err)
	}
}

type screenshotWriter func([]byte) (int, error)

func (f screenshotWriter) Write(p []byte) (int, error) { return f(p) }

func TestScreenshotPrivateFileIsRemoved(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	bin := filepath.Join(dir, "phone's cli")
	trace := filepath.Join(dir, "trace")
	t.Setenv("TRACE", trace)
	script := "#!/bin/sh\nprintf '%s\\n' \"$4\" >> \"$TRACE\"\n[ -f \"$4\" ] && [ -n \"$(find \"$4\" -perm 0600 -print)\" ] || exit 3\nprintf PNG > \"$4\"\nexit \"$RESULT\"\n"
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	x := NewX86Sim([]string{bin}, []string{"sh", "-c"}, dir, time.Minute)
	x.ShellBin = bin
	var img bytes.Buffer
	for _, code := range []string{"0", "2"} {
		t.Setenv("RESULT", code)
		err := x.Screenshot(t.Context(), Device{ID: "phone's id"}, &img)
		if (err == nil) != (code == "0") {
			t.Errorf("exit %s: %v", code, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	t.Setenv("RESULT", "0")
	if err := x.Screenshot(ctx, Device{ID: "phone"}, screenshotWriter(func([]byte) (int, error) { cancel(); return 0, io.ErrClosedPipe })); err == nil {
		t.Fatal("screenshot write failure lost")
	}
	b, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	paths := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(paths) != 3 || paths[0] == paths[1] || paths[1] == paths[2] || img.String() != "PNG" {
		t.Fatalf("paths %v, image %q", paths, img.String())
	}
	for _, p := range paths {
		if filepath.Dir(filepath.Dir(p)) != dir || filepath.Ext(p) != ".png" {
			t.Errorf("unexpected temp path %s", p)
		}
		if _, err := os.Stat(filepath.Dir(p)); !os.IsNotExist(err) {
			t.Errorf("temporary file %q: %v", p, err)
		}
	}
}

// x86sim puts a source build's app in the engine user's DerivedData, outside the session (seen 11 Dec 2026). A product
// there is accepted only when this build wrote it; an older one (another session's) is refused, and the build's last
// "product:" line is the one taken.
func TestBuildAcceptsFreshDerivedDataProductOnly(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	if err := os.Mkdir(filepath.Join(ws, "s"), 0700); err != nil {
		t.Fatal(err)
	}
	dd := filepath.Join(home, "Library", "Developer", "Xcode", "DerivedData")
	fresh := filepath.Join(dd, "Hello-abc", "Build", "Products", "Debug-iphonesimulator", "Hello.app")
	stale := filepath.Join(dd, "Other-def", "Build", "Products", "Debug-iphonesimulator", "Other.app")
	for _, app := range []string{fresh, stale} {
		os.MkdirAll(app, 0o755)
		plist := `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>CFBundleIdentifier</key><string>dev.` + filepath.Base(app) + `</string></dict></plist>`
		os.WriteFile(filepath.Join(app, "Info.plist"), []byte(plist), 0o644)
	}
	old := time.Now().Add(-time.Hour)
	os.Chtimes(stale, old, old)
	x := NewX86Sim(nil, []string{"env", "HOME=" + home, "sh", "-c"}, ws, time.Minute)
	x.ShellBin = filepath.Join(ws, "engine")
	// the project's own output claims another product first; x86sim's line comes last
	os.WriteFile(x.ShellBin, []byte("#!/bin/sh\nprintf 'product: %s\\nproduct: %s\\n' \"$STALE\" \"$FRESH\"\n"), 0o700)
	t.Setenv("FRESH", fresh)
	t.Setenv("STALE", stale)
	res, err := x.Build(t.Context(), "s", Device{}, filepath.Join(ws, "s", "Hello"), "", io.Discard)
	if err != nil || res.App != fresh || res.BundleID != "dev.Hello.app" {
		t.Fatalf("fresh DerivedData product: %+v %v", res, err)
	}
	// only the stale one: refused
	os.WriteFile(x.ShellBin, []byte("#!/bin/sh\nprintf 'product: %s\\n' \"$STALE\"\n"), 0o700)
	if res, err := x.Build(t.Context(), "s", Device{}, filepath.Join(ws, "s", "Hello"), "", io.Discard); err == nil || res.App != "" ||
		!strings.Contains(err.Error(), "not written by this build") {
		t.Fatalf("stale DerivedData product: %+v %v", res, err)
	}
}
