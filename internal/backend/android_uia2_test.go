package backend

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func configureAndroidUIA2Fixture(t *testing.T, a *Android, root string) []byte {
	t.Helper()
	tarball := automationTarball(t,
		automationTarEntry{name: "package/apks/appium-uiautomator2-server-v11.6.1.apk", body: "server APK"},
		automationTarEntry{name: "package/apks/appium-uiautomator2-server-debug-androidTest.apk", body: "test APK"})
	a.cfg.Automation = automationFixtureConfig(tarball)
	a.cfg.Automation.Version = "11.6.1"
	baseIndex := len(a.cfg.ADB) - 2 // the fake ADB script is followed by its fixture directory
	src, err := os.ReadFile(a.cfg.ADB[baseIndex])
	if err != nil {
		t.Fatal(err)
	}
	// The shared fixture already tracks the runner APK. Give the server APK
	// the same pm path, sha256sum and install behavior for the digest checks.
	script := strings.NewReplacer(
		`    "'pm' 'path' 'io.appium.uiautomator2.server.test'")`,
		`    "'pm' 'path' 'io.appium.uiautomator2.server'")
        [ -f "$root/uia2-server-$num.apk" ]
        echo 'package:/data/app/graftdeck-uia2-server/base.apk';;
    "'sha256sum' '/data/app/graftdeck-uia2-server/base.apk'")
        if command -v sha256sum >/dev/null; then
            sha256sum "$root/uia2-server-$num.apk"
        else
            shasum -a 256 "$root/uia2-server-$num.apk"
        fi;;
    "'pm' 'path' 'io.appium.uiautomator2.server.test'")`,
		`echo "$version" > "$root/io.appium.uiautomator2.server-$num";;`,
		`echo "$version" > "$root/io.appium.uiautomator2.server-$num"
                cp "$apk" "$root/uia2-server-$num.apk";;`,
	).Replace(string(src))
	adb := filepath.Join(root, "uia2-adb.sh")
	writeAndroidFile(t, adb, []byte(script), 0o600)
	a.cfg.ADB[baseIndex] = adb
	return tarball
}

func TestUIA2AutomationInstallSkipAndStop(t *testing.T) {
	a, root := androidFixture(t)
	tarball := configureAndroidUIA2Fixture(t, a, root)
	device := startFakeAndroid(t, a, "uia2-lifecycle", a.cfg.DefaultModel)
	var downloads atomic.Int32
	pidFile := filepath.Join(root, "uia2-1.pid")
	forwards := filepath.Join(root, "forwards")
	a.automationHTTP = automationHTTPFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() == a.cfg.Automation.DownloadURL() {
			downloads.Add(1)
			return automationResponse(http.StatusOK, bytes.NewReader(tarball)), nil
		}
		if req.URL.Path != "/status" || req.URL.Hostname() != "127.0.0.1" {
			return nil, fmt.Errorf("unexpected request %s", req.URL)
		}
		pid, pidErr := os.Stat(pidFile)
		forward, forwardErr := os.ReadFile(forwards)
		if pidErr != nil || pid.Size() == 0 || forwardErr != nil || !strings.Contains(string(forward), " tcp:"+req.URL.Port()+" tcp:6790\n") {
			return automationResponse(http.StatusServiceUnavailable, strings.NewReader(`{"value":{"ready":false}}`)), nil
		}
		return automationResponse(http.StatusOK, strings.NewReader(`{"value":{"ready":true}}`)), nil
	})
	ctx, cancel := context.WithTimeout(WithLeaseSession(t.Context(), "uia2-lifecycle"), 15*time.Second)
	defer cancel()
	for i, port := range []int{0, 8411, 0} {
		if i == 2 {
			for _, apk := range []string{"uia2-server-1.apk", "uia2-runner-1.apk"} {
				writeAndroidFile(t, filepath.Join(root, apk), []byte("other APK"), 0o600)
			}
			writeAndroidFile(t, filepath.Join(root, uia2Package+".test-1"), []byte(a.cfg.Automation.Version+"\n"), 0o600)
		}
		before := len(androidCallLines(t, root))
		start, finish := context.WithCancel(ctx)
		server, err := a.StartAutomation(start, device, AutomationOptions{HostPort: port})
		finish()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { stopTestAutomation(t, server) })
		selected := port
		if selected == 0 {
			selected = 8211 // fake adb's allocated port
		}
		if server.BaseURL != fmt.Sprintf("http://127.0.0.1:%d", selected) {
			t.Errorf("UiAutomator2 URL = %q", server.BaseURL)
		}
		pid := automationPID(t, pidFile)
		if err := syscall.Kill(pid, 0); err != nil {
			t.Fatalf("instrumentation ended when startup context was canceled: %v", err)
		}
		stopTestAutomation(t, server)
		stopTestAutomation(t, server) // cleanup must be idempotent
		assertAutomationExited(t, pid)
		if data := readAutomationFile(t, forwards); data != "" {
			t.Errorf("Stop left the ADB forward active: %q", data)
		}
		if _, err := os.Stat(filepath.Join(root, "uia2-force-stop-1")); err != nil {
			t.Errorf("Stop did not force-stop the server package: %v", err)
		}
		if err := os.Remove(pidFile); err != nil {
			t.Fatal(err)
		}
		calls := strings.Join(androidCallLines(t, root)[before:], "\n")
		if i == 1 {
			if strings.Contains(calls, "install -r -g ") {
				t.Errorf("installed an APK that already matched its pin:\n%s", calls)
			}
		} else {
			if strings.Count(calls, "install -r -g ") != 2 || strings.Count(calls, "install -r -g -t ") != 1 {
				t.Errorf("startup %d did not install both APKs:\n%s", i+1, calls)
			}
		}
	}
	calls := readAutomationFile(t, filepath.Join(root, "calls"))
	if downloads.Load() != 1 {
		t.Errorf("expected one download over three starts, got %d", downloads.Load())
	}
	if strings.Count(calls, "shell 'am' 'force-stop' 'io.appium.uiautomator2.server'\n") != 3 ||
		strings.Count(calls, "forward --remove tcp:") != 3 {
		t.Errorf("expected one cleanup per start, calls:\n%s", calls)
	}
}

func TestUIA2AutomationStartupDeadline(t *testing.T) {
	a, root := androidFixture(t)
	tarball := configureAndroidUIA2Fixture(t, a, root)
	d := startFakeAndroid(t, a, "uia2-timeout", a.cfg.DefaultModel)
	a.cfg.Automation.StartTimeout = "1250ms"
	a.automationHTTP = automationHTTPFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() == a.cfg.Automation.DownloadURL() {
			return automationResponse(http.StatusOK, bytes.NewReader(tarball)), nil
		}
		if req.URL.Path != "/status" && req.URL.Path != "/wd/hub/status" {
			t.Errorf("unexpected request: %s", req.URL)
		}
		return automationResponse(http.StatusOK, strings.NewReader(`{"value":{"ready":false}}`)), nil
	})
	server, err := a.StartAutomation(WithLeaseSession(t.Context(), "uia2-timeout"), d, AutomationOptions{})
	if !errors.Is(err, context.DeadlineExceeded) || server.BaseURL != "" || server.Stop != nil {
		t.Fatalf("timeout start returned %+v, %v", server, err)
	}
	assertAutomationExited(t, automationPID(t, filepath.Join(root, "uia2-1.pid")))
	if forward := readAutomationFile(t, filepath.Join(root, "forwards")); forward != "" {
		t.Errorf("startup failure left a forward: %q", forward)
	}
	if _, err := os.Stat(filepath.Join(root, "uia2-force-stop-1")); err != nil {
		t.Errorf("startup failure left the server package running: %v", err)
	}
}

func TestAndroidUIA2AutomationRequiresLease(t *testing.T) {
	a, root := androidFixture(t)
	d := startFakeAndroid(t, a, "uia2-lease", "")
	a.automationHTTP = automationHTTPFunc(func(req *http.Request) (*http.Response, error) {
		t.Errorf("start without a lease made a request to %s", req.URL)
		return nil, errors.New("unexpected automation request")
	})
	before := len(androidCallLines(t, root))
	server, err := a.StartAutomation(t.Context(), d, AutomationOptions{})
	if err == nil || err.Error() != "Android automation requires a lease session" || server.Stop != nil {
		t.Fatalf("start without a lease returned %+v, %v", server, err)
	}
	if after := len(androidCallLines(t, root)); after != before {
		t.Errorf("start without a lease called adb %d times", after-before)
	}
}

func TestAndroidUIA2SnapshotWhileAutomationRuns(t *testing.T) {
	a, root := androidUIFixture(t)
	tarball := configureAndroidUIA2Fixture(t, a, root)
	d := startFakeAndroid(t, a, "uia2-snapshot", "")
	ctx := WithLeaseSession(t.Context(), "uia2-snapshot")
	source, err := json.Marshal(map[string]string{"value": `<?xml version="1.0" encoding="UTF-8"?>
<hierarchy rotation="1">
  <android.widget.FrameLayout index="0" package="demo" class="android.widget.FrameLayout" bounds="[0,0][1080,2400]" displayed="true">
    <android.widget.Button index="0" package="demo" class="android.widget.Button" text="From UiAutomator2" resource-id="demo:id/open" clickable="true" enabled="true" bounds="[100,200][300,400]" displayed="true"/>
  </android.widget.FrameLayout>
</hierarchy>`})
	if err != nil {
		t.Fatal(err)
	}
	var sessions atomic.Bool
	a.automationHTTP = automationHTTPFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() == a.cfg.Automation.DownloadURL() {
			return automationResponse(http.StatusOK, bytes.NewReader(tarball)), nil
		}
		if req.Method != http.MethodGet || req.URL.Host != "127.0.0.1:8211" {
			return nil, fmt.Errorf("unexpected request %s %s", req.Method, req.URL)
		}
		switch req.URL.Path {
		case "/wd/hub/status":
			return automationResponse(http.StatusOK, strings.NewReader(`{"value":{"ready":true}}`)), nil
		case "/status":
			return automationResponse(http.StatusNotFound, strings.NewReader(`{}`)), nil
		case "/wd/hub/sessions":
			reply := `{"value":[]}`
			if sessions.Load() {
				reply = `{"value":[{"id":"uia2-test-id"}]}`
			}
			return automationResponse(http.StatusOK, strings.NewReader(reply)), nil
		case "/wd/hub/session/uia2-test-id/source":
			if !sessions.Load() {
				return nil, errors.New("source requested without a session")
			}
			return automationResponse(http.StatusOK, bytes.NewReader(source)), nil
		default:
			return nil, fmt.Errorf("unexpected request %s", req.URL)
		}
	})
	server, err := a.StartAutomation(ctx, d, AutomationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stopTestAutomation(t, server) })

	if _, err := a.CallDeviceTool(ctx, d, "snapshot", nil); err == nil || err.Error() != "the Appium session's UiAutomator2 server has no session yet" {
		t.Fatalf("snapshot with no UiAutomator2 session: %v", err)
	}
	sessions.Store(true)
	limit := a.cfg.SnapshotBytes
	a.cfg.SnapshotBytes = 128
	if _, err := a.CallDeviceTool(ctx, d, "snapshot", nil); err == nil || !strings.Contains(err.Error(), "response exceeds 128 bytes") {
		t.Fatalf("oversized UiAutomator2 response: %v", err)
	}
	a.cfg.SnapshotBytes = limit
	raw, err := a.CallDeviceTool(ctx, d, "snapshot", map[string]any{"json": true})
	if err != nil {
		t.Fatal(err)
	}
	var res struct {
		Content           []struct{ Text string }
		StructuredContent androidUITree
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatal(err)
	}
	tree := res.StructuredContent
	if len(res.Content) != 1 || !strings.Contains(res.Content[0].Text, `Button text="From UiAutomator2"`) ||
		tree.Package != "demo" || tree.Rot != 90 || len(tree.Nodes) != 2 {
		t.Fatalf("invalid UiAutomator2 snapshot: %s", raw)
	}
	button := tree.Nodes[1]
	if button.Parent != 0 || button.Ref == "" || button.Class != "android.widget.Button" || button.Bounds != [4]int{100, 200, 300, 400} {
		t.Fatalf("invalid UiAutomator2 button: %+v", button)
	}
	if _, err := a.CallDeviceTool(ctx, d, "tap", map[string]any{"ref": button.Ref}); err != nil {
		t.Fatal(err)
	}
	if input := androidInputs(t, root); input != "input tap 200 300\n" {
		t.Fatalf("tap by UiAutomator2 ref: %q", input)
	}
	if _, err := os.Stat(filepath.Join(root, "dumps")); !os.IsNotExist(err) {
		t.Fatalf("snapshot ran uiautomator dump while UiAutomator2 was active: %v", err)
	}
	stopTestAutomation(t, server)
	if text := androidSnapshotText(t, a, d); !strings.Contains(text, "Open & go") {
		t.Fatalf("snapshot after stopping UiAutomator2 did not return the adb hierarchy: %q", text)
	}
}
