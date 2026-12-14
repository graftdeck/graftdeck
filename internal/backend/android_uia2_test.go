package backend

import (
	"bytes"
	"context"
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

func TestUIA2AutomationInstallSkipAndStop(t *testing.T) {
	a, root := androidFixture(t)
	device := startFakeAndroid(t, a, "uia2-lifecycle", a.cfg.DefaultModel)
	tarball := automationTarball(t,
		automationTarEntry{name: "package/apks/appium-uiautomator2-server-v11.6.1.apk", body: "server APK"},
		automationTarEntry{name: "package/apks/appium-uiautomator2-server-debug-androidTest.apk", body: "test APK"})
	a.cfg.Automation = automationFixtureConfig(tarball)
	a.cfg.Automation.Version = "11.6.1"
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
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	for _, port := range []int{0, 8411} {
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
	}
	calls := readAutomationFile(t, filepath.Join(root, "calls"))
	if strings.Count(calls, "install -r -g ") != 2 || downloads.Load() != 1 {
		t.Errorf("expected one APK pair installed and one download over two starts, downloads %d, calls:\n%s", downloads.Load(), calls)
	}
	if strings.Count(calls, "shell 'am' 'force-stop' 'io.appium.uiautomator2.server'\n") != 2 ||
		strings.Count(calls, "forward --remove tcp:") != 2 {
		t.Errorf("expected one cleanup per start, calls:\n%s", calls)
	}
}

func TestUIA2AutomationStartupDeadline(t *testing.T) {
	a, root := androidFixture(t)
	d := startFakeAndroid(t, a, "uia2-timeout", a.cfg.DefaultModel)
	for _, pkg := range []string{uia2Package, uia2Package + ".test"} {
		writeAndroidFile(t, filepath.Join(root, pkg+"-1"), []byte(a.cfg.Automation.Version+"\n"), 0o600)
	}
	a.cfg.Automation.StartTimeout = "1250ms"
	a.automationHTTP = automationHTTPFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path != "/status" && req.URL.Path != "/wd/hub/status" {
			t.Errorf("unexpected request: %s", req.URL)
		}
		return automationResponse(http.StatusOK, strings.NewReader(`{"value":{"ready":false}}`)), nil
	})
	server, err := a.StartAutomation(t.Context(), d, AutomationOptions{})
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
