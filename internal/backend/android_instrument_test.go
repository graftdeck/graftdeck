package backend

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const rawInstrumentation = `INSTRUMENTATION_STATUS: class=com.example.LoginTest
INSTRUMENTATION_STATUS: current=1
INSTRUMENTATION_STATUS: id=AndroidJUnitRunner
INSTRUMENTATION_STATUS: numtests=3
INSTRUMENTATION_STATUS: test=acceptsCredentials
INSTRUMENTATION_STATUS_CODE: 1
INSTRUMENTATION_STATUS: class=com.example.LoginTest
INSTRUMENTATION_STATUS: test=acceptsCredentials
INSTRUMENTATION_STATUS: stream=.
INSTRUMENTATION_STATUS_CODE: 0
INSTRUMENTATION_STATUS: class=com.example.LoginTest
INSTRUMENTATION_STATUS: test=rejectsCredential
INSTRUMENTATION_STATUS_CODE: 1
INSTRUMENTATION_STATUS: class=com.example.LoginTest
INSTRUMENTATION_STATUS: test=rejectsCredential
INSTRUMENTATION_STATUS: stack=java.lang.AssertionError: expected <invalid> but was <empty>
    at org.junit.Assert.fail(Assert.java:89)
    at com.example.LoginTest.rejectsCredential(LoginTest.kt:42)
INSTRUMENTATION_STATUS: stream=F
INSTRUMENTATION_STATUS_CODE: -2
INSTRUMENTATION_STATUS: class=com.example.LoginTest
INSTRUMENTATION_STATUS: test=requiresCamera
INSTRUMENTATION_STATUS_CODE: -3
INSTRUMENTATION_RESULT: stream=
Time: 0.120
FAILURES!!!
Tests run: 3,  Failures: 1
INSTRUMENTATION_CODE: -1
`

func TestParseInstrumentation(t *testing.T) {
	suite, err := parseInstrumentation(strings.ReplaceAll(rawInstrumentation, "\n", "\r\n"), time.Second)
	if err != nil || suite.Time != .120 || suite.Tests != 3 || suite.Failures != 1 || suite.Skipped != 1 {
		t.Fatalf("instrumentation: %+v, %v", suite, err)
	}
	failure := suite.Cases[1].Failure
	if failure == nil || failure.File != "LoginTest.kt" || failure.Line != 42 ||
		!strings.Contains(failure.Message, "expected <invalid>") || !strings.Contains(failure.Detail, "Assert.java") {
		t.Fatalf("test failure: %+v", failure)
	}
	for name, raw := range map[string]string{
		"truncated":   strings.Split(rawInstrumentation, "INSTRUMENTATION_RESULT:")[0],
		"runner died": strings.Replace(rawInstrumentation, "INSTRUMENTATION_RESULT: stream=", "INSTRUMENTATION_RESULT: shortMsg=Process crashed", 1),
		"wrong count": strings.Replace(rawInstrumentation, "numtests=3", "numtests=4", 1),
		"cancelled":   strings.Replace(rawInstrumentation, "INSTRUMENTATION_CODE: -1", "INSTRUMENTATION_CODE: 0", 1),
		"no cases":    "INSTRUMENTATION_CODE: -1",
		"second run":  rawInstrumentation + rawInstrumentation,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseInstrumentation(raw, time.Second); err == nil {
				t.Fatal("incomplete output passed")
			}
		})
	}
}

func instrumentationAPK(t *testing.T, dest, pkg string) {
	t.Helper()
	fixture, err := zip.OpenReader("../projects/testdata/android.apk")
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Close()
	manifest, err := fixture.Open("AndroidManifest.xml")
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(manifest)
	manifest.Close()
	if err != nil || !bytes.Contains(data, []byte(testPackage)) || len(pkg) != len(testPackage) {
		t.Fatalf("fixture manifest does not have the expected UTF-8 package: %v", err)
	}
	var out bytes.Buffer
	zw := zip.NewWriter(&out)
	w, err := zw.Create("AndroidManifest.xml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(bytes.ReplaceAll(data, []byte(testPackage), []byte(pkg))); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	writeAndroidFile(t, dest, out.Bytes(), 0600)
}

func TestAndroidRunsInstrumentedTestsOnItsVerifiedTransport(t *testing.T) {
	if _, err := exec.LookPath("unzip"); err != nil {
		t.Skip("unzip is required to read the fake APK manifest")
	}
	a, root := androidFixture(t)
	d := startFakeAndroid(t, a, "instrument", "Phone")
	const testPkg = "com.example.grafttest"
	const component = testPkg + "/androidx.test.runner.AndroidJUnitRunner"
	const instrument = "'am' 'instrument' '-w' '-r' "
	original := androidWords(a.cfg.ADB...)
	wrapper := filepath.Join(root, "adb-instrument")
	script := `#!/bin/sh
set -eu
if [ "$1" = -t ]; then
    test "$2" = 1
    case "$3" in
    install) test "$4 $5" = '-r -t'; test -f "$6"; printf '%s\n' "${6##*/}" >> "$CALLS"; echo Success; exit;;
    get-state) echo offline; exit;;
    shell) case "$4" in
        ` + shellQuote(androidWords("pm", "list", "instrumentation", testPackage)) + `)
            echo "instrumentation:unrelated/Runner (target=` + testPackage + `)"
            echo "instrumentation:` + component + ` (target=` + testPackage + `)"
            exit;;
        ` + shellQuote(instrument) + `*)
            printf '%s\n' "$4" >> "$CALLS"
            [ -z "${SILENT:-}" ] || exit 255
            cat "$RAW"
            exit;;
        esac;;
    esac
fi
exec ` + original + ` "$@"
`
	writeAndroidFile(t, wrapper, []byte(script), 0700)
	a.cfg.ADB = []string{wrapper}
	raw, calls := filepath.Join(root, "raw"), filepath.Join(root, "instrument-calls")
	writeAndroidFile(t, raw, []byte(rawInstrumentation), 0600)
	t.Setenv("RAW", raw)
	t.Setenv("CALLS", calls)
	dir := filepath.Join(root, "uploaded project's apps")
	instrumentationAPK(t, filepath.Join(dir, "app.apk"), testPackage)
	instrumentationAPK(t, filepath.Join(dir, "test.apk"), testPkg)
	req := TestRequest{Session: "instrument", Workspace: dir, App: "app.apk", Bundle: "test.apk", MaxBytes: 4096}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var log strings.Builder
	result, err := a.Test(ctx, d, req, &log)
	if err != nil || !strings.Contains(string(result.JUnit), `failures="1" skipped="1" time="0.12"`) ||
		!strings.Contains(string(result.JUnit), `file="LoginTest.kt" line="42"`) ||
		!strings.Contains(log.String(), "INSTRUMENTATION_CODE: -1") {
		t.Fatalf("test: %v, %s, log %s", err, result.JUnit, log.String())
	}
	const installs = "app.apk\ntest.apk\n"
	const unfiltered = installs + instrument + "'" + component + "'\n"
	if data, _ := os.ReadFile(calls); string(data) != unfiltered {
		t.Fatalf("unexpected install/run order: %q", data)
	}
	// am instrument that ends at once without a word (exit 255 on the test PC): the error says what ADB reports then
	t.Setenv("SILENT", "1")
	if _, err := a.Test(ctx, d, req, io.Discard); err == nil || !strings.Contains(err.Error(), "without any output; ADB then reported the device as offline") {
		t.Fatalf("silent instrumentation: %v", err)
	}
	t.Setenv("SILENT", "")
	writeAndroidFile(t, calls, []byte(unfiltered), 0600)
	req.Component = testPkg + "/Runner;echo"
	if _, err := a.Test(ctx, d, req, io.Discard); err == nil || !strings.Contains(err.Error(), "component") {
		t.Fatalf("accepted an unsafe component: %v", err)
	}
	req.Component, req.App, req.Bundle = "", "", ""
	a.cfg.SourceBuilds = "off"
	if _, err := a.Test(ctx, d, req, io.Discard); err == nil || !strings.Contains(err.Error(), "source_builds") {
		t.Fatalf("source-build policy was bypassed: %v", err)
	}

	a.cfg.SourceBuilds = "on"
	a.cfg.SDKDir = filepath.Join(root, "sdk")
	writeAndroidFile(t, filepath.Join(a.cfg.SDKDir, "platforms", "platform"), nil, 0600)
	writeAndroidFile(t, filepath.Join(a.cfg.SDKDir, "licenses", "android-sdk-license"), []byte("accepted"), 0600)
	appOutput := filepath.Join(dir, "app/build/outputs/apk/debug/app.apk")
	testOutput := filepath.Join(dir, "app/build/outputs/apk/androidTest/debug/test.apk")
	instrumentationAPK(t, appOutput, testPackage)
	instrumentationAPK(t, testOutput, testPkg)
	// another module's test APK (as architecture-samples' shared-test makes): the app's own module's one is taken
	instrumentationAPK(t, filepath.Join(dir, "shared-test/build/outputs/apk/androidTest/debug/shared-test.apk"), "com.example.sharedtes")
	gradle := `#!/bin/sh
set -eu
[ "$1 $2" = '--no-daemon --build-cache' ] && [ $# = 3 ]
printf '%s\n' "$3" >> "$CALLS"
case "$3" in assembleDebug|:app:assembleAndroidTest) ;; *) exit 9;; esac
`
	writeAndroidFile(t, filepath.Join(dir, "gradlew"), []byte(gradle), 0700)
	if _, err := a.Test(ctx, d, req, io.Discard); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(calls)
	const builds = "assembleDebug\n:app:assembleAndroidTest\n"
	if string(data) != unfiltered+builds+unfiltered {
		t.Fatalf("unexpected source run: %s", data)
	}

	for _, mode := range []struct {
		name, app, bundle, builds string
	}{
		{name: "prebuilt", app: "app.apk", bundle: "test.apk"},
		{name: "source", builds: builds},
	} {
		t.Run(mode.name, func(t *testing.T) {
			for _, filter := range []struct{ name, target, extra string }{
				{"class", "com.example.LoginTest", "'-e' 'class' 'com.example.LoginTest' "},
				{"method", "com.example.LoginTest$Nested#répond", "'-e' 'class' 'com.example.LoginTest$Nested#répond' "},
				{"package dot", "com.example.", "'-e' 'package' 'com.example' "},
				{"package wildcard", "com.example.*", "'-e' 'package' 'com.example' "},
			} {
				t.Run(filter.name, func(t *testing.T) {
					writeAndroidFile(t, calls, nil, 0600)
					req := req
					req.App, req.Bundle, req.Target = mode.app, mode.bundle, filter.target
					ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
					defer cancel()
					if _, err := a.Test(ctx, d, req, io.Discard); err != nil {
						t.Fatal(err)
					}
					got, err := os.ReadFile(calls)
					want := mode.builds + installs + instrument + filter.extra + "'" + component + "'\n"
					if err != nil || string(got) != want {
						t.Fatalf("calls = %q, want %q (read error: %v)", got, want, err)
					}
				})
			}
		})
	}
}

func TestAndroidRejectsInvalidTestOptions(t *testing.T) {
	a := &Android{}
	for _, target := range []string{
		"com.example.Test;", "com.example.Test ", "com.example.Test\n", "com.example.Test\x00",
		".Test", "com..Test", "com.1Test", "com.example.Test#", "com.example.Test##method",
		"com.example.Test#another.method", "com.example.Test#1method", "com.example.Test#method.*",
		".*", "com.example..*", "com.example*", "com.*.Test",
	} {
		if _, err := a.Test(t.Context(), Device{}, TestRequest{Target: target}, io.Discard); err == nil ||
			!strings.Contains(err.Error(), "invalid Android test target") {
			t.Errorf("target %q: want invalid target error, got %v", target, err)
		}
	}
	if _, err := a.Test(t.Context(), Device{}, TestRequest{Scheme: "Debug", Target: "com.example.Test"}, io.Discard); err == nil ||
		!strings.Contains(err.Error(), "Leave scheme empty") {
		t.Errorf("want Android scheme error, got %v", err)
	}
}

func TestAppModuleFindsTheGradleModuleOfTheApp(t *testing.T) {
	for app, want := range map[string]string{
		"/ws/app/build/outputs/apk/debug/app-debug.apk":             "app",
		"/ws/feature/login/build/outputs/apk/debug/login-debug.apk": "feature/login",
		"/ws/build/outputs/apk/debug/root-debug.apk":                "",
		"/elsewhere/app/build/outputs/apk/debug/app-debug.apk":      "",
		"/ws/bad name/build/outputs/apk/debug/app.apk":              "",
	} {
		if got := appModule("/ws", app); got != want {
			t.Errorf("appModule(%q) = %q, want %q", app, got, want)
		}
	}
}
