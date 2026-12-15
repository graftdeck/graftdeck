package backend

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
)

func TestWDAAutomationParallelStarts(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("the x86sim shell requires python3")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	fixture := t.TempDir()
	t.Setenv("WDA_FIXTURE", fixture)
	versionFile := filepath.Join(fixture, "version")
	writeAndroidFile(t, versionFile, []byte("x86Sim 0.13.3\n"), 0o600)
	bin, err := filepath.Abs("testdata/x86sim/wda.sh")
	if err != nil {
		t.Fatal(err)
	}
	workspace := filepath.Join(fixture, "engine ' state")
	x := NewX86Sim([]string{bin}, []string{"bash", "-c"}, workspace, time.Minute)
	x.ShellBin = bin

	tarball := automationTarball(t,
		automationTarEntry{name: "package/WebDriverAgent.xcodeproj/project.pbxproj", body: "test project"},
		automationTarEntry{name: "package/" + wdaScheme, body: `<Scheme><TestAction><PostActions>
<ExecutionAction scriptText="Embed app icon"/></PostActions><Testables/></TestAction>
<BuildAction><PostActions/><BuildActionEntries/><PostActions><ExecutionAction/></PostActions></BuildAction></Scheme>`},
		automationTarEntry{name: "package/unused.js", body: "ignored"})
	cfg := config.Default()
	cfg.Paths.Home = filepath.Join(fixture, "local state")
	cfg.Paths.Sessions = filepath.Join(cfg.Paths.Home, "sessions")
	cfg.Backend.X86Sim.Automation = automationFixtureConfig(tarball)
	x.ConfigurePool(cfg)
	x.ConfigureColdStarts(cfg)

	devices := map[string]string{"8123": "with-app", "8124": "without-app"}
	var downloads atomic.Int32
	x.automationHTTP = automationHTTPFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Scheme == "https" && req.URL.String() == cfg.Backend.X86Sim.Automation.DownloadURL() {
			downloads.Add(1)
			return automationResponse(http.StatusOK, bytes.NewReader(tarball)), nil
		}
		device := devices[req.URL.Port()]
		if device == "" || req.URL.Path != "/status" || req.URL.Hostname() != "127.0.0.1" {
			return nil, fmt.Errorf("unexpected request %s", req.URL)
		}
		// Stand in for WDA's HTTP server only after the real runner command path reached the fake.
		if _, err := os.Stat(filepath.Join(fixture, device+".pid")); err != nil {
			return automationResponse(http.StatusServiceUnavailable, strings.NewReader(`{"value":{"ready":false}}`)), nil
		}
		return automationResponse(http.StatusOK, strings.NewReader(`{"value":{"ready":true}}`)), nil
	})
	app := filepath.Join(workspace, "newest & relevant.app")
	device := Device{ID: "with-app"}
	session := WithLeaseSession(ctx, "wda-session")
	if err := os.MkdirAll(filepath.Join(cfg.Paths.Sessions, "wda-session"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(workspace, "previous.app"), app} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := x.Install(session, device, path); err != nil {
			t.Fatal(err)
		}
	}
	type result struct {
		device string
		port   string
		server Automation
		err    error
	}
	done := make(chan result, len(devices))
	var retries atomic.Int32
	for port, name := range devices {
		go func() {
			portNumber, _ := strconv.Atoi(port)
			start, finish := context.WithCancel(WithLeaseSession(ctx, "wda-session"))
			defer finish()
			requested := portNumber
			if name == "without-app" {
				requested = 0
			}
			server, err := x.startWDA(start, Device{ID: name}, AutomationOptions{HostPort: requested}, func(p int) (int, func() error, error) {
				if p == 0 {
					if retries.Add(1) == 1 {
						return 0, nil, syscall.EADDRINUSE
					}
					p = portNumber
				}
				return p, func() error { return nil }, nil
			})
			done <- result{device: name, port: port, server: server, err: err}
		}()
	}
	results := make([]result, 0, len(devices))
	for range devices {
		res := <-done
		results = append(results, res)
		if res.err == nil {
			t.Cleanup(func() { stopTestAutomation(t, res.server) })
		}
	}
	for _, res := range results {
		if res.err != nil || res.server.BaseURL != "http://127.0.0.1:"+res.port {
			t.Fatalf("%s: URL = %q, err = %v", res.device, res.server.BaseURL, res.err)
		}
	}
	if builds := readAutomationFile(t, filepath.Join(fixture, "builds")); strings.Count(builds, "\n") != 1 || downloads.Load() != 1 {
		t.Fatalf("parallel starts = %q, downloads = %d; want one build and one download", builds, downloads.Load())
	}
	// automatic allocations: the conflict and its retry for the start without a port, and each start's MJPEG port
	if retries.Load() != 4 {
		t.Errorf("automatic port allocation made %d attempts, want four (a conflict, its retry, two MJPEG ports)", retries.Load())
	}
	scheme := readAutomationFile(t, filepath.Join(fixture, "built.xcscheme"))
	if strings.Contains(scheme, "PostActions") || !strings.Contains(scheme, "<Testables") || !strings.Contains(scheme, "<BuildActionEntries") {
		t.Fatalf("build received the wrong scheme: %s", scheme)
	}
	for _, res := range results {
		run := readAutomationFile(t, filepath.Join(fixture, res.device+".xctestrun"))
		plan := strings.TrimSpace(readAutomationFile(t, filepath.Join(fixture, res.device+".plan")))
		// the runner is the UI target even when the session installed an app: x86sim reinstalls (restarts) the target
		target := filepath.Join(filepath.Dir(plan), wdaRunner)
		for _, field := range []string{
			"<key>TestHostPath</key><string>__TESTROOT__/" + wdaRunner + "</string>",
			"<key>TestBundlePath</key><string>__TESTHOST__/" + wdaTest + "</string>",
			"<key>IsUITestBundle</key><true/>",
			"<key>EnvironmentVariables</key><dict><key>USE_PORT</key><string>" + res.port + "</string>",
			"<key>TestingEnvironmentVariables</key><dict><key>USE_PORT</key><string>" + res.port + "</string>",
			"<key>FormatVersion</key><integer>1</integer>",
			"<key>MJPEG_SERVER_PORT</key><string>",
			"<key>USE_IP</key><string>127.0.0.1</string>", // WDA and its MJPEG server listen on loopback only
		} {
			if !strings.Contains(run, field) {
				t.Errorf("%s: missing %s in %s", res.device, field, run)
			}
		}
		_, targetXML, _ := strings.Cut(run, "<key>UITargetAppPath</key>")
		targetXML, _, _ = strings.Cut(targetXML, "</string>")
		var parsedTarget string
		if err := xml.Unmarshal([]byte(targetXML+"</string>"), &parsedTarget); err != nil || parsedTarget != target {
			t.Errorf("%s: target app = %q, err = %v, want %q", res.device, parsedTarget, err, target)
		}
		pid := automationPID(t, filepath.Join(fixture, res.device+".pid"))
		if err := syscall.Kill(pid, 0); err != nil {
			t.Fatalf("startup context cancellation killed %s: %v", res.device, err)
		}
		stopTestAutomation(t, res.server)
		assertAutomationExited(t, pid)
		if _, err := os.Stat(plan); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: xctestrun remains after Stop: %v", res.device, err)
		}
		// WebDriverAgent reads the location only with Always access
		if grants := readAutomationFile(t, filepath.Join(fixture, "privacy")); !strings.Contains(grants, res.device+" grant location-always "+wdaBundleID+"\n") {
			t.Errorf("%s: location access not granted to WebDriverAgent: %q", res.device, grants)
		}
		terminations := readAutomationFile(t, filepath.Join(fixture, "terminate"))
		if strings.Count(terminations, res.device+" "+wdaBundleID+"\n") != 1 {
			t.Errorf("runner termination for %s: %q", res.device, terminations)
		}
	}

	writeAndroidFile(t, versionFile, []byte("x86Sim 0.13.4\n"), 0o600)
	if _, err := x.prepareWDA(ctx); err != nil {
		t.Fatal(err)
	}
	if builds := readAutomationFile(t, filepath.Join(fixture, "builds")); strings.Count(builds, "\n") != 2 || downloads.Load() != 1 {
		t.Fatalf("changing x86sim version should rebuild cached source: builds = %q, downloads = %d", builds, downloads.Load())
	}
}

func readAutomationFile(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func automationPID(t *testing.T, name string) int {
	t.Helper()
	pid, err := strconv.Atoi(strings.TrimSpace(readAutomationFile(t, name)))
	if err != nil || pid < 1 {
		t.Fatalf("invalid process marker %s: %d, %v", name, pid, err)
	}
	return pid
}

func assertAutomationExited(t *testing.T, pid int) {
	t.Helper()
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("process %d still exists after Stop: %v", pid, err)
	}
}

func stopTestAutomation(t *testing.T, server Automation) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
	defer cancel()
	if err := server.Stop(ctx); err != nil {
		t.Errorf("stop automation: %v", err)
	}
}

func TestWDARefusesAStartWithoutALeaseSession(t *testing.T) {
	x := NewX86Sim([]string{"/nonexistent/x86sim"}, []string{"bash", "-c"}, t.TempDir(), time.Minute)
	_, err := x.startWDA(t.Context(), Device{ID: "gd556298531105-1"}, AutomationOptions{}, func(int) (int, func() error, error) {
		t.Fatal("a port was reserved for a start without a lease session")
		return 0, nil, nil
	})
	if err == nil || !strings.Contains(err.Error(), "lease") {
		t.Fatalf("start without a lease session: %v", err)
	}
}

func TestReserveFreePortRetriesATakenPort(t *testing.T) {
	calls := 0
	port, _, err := reserveFreePort(func(p int) (int, func() error, error) {
		if calls++; p != 0 {
			t.Fatalf("asked for port %d, want any (0)", p)
		}
		if calls == 1 {
			return 0, nil, syscall.EADDRINUSE
		}
		return 9200, func() error { return nil }, nil
	})
	if err != nil || port != 9200 || calls != 2 {
		t.Fatalf("port %d err %v after %d calls, want 9200 on the second", port, err, calls)
	}
	calls = 0
	if _, _, err := reserveFreePort(func(int) (int, func() error, error) { calls++; return 0, nil, syscall.EACCES }); !errors.Is(err, syscall.EACCES) || calls != 1 {
		t.Fatalf("another error: %v after %d calls, want it at once", err, calls)
	}
}
