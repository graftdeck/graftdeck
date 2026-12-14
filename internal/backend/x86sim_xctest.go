package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/store"
)

// Put each run's output in a fresh directory. A build or engine log can name any
// path, so no paths printed by those commands are used to fetch artifacts.
func (x *X86Sim) Test(ctx context.Context, d Device, req TestRequest, log io.Writer) (TestOutput, error) {
	if !store.ValidID(req.Run) || !filepath.IsAbs(req.Workspace) || req.Component != "" {
		return TestOutput{}, errors.New("x86sim tests require a synced iOS workspace")
	}
	if strings.HasPrefix(req.Scheme, "-") || strings.HasPrefix(req.Target, "-") {
		return TestOutput{}, errors.New("invalid test scheme or target")
	}
	var app, bundle string
	if req.App != "" {
		if !safeTestPath(req.App) || filepath.Ext(req.App) != ".app" || req.Scheme != "" {
			return TestOutput{}, errors.New("a prebuilt iOS test requires a simulator .app and has no scheme")
		}
		app = filepath.Join(req.Workspace, req.App)
		if req.Bundle != "" {
			if !safeTestPath(req.Bundle) || !strings.HasSuffix(req.Bundle, "-Runner.app") && filepath.Ext(req.Bundle) != ".xctest" {
				return TestOutput{}, errors.New("test_bundle must name an XCUITest -Runner.app or a logic .xctest bundle")
			}
			bundle = filepath.Join(req.Workspace, req.Bundle)
		}
	} else if req.Bundle != "" {
		return TestOutput{}, errors.New("test_bundle applies to prebuilt app uploads")
	}

	ws, err := x.workspaceDir(ctx)
	if err != nil {
		return TestOutput{}, err
	}
	report := filepath.Join(ws, "."+req.Run)
	control, unlock, err := x.poolDeviceContext(ctx, d.ID)
	if err != nil {
		return TestOutput{}, err
	}
	// Bound the engine process on its host as well as the connection to it.
	// The connection can go away while the test process is still running.
	deadline, ok := control.Deadline()
	if !ok || control.Err() != nil {
		unlock()
		return TestOutput{}, errors.New("x86sim tests require an active deadline")
	}
	// Let the supervisor stop the process group before its transport times out.
	// Keep it a child of the shell: canceling a local command kills the shell.
	cutoff := deadline.Add(-min(x.waitDelay(), time.Until(deadline)/10))
	limit := strconv.FormatInt(req.MaxBytes, 10)
	command := androidWords("python3", "-c", runX86Test, report, req.Workspace,
		strconv.FormatInt(cutoff.UnixMilli(), 10), x.shellBin(), d.ID, req.Scheme, req.Target, app, bundle, devicePlatform(d)) + "\nexit $?"
	_, code, runErr := x.sh(control, command, nil, log)
	if control.Err() != nil {
		runErr = control.Err()
	}
	cleanup := func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), x.waitDelay())
		defer cancel()
		_, code, err := x.sh(cleanup, "rm -rf -- "+shellQuote(report), nil, io.Discard)
		if err != nil || code != 0 {
			x.log.Warn("could not remove test output", "event", "x86sim.test.cleanup", "run", req.Run, "exit", code)
		}
	}
	if runErr != nil || code < 0 || code > 125 {
		// A broken connection cannot confirm the engine process exited.
		// Keep the release lock until its remote deadline on a reusable name.
		if x.ReusesDeviceName(d.ID) && time.Now().Before(deadline) {
			time.AfterFunc(time.Until(deadline), func() { unlock(); cleanup() })
		} else {
			unlock()
			cleanup()
		}
		if runErr != nil {
			return TestOutput{}, runErr
		}
		return TestOutput{}, fmt.Errorf("test host connection ended with status %d", code)
	}
	unlock()
	defer cleanup()
	encoded := poolOutput{limit: int(req.MaxBytes)}
	_, exportCode, err := x.sh(ctx, "exec "+androidWords("python3", "-c", exportX86Test, report, limit), nil, &encoded)
	var exported struct {
		JUnit       []byte
		Screenshots [][]byte
		Incomplete  bool
	}
	if err != nil || exportCode != 0 || encoded.truncated || json.Unmarshal(encoded.buf.Bytes(), &exported) != nil || len(exported.JUnit) == 0 {
		return TestOutput{}, fmt.Errorf("x86sim exited %d without a readable JUnit report within the configured limit; see the test log", code)
	}
	result := TestOutput{JUnit: exported.JUnit, Screenshots: exported.Screenshots}
	if exported.Incomplete {
		return result, errors.New("x86sim reported an incomplete test run; see the test log")
	}
	// Both entry points use a distinct exit status for a failed test. The caller
	// checks that JUnit actually has a failed case before accepting that verdict.
	if code != 0 {
		return result, TestVerdictExit{Code: code}
	}
	return result, nil
}

// The stand-in writes the test engine's own reports next to -resultBundlePath.
// Force a single destination and disable simulator cloning even if a plan asks
// for parallel testing, since a session owns just one simulator.
const runX86Test = projectDerivedData + `
import json, re, shutil, signal, subprocess, time
out, project, deadline, binary, phone, scheme, target, app, bundle, platform = sys.argv[1:]
deadline = int(deadline) / 1000
binary = shutil.which(binary)
if not binary:
    sys.exit("x86sim is missing from the engine shell")
binary = os.path.abspath(binary)
os.umask(0o077)
os.mkdir(out)
project = os.path.realpath(project)
os.chdir(project)
for item in (app, bundle):
    if item and (not os.path.isdir(item) or os.path.commonpath([project, os.path.realpath(item)]) != project):
        sys.exit("test bundle is outside the synced workspace or missing")
if app or (os.path.isfile("Package.swift") and not any(n.endswith((".xcodeproj", ".xcworkspace")) for n in os.listdir("."))):
    args = [binary, "test", phone, "--out", out, "--junit", os.path.join(out, "junit.xml"), "--parallel-workers", "1"]
    if bundle.endswith(".xctest"):
        args += ["--test-bundle", bundle]
    elif app:
        args += ["--app", app]
        if bundle:
            args += ["--ui-test-runner", bundle]
    else:
        if scheme:
            sys.exit("Swift package tests use a target; leave the Xcode scheme empty")
        args += ["--spm", project]
    if target:
        args += ["--only-testing", target]
else:
    # As session_run builds it: the same DerivedData folder (a test after a run reuses its build) and Swift Build's
    # toolchain from x86sim dev env (without it the test build stops at "'swift' not found on PATH").
    names = sorted(os.listdir("."))
    containers = [n for n in names if n.endswith(".xcworkspace") and os.path.isfile(os.path.join(n, "contents.xcworkspacedata"))]
    containers += [n for n in names if n.endswith(".xcodeproj") and os.path.isdir(n)]
    simulator = {"ios": "iOS Simulator", "tvos": "tvOS Simulator", "watchos": "watchOS Simulator", "xros": "visionOS Simulator"}[platform]
    args = [binary, "tool", "xcodebuild", "test", "-destination", "platform=" + simulator + ",name=" + phone,
            "-parallel-testing-enabled", "NO", "-resultBundlePath", os.path.join(out, "result.xcresult")]
    if containers:
        dd = os.path.join(os.path.expanduser("~"), "Library/Developer/Xcode/DerivedData", derived_name(os.path.join(project, containers[0])))
        args += ["-derivedDataPath", dd]
    if scheme:
        args += ["-scheme", scheme]
    if target:
        args += ["-only-testing:" + target]
    # Before x86sim 0.13.3 (x86sim/x86sim#357) its xcodebuild wrote a hosted test bundle's dSYM into the host app's
    # PlugIns folder, where signing the app at install failed ("__LINKEDIT isn't final Mach-O segment"): only an older
    # x86sim gets the tests built with the debug information in place (checked on 0.13.3 on the Windows test PC, 14 Dec
    # 2026: the dSYM in PlugIns, the tests installed and passed).
    def x86sim_version():
        # within the run's deadline; an x86sim that does not say its version gets the workarounds
        try:
            asked = subprocess.Popen([binary, "--version"], stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                                     stderr=subprocess.STDOUT, start_new_session=True)
        except OSError:
            return None
        try:
            said = asked.communicate(timeout=max(0, min(60, deadline - time.time())))[0].decode(errors="replace")
        except subprocess.TimeoutExpired:
            try:
                os.killpg(asked.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            asked.communicate()
            return None
        found = re.search(r"\b(\d+)\.(\d+)\.(\d+)\b", said)
        return tuple(int(n) for n in found.groups()) if found else None
    version = x86sim_version()
    old_x86sim = version is None or version < (0, 13, 3)
    if old_x86sim:
        args += ["DEBUG_INFORMATION_FORMAT=dwarf"]
    got = subprocess.Popen(["bash", "-c", 'out=$("$0" dev env) && eval "$out" && env -0', binary], stdin=subprocess.DEVNULL,
                           stdout=subprocess.PIPE, stderr=subprocess.PIPE, start_new_session=True)
    try:
        env, err = got.communicate(timeout=max(0, deadline - time.time()))
    except subprocess.TimeoutExpired:
        try:
            os.killpg(got.pid, signal.SIGKILL)
        except ProcessLookupError:
            pass
        got.communicate()
        sys.exit(124)
    if got.returncode == 0:
        os.environ.update(kv.split("=", 1) for kv in env.decode(errors="replace").split("\0") if "=" in kv)
    else:
        print("== x86sim dev env failed (%s): the tests build without Swift Build's environment" % err.decode(errors="replace").strip()[-300:], flush=True)
    # Without -scheme, x86sim's xcodebuild tests every target once and leaves the scheme's test plan out: its
    # configurations do not run, and a StoreKit option in it is reported as unsupported (x86sim 0.13.3, a plan with two
    # configurations on the Windows test PC, 14 Dec 2026). Xcode itself requires a scheme. Pick it as session_run
    # does: the scheme named after the project, else the first.
    if not scheme and containers:
        flag = "-workspace" if containers[0].endswith(".xcworkspace") else "-project"
        try:
            listed = subprocess.run([binary, "tool", "xcodebuild", flag, containers[0], "-list", "-json"], stdin=subprocess.DEVNULL,
                                    stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=max(1, min(120, deadline - time.time())))
            info = json.loads(listed.stdout)
        except (OSError, ValueError, subprocess.TimeoutExpired):
            info = {}
        schemes = [s for k in ("project", "workspace") for s in ((info if isinstance(info, dict) else {}).get(k) or {}).get("schemes") or [] if isinstance(s, str)]
        stem = os.path.splitext(containers[0])[0]
        scheme = stem if stem in schemes else (schemes[0] if schemes else "")
        if scheme:
            at = args.index("-derivedDataPath") + 2
            args[at:at] = ["-scheme", scheme]
            print("== testing scheme %s, the project's own (pass a scheme to test another)" % scheme, flush=True)
    # x86sim's xcodebuild refuses a test plan that names a StoreKit configuration ("unsupported test-plan option
    # 'storeKitConfigurationFileReference'"). 0.13.3 leaves the option out itself (x86sim/x86sim#356), but only when it
    # finds the scheme's plan, and it misses it in a scheme that XcodeGen wrote (default = "YES" before reference =;
    # checked on 0.13.3 on the Windows test PC, 14 Dec 2026; fix proposed in x86sim/x86sim#561): run the plan without
    # it, and say so
    for root, dirs, files in os.walk("."):
        dirs[:] = [d for d in dirs if not d.startswith(".") and d not in ("DerivedData", "build", "Pods", "node_modules")]
        for name in files:
            if not name.endswith(".xctestplan"):
                continue
            path = os.path.join(root, name)
            try:
                with open(path) as f:
                    plan = json.load(f)
            except (OSError, ValueError):
                continue
            options = [plan.get("defaultOptions")] + [c.get("options") for c in plan.get("configurations") or [] if isinstance(c, dict)]
            dropped = [o.pop("storeKitConfigurationFileReference") for o in options if isinstance(o, dict) and "storeKitConfigurationFileReference" in o]
            if dropped:
                with open(path, "w") as f:
                    json.dump(plan, f, indent=2)
                print("== %s: runs without its StoreKit configuration (x86sim's xcodebuild does not support it)" % os.path.normpath(path), flush=True)
# XCTest's own frameworks: x86sim test finds them in its sdks folder (x86sim test fetch-platform) or, from x86sim
# 0.13, in the Darwin SDK it registered; older releases also take X86SIM_XCTEST_PLATFORMS, pointed here at that SDK
xctest = "iPhoneSimulator.platform/Developer/Library/Frameworks/XCTest.framework"
if not os.environ.get("X86SIM_XCTEST_PLATFORMS") and not os.path.isdir(os.path.expanduser("~/.local/share/x86sim/sdks/" + xctest)):
    for sdk in ("~/.swiftpm", "~/.config/swiftpm"):
        platforms = os.path.expanduser(sdk + "/swift-sdks/darwin.artifactbundle/Developer/Platforms")
        if os.path.isdir(os.path.join(platforms, xctest)):
            os.environ["X86SIM_XCTEST_PLATFORMS"] = platforms
            break
def stop(signum, frame):
    raise InterruptedError()
for sig in (signal.SIGHUP, signal.SIGTERM, signal.SIGINT):
    signal.signal(sig, stop)
if time.time() >= deadline:
    sys.exit(124)
process = subprocess.Popen(args, stdin=subprocess.DEVNULL, start_new_session=True)
try:
    rc = process.wait(timeout=max(0, deadline - time.time()))
except (subprocess.TimeoutExpired, InterruptedError):
    try:
        os.killpg(process.pid, signal.SIGKILL)
    except ProcessLookupError:
        pass
    process.wait()
    rc = 124
sys.exit(rc if rc >= 0 else 128 - rc)
`

// Use only regular files from the fresh report, and never open symlinks or a
// FIFO emitted as an attachment. Export the originals under a shared budget.
const exportX86Test = `
import base64, json, os, stat, sys
root, remaining = sys.argv[1], int(sys.argv[2])
root = os.path.join(os.path.realpath(os.path.dirname(root)), os.path.basename(root))
payload = {"junit": "", "screenshots": [], "incomplete": False}
def read(path, limit):
    if limit <= 0 or os.path.realpath(path) != path:
        return b""
    try:
        fd = os.open(path, os.O_RDONLY | os.O_NONBLOCK | os.O_NOFOLLOW)
    except OSError:
        return b""
    with os.fdopen(fd, "rb") as f:
        st = os.fstat(fd)
        if not stat.S_ISREG(st.st_mode) or st.st_nlink != 1 or st.st_size > limit:
            return b""
        data = f.read(limit + 1)
        return data if len(data) <= limit else b""
def encode(path):
    global remaining
    data = read(path, max(0, (remaining - 4) // 4 * 3))
    if not data:
        return ""
    value = base64.b64encode(data).decode("ascii")
    remaining -= len(value) + 4
    return value
remaining -= len(json.dumps(payload))
for report in (os.path.join(root, "result.xcresult.x86sim"), root):
    junit = encode(os.path.join(report, "junit.xml"))
    if not junit:
        continue
    payload["junit"] = junit
    results = read(os.path.join(report, "results.json"), int(sys.argv[2]))
    if results:
        data = json.loads(results)
        if isinstance(data, dict):
            targets = data.get("targets")
            payload["incomplete"] = bool(data.get("incomplete")) or (isinstance(targets, list) and any(
                t.get("incomplete") for t in targets if isinstance(t, dict)))
    attachments = os.path.join(report, "attachments")
    if os.path.realpath(attachments) == attachments:
        for folder, dirs, files in os.walk(attachments):
            if remaining <= 4:
                break
            for name in files:
                if name.lower().endswith((".png", ".jpg", ".jpeg")):
                    value = encode(os.path.join(folder, name))
                    if value:
                        payload["screenshots"].append(value)
    break
print(json.dumps(payload))
`
