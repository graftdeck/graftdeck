package backend

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/uitree"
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

func TestPhysicalPhoneReleaseWaitsForUIA2Startup(t *testing.T) {
	a, root := physicalFixture(t, "AAA1 device 11 AAA1 o_a")
	tarball := configureAndroidUIA2Fixture(t, a, root)
	a.automationHTTP = automationHTTPFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() == a.cfg.Automation.DownloadURL() {
			return automationResponse(http.StatusOK, bytes.NewReader(tarball)), nil
		}
		return automationResponse(http.StatusOK, strings.NewReader(`{"value":{"ready":true}}`)), nil
	})
	ctx, cancel := context.WithTimeout(WithLeaseSession(orgCtx(t, "o_a"), "uia2-phone"), 12*time.Second)
	defer cancel()
	d, err := a.Create(ctx, "uia2-phone", Target{Device: "Pixel 8"})
	if err != nil {
		t.Fatal(err)
	}
	writeAndroidFile(t, filepath.Join(root, "uia2-forward-hold"), nil, 0o600)
	goOn := filepath.Join(root, "uia2-forward-go")
	t.Cleanup(func() { _ = os.WriteFile(goOn, nil, 0o600) })
	type result struct {
		server Automation
		err    error
	}
	done := make(chan result, 1)
	go func() {
		server, err := a.StartAutomation(ctx, d, AutomationOptions{})
		done <- result{server, err}
	}()
	for {
		if _, err := os.Stat(filepath.Join(root, "uia2-forward-started")); err == nil {
			break
		}
		select {
		case result := <-done:
			stopIfStarted(t, result.server)
			t.Fatalf("start did not reach ADB forward: %v", result.err)
		case <-ctx.Done():
			t.Fatal("start did not reach the held ADB forward")
		case <-time.After(20 * time.Millisecond):
		}
	}

	// Release uses a different Android instance and must wait on the phone's file lock.
	releaser := NewAndroid(a.cfg, a.state, false, 4096)
	closing, cancelClose := context.WithTimeout(ctx, 300*time.Millisecond)
	early := releaser.Release(closing, d)
	cancelClose()
	writeAndroidFile(t, goOn, nil, 0o600)
	select {
	case result := <-done:
		stopIfStarted(t, result.server)
		if !errors.Is(result.err, errAndroidLeaseEnded) || !errors.Is(early, context.DeadlineExceeded) {
			t.Errorf("release crossed startup: release = %v, start = %v", early, result.err)
		}
	case <-ctx.Done():
		t.Fatal("startup did not finish")
	}
	if err := releaser.Release(ctx, d); err != nil {
		t.Fatal(err)
	}
	if got := readAutomationFile(t, filepath.Join(root, "forwards")); got != "" {
		t.Fatalf("release left the UiAutomator2 forward: %q", got)
	}
	if _, err := os.Stat(filepath.Join(root, "uia2-force-stop-11")); err != nil {
		t.Fatalf("release did not stop UiAutomator2: %v", err)
	}
}

func stopIfStarted(t *testing.T, server Automation) {
	t.Helper()
	if server.Stop != nil {
		stopTestAutomation(t, server)
	}
}

func TestAndroidUIA2SnapshotWhileAutomationRuns(t *testing.T) {
	if state := os.Getenv("GRAFTDECK_TEST_UIA2_STATE"); state != "" {
		a := NewAndroid(config.AndroidSettings{SnapshotBytes: 4096, SnapshotWait: "1s"}, state, false, 4096)
		a.automationHTTP = automationHTTPFunc(func(req *http.Request) (*http.Response, error) {
			switch req.URL.String() {
			case "http://127.0.0.1:8211/wd/hub/sessions":
				return automationResponse(http.StatusOK, strings.NewReader(`{"value":[{"id":"uia2-test-id"}]}`)), nil
			case "http://127.0.0.1:8211/wd/hub/session/uia2-test-id/source":
				return automationResponse(http.StatusOK, strings.NewReader(`{"value":"<hierarchy/>"}`)), nil
			default:
				return nil, fmt.Errorf("unexpected child request %s", req.URL)
			}
		})
		ctx := WithLeaseSession(t.Context(), "uia2-snapshot")
		xml, running, err := a.readRunningUIA2Hierarchy(ctx, os.Getenv("GRAFTDECK_TEST_UIA2_DEVICE"))
		if err != nil || !running || string(xml) != "<hierarchy/>" {
			t.Fatalf("separate process could not read UiAutomator2: %q, %t, %v", xml, running, err)
		}
		return
	}
	a, root := androidUIFixture(t)
	tarball := configureAndroidUIA2Fixture(t, a, root)
	d := startFakeAndroid(t, a, "uia2-snapshot", "")
	ctx := WithLeaseSession(t.Context(), "uia2-snapshot")
	source, err := json.Marshal(map[string]string{"value": `<?xml version="1.0" encoding="UTF-8"?>
<hierarchy rotation="1">
  <android.widget.FrameLayout index="0" package="demo" class="android.widget.FrameLayout" bounds="[0,0][1080,2400]" displayed="true">
    <android.widget.Button index="0" package="demo" class="android.widget.Button" text="From UiAutomator2" resource-id="demo:id/open" clickable="true" bounds="[1,1][99,99]" displayed="false"/>
    <android.widget.Button index="0" package="demo" class="android.widget.Button" text="From UiAutomator2" resource-id="demo:id/open" clickable="true" enabled="true" bounds="[100,200][300,400]" displayed="true"/>
  </android.widget.FrameLayout>
</hierarchy>`})
	if err != nil {
		t.Fatal(err)
	}
	var sessions atomic.Bool
	var oversized atomic.Bool
	var reads atomic.Int32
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
			reads.Add(1)
			reply := `{"value":[]}`
			if sessions.Load() {
				reply = `{"value":[{"id":"uia2-test-id"}]}`
			}
			return automationResponse(http.StatusOK, strings.NewReader(reply)), nil
		case "/wd/hub/session/uia2-test-id/source":
			if !sessions.Load() {
				return nil, errors.New("source requested without a session")
			}
			if oversized.Load() {
				xml := "<hierarchy>" + strings.Repeat("<node/>", uitree.MaxTreeElements+1) + "</hierarchy>"
				return automationResponse(http.StatusOK, strings.NewReader(fmt.Sprintf(`{"value":%q}`, xml))), nil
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

	record := filepath.Join(a.state, "automation", d.ID+".uia2.json")
	saved, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	var endpoint uia2Server
	if err := json.Unmarshal(saved, &endpoint); err != nil || endpoint.Base != server.BaseURL || endpoint.Lease != "uia2-snapshot" {
		t.Fatalf("wrong shared endpoint: %q, %v", saved, err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	childCtx, cancelChild := context.WithTimeout(ctx, 5*time.Second)
	defer cancelChild()
	cmd := exec.CommandContext(childCtx, executable, "-test.run=^"+t.Name()+"$")
	cmd.Env = append(os.Environ(), "GRAFTDECK_TEST_UIA2_STATE="+a.state, "GRAFTDECK_TEST_UIA2_DEVICE="+d.ID)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("cross-process snapshot: %v\n%s", err, out)
	}
	// An independently constructed backend (as in standalone MCP) shares only the Android state directory.
	reader := NewAndroid(a.cfg, a.state, false, 4096)
	reader.automationHTTP = a.automationHTTP
	for _, lease := range []string{"", "other-lease"} {
		if _, err := reader.CallDeviceTool(WithLeaseSession(t.Context(), lease), d, "snapshot", nil); err == nil ||
			!strings.Contains(err.Error(), "different Android lease") {
			t.Fatalf("hierarchy read with lease %q: %v", lease, err)
		}
	}
	if got := reads.Load(); got != 0 {
		t.Fatalf("wrong or missing leases made %d HTTP requests", got)
	}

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
	oversized.Store(true)
	if raw, err := reader.CallDeviceTool(ctx, d, "snapshot", map[string]any{"json": true}); len(raw) != 0 ||
		err == nil || !strings.Contains(err.Error(), "5000 elements") {
		t.Fatalf("oversized UiAutomator2 hierarchy returned %d bytes and %v", len(raw), err)
	}
	oversized.Store(false)
	raw, err := reader.CallDeviceTool(ctx, d, "snapshot", map[string]any{"json": true})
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
		tree.Package != "demo" || tree.Rot != 90 || len(tree.Nodes) != 3 {
		t.Fatalf("invalid UiAutomator2 snapshot: %s", raw)
	}
	hidden, button := tree.Nodes[1], tree.Nodes[2]
	if hidden.Displayed || hidden.Ref != "" || strings.Count(res.Content[0].Text, "From UiAutomator2") != 1 {
		t.Fatalf("hidden duplicate was actionable: %+v, %s", hidden, res.Content[0].Text)
	}
	if button.Parent != 0 || button.Ref == "" || button.Class != "android.widget.Button" || button.Bounds != [4]int{100, 200, 300, 400} {
		t.Fatalf("invalid UiAutomator2 button: %+v", button)
	}
	if _, err := reader.CallDeviceTool(ctx, d, "tap", map[string]any{"ref": button.Ref}); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"From UiAutomator2", "id:demo:id/open"} {
		if _, err := reader.CallDeviceTool(ctx, d, "tap", map[string]any{"target": target}); err != nil {
			t.Fatal(err)
		}
	}
	if input := androidInputs(t, root); input != strings.Repeat("input tap 200 300\n", 3) {
		t.Fatalf("taps selected the wrong UiAutomator2 node: %q", input)
	}
	if _, err := os.Stat(filepath.Join(root, "dumps")); !os.IsNotExist(err) {
		t.Fatalf("snapshot ran uiautomator dump while UiAutomator2 was active: %v", err)
	}
	stopTestAutomation(t, server)
	if _, err := os.Stat(record); !os.IsNotExist(err) {
		t.Fatalf("Stop left its shared endpoint: %v", err)
	}
	writeAndroidFile(t, record, saved, 0o600) // a stale record from a process that exited without Stop
	if text := androidSnapshotText(t, reader, d); !strings.Contains(text, "Open & go") {
		t.Fatalf("snapshot after stopping UiAutomator2 did not return the adb hierarchy: %q", text)
	}
}

// A UiAutomator2 server says why it failed in the body of its answer. The error keeps the W3C error and message (not
// the stack trace), or the start of a body that is not JSON: the Emulator's HTTP 500 to a hierarchy read after
// fingerprint touches (Windows test PC, 14 and 15 Dec 2026) said nothing more, so its cause was never captured.
func TestUIA2FailedAnswerKeepsWhatTheServerSaid(t *testing.T) {
	for _, tc := range []struct{ body, want, not string }{
		{`{"value":{"error":"unknown error","message":"Could not get the hierarchy: DeadObjectException","stacktrace":"at io.appium.Hidden"}}`,
			"read the UiAutomator2 hierarchy: HTTP 500: unknown error Could not get the hierarchy: DeadObjectException", "io.appium.Hidden"},
		{"upstream connect error", "read the UiAutomator2 hierarchy: HTTP 500: upstream connect error", ""},
		{"", "Android could not read the UiAutomator2 hierarchy: HTTP 500", "exact"},
		{"\xff\xfe\x00", "Android could not read the UiAutomator2 hierarchy: HTTP 500", "exact"},
	} {
		client := &http.Client{Transport: automationHTTPFunc(func(*http.Request) (*http.Response, error) {
			return automationResponse(http.StatusInternalServerError, strings.NewReader(tc.body)), nil
		})}
		var source struct{ Value string }
		err := readUIA2Response(t.Context(), client, "http://127.0.0.1:8211/wd/hub/session/x/source", "read the UiAutomator2 hierarchy", 4096, &source)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("body %q: got %v, want it to contain %q", tc.body, err, tc.want)
		}
		if tc.not == "exact" && err.Error() != tc.want {
			t.Fatalf("body %q: got %q, want nothing after the status", tc.body, err)
		}
		if tc.not != "" && tc.not != "exact" && strings.Contains(err.Error(), tc.not) {
			t.Fatalf("body %q: %q should not carry %q", tc.body, err, tc.not)
		}
	}
}
