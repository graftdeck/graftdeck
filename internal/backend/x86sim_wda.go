package backend

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/logx"
	"github.com/graftdeck/graftdeck/internal/store"
)

const (
	wdaScheme   = "WebDriverAgent.xcodeproj/xcshareddata/xcschemes/WebDriverAgentRunner.xcscheme"
	wdaProducts = "dd/Build/Products"
	wdaRunner   = "Debug-iphonesimulator/WebDriverAgentRunner-Runner.app"
	wdaTest     = "PlugIns/WebDriverAgentRunner.xctest"
	wdaBundleID = "com.facebook.WebDriverAgentRunner.xctrunner"
)

var (
	_                AutomationServer = (*X86Sim)(nil)
	x86simWDAVersion                  = regexp.MustCompile(`\b[0-9]+\.[0-9]+\.[0-9]+(?:[-+][0-9A-Za-z.-]+)?\b`)
)

type wdaApp struct {
	session string
	path    string
}

func (x *X86Sim) wdaAppReceipt(session string) string {
	if x.pool == nil || x.pool.stateDir == "" || !store.ValidID(session) {
		return ""
	}
	return filepath.Join(x.pool.stateDir, session, ".wda-app.json")
}

func (x *X86Sim) rememberWDAApp(ctx context.Context, d Device, app string) {
	if !filepath.IsAbs(app) || filepath.Ext(app) != ".app" {
		return
	}
	session := leaseSession(ctx)
	x.automationApps.Store(d.ID, wdaApp{session: session, path: app})
	if receipt := x.wdaAppReceipt(session); receipt != "" {
		if err := writeWDAAppReceipt(receipt, d.ID, app); err != nil {
			x.log.Warn("Could not record the WebDriverAgent target app", "event", "x86sim.wda.app_receipt", "device", d.ID, "err", err.Error())
		}
	}
}

type wdaAppReceipt struct {
	Device string `json:"device"`
	Path   string `json:"path"`
}

func writeWDAAppReceipt(name, device, app string) error {
	f, err := os.CreateTemp(filepath.Dir(name), ".wda-app-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	writeErr := json.NewEncoder(f).Encode(wdaAppReceipt{Device: device, Path: app})
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), name)
}

func (x *X86Sim) wdaTarget(ctx context.Context, d Device, runner string) string {
	session := leaseSession(ctx)
	var app string
	if receipt := x.wdaAppReceipt(session); receipt != "" {
		if f, err := os.Open(receipt); err == nil {
			var rec wdaAppReceipt
			err := json.NewDecoder(io.LimitReader(f, 64<<10)).Decode(&rec)
			f.Close()
			if err == nil && rec.Device == d.ID {
				app = rec.Path
			}
		}
	}
	if app == "" {
		if raw, ok := x.automationApps.Load(d.ID); ok {
			rec := raw.(wdaApp)
			if rec.session == session && (!x.ReusesDeviceName(d.ID) || session != "") {
				app = rec.path
			}
		}
	}
	if filepath.IsAbs(app) && filepath.Ext(app) == ".app" {
		if _, err := x.wdaShell(ctx, "find session app", "test -d "+shellQuote(app), nil); err == nil {
			return app
		}
	}
	return runner
}

func (x *X86Sim) StartAutomation(ctx context.Context, d Device, o AutomationOptions) (Automation, error) {
	return x.startWDA(ctx, d, o, listenWDAPort)
}

// stopLeftoverWDA ends a WebDriverAgent runner still on a pool phone that goes back to the pool. The WebDriver gateway
// stops its runner when the session ends, but one Graftdeck stopped without that (a crash, a kill) leaves running, and
// a pool phone stays booted between sessions of one organization: its runner would keep driving the phone for
// whoever reaches its port. Not running is the usual answer and is not an error.
func (x *X86Sim) stopLeftoverWDA(ctx context.Context, d Device) {
	if devicePlatform(d) != "ios" {
		return
	}
	stop, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := x.Terminate(stop, d, wdaBundleID); err != nil {
		x.log.Debug("no WebDriverAgent runner stopped at release", "event", "x86sim.wda.release_stop", "device", d.ID, "err", truncate(err.Error(), 200))
	}
}

// reserveFreePort asks for any free port, again when the one it got is taken meanwhile (as the main port does; a full
// check run under load met it: "reserving WebDriverAgent MJPEG port: address already in use", 15 Dec 2026).
func reserveFreePort(reserve func(int) (int, func() error, error)) (port int, release func() error, err error) {
	for range 3 {
		if port, release, err = reserve(0); !errors.Is(err, syscall.EADDRINUSE) {
			return port, release, err
		}
	}
	return 0, nil, err
}

func listenWDAPort(port int) (int, func() error, error) {
	listener, err := net.Listen("tcp4", net.JoinHostPort("0.0.0.0", strconv.Itoa(port)))
	if err != nil {
		return 0, nil, err
	}
	return listener.Addr().(*net.TCPAddr).Port, listener.Close, nil
}

func (x *X86Sim) startWDA(ctx context.Context, d Device, o AutomationOptions, reserve func(int) (int, func() error, error)) (Automation, error) {
	if err := validateAutomationPort(o.HostPort); err != nil {
		return Automation{}, err
	}
	if err := validBundleID(d.ID); err != nil {
		return Automation{}, err
	}
	if strings.HasPrefix(d.ID, "-") {
		return Automation{}, errors.New("invalid x86sim device ID")
	}
	if devicePlatform(d) != "ios" {
		return Automation{}, errors.New("WebDriverAgent requires an iOS simulator")
	}
	if leaseSession(ctx) == "" {
		// without it a pool phone's lease check accepts whichever session holds the phone now
		return Automation{}, errors.New("WebDriverAgent starts only for a session that holds the device's lease")
	}
	budget := config.Dur(x.automationConfig.StartTimeout)
	prepare, cancelPrepare := context.WithTimeout(ctx, budget)
	products, err := x.prepareWDA(prepare)
	cancelPrepare()
	if err != nil {
		return Automation{}, err
	}
	start, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	control, unlockDevice, err := x.poolDeviceContext(start, d.ID)
	if err != nil {
		return Automation{}, err
	}
	defer unlockDevice()
	deviceLock := filepath.Join(x.automationState, "device-"+d.ID+".lock")
	unlock, busy, err := store.TryLockFile(deviceLock)
	if err != nil {
		return Automation{}, err
	}
	if busy {
		return Automation{}, errors.New("WebDriverAgent is already starting or running on this device")
	}
	life := WithLeaseSession(ctx, leaseSession(control))
	result, err := x.launchWDA(control, life, d, o, products, reserve, unlock)
	if err != nil {
		unlock()
		return Automation{}, err
	}
	return result, nil
}

func (x *X86Sim) launchWDA(start, life context.Context, d Device, o AutomationOptions, products string,
	reserve func(int) (int, func() error, error), unlockDevice func()) (Automation, error) {
	target := x.wdaTarget(start, d, filepath.Join(products, wdaRunner))
	for attempt := 0; attempt < 3; attempt++ {
		port, release, err := reserve(o.HostPort)
		if err != nil {
			if o.HostPort == 0 && errors.Is(err, syscall.EADDRINUSE) {
				continue
			}
			return Automation{}, fmt.Errorf("reserving WebDriverAgent host port: %w", err)
		}
		portLock := filepath.Join(x.automationState, "port-"+strconv.Itoa(port)+".lock")
		unlockPort, busy, err := store.TryLockFile(portLock)
		if err != nil || busy {
			_ = release()
			if err != nil {
				return Automation{}, err
			}
			if o.HostPort != 0 {
				return Automation{}, fmt.Errorf("WebDriverAgent host port %d is in use", port)
			}
			continue
		}
		// WebDriverAgent also serves an MJPEG stream, on 9100 unless told otherwise: two iPhones on one host would
		// collide there, so each gets its own (a free port, as for the main one)
		mjpeg, releaseMJPEG, err := reserveFreePort(reserve)
		if err != nil {
			_ = release()
			unlockPort()
			return Automation{}, fmt.Errorf("reserving WebDriverAgent MJPEG port: %w", err)
		}
		_ = releaseMJPEG()
		result, err := x.launchWDAOnPort(start, life, d, products, target, port, mjpeg, release, unlockPort, unlockDevice)
		if err == nil {
			return result, nil
		}
		if o.HostPort != 0 || !strings.Contains(strings.ToLower(err.Error()), "address already in use") {
			return Automation{}, err
		}
		x.log.Warn("WebDriverAgent port was taken during startup", "event", "x86sim.wda.port_conflict", "device", d.ID, "port", port)
	}
	return Automation{}, errors.New("could not reserve a WebDriverAgent port after three attempts")
}

func (x *X86Sim) launchWDAOnPort(start, life context.Context, d Device, products, target string, port, mjpeg int,
	release func() error, unlockPort, unlockDevice func()) (Automation, error) {
	run, err := x.wdaShell(start, "create test run", "umask 077; mktemp -d "+shellQuote(filepath.Join(products, ".wda-XXXXXXXX")), nil)
	if err != nil {
		_ = release()
		unlockPort()
		return Automation{}, err
	}
	run = strings.TrimSpace(run)
	plan := run + ".xctestrun" // __TESTROOT__ is the directory containing this file
	remove := func(clean context.Context) error {
		_, err := x.wdaShell(clean, "remove test run", "exec "+androidWords("rm", "-rf", "--", run, plan), nil)
		return err
	}
	x.log.Info("Writing WebDriverAgent test run", "event", "x86sim.wda.xctestrun", "device", d.ID, "port", port, "target", target)
	_, err = x.wdaShell(start, "write test run", "umask 077; cat > "+shellQuote(plan), bytes.NewReader(wdaTestRun(target, port, mjpeg)))
	if err := errors.Join(err, release()); err != nil {
		unlockPort()
		return Automation{}, stopAutomationAfterFailure(life, remove, err)
	}

	x.log.Info("Starting WebDriverAgent XCTest", "event", "x86sim.wda.start", "device", d.ID, "port", port)
	process := runAutomationProcess(life, func(ctx context.Context) error {
		tail := &logx.Tail{Limit: 4096}
		cmd := "exec " + androidWords(x.shellBin(), "test", d.ID, "--xctestrun", plan, "--out", run,
			"--parallel-workers", "1", "--timeout", "86400")
		_, code, err := x.sh(ctx, cmd, nil, tail)
		x.log.Debug("WebDriverAgent XCTest exited", "event", "x86sim.wda.exit", "device", d.ID, "exit", code, "err", errString(err), "output", tail.String())
		return fmt.Errorf("x86sim test exited %d: %v: %s", code, err, tail.String())
	})
	ready := false
	stop := process.stopper(func(clean context.Context) error {
		defer unlockPort()
		if ready {
			defer unlockDevice()
		}
		if session := leaseSession(life); session != "" {
			clean = WithLeaseSession(clean, session)
		}
		x.log.Info("Stopping WebDriverAgent", "event", "x86sim.wda.stop", "device", d.ID, "port", port)
		terminate, cancel := context.WithTimeout(clean, 5*time.Second)
		terminateErr := x.Terminate(terminate, d, wdaBundleID)
		cancel()
		err := errors.Join(terminateErr, remove(clean))
		if err != nil {
			x.log.Warn("WebDriverAgent cleanup failed", "event", "x86sim.wda.cleanup", "device", d.ID, "err", err.Error())
		}
		return err
	})
	base := automationURL(port)
	x.log.Info("Waiting for WebDriverAgent status", "event", "x86sim.wda.poll", "device", d.ID, "port", port)
	if _, err := waitAutomation(start, process, x.automationHTTP, base); err != nil {
		x.log.Warn("WebDriverAgent startup failed", "event", "x86sim.wda.failed", "device", d.ID, "port", port, "err", err.Error())
		return Automation{}, stopAutomationAfterFailure(life, stop, err)
	}
	ready = true
	x.log.Info("WebDriverAgent ready", "event", "x86sim.wda.ready", "device", d.ID, "port", port)
	return Automation{BaseURL: base, Stop: stop}, nil
}

func (x *X86Sim) wdaShell(ctx context.Context, step, command string, input io.Reader) (string, error) {
	out, code, err := x.sh(ctx, command, input, nil)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err == nil && code != 0 {
		err = fmt.Errorf("exit %d: %s", code, tailStr(out, 600))
	}
	if err != nil {
		return "", fmt.Errorf("WebDriverAgent %s: %w", step, err)
	}
	return out, nil
}

func (x *X86Sim) prepareWDA(ctx context.Context) (string, error) {
	workspace, err := x.workspaceDir(ctx)
	if err != nil {
		return "", err
	}
	cfg := x.automationConfig
	pin, err := automationCacheKey(cfg)
	if err != nil {
		return "", err
	}
	out, err := x.wdaShell(ctx, "read x86sim version", "exec "+androidWords(x.shellBin(), "--version"), nil)
	if err != nil {
		return "", err
	}
	version := x86simWDAVersion.FindString(out)
	if version == "" || len(version) > 64 {
		return "", errors.New("x86sim did not report a usable version for the WebDriverAgent build cache")
	}
	cache := filepath.Join(workspace, ".automation", "wda", pin, "x86sim-"+version)
	products := filepath.Join(cache, wdaProducts)
	bundle := filepath.Join(products, wdaRunner, wdaTest)
	if err := os.MkdirAll(x.automationState, 0o700); err != nil {
		return "", err
	}
	if out, err := x.wdaShell(ctx, "check build cache", "if [ -d "+shellQuote(bundle)+" ]; then printf ready; fi", nil); err != nil {
		return "", err
	} else if out == "ready" {
		x.log.Info("Using cached WebDriverAgent build", "event", "x86sim.wda.build_cached", "wda", cfg.Version, "x86sim", version)
		return products, nil
	}

	x.log.Info("Preparing pinned WebDriverAgent source", "event", "x86sim.wda.cache", "wda", cfg.Version)
	source, err := cacheAutomationPackage(ctx, filepath.Join(x.automationState, "wda"), cfg, x.automationHTTP, wdaSourceFile,
		"WebDriverAgent.xcodeproj/project.pbxproj", wdaScheme)
	if err != nil {
		return "", fmt.Errorf("preparing WebDriverAgent source: %w", err)
	}
	deadline, _ := ctx.Deadline()
	// The engine-side lock also covers another Graftdeck process and survives
	// losing the command transport during a build.
	command := "exec " + androidWords("python3", "-c", buildWDA, cache, filepath.Base(source), x.shellBin(),
		wdaScheme, filepath.Join(wdaProducts, wdaRunner, wdaTest), strconv.FormatInt(deadline.UnixMilli(), 10))
	x.log.Info("Preparing WebDriverAgent build", "event", "x86sim.wda.build", "wda", cfg.Version, "x86sim", version)
	tail := &logx.Tail{Limit: 4096}
	if err := x.copyProject(ctx, source, command, tail); err != nil {
		return "", fmt.Errorf("building WebDriverAgent: %w: %s", err, tail.String())
	}
	x.log.Info("WebDriverAgent build available", "event", "x86sim.wda.build_ready", "wda", cfg.Version, "x86sim", version)
	return products, nil
}

func wdaSourceFile(name string) bool {
	tree, _, ok := strings.Cut(name, "/")
	if !ok {
		return false
	}
	switch tree {
	case "WebDriverAgent.xcodeproj", "Configurations", "PrivateHeaders", "WebDriverAgentLib",
		"WebDriverAgentRunner", "WebDriverAgentTests", "XCTWebDriverAgentLib":
		return true
	}
	return false
}

func wdaTestRun(target string, port, mjpeg int) []byte {
	var path bytes.Buffer
	_ = xml.EscapeText(&path, []byte(target))
	return fmt.Appendf(nil, `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>WebDriverAgentRunner</key><dict>
    <key>TestHostPath</key><string>__TESTROOT__/%s</string>
    <key>TestBundlePath</key><string>__TESTHOST__/%s</string>
    <key>UITargetAppPath</key><string>%s</string>
    <key>IsUITestBundle</key><true/>
    <key>EnvironmentVariables</key><dict><key>USE_PORT</key><string>%d</string><key>MJPEG_SERVER_PORT</key><string>%d</string><key>USE_IP</key><string>127.0.0.1</string></dict>
    <key>TestingEnvironmentVariables</key><dict><key>USE_PORT</key><string>%d</string><key>MJPEG_SERVER_PORT</key><string>%d</string><key>USE_IP</key><string>127.0.0.1</string></dict>
  </dict>
  <key>__xctestrun_metadata__</key><dict><key>FormatVersion</key><integer>1</integer></dict>
</dict></plist>
`, wdaRunner, wdaTest, path.String(), port, mjpeg, port, mjpeg)
}

// copyProject streams only the previously verified and selected source files.
// The x86sim builder and its paths live on the engine, which can be a container.
const buildWDA = `
import fcntl, os, pathlib, shutil, signal, subprocess, sys, tempfile, time, xml.etree.ElementTree as xml
cache, source, binary, scheme, product, deadline = sys.argv[1:]
cache = pathlib.Path(cache)
deadline = int(deadline) / 1000
binary = shutil.which(binary)
if not binary:
    sys.exit("x86sim is missing from the engine shell")
binary = os.path.abspath(binary)
os.umask(0o077)
cache.parent.mkdir(parents=True, exist_ok=True)
def remaining():
    left = deadline - time.time()
    if left <= 0:
        sys.exit("WebDriverAgent build deadline exceeded")
    return left
def build(cwd):
    tree = xml.parse(cwd / scheme)
    for parent in tree.iter():
        for action in parent.findall("PostActions"):
            parent.remove(action)
    tree.write(cwd / scheme, encoding="utf-8", xml_declaration=True)
    args = [binary, "tool", "xcodebuild", "-project", "WebDriverAgent.xcodeproj", "-scheme", "WebDriverAgentRunner",
            "-destination", "generic/platform=iOS Simulator", "-derivedDataPath", str(cwd / "dd"),
            "CODE_SIGNING_ALLOWED=NO", "build-for-testing"]
    limit = remaining()
    with subprocess.Popen(["bash", "-c", 'wda_env=$("$1" dev env) && eval "$wda_env" && shift && exec "$@"', "wda-build", binary, *args],
                          cwd=cwd, stdin=subprocess.DEVNULL, start_new_session=True) as p:
        try:
            code = p.wait(timeout=limit)
        except (subprocess.TimeoutExpired, KeyboardInterrupt):
            try:
                os.killpg(p.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            p.wait()
            raise
        if code:
            sys.exit(code)
with tempfile.TemporaryDirectory(prefix=".build-", dir=cache.parent) as staging:
    subprocess.run(["tar", "-xf", "-", "-C", staging], check=True, timeout=remaining())
    with open(str(cache) + ".lock", "a") as lock:
        while True:
            try:
                fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
                break
            except BlockingIOError:
                time.sleep(min(0.1, remaining()))
        if (cache / product).is_dir():
            sys.exit(0)
        cwd = pathlib.Path(staging) / source
        build(cwd)
        if not (cwd / product).is_dir():
            sys.exit("x86sim build did not produce the WebDriverAgent runner and its test bundle")
        if cache.exists():
            shutil.rmtree(cache)
        cwd.rename(cache)
`
