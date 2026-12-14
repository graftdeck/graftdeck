package backend

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestX86SimTestUsesSessionDeviceAndExportsOnlyReportFiles(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is required by the x86sim backend")
	}
	ws := t.TempDir()
	project := filepath.Join(ws, "project ' with spaces")
	if err := os.MkdirAll(filepath.Join(project, "Example.xcodeproj"), 0700); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(ws, "fake x86sim")
	writeAndroidFile(t, bin, []byte(`#!/bin/sh
set -eu
[ "$PWD" = "$TEST_PROJECT" ] || exit 90
case "$1" in
--version)
    echo "x86Sim $X86SIM_FAKE_VERSION (Darling 9cf1344c38d7f791, userns mode)"
    exit 0
    ;;
dev)
    test "$2" = env
    echo "export GD_DEV_ENV='from dev env'"
    exit 0
    ;;
tool)
    if [ "$3 $4 $5 $6" = '-project Example.xcodeproj -list -json' ]; then
        echo '{"project":{"name":"Example","schemes":["Other","Example"]}}'
        exit 0
    fi
    test "$2 $3 $4 $5" = 'xcodebuild test -destination platform=iOS Simulator,name=leased-phone'
    test "$6 $7 $8" = '-parallel-testing-enabled NO -resultBundlePath'
    report="$9.x86sim"
    test "${10} ${11}" = "-derivedDataPath $WANT_DD"
    test "${12}" = -scheme
    test "${13}" = "$WANT_SCHEME"
    shift 13
    if [ -n "$WANT_TARGET" ]; then test "$1" = "-only-testing:$WANT_TARGET"; shift; fi
    test "$GD_DEV_ENV" = 'from dev env'
    test "$X86SIM_XCTEST_PLATFORMS" = "$HOME/.swiftpm/swift-sdks/darwin.artifactbundle/Developer/Platforms"
    if [ "$X86SIM_FAKE_VERSION" = 0.13.2 ]; then
        test "$*" = DEBUG_INFORMATION_FORMAT=dwarf
    else
        test "$#" = 0 # 0.13.3 signs around the dSYM itself
    fi
    if grep -q storeKitConfigurationFileReference "$TEST_PROJECT/Plans/App.xctestplan"; then exit 91; fi
    ;;
test)
    test "$2 $3 $5 $7 $8" = 'leased-phone --out --junit --parallel-workers 1'
    test "${9} ${10}" = "--app $TEST_PROJECT/Example.app"
    test "${11} ${12}" = "--ui-test-runner $TEST_PROJECT/ExampleUITests-Runner.app"
    report="$4"
    ;;
*) exit 90;;
esac
mkdir -p "$report/attachments/LoginTests.testLogin"
printf '%s' '<testsuite><testcase name="testLogin"><failure message="Bad credentials">LoginTests.swift:42: assertion failed</failure></testcase></testsuite>' >"$report/junit.xml"
printf '%s' "$RESULT_JSON" >"$report/results.json"
cp "$IMAGE" "$report/attachments/LoginTests.testLogin/screen.png"
ln -s "$IMAGE" "$report/attachments/LoginTests.testLogin/foreign.png"
mkfifo "$report/attachments/LoginTests.testLogin/wait.png"
printf 'failed test on leased-phone\n'
exit 1
`), 0700)
	var image bytes.Buffer
	image.WriteString("only bytes from the regular attachment")
	shot := filepath.Join(ws, "fixture")
	writeAndroidFile(t, shot, image.Bytes(), 0600)
	t.Setenv("IMAGE", shot)
	realProject, err := filepath.EvalSymlinks(project)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_PROJECT", realProject)
	// the Darwin SDK x86sim dev setup registered holds XCTest; x86sim's own sdks folder does not
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("X86SIM_XCTEST_PLATFORMS", "")
	if err := os.MkdirAll(filepath.Join(home, ".swiftpm/swift-sdks/darwin.artifactbundle/Developer/Platforms/iPhoneSimulator.platform/Developer/Library/Frameworks/XCTest.framework"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WANT_DD", x86DerivedData(home, filepath.Join(realProject, "Example.xcodeproj")))
	// a test plan that names a StoreKit configuration runs without it (x86sim's xcodebuild refuses the option)
	plan := filepath.Join(realProject, "Plans", "App.xctestplan")
	writeAndroidFile(t, plan, []byte(`{"defaultOptions":{"storeKitConfigurationFileReference":{"identifier":"../Shop.storekit"},"language":"tr"},"configurations":[{"name":"Smoke","options":{"storeKitConfigurationFileReference":{}}}],"version":1}`), 0600)
	t.Setenv("RESULT_JSON", `{"targets":[{"incomplete":false}]}`)
	t.Setenv("X86SIM_FAKE_VERSION", "0.13.2") // before x86sim/x86sim#356 and #357
	t.Setenv("WANT_SCHEME", "John's UI Tests")
	t.Setenv("WANT_TARGET", "LoginTests")
	shell := []string{"sh", "-c", "cd " + shellQuote(ws) + ` && exec sh -c "$1"`, "shell"}
	x := NewX86Sim([]string{bin}, shell, ws, time.Minute)
	x.ShellBin = "./" + filepath.Base(bin)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req := TestRequest{Session: "s", Run: "test-111", Workspace: realProject, Scheme: "John's UI Tests", Target: "LoginTests", MaxBytes: 4096}
	device := Device{ID: "leased-phone"}
	var log strings.Builder
	result, err := x.Test(ctx, device, req, &log)
	var exit TestVerdictExit
	if !errors.As(err, &exit) || exit.Code != 1 || len(result.Screenshots) != 1 || !bytes.Equal(result.Screenshots[0], image.Bytes()) ||
		!bytes.Contains(result.JUnit, []byte("LoginTests.swift:42")) || !strings.Contains(log.String(), "failed test on leased-phone") {
		t.Fatalf("output: %+v, err: %v, log: %q", result, err, log.String())
	}
	if _, statErr := os.Stat(filepath.Join(ws, "."+req.Run)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("engine report leaked: %v", statErr)
	}
	if b, err := os.ReadFile(plan); err != nil || bytes.Contains(b, []byte("storeKit")) || !bytes.Contains(b, []byte(`"language": "tr"`)) ||
		!strings.Contains(log.String(), filepath.Join("Plans", "App.xctestplan")+": runs without its StoreKit configuration") {
		t.Fatalf("test plan with StoreKit: %s, %v; log %q", b, err, log.String())
	}
	// x86sim 0.13.3 keeps the project's dSYM setting; its StoreKit handling misses XcodeGen's schemes, so the plan still
	// runs without StoreKit
	writeAndroidFile(t, plan, []byte(`{"defaultOptions":{"storeKitConfigurationFileReference":{"identifier":"../Shop.storekit"}},"version":1}`), 0600)
	t.Setenv("X86SIM_FAKE_VERSION", "0.13.3")
	log.Reset()
	req.Run = "test-112"
	if _, err := x.Test(ctx, device, req, &log); !errors.As(err, &exit) || exit.Code != 1 {
		t.Fatalf("test run on x86sim 0.13.3: %v; log %q", err, log.String())
	}
	if b, err := os.ReadFile(plan); err != nil || bytes.Contains(b, []byte("storeKit")) || !strings.Contains(log.String(), "runs without its StoreKit") {
		t.Fatalf("x86sim 0.13.3 StoreKit plan: %s, %v; log %q", b, err, log.String())
	}
	// without a scheme the run tests the project's own (named after the project), so its test plan applies: x86sim's
	// xcodebuild leaves the plan out without -scheme
	t.Setenv("WANT_SCHEME", "Example")
	t.Setenv("WANT_TARGET", "")
	log.Reset()
	req.Run, req.Scheme, req.Target = "test-113", "", ""
	if _, err := x.Test(ctx, device, req, &log); !errors.As(err, &exit) || exit.Code != 1 || !strings.Contains(log.String(), "testing scheme Example") {
		t.Fatalf("test run without a scheme: %v; log %q", err, log.String())
	}
	t.Setenv("X86SIM_FAKE_VERSION", "0.13.2")
	req.Run, req.Scheme, req.Target = "test-222", "", ""
	req.App, req.Bundle = "Example.app", "ExampleUITests-Runner.app"
	t.Setenv("RESULT_JSON", `{"targets":[{"incomplete":true}]}`)
	for _, app := range []string{req.App, req.Bundle} {
		if err := os.Mkdir(filepath.Join(realProject, app), 0700); err != nil {
			t.Fatal(err)
		}
	}
	result, err = x.Test(ctx, device, req, &log)
	if err == nil || !strings.Contains(err.Error(), "incomplete") || len(result.JUnit) == 0 {
		t.Fatalf("interrupted run lost its report or verdict: %+v %v", result, err)
	}
}

func TestX86SimTestStopsProcessGroupOnDeadline(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is required by the x86sim backend")
	}
	ws := t.TempDir()
	bin := filepath.Join(ws, "x86sim")
	// A 3 s deadline: with 1 s, a loaded machine (the full check with eight packages at once, 13 Dec 2026) had not
	// started the fake process yet when the deadline came, and the test failed on "fake process did not start".
	writeAndroidFile(t, bin, []byte(`#!/bin/sh
: >"$STARTED"
sleep 4
: >"$SURVIVED"
`), 0700)
	started, survived := filepath.Join(ws, "started"), filepath.Join(ws, "survived")
	t.Setenv("STARTED", started)
	t.Setenv("SURVIVED", survived)
	x := NewX86Sim([]string{bin}, []string{"sh", "-c"}, ws, time.Minute)
	x.ShellBin = bin
	start := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	var log strings.Builder
	_, err := x.Test(ctx, Device{ID: "leased-phone"}, TestRequest{Session: "s", Run: "test-123", Workspace: ws, MaxBytes: 4096}, &log)
	if err == nil || time.Since(start) > 3800*time.Millisecond {
		t.Fatalf("hung process did not reach its deadline: %v after %s", err, time.Since(start))
	}
	if _, err := os.Stat(started); err != nil {
		t.Fatalf("fake process did not start: %v", err)
	}
	<-time.After(time.Until(start.Add(4400 * time.Millisecond)))
	if _, err := os.Stat(survived); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("timed-out process kept running: %v", err)
	}
}
