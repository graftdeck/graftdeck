package backend

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type scrcpyRoundTrip func(*http.Request) (*http.Response, error)

func (fn scrcpyRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestAndroidScrcpyDownloadVerifiesBeforeAtomicReplace(t *testing.T) {
	a, root := androidFixture(t)
	data := []byte("test scrcpy server")
	a.cfg.Scrcpy.SHA256 = fmt.Sprintf("%x", sha256.Sum256(data))
	a.cfg.Scrcpy.ServerMaxBytes = 32
	wantPath := filepath.Join(root, "local/scrcpy/scrcpy-server-v5.1")
	if got := a.scrcpyServerPath(); got != wantPath {
		t.Fatalf("cache path = %q, want %q", got, wantPath)
	}
	check := func() Check {
		t.Helper()
		checks, _ := a.checks(t.Context())
		for _, c := range checks {
			if c.Name == "scrcpy server" {
				return c
			}
		}
		t.Fatal("missing engine check for scrcpy server")
		return Check{}
	}
	if c := check(); c.Status != "missing" || c.Fix != "graftdeck android-image fetch" {
		t.Fatalf("check without server = %+v", c)
	}

	var payload []byte
	client := &http.Client{Transport: scrcpyRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || r.URL.Path != "/Genymobile/scrcpy/releases/download/v5.1/scrcpy-server-v5.1" {
			return nil, fmt.Errorf("unexpected server request %s %s", r.Method, r.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(payload))}, nil
	})}
	payload = data
	if err := a.downloadScrcpyServer(t.Context(), client); err != nil {
		t.Fatal(err)
	}
	f, err := os.Stat(wantPath)
	if err != nil || f.Mode().Perm() != 0o644 {
		t.Fatalf("installed server attributes = %v, %v", f, err)
	}
	if c := check(); c.Status != "ok" {
		t.Fatalf("check with verified file = %+v", c)
	}
	for _, invalid := range [][]byte{[]byte("wrong bytes"), bytes.Repeat([]byte{1}, 33)} {
		payload = invalid
		if err := a.downloadScrcpyServer(t.Context(), client); err == nil {
			t.Fatal("accepted corrupt or oversized server")
		}
		actual, err := a.verifiedScrcpyServer()
		if err != nil || !bytes.Equal(actual, data) {
			t.Fatalf("failed download replaced the verified server: %q, %v", actual, err)
		}
	}
	entries, err := os.ReadDir(filepath.Dir(wantPath))
	if err != nil || len(entries) != 1 {
		t.Fatalf("download left staging files: %v, %v", entries, err)
	}
}

func TestAndroidScrcpyGuestCacheAndForwardCleanup(t *testing.T) {
	a, root := androidFixture(t)
	d := startFakeAndroid(t, a, "scrcpy-cache", "")
	data := []byte("verified payload")
	a.cfg.Scrcpy.SHA256 = fmt.Sprintf("%x", sha256.Sum256(data))
	writeAndroidFile(t, a.scrcpyServerPath(), data, 0o644)
	adb := filepath.Join(root, "scrcpy-adb")
	code := `#!/bin/sh
set -eu
root=$1
shift
sha256sum() {
  if command -v sha256sum >/dev/null 2>&1; then command sha256sum "$@"
  else shasum -a 256 "$@"; fi
}
if [ "$*" = "forward --list" ]; then cat "$root/scrcpy-forwards"; exit; fi
if [ "$1" = "-t" ]; then
  case "$3" in
    shell)
      case "$4" in
        "'sha256sum' "*|"'mv' "*|"'cp' "*|"'rm' "*) eval "$4"; exit;;
      esac;;
    push)
      printf '%s\n' push >> "$root/scrcpy-pushes"
      cp "$4" "$5"
      exit;;
    forward)
      case "$4 $5" in
        "--no-rebind tcp:0")
          printf 'test tcp:12345 %s\n' "$6" > "$root/scrcpy-forwards"
          echo 'allocation result was lost'
          exit;;
        "--remove tcp:12345")
          rm "$root/scrcpy-forwards"
          exit;;
      esac;;
  esac
fi
exec sh "$root/original-adb" "$root" "$@"
`
	original, err := os.ReadFile(a.cfg.ADB[1])
	if err != nil {
		t.Fatal(err)
	}
	writeAndroidFile(t, adb, []byte(code), 0o700)
	writeAndroidFile(t, filepath.Join(root, "original-adb"), original, 0o700)
	a.cfg.ADB = []string{"sh", adb, root}
	a.cfg.Scrcpy.DeviceServer = filepath.Join(root, "guest cache.jar")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for range 2 {
		s, err := a.startScrcpy(ctx, ctx, d)
		if err == nil || !strings.Contains(err.Error(), "allocate scrcpy ADB forward") {
			t.Fatalf("scrcpy did not reach the failed forward: %v", err)
		}
		s.close()
		if _, err := os.Stat(filepath.Join(root, "scrcpy-forwards")); !os.IsNotExist(err) {
			t.Fatalf("failed startup leaked its forward: %v", err)
		}
		if jars, err := filepath.Glob(a.cfg.Scrcpy.DeviceServer + ".*.jar"); err != nil || len(jars) != 0 {
			t.Fatalf("failed startup leaked a launch jar: %v, %v", jars, err)
		}
	}
	if got, err := os.ReadFile(filepath.Join(root, "scrcpy-pushes")); err != nil || string(got) != "push\n" {
		t.Fatalf("initial start and reuse issued push calls %q, %v", got, err)
	}
	writeAndroidFile(t, a.scrcpyServerPath(), []byte("altered host file"), 0o644)
	if _, err := a.startScrcpy(ctx, ctx, d); err != errScrcpyDigest {
		t.Fatalf("start used guest cache after local verification failed: %v", err)
	}
}

func TestAndroidScrcpyADBToolbarFallback(t *testing.T) {
	a, root := androidFixture(t)
	d := startFakeAndroid(t, a, "adb-toolbar", "")
	adb := filepath.Join(root, "toolbar-adb")
	code := `#!/bin/sh
set -eu
root=$1
shift
if [ "$1" = "-t" ] && [ "$3" = shell ]; then
  case "$4" in
    "'wm' 'user-rotation'") echo 'lock 0'; exit;;
    "'wm' 'user-rotation' 'lock' '1'") touch "$root/rotated"; exit;;
    -T)
      [ "$5" = sh ]
      input() { printf '%s\n' "$*" >> "$root/paste"; }
      script=$(cat)
      eval "$script"
      exit;;
  esac
fi
exec sh "$root/original-adb" "$root" "$@"
`
	original, err := os.ReadFile(a.cfg.ADB[1])
	if err != nil {
		t.Fatal(err)
	}
	writeAndroidFile(t, adb, []byte(code), 0o700)
	writeAndroidFile(t, filepath.Join(root, "original-adb"), original, 0o700)
	a.cfg.ADB = []string{"sh", adb, root}
	a.cfg.Scrcpy.Enabled = "off"
	if err := a.input(t.Context(), d, androidInput{Type: "rotate"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "rotated")); err != nil {
		t.Fatal("fallback did not rotate through adb", err)
	}
	if err := a.input(t.Context(), d, androidInput{Type: "paste", Text: "two words %s\n'$(exit 88)'"}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(root, "paste"))
	if err != nil || string(b) != "text two%swords%s%\ntext s\nkeyevent KEYCODE_ENTER\ntext '$(exit%s88)'\n" {
		t.Fatalf("fallback paste = %q, %v", b, err)
	}
	a.cfg.MaxPasteSteps = 2
	if err := a.input(t.Context(), d, androidInput{Type: "paste", Text: "a\nb"}); err == nil {
		t.Fatal("accepted oversized fallback")
	}
	if after := emulatorTestRead(t, filepath.Join(root, "paste")); after != string(b) {
		t.Fatal("partial paste before limit check")
	}
	a.cfg.MaxPasteSteps = 4
	checks := 0
	err = a.pasteAndroidADB(t.Context(), "1", "a\nb", func() bool { checks++; return checks == 1 })
	if !errors.Is(err, errAndroidInputGrant) || emulatorTestRead(t, filepath.Join(root, "paste")) != string(b)+"text a\n" {
		t.Fatalf("paste continued after revocation: %v", err)
	}
	if err := a.input(t.Context(), d, androidInput{Type: "paste", Text: "🚀"}); err == nil {
		t.Fatal("fallback accepted text it could not type")
	}
}

func TestAndroidEmulatorFetchResult(t *testing.T) {
	a, _ := androidEmulatorFixture(t)
	data := []byte("verified fixture")
	a.cfg.Scrcpy.Enabled = "auto"
	a.cfg.Scrcpy.SHA256 = fmt.Sprintf("%x", sha256.Sum256(data))
	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	http.DefaultTransport = scrcpyRoundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(data))}, nil
	})
	var progress bytes.Buffer
	err := a.FetchImage(t.Context(), &progress)
	if _, verify := a.verifiedScrcpyServer(); verify != nil {
		t.Fatal(verify)
	}
	if err != nil || !strings.Contains(progress.String(), "scrcpy server verified") || !strings.Contains(progress.String(), "sdkmanager") {
		t.Fatalf("verified download: %q, %v", progress.String(), err)
	}
	progress.Reset()
	a.cfg.Scrcpy.SHA256 = strings.Repeat("0", 64)
	if err := a.FetchImage(t.Context(), &progress); !errors.Is(err, errScrcpyDigest) || !strings.Contains(progress.String(), "sdkmanager") || strings.Contains(progress.String(), "server verified") {
		t.Fatalf("corrupt download: %q, %v", progress.String(), err)
	}
}

// A pinned scrcpy server that is missing (Graftdeck was updated to a new version, test PC 14 Dec 2026) is fetched in
// the background when a live screen asks for it, so the next one gets scrcpy; a failed fetch is not tried again by
// every live screen.
func TestAndroidScrcpyMissingServerIsFetchedInTheBackground(t *testing.T) {
	data := []byte("pinned scrcpy server")
	var hits atomic.Int32
	status := atomic.Int32{}
	status.Store(http.StatusOK)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if code := int(status.Load()); code != http.StatusOK {
			w.WriteHeader(code)
			return
		}
		w.Write(data)
	}))
	defer srv.Close()
	setup := func() *Android {
		a, _ := androidFixture(t)
		a.cfg.Scrcpy.SHA256 = fmt.Sprintf("%x", sha256.Sum256(data))
		a.cfg.Scrcpy.ServerMaxBytes = 64
		a.cfg.Scrcpy.URL = srv.URL + "/scrcpy-server-v{version}"
		return a
	}
	idle := func(a *Android) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for a.scrcpyFetching.Load() {
			if time.Now().After(deadline) {
				t.Fatal("the background fetch did not finish")
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	a := setup()
	if _, err := a.startScrcpy(t.Context(), t.Context(), Device{ID: "gd-any"}); !errors.Is(err, errScrcpyMissing) {
		t.Fatalf("start without the server file: %v", err)
	}
	idle(a)
	if got, err := a.verifiedScrcpyServer(); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("the missing server was not fetched: %q, %v", got, err)
	}

	// a failed fetch waits before another live screen tries again
	status.Store(http.StatusNotFound)
	a = setup()
	before := hits.Load()
	a.fetchScrcpyServerLater()
	idle(a)
	a.fetchScrcpyServerLater()
	idle(a)
	if hits.Load()-before != 1 || a.scrcpyFetchAfter.Load() <= time.Now().UnixNano() {
		t.Fatalf("a failed fetch was tried %d times; retry after %d", hits.Load()-before, a.scrcpyFetchAfter.Load())
	}
	// off: nothing is fetched
	a = setup()
	a.cfg.Scrcpy.Enabled = "off"
	before = hits.Load()
	a.fetchScrcpyServerLater()
	idle(a)
	if hits.Load() != before {
		t.Fatal("scrcpy off fetched the server")
	}
}
