package backend

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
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
	original := androidWords(a.cfg.ADB...)
	wrapper := filepath.Join(root, "adb-instrument")
	script := `#!/bin/sh
set -eu
if [ "$1" = -t ]; then
    test "$2" = 1
    case "$3" in
    install) test "$4 $5" = '-r -t'; test -f "$6"; printf '%s\n' "${6##*/}" >> "$CALLS"; echo Success; exit;;
    shell) case "$4" in
        ` + shellQuote(androidWords("pm", "list", "instrumentation", testPackage)) + `)
            echo "instrumentation:unrelated/Runner (target=` + testPackage + `)"
            echo "instrumentation:` + component + ` (target=` + testPackage + `)"
            exit;;
        ` + shellQuote(androidWords("am", "instrument", "-w", "-r", component)) + `)
            printf '%s\n' instrument >> "$CALLS"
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
	if data, _ := os.ReadFile(calls); string(data) != "app.apk\ntest.apk\ninstrument\n" {
		t.Fatalf("unexpected install/run order: %q", data)
	}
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
	gradle := `#!/bin/sh
set -eu
[ "$1" = --no-daemon ]
printf '%s\n' "$2" >> "$CALLS"
case "$2" in assembleDebug|assembleAndroidTest) ;; *) exit 9;; esac
`
	writeAndroidFile(t, filepath.Join(dir, "gradlew"), []byte(gradle), 0700)
	if _, err := a.Test(ctx, d, req, io.Discard); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(calls)
	if got := strings.Fields(string(data)); !reflect.DeepEqual(got, []string{"app.apk", "test.apk", "instrument", "assembleDebug", "assembleAndroidTest", "app.apk", "test.apk", "instrument"}) {
		t.Fatalf("unexpected source run: %s", data)
	}
}
