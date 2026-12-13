package backend

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/logx"
	"github.com/graftdeck/graftdeck/internal/projects"
)

func (a *Android) Test(ctx context.Context, d Device, req TestRequest, log io.Writer) (TestOutput, error) {
	if req.Flow != "" {
		return a.maestroTest(ctx, d, req, log)
	}
	if req.Scheme != "" {
		return TestOutput{}, errors.New("Android tests use the debug variant. Leave scheme empty")
	}
	filter, err := androidTestFilter(req.Target)
	if err != nil {
		return TestOutput{}, err
	}
	app, tests := req.App, req.Bundle
	if app == "" {
		if tests != "" {
			return TestOutput{}, errors.New("open a prebuilt APK bundle or omit test_bundle to build from source")
		}
		res, err := a.Build(ctx, req.Session, d, req.Workspace, "", log)
		if err != nil {
			return TestOutput{}, err
		}
		// Build already checks the source-build policy. Check it again before the second Gradle invocation.
		if err := a.CheckBuildSource(ctx); err != nil {
			return TestOutput{}, err
		}
		// A multi-module project (Google's architecture-samples: app and shared-test) makes a test APK per module: build
		// and take the one of the module that made the app (13 Dec 2026: "must produce one test APK").
		module := appModule(req.Workspace, res.App)
		task := "assembleAndroidTest"
		if module != "" {
			task = ":" + strings.ReplaceAll(module, "/", ":") + ":assembleAndroidTest"
		}
		command := a.gradleCommand(req.Workspace, task)
		if err := a.stream(ctx, "Gradle assembleAndroidTest", command, log); err != nil {
			return TestOutput{}, err
		}
		products, err := a.output(ctx, "find instrumentation APK", a.buildProducts(req.Workspace))
		if err != nil {
			return TestOutput{}, err
		}
		var matches []string
		for name := range strings.SplitSeq(products, "\x00") {
			if strings.Contains(name, "/androidTest/") || strings.HasSuffix(name, "-androidTest.apk") {
				matches = append(matches, name)
			}
		}
		if module != "" && len(matches) > 1 {
			mine := matches[:0:0]
			for _, name := range matches {
				if strings.HasPrefix(path.Clean(name), module+"/build/outputs/apk/") {
					mine = append(mine, name)
				}
			}
			matches = mine
		}
		if len(matches) != 1 || !safeTestPath(path.Clean(matches[0])) {
			return TestOutput{}, fmt.Errorf("assembleAndroidTest must produce one test APK under build/outputs/apk for the app's module; found %d", len(matches))
		}
		app, tests = res.App, path.Join(req.Workspace, matches[0])
	} else {
		if !safeTestPath(app) || !safeTestPath(tests) || !strings.EqualFold(path.Ext(app), ".apk") || !strings.EqualFold(path.Ext(tests), ".apk") {
			return TestOutput{}, errors.New("an Android test bundle needs an app APK and test_bundle naming its test APK")
		}
		app, tests = path.Join(req.Workspace, app), path.Join(req.Workspace, tests)
	}

	appPackage, err := a.testAPKPackage(ctx, app, req.MaxBytes)
	if err != nil {
		return TestOutput{}, err
	}
	testPackage, err := a.testAPKPackage(ctx, tests, req.MaxBytes)
	if err != nil {
		return TestOutput{}, err
	}
	if appPackage == testPackage {
		return TestOutput{}, errors.New("app and instrumentation APKs must use different package names")
	}
	if req.Component != "" && !androidTestComponent(req.Component, testPackage) {
		return TestOutput{}, errors.New("component must name a runner in the test APK's package")
	}
	// Keep the verified transport across all commands; an ADB port may be assigned to another session after Down.
	transport, err := a.transport(ctx, d)
	if err != nil {
		return TestOutput{}, err
	}
	for _, pkg := range []string{appPackage, testPackage} {
		if err := a.notePhoneInstall(ctx, d.ID, transport, pkg); err != nil {
			return TestOutput{}, err
		}
	}
	for _, apk := range []string{app, tests} {
		command := "exec " + a.adbArgs("-t", transport, "install", "-r", "-t", apk)
		out, err := a.output(ctx, "adb install APK for tests", command)
		if err := adbSuccess("install", out, err); err != nil {
			return TestOutput{}, err
		}
	}
	out, err := a.output(ctx, "list instrumentation", a.guest(transport, "pm", "list", "instrumentation", appPackage))
	if err != nil {
		return TestOutput{}, err
	}
	var runners []string
	for line := range strings.SplitSeq(out, "\n") {
		component, target, ok := strings.Cut(strings.TrimPrefix(line, "instrumentation:"), " (target=")
		if ok && target == appPackage+")" && androidTestComponent(component, testPackage) &&
			(req.Component == "" || req.Component == component) {
			runners = append(runners, component)
		}
	}
	if len(runners) != 1 {
		return TestOutput{}, errors.New("expected one runner in the test APK targeting the app; specify component if there are several")
	}
	fmt.Fprintf(log, "Running %s\n", runners[0])
	var raw bytes.Buffer
	start := time.Now()
	args := append([]string{"instrument", "-w", "-r"}, filter...)
	command := a.guest(transport, "am", append(args, runners[0])...)
	err = a.runCommand(ctx, "run instrumentation", command, nil, io.MultiWriter(log, &raw), req.MaxBytes)
	suite, parseErr := parseInstrumentation(raw.String(), time.Since(start))
	if suite.Tests == 0 {
		if err != nil && strings.TrimSpace(raw.String()) == "" {
			// am instrument printed nothing and exited (255 once on the Windows test PC, 13 Dec 2026, while another
			// Emulator was being started and stopped on the same host; not seen again). Record what ADB says about the
			// device then, so the next one shows whether its connection had gone.
			err = errors.Join(err, a.instrumentationLost(ctx, transport, time.Since(start)))
		}
		return TestOutput{}, errors.Join(err, parseErr)
	}
	junit, xmlErr := xml.Marshal(suite)
	if xmlErr == nil {
		junit = append([]byte(xml.Header), junit...)
	}
	return TestOutput{JUnit: junit}, errors.Join(err, parseErr, xmlErr)
}

// instrumentationLost describes the device's ADB state after am instrument ended without a word, and logs it.
func (a *Android) instrumentationLost(ctx context.Context, transport string, ran time.Duration) error {
	probe, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.probeTimeout())
	defer cancel()
	state, stateErr := a.output(probe, "ADB device state", "exec "+a.adbArgs("-t", transport, "get-state"))
	devices, _ := a.output(probe, "ADB devices", "exec "+a.adbArgs("devices"))
	state = strings.TrimSpace(state)
	if stateErr != nil {
		state = "unknown (" + stateErr.Error() + ")"
	}
	logx.For("android").Warn("instrumentation ended without output", "event", "android.test.silent", "transport", transport,
		"ran_ms", ran.Milliseconds(), "adb_state", state, "adb_devices", strings.Join(strings.Fields(devices), " "))
	return fmt.Errorf("am instrument ended after %s without any output; ADB then reported the device as %s", ran.Round(time.Millisecond), state)
}

// Java identifiers can include Unicode letters, currency symbols, and connector punctuation.
const javaTestIdentifier = `[\pL\p{Nl}\p{Sc}\p{Pc}][\pL\p{Nl}\p{Sc}\p{Pc}\p{Nd}\p{Mc}\p{Mn}]*`
const javaTestName = javaTestIdentifier + `(?:\.` + javaTestIdentifier + `)*`

var (
	androidTestClass   = regexp.MustCompile(`^` + javaTestName + `(?:#` + javaTestIdentifier + `)?$`)
	androidTestPackage = regexp.MustCompile(`^` + javaTestName + `$`)
)

func androidTestFilter(target string) ([]string, error) {
	if target == "" {
		return nil, nil
	}
	if pkg, ok := strings.CutSuffix(strings.TrimSuffix(target, "*"), "."); ok && androidTestPackage.MatchString(pkg) {
		return []string{"-e", "package", pkg}, nil
	}
	if androidTestClass.MatchString(target) {
		return []string{"-e", "class", target}, nil
	}
	return nil, fmt.Errorf("invalid Android test target %q. Use a test class, Class#method, or a package ending in . or .*", target)
}

func (a *Android) testAPKPackage(ctx context.Context, apk string, limit int64) (string, error) {
	manifest, err := a.capture(ctx, "read APK manifest for tests", a.builtManifest(apk), limit)
	if err != nil {
		return "", err
	}
	info, err := projects.ParseAPKManifest(manifest)
	return info.BundleID, err
}

func androidTestComponent(component, pkg string) bool {
	p, class, ok := strings.Cut(component, "/")
	return ok && p == pkg && activityClass.MatchString(class)
}

var javaFrame = regexp.MustCompile(`(?m)^\s*at\s+([^\s(]+)\(([^():\n]+):([0-9]+)\)`)

// AndroidJUnitRunner reports each test separately from the final activity result.
// RESULT_OK (-1) at the end also occurs when assertions fail.
func parseInstrumentation(raw string, elapsed time.Duration) (testSuite, error) {
	suite := testSuite{Name: "Android instrumentation", Time: elapsed.Seconds()}
	type testID struct{ class, name string }
	pending := map[testID]bool{}
	var id testID
	var stack strings.Builder
	var code, expected int
	var haveFinal, broken, readingStack bool
	for line := range strings.SplitSeq(raw, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if haveFinal && strings.TrimSpace(line) != "" {
			broken = true
		}
		switch {
		case strings.HasPrefix(line, "INSTRUMENTATION_STATUS: "):
			readingStack = false
			key, value, _ := strings.Cut(strings.TrimPrefix(line, "INSTRUMENTATION_STATUS: "), "=")
			switch key {
			case "class":
				id.class = value
			case "test":
				id.name = value
			case "numtests":
				if n, err := strconv.Atoi(value); err == nil && n >= 0 {
					expected = n
				}
			case "stack":
				stack.WriteString(value)
				readingStack = true
			case "Error", "shortMsg":
				broken = true
			}
		case strings.HasPrefix(line, "INSTRUMENTATION_STATUS_CODE: "):
			status, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "INSTRUMENTATION_STATUS_CODE: ")))
			switch {
			case err != nil:
				broken = true
			case id.class == "" || id.name == "":
				broken = broken || status != 2 // additional runner progress can lack a test id
			case status == 1:
				pending[id] = true
			case status == 0 || status >= -4 && status <= -1:
				delete(pending, id)
				c := testCase{Class: id.class, Name: id.name}
				switch status {
				case -1, -2:
					detail := strings.TrimSpace(stack.String())
					message, _, _ := strings.Cut(detail, "\n")
					if message == "" {
						message = "Instrumentation reported a test failure"
					}
					f := testFailure{Message: message, Detail: detail}
					for _, frame := range javaFrame.FindAllStringSubmatch(detail, -1) {
						line, _ := strconv.Atoi(frame[3])
						if f.File == "" || strings.HasPrefix(frame[1], id.class+".") {
							f.File, f.Line = frame[2], line
						}
						if strings.HasPrefix(frame[1], id.class+".") {
							break
						}
					}
					c.Failure = &f
				case -3, -4:
					c.Skipped = &struct{}{}
				}
				suite.add(c)
			case status != 2:
				broken = true
			}
			id, readingStack = testID{}, false
			stack.Reset()
		case strings.HasPrefix(line, "INSTRUMENTATION_CODE: "):
			var err error
			code, err = strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "INSTRUMENTATION_CODE: ")))
			broken = broken || err != nil
			haveFinal, readingStack = true, false
		case strings.HasPrefix(line, "INSTRUMENTATION_FAILED:"), strings.HasPrefix(line, "INSTRUMENTATION_ABORTED:"),
			strings.HasPrefix(line, "INSTRUMENTATION_RESULT: shortMsg="):
			broken, readingStack = true, false
		case strings.HasPrefix(line, "INSTRUMENTATION_RESULT: "):
			readingStack = false
		case strings.HasPrefix(line, "Time: ") && !readingStack:
			if v, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimPrefix(line, "Time: ")), 64); err == nil && v >= 0 && v < float64(math.MaxInt64)/float64(time.Second) {
				suite.Time = v
			}
		case readingStack:
			stack.WriteByte('\n')
			stack.WriteString(line)
		}
	}
	if !haveFinal || code != -1 || broken || len(pending) != 0 || suite.Tests == 0 || expected != 0 && expected != suite.Tests {
		return suite, errors.New("instrumentation did not return a complete test run; see the test log")
	}
	return suite, nil
}

var gradleModulePath = regexp.MustCompile(`^[A-Za-z0-9_-]+(/[A-Za-z0-9_-]+)*$`)

// appModule is the Gradle module (its folder, relative to the project) whose build made the app APK, or "" for the root
// project or a path that does not look like one.
func appModule(workspace, app string) string {
	rel, ok := strings.CutPrefix(path.Clean(app), path.Clean(workspace)+"/")
	if !ok {
		return ""
	}
	module, _, found := strings.Cut(rel, "/build/outputs/apk/")
	if !found || !gradleModulePath.MatchString(module) {
		return ""
	}
	return module
}
