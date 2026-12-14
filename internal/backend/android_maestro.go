package backend

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/graftdeck/graftdeck/internal/logx"
	"io"
	"os/exec"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Maestro flows (https://maestro.dev) on an Android session's device: session_test {flow} runs `maestro test` on the
// engine host against the device's own adb serial and reads its JUnit report. Checked with Maestro 2.13.0 on the
// Windows test PC (14 Dec 2026, Cuttlefish, Android SDK 37): two flows on two devices at once each drove only their
// own device; the report is a <testsuites> document with one testcase per flow, a failing one with <failure>, and
// `--debug-output DIR --flatten-debug-output` puts the failure screenshot under DIR. Without --test-output-dir a
// flow's takeScreenshot went to the working directory (the session's workspace, removed with it).
// bin/maestro ends in `exec java`, so stopping the command stops Maestro.

// maestroDeviceRetry is the pause before a run Maestro ended for not finding the device is tried again.
var maestroDeviceRetry = 2 * time.Second

// maestroShots bounds the screenshots kept from one run, and maestroShotBytes each one.
const (
	maestroShots     = 10
	maestroShotBytes = 8 << 20
	maestroMaxVars   = 64
	maestroMaxValue  = 4096
	// maestroMaskMin: a shorter value is not masked in the log (it would hide ordinary text); a password is longer.
	maestroMaskMin = 4
)

var (
	maestroVarName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
	maestroOutDir  = regexp.MustCompile(`^/[A-Za-z0-9._/-]*/graftdeck-maestro\.[A-Za-z0-9]+$`)
)

// MaestroVars checks a flow's variables: names Maestro's ${NAME} can use, values that fit an argument.
func MaestroVars(env map[string]string) error {
	if len(env) > maestroMaxVars {
		return fmt.Errorf("at most %d flow variables", maestroMaxVars)
	}
	for name, value := range env {
		if !maestroVarName.MatchString(name) {
			return fmt.Errorf("flow variable %q: use letters, digits and _, starting with a letter or _", name)
		}
		if len(value) > maestroMaxValue || strings.ContainsRune(value, 0) {
			return fmt.Errorf("flow variable %s: at most %d bytes, no NUL", name, maestroMaxValue)
		}
	}
	return nil
}

func (a *Android) maestroTest(ctx context.Context, d Device, req TestRequest, log io.Writer) (TestOutput, error) {
	if a.cfg.Maestro == "" {
		return TestOutput{}, ErrUnsupported{"android", "Maestro flows",
			"set backend.android.maestro to the maestro command on the engine host (Maestro runs a flow's scripts there)"}
	}
	// runScript, evalScript and http in a flow run in Maestro's JavaScript engine on the engine host, and runFlow and
	// addMedia read files there: the same trust as running Gradle, so the same policy decides.
	if !a.sourceBuildsAllowed() {
		return TestOutput{}, ErrUnsupported{"android", "Maestro flows",
			"backend.android.source_builds does not permit running a flow's scripts on the engine host"}
	}
	if req.Scheme != "" || req.Target != "" || req.Bundle != "" || req.Component != "" {
		return TestOutput{}, errors.New("a Maestro flow takes flow, env and app; leave scheme, target, test_bundle and component empty")
	}
	flow := path.Clean(req.Flow)
	if !safeTestPath(flow) {
		return TestOutput{}, errors.New("flow must be a Maestro flow file or folder inside the upload or project")
	}
	if err := MaestroVars(req.Env); err != nil {
		return TestOutput{}, err
	}
	var app string
	var pkgs []string
	if req.App != "" {
		app = path.Join(req.Workspace, req.App)
		if !safeTestPath(req.App) || !strings.EqualFold(path.Ext(app), ".apk") {
			return TestOutput{}, errors.New("app must name an APK inside the upload")
		}
		pkg, err := a.testAPKPackage(ctx, app, req.MaxBytes)
		if err != nil {
			return TestOutput{}, err
		}
		pkgs = []string{pkg}
	}
	if _, err := a.installing(ctx, d, pkgs, func(transport string) error {
		if app == "" {
			return nil
		}
		out, err := a.output(ctx, "adb install APK for the flow", "exec "+a.adbArgs("-t", transport, "install", "-r", "-t", app))
		return adbSuccess("install", out, err)
	}); err != nil {
		return TestOutput{}, err
	}
	serial, ok := a.addresses.Load(d.ID)
	if !ok {
		return TestOutput{}, errors.New("Android session device has no ADB address")
	}
	dir, err := a.output(ctx, "make Maestro output folder", `exec mktemp -d "${TMPDIR:-/tmp}/graftdeck-maestro.XXXXXX"`)
	dir = strings.TrimSpace(dir)
	if err != nil || !maestroOutDir.MatchString(dir) {
		return TestOutput{}, errors.Join(errors.New("could not make a folder for Maestro's report"), err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.probeTimeout())
		defer cancel()
		_, _ = a.output(cleanup, "remove Maestro output folder", "exec rm -rf -- "+shellQuote(dir))
	}()

	names := make([]string, 0, len(req.Env))
	for name := range req.Env {
		names = append(names, name)
	}
	sort.Strings(names)
	args := []string{"--device", serial.(string), "test", "--no-ansi", "--format", "JUNIT", "--output", dir + "/report.xml",
		"--debug-output", dir + "/debug", "--flatten-debug-output", "--test-output-dir", dir + "/out"}
	var secrets []string
	for _, name := range names {
		args = append(args, "-e", name+"="+req.Env[name])
		secrets = append(secrets, req.Env[name])
	}
	args = append(args, "--", flow)
	// Maestro's analytics and update check would call its servers from the engine host on every run.
	command := "cd " + shellPath(req.Workspace) + " && exec env MAESTRO_CLI_NO_ANALYTICS=1 MAESTRO_DISABLE_UPDATE_CHECK=true " +
		"MAESTRO_CLI_ANALYSIS_NOTIFICATION_DISABLED=true " + shellPath(a.cfg.Maestro) + " " + androidWords(args...) + " 2>&1"
	var said bytes.Buffer
	masked := newLineMasker(io.MultiWriter(log, &said), secrets)
	fmt.Fprintf(log, "Running Maestro flow %s on %s\n", flow, serial)
	runErr := a.runCommand(ctx, "Maestro test", command, nil, masked, req.MaxBytes)
	masked.Flush()
	// Twice on the Windows test PC (14 Dec 2026), right after a session opened or its app was installed, Maestro ended
	// at once with "Device localhost:6521 was requested, but it is not connected." although Graftdeck's own adb check
	// had just seen that serial as a device. Why adb's list did not show it to Maestro then is not known: the device is
	// checked again and the run tried once more, and the event says it happened.
	if runErr != nil && strings.Contains(said.String(), "was requested, but it is not connected") && ctx.Err() == nil {
		// Not seen again in 5 runs right after an open on the Emulator (14 Dec 2026); both times were on Cuttlefish,
		// whose devices adb reaches over TCP. What adb listed and what Maestro logged at that moment go with the event,
		// so the next time says why.
		devices, debug := a.maestroMissingEvidence(ctx, dir)
		logx.For("android").Warn("Maestro did not find the device; trying again", "event", "android.maestro_device_missing", "device", d.ID, "serial", serial,
			"adb_devices", devices, "maestro_debug", debug)
		fmt.Fprintf(log, "adb listed at that moment:\n%s\n", devices)
		select {
		case <-ctx.Done():
		case <-time.After(maestroDeviceRetry):
		}
		if _, err := a.transport(ctx, d); err == nil && ctx.Err() == nil {
			fmt.Fprintf(log, "Maestro did not find %s; running the flow again\n", serial)
			said.Reset()
			runErr = a.runCommand(ctx, "Maestro test", command, nil, masked, req.MaxBytes)
			masked.Flush()
		}
	}
	var exit *exec.ExitError
	flowFailed := errors.As(runErr, &exit) && exit.ExitCode() == 1 // maestro's "a flow failed": the report says which
	if runErr != nil {
		runErr = errors.New(masked.mask(runErr.Error()))
	}
	report, err := a.capture(ctx, "read Maestro report", "exec cat -- "+shellQuote(dir+"/report.xml"), req.MaxBytes)
	if err != nil || len(bytes.TrimSpace(report)) == 0 {
		if ctx.Err() != nil {
			return TestOutput{}, ctx.Err()
		}
		return TestOutput{}, errors.Join(errors.New("Maestro wrote no test report; the test log says why"), runErr)
	}
	if flowFailed {
		runErr = TestVerdictExit{Code: 1}
	}
	var shots [][]byte
	list, err := a.output(ctx, "list Maestro screenshots",
		"exec find "+shellQuote(dir)+" -type f -name '*.png' -size -"+fmt.Sprint(maestroShotBytes/1024)+"k")
	if err != nil {
		fmt.Fprintln(log, "Maestro's pictures could not be listed")
	}
	files := strings.Fields(list)
	sort.Strings(files)
	for _, f := range files {
		if len(shots) == maestroShots || !strings.HasPrefix(f, dir+"/") {
			break
		}
		if png, err := a.capture(ctx, "read Maestro screenshot", "exec cat -- "+shellQuote(f), maestroShotBytes); err == nil {
			shots = append(shots, png)
		}
	}
	// the count only: a picture's file name can hold a flow variable's value (review of 14 Dec 2026)
	fmt.Fprintf(log, "Maestro pictures kept: %d\n", len(shots))
	return TestOutput{JUnit: report, Screenshots: shots}, runErr
}

// sourceBuildsAllowed is backend.android.source_builds' decision about running a project's code on the engine host.
func (a *Android) sourceBuildsAllowed() bool {
	return a.cfg.SourceBuilds == "on" || (a.cfg.SourceBuilds == "single-team" && a.singleOrganization != nil && a.singleOrganization() != "")
}

// lineMasker writes whole lines with each secret replaced, so a flow variable Maestro prints (inputText: ${PASSWORD}
// is shown resolved) never reaches the test log.
type lineMasker struct {
	w       io.Writer
	secrets [][]byte
	buf     []byte
}

func newLineMasker(w io.Writer, secrets []string) *lineMasker {
	m := &lineMasker{w: w}
	for _, s := range secrets {
		if len(s) >= maestroMaskMin {
			m.secrets = append(m.secrets, []byte(s))
		}
	}
	// the longest first, so a secret that contains another is masked whole
	sort.Slice(m.secrets, func(i, j int) bool { return len(m.secrets[i]) > len(m.secrets[j]) })
	return m
}

func (m *lineMasker) Write(p []byte) (int, error) {
	m.buf = append(m.buf, p...)
	for {
		i := bytes.IndexByte(m.buf, '\n')
		if i < 0 {
			// a very long line without a newline is written in pieces; keep the tail a secret could still span
			if keep := m.longest(); len(m.buf) > 64<<10+keep {
				cut := len(m.buf) - keep
				if _, err := m.w.Write(m.maskBytes(m.buf[:cut])); err != nil {
					return 0, err
				}
				m.buf = append(m.buf[:0], m.buf[cut:]...)
			}
			return len(p), nil
		}
		if _, err := m.w.Write(m.maskBytes(m.buf[:i+1])); err != nil {
			return 0, err
		}
		m.buf = append(m.buf[:0], m.buf[i+1:]...)
	}
}

// Flush writes what is left of the last line.
func (m *lineMasker) Flush() {
	if len(m.buf) > 0 {
		_, _ = m.w.Write(m.maskBytes(m.buf))
		m.buf = m.buf[:0]
	}
}

func (m *lineMasker) longest() int {
	if len(m.secrets) == 0 {
		return 0
	}
	return len(m.secrets[0])
}

func (m *lineMasker) maskBytes(b []byte) []byte {
	for _, s := range m.secrets {
		b = bytes.ReplaceAll(b, s, []byte("[masked]"))
	}
	return b
}

func (m *lineMasker) mask(s string) string { return string(m.maskBytes([]byte(s))) }

// maestroMissingEvidence: adb's device list and the end of Maestro's own debug log, bounded, for a run where Maestro did
// not find a device adb had just listed.
func (a *Android) maestroMissingEvidence(ctx context.Context, dir string) (devices, debug string) {
	probe, cancel := context.WithTimeout(ctx, a.probeTimeout())
	defer cancel()
	if out, err := a.output(probe, "adb devices", a.transports()); err != nil {
		devices = "adb devices failed: " + err.Error()
	} else {
		devices = truncate(strings.TrimSpace(out), 2048)
	}
	out, _ := a.output(probe, "read Maestro's debug log", "d="+shellQuote(dir+"/debug")+`; for f in "$d"/*.log; do [ -f "$f" ] && tail -n 40 -- "$f"; done; exit 0`)
	return devices, truncate(strings.TrimSpace(out), 4096)
}
