package session

import (
	"context"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/graftdeck/graftdeck/internal/backend"
)

// A failed test is named for a run of its own as each engine's target takes it: Android's class#method, iOS's
// TestTarget/Class/method (the module from the report's class, else the run's own target); a test it cannot name
// precisely is not retried, with why.
func TestRetryTarget(t *testing.T) {
	for _, tc := range []struct {
		engine, runTarget string
		f                 TestFailure
		want, why         string
	}{
		{"android", "", TestFailure{Class: "com.example.LoginTest", Test: "badPassword"}, "com.example.LoginTest#badPassword", ""},
		{"android", "", TestFailure{Class: "LoginTest", Test: "badPassword"}, "", "full class name"},
		{"x86sim", "", TestFailure{Class: "AppTests.LoginTests", Test: "testBadPassword"}, "AppTests/LoginTests/testBadPassword", ""},
		{"x86sim", "AppTests/LoginTests", TestFailure{Class: "LoginTests", Test: "testBadPassword"}, "AppTests/LoginTests/testBadPassword", ""},
		{"x86sim", "AppTests/LoginTests", TestFailure{Class: "LoginTests", Test: "loadsTwoPages()"}, "AppTests/LoginTests/loadsTwoPages()", ""},
		{"x86sim", "", TestFailure{Class: "LoginTests", Test: "testBadPassword"}, "", "names no test target"},
		{"x86sim", "", TestFailure{Class: "AppTests.LoginTests", Test: "test bad; rm -rf"}, "", "cannot be run alone"},
		{"x86sim", "", TestFailure{Class: "WUWTVTests (setup)", Test: "x"}, "", "cannot be run alone"},
	} {
		got, why := retryTarget(tc.engine, tc.runTarget, tc.f)
		if got != tc.want || (tc.why == "") != (why == "") || tc.why != "" && !strings.Contains(why, tc.why) {
			t.Errorf("%s %q %+v = %q, %q; want %q, %q", tc.engine, tc.runTarget, tc.f, got, why, tc.want, tc.why)
		}
	}
}

// retry_failed runs each failed test again alone: one that passes counts as passed and is listed as flaky, one that
// keeps failing stays failed after every attempt, and the first run's JUnit report is kept.
func TestTestRunRetriesFailedTests(t *testing.T) {
	const first = `<testsuite>
  <testcase classname="AppTests.LoginTests" name="testOpens"/>
  <testcase classname="AppTests.LoginTests" name="testFlaky"><failure message="timing"/></testcase>
  <testcase classname="AppTests.LoginTests" name="testBroken"><failure message="broken"/></testcase>
</testsuite>`
	var mu sync.Mutex
	var targets []string
	b := &scriptedTestBackend{run: func(_ context.Context, req backend.TestRequest, _ io.Writer) (backend.TestOutput, error) {
		mu.Lock()
		targets = append(targets, req.Target)
		mu.Unlock()
		switch req.Target {
		case "AppTests/LoginTests/testFlaky":
			return backend.TestOutput{JUnit: []byte(`<testsuite><testcase classname="AppTests.LoginTests" name="testFlaky"/></testsuite>`)}, nil
		case "AppTests/LoginTests/testBroken":
			return backend.TestOutput{JUnit: []byte(`<testsuite><testcase classname="AppTests.LoginTests" name="testBroken"><failure message="broken"/></testcase></testsuite>`)}, backend.TestVerdictExit{Code: 65}
		}
		return backend.TestOutput{JUnit: []byte(first)}, backend.TestVerdictExit{Code: 65}
	}}
	m := newTestManager(t, b)
	s := up(t, m)
	result, err := m.Test(t.Context(), agent, s.ID, TestOptions{RetryFailed: 2}, nil)
	if err != nil {
		t.Fatalf("a run with a failing test is a completed run: %v", err)
	}
	if result.Passed != 2 || result.Failed != 1 || result.Flaky != 1 || len(result.Failures) != 1 || result.Failures[0].Test != "testBroken" {
		t.Fatalf("result after retries: %+v", result)
	}
	if len(result.Retries) != 2 || result.Retries[0] != (TestRetry{Class: "AppTests.LoginTests", Test: "testFlaky", Attempts: 1, Passed: true}) ||
		result.Retries[1] != (TestRetry{Class: "AppTests.LoginTests", Test: "testBroken", Attempts: 2}) {
		t.Fatalf("retries: %+v", result.Retries)
	}
	if strings.Join(targets, ",") != ",AppTests/LoginTests/testFlaky,AppTests/LoginTests/testBroken,AppTests/LoginTests/testBroken" {
		t.Fatalf("runs: %q", targets)
	}
	if result.JUnit == "" {
		t.Fatal("the first run's JUnit report was not kept")
	}

	// without retry_failed nothing runs again; a value out of range is refused before anything runs
	targets = nil
	if result, _ := m.Test(t.Context(), agent, s.ID, TestOptions{}, nil); result.Failed != 2 || len(result.Retries) != 0 || len(targets) != 1 {
		t.Fatalf("run without retries: %+v, runs %q", result, targets)
	}
	targets = nil
	if _, err := m.Test(t.Context(), agent, s.ID, TestOptions{RetryFailed: 4}, nil); err == nil || !strings.Contains(err.Error(), "retry_failed") || len(targets) != 0 {
		t.Fatalf("retry_failed 4: %v, runs %q", err, targets)
	}
}
