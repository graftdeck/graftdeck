package backend

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeMaestro stands in for bin/maestro: it checks the environment Graftdeck sets, records its arguments, prints the
// flow variables as Maestro prints a resolved inputText, writes a JUnit report and a screenshot where it was told, and
// exits 1 for a flow whose name has "fail" (Maestro's "a flow failed").
const fakeMaestro = `#!/bin/sh
[ "$MAESTRO_CLI_NO_ANALYTICS" = 1 ] && [ "$MAESTRO_DISABLE_UPDATE_CHECK" = true ] || { echo "analytics left on" >&2; exit 9; }
printf '%s\n' "$PWD" "$@" > "$MAESTRO_ARGS"
out= dbg= tod= flow=
while [ $# -gt 0 ]; do
  case "$1" in
    --output) out=$2; shift;;
    --debug-output) dbg=$2; shift;;
    --test-output-dir) tod=$2; shift;;
    -e) echo "inputText: ${2#*=}";  shift;;
    --) flow=$2; shift;;
  esac
  shift
done
echo "$dbg" > "$MAESTRO_DEBUG"
mkdir -p "$dbg/screenshots" "$tod/takeScreenshot" && printf 'PNG1' > "$dbg/screenshots/step-1.png" && printf 'PNG2' > "$tod/takeScreenshot/search.png"
case "$flow" in
  *broken*) echo "flow file could not be parsed: ${PASSWORD_ECHO:-}" >&2; exit 2;;
  *noreport*) echo "Unknown option: '-e'" >&2; exit 1;;
  *nodevice*) if [ ! -f "$MAESTRO_TRIED" ]; then touch "$MAESTRO_TRIED"; mkdir -p "$dbg"; echo "dadb: no device emulator-5554 in host:devices" > "$dbg/maestro.log"; echo "Device emulator-5554 was requested, but it is not connected."; exit 1; fi
    printf '%s\n' '<?xml version="1.0"?><testsuites><testsuite name="Test Suite" tests="1" failures="0"><testcase name="login" classname="login" time="1"/></testsuite></testsuites>' > "$out";;
  *fail*)
    printf '%s\n' '<?xml version="1.0"?><testsuites><testsuite name="Test Suite" tests="1" failures="1"><testcase name="login" classname="login" time="1.5"><failure>Assertion is false: "Welcome" is visible</failure></testcase></testsuite></testsuites>' > "$out"
    echo "1/1 Flow Failed"; exit 1;;
  *) printf '%s\n' '<?xml version="1.0"?><testsuites><testsuite name="Test Suite" tests="1" failures="0"><testcase name="login" classname="login" time="1.5"/></testsuite></testsuites>' > "$out"
    echo "1/1 Flow Passed";;
esac
`

func TestAndroidRunsMaestroFlows(t *testing.T) {
	a, root := androidFixture(t)
	d := startFakeAndroid(t, a, "maestro", "Phone")
	maestro := filepath.Join(root, "maestro dir", "maestro")
	writeAndroidFile(t, maestro, []byte(fakeMaestro), 0o700)
	argsFile, debugFile := filepath.Join(root, "maestro-args"), filepath.Join(root, "maestro-debug")
	t.Setenv("MAESTRO_ARGS", argsFile)
	t.Setenv("MAESTRO_DEBUG", debugFile)
	workspace := filepath.Join(root, "project space")
	writeAndroidFile(t, filepath.Join(workspace, "flows", "login.yaml"), []byte("appId: com.example\n---\n- launchApp\n"), 0o600)
	req := TestRequest{Session: "maestro", Workspace: workspace, Flow: "flows/login.yaml", MaxBytes: 1 << 20,
		Env: map[string]string{"PASSWORD": "hunter2-secret", "PIN": "12"}}
	ctx := t.Context()

	// off until an operator names the maestro command, and then only where source builds may run
	if _, err := a.Test(ctx, d, req, &strings.Builder{}); err == nil || !strings.Contains(err.Error(), "backend.android.maestro") {
		t.Fatalf("Maestro without a command: %v", err)
	}
	a.cfg.Maestro = maestro
	a.cfg.SourceBuilds = "off"
	if _, err := a.Test(ctx, d, req, &strings.Builder{}); err == nil || !strings.Contains(err.Error(), "source_builds") {
		t.Fatalf("Maestro where source builds are off: %v", err)
	}
	a.cfg.SourceBuilds = "on"

	var log strings.Builder
	out, err := a.Test(ctx, d, req, &log)
	if err != nil || !strings.Contains(string(out.JUnit), `<testcase name="login"`) || len(out.Screenshots) != 2 ||
		string(out.Screenshots[0])+string(out.Screenshots[1]) != "PNG1PNG2" {
		t.Fatalf("passing flow: %v, %s, %d screenshots", err, out.JUnit, len(out.Screenshots))
	}
	args, _ := os.ReadFile(argsFile)
	lines := strings.Split(strings.TrimSpace(string(args)), "\n")
	serial, _ := a.addresses.Load(d.ID)
	if lines[0] != workspace || lines[1] != "--device" || lines[2] != serial || lines[3] != "test" ||
		!strings.Contains(string(args), "\n-e\nPASSWORD=hunter2-secret\n-e\nPIN=12\n--\nflows/login.yaml") {
		t.Fatalf("maestro ran with %q", lines)
	}
	if strings.Contains(log.String(), "hunter2-secret") || !strings.Contains(log.String(), "inputText: [masked]") || !strings.Contains(log.String(), "1/1 Flow Passed") {
		t.Fatalf("test log: %s", log.String())
	}
	if dbg, _ := os.ReadFile(debugFile); len(dbg) == 0 {
		t.Fatal("maestro got no debug folder")
	} else if _, err := os.Stat(filepath.Dir(strings.TrimSpace(string(dbg)))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the run's folder was left behind: %v", err)
	}

	// a failed flow is a verdict with its report; a run with no report is an error that says why, masked
	req.Flow = "flows/fail.yaml"
	out, err = a.Test(ctx, d, req, &strings.Builder{})
	var verdict TestVerdictExit
	if !errors.As(err, &verdict) || verdict.Code != 1 || !strings.Contains(string(out.JUnit), "<failure>") {
		t.Fatalf("failing flow: %v, %s", err, out.JUnit)
	}
	req.Flow = "flows/broken.yaml"
	t.Setenv("PASSWORD_ECHO", "hunter2-secret")
	log.Reset()
	if _, err := a.Test(ctx, d, req, &log); err == nil || !strings.Contains(err.Error(), "no test report") || strings.Contains(err.Error()+log.String(), "hunter2") ||
		!strings.Contains(log.String(), "flow file could not be parsed: [masked]") {
		t.Fatalf("broken flow: %v, log %s", err, log.String())
	}
	// exit 1 is a failed flow only with a report: without one, what Maestro said is in the log and it is an error
	req.Flow = "flows/noreport.yaml"
	log.Reset()
	if _, err := a.Test(ctx, d, req, &log); errors.As(err, &verdict) || err == nil || !strings.Contains(log.String(), "Unknown option") {
		t.Fatalf("exit 1 without a report: %v, log %s", err, log.String())
	}

	// Maestro that does not find the device at first (seen twice on the test PC) is tried once more
	old := maestroDeviceRetry
	maestroDeviceRetry = time.Millisecond
	t.Cleanup(func() { maestroDeviceRetry = old })
	t.Setenv("MAESTRO_TRIED", filepath.Join(root, "maestro-tried"))
	req.Flow = "flows/nodevice.yaml"
	log.Reset()
	if out, err := a.Test(ctx, d, req, &log); err != nil || !strings.Contains(string(out.JUnit), `<testcase name="login"`) || !strings.Contains(log.String(), "running the flow again") ||
		!strings.Contains(log.String(), "adb listed at that moment:") {
		t.Fatalf("device not found at first: %v, log %s", err, log.String())
	}
	if devices, debug := a.maestroMissingEvidence(ctx, filepath.Join(root, "no-such-run")); devices == "" || debug != "" {
		t.Fatalf("evidence without a Maestro log: %q, %q", devices, debug)
	}
	run := filepath.Join(root, "maestro-run")
	writeAndroidFile(t, filepath.Join(run, "debug", "maestro.log"), []byte("dadb: no device emulator-5554 in host:devices\n"), 0o600)
	if _, debug := a.maestroMissingEvidence(ctx, run); !strings.Contains(debug, "dadb: no device emulator-5554") {
		t.Fatalf("Maestro's debug log was not read: %q", debug)
	}

	// a flow takes no instrumentation inputs, and its path and variables stay inside their limits
	for _, bad := range []TestRequest{
		{Flow: "flows/login.yaml", Target: "com.example.LoginTest"},
		{Flow: "../outside.yaml"},
		{Flow: "flows/login.yaml", Env: map[string]string{"1BAD": "x"}},
		{Flow: "flows/login.yaml", Env: map[string]string{"OK": "a\x00b"}},
	} {
		bad.Workspace, bad.MaxBytes = workspace, 1<<20
		if _, err := a.Test(ctx, d, bad, &strings.Builder{}); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

// The masker keeps a secret out of the log however the output is cut into writes, and leaves short values alone.
func TestMaestroLineMasker(t *testing.T) {
	var out strings.Builder
	m := newLineMasker(&out, []string{"hunter2-secret", "hunter2", "ab"})
	for _, piece := range []string{"typing hun", "ter2-sec", "ret now\nand hunter2 ", "again ab\nlast hunter2-se", "cret"} {
		if _, err := m.Write([]byte(piece)); err != nil {
			t.Fatal(err)
		}
	}
	m.Flush()
	if got := out.String(); got != "typing [masked] now\nand [masked] again ab\nlast [masked]" {
		t.Fatalf("masked: %q", got)
	}
}
