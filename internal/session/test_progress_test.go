package session

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/graftdeck/graftdeck/internal/backend"
)

const xctestStopped = `Test Suite 'All tests' started at 2026-12-13 00:06:30.000.
Test Case '-[DemoTests.LoginTests testLogin]' started.
Test Case '-[DemoTests.LoginTests testLogin]' passed (0.221 seconds).
Test Case '-[DemoTests.LoginTests testLogout]' started.
/src/DemoTests/LoginTests.swift:42: error: -[DemoTests.LoginTests testLogout] : XCTAssertTrue failed - The button did not draw
Test Case '-[DemoTests.LoginTests testLogout]' failed (1.020 seconds).
Test Case '-[DemoTests.FeedTests testOffline]' started.
Test Case '-[DemoTests.FeedTests testOffline]' skipped (0.005 seconds).
Test case 'FeedTests/loadsTwoPages()' passed on 'Clone 1 of iPhone 17 Pro' (0.004 seconds)
Test Case '-[DemoTests.FeedTests testSlow]' started.
`

const instrumentationStopped = `INSTRUMENTATION_STATUS: class=com.example.AddTaskTest
INSTRUMENTATION_STATUS: current=1
INSTRUMENTATION_STATUS: numtests=4
INSTRUMENTATION_STATUS: test=emptyTask_isNotSaved
INSTRUMENTATION_STATUS_CODE: 1
INSTRUMENTATION_STATUS: class=com.example.AddTaskTest
INSTRUMENTATION_STATUS: current=1
INSTRUMENTATION_STATUS: numtests=4
INSTRUMENTATION_STATUS: stream=.
INSTRUMENTATION_STATUS: test=emptyTask_isNotSaved
INSTRUMENTATION_STATUS_CODE: 0
INSTRUMENTATION_STATUS: class=com.example.AddTaskTest
INSTRUMENTATION_STATUS: test=validTask_isSaved
INSTRUMENTATION_STATUS_CODE: 1
INSTRUMENTATION_STATUS: class=com.example.AddTaskTest
INSTRUMENTATION_STATUS: stack=java.lang.AssertionError: expected:<1> but was:<0>
	at com.example.AddTaskTest.validTask_isSaved(AddTaskTest.kt:31)
INSTRUMENTATION_STATUS: test=validTask_isSaved
INSTRUMENTATION_STATUS_CODE: -2
INSTRUMENTATION_STATUS: class=com.example.AddTaskTest
INSTRUMENTATION_STATUS: test=ignored_test
INSTRUMENTATION_STATUS_CODE: -3
INSTRUMENTATION_STATUS: class=com.example.StatsTest
INSTRUMENTATION_STATUS: test=noTasks
INSTRUMENTATION_STATUS_CODE: 1
`

// writeInPieces feeds the output in small chunks that split lines, as an engine's pipe does.
func writeInPieces(t *testing.T, w io.Writer, s string) {
	t.Helper()
	for len(s) > 0 {
		n := min(7, len(s))
		if _, err := io.WriteString(w, s[:n]); err != nil {
			t.Fatal(err)
		}
		s = s[n:]
	}
}

func TestTestProgressReadsXCTestVerdicts(t *testing.T) {
	var p testProgress
	writeInPieces(t, &p, xctestStopped)
	var r TestResult
	p.fill(&r)
	if r.Passed != 2 || r.Failed != 1 || r.Skipped != 1 || !r.Partial {
		t.Fatalf("counts = %d passed, %d failed, %d skipped, partial %v; want 2, 1, 1, true", r.Passed, r.Failed, r.Skipped, r.Partial)
	}
	want := TestFailure{Class: "DemoTests.LoginTests", Test: "testLogout", Message: "XCTAssertTrue failed - The button did not draw",
		File: "/src/DemoTests/LoginTests.swift", Line: 42}
	if len(r.Failures) != 1 || r.Failures[0] != want {
		t.Fatalf("failures = %+v, want %+v", r.Failures, want)
	}
}

func TestTestProgressReadsInstrumentationVerdicts(t *testing.T) {
	var p testProgress
	writeInPieces(t, &p, strings.ReplaceAll(instrumentationStopped, "\n", "\r\n"))
	var r TestResult
	p.fill(&r)
	if r.Passed != 1 || r.Failed != 1 || r.Skipped != 1 {
		t.Fatalf("counts = %d passed, %d failed, %d skipped; want 1, 1, 1 (started tests are not verdicts)", r.Passed, r.Failed, r.Skipped)
	}
	f := r.Failures[0]
	if f.Class != "com.example.AddTaskTest" || f.Test != "validTask_isSaved" || f.Message != "java.lang.AssertionError: expected:<1> but was:<0>" {
		t.Fatalf("failure = %+v", f)
	}
}

func TestTestProgressCapsFailuresAndLongLines(t *testing.T) {
	var p testProgress
	var b strings.Builder
	for range progressMaxFailures + 3 {
		b.WriteString("Test Case '-[A.B testX]' failed (0.1 seconds).\n")
	}
	b.WriteString("Test Case '-[A.B testY]' passed (0.1 seconds)." + strings.Repeat("x", 3*progressLineWindow) + "\n")
	writeInPieces(t, &p, b.String())
	var r TestResult
	p.fill(&r)
	if r.Failed != progressMaxFailures+3 || r.Passed != 1 || len(r.Failures) != progressMaxFailures+1 ||
		!strings.HasPrefix(r.Failures[progressMaxFailures].Message, "3 more failed tests") {
		t.Fatalf("capped failures: failed %d, passed %d, %d listed, last %+v", r.Failed, r.Passed, len(r.Failures), r.Failures[len(r.Failures)-1])
	}
}

// The uploaded project writes these lines, so every kept field is bounded: 200 failures with names near the line
// window (16 KiB each for the class, the test and the file) made a summary of tens of MB on disk.
func TestTestProgressCutsLongNames(t *testing.T) {
	long := strings.Repeat("N", progressLineWindow/4)
	var b strings.Builder
	for range progressMaxFailures {
		b.WriteString("/src/" + long + ".swift:7: error: -[" + long + " test" + long + "] : " + long + "\n")
		b.WriteString("Test Case '-[" + long + " test" + long + "]' failed (0.1 seconds).\n")
		b.WriteString("INSTRUMENTATION_STATUS: class=" + long + "\nINSTRUMENTATION_STATUS: test=" + long + "\n")
		b.WriteString("INSTRUMENTATION_STATUS: stack=" + long + "\nINSTRUMENTATION_STATUS_CODE: -2\n")
	}
	var p testProgress
	writeInPieces(t, &p, b.String())
	var r TestResult
	p.fill(&r)
	if r.Failed != 2*progressMaxFailures || len(r.Failures) != progressMaxFailures+1 {
		t.Fatalf("failed %d, %d listed", r.Failed, len(r.Failures))
	}
	xctest, android := r.Failures[0], r.Failures[1]
	if xctest.File == "" || xctest.Line != 7 || android.Class == "" {
		t.Fatalf("the failures were not read: %+v / %+v", xctest, android)
	}
	for _, f := range r.Failures[:progressMaxFailures] {
		for _, field := range []string{f.Class, f.Test, f.File} {
			if len(field) > progressName+len("…") {
				t.Fatalf("a field of %d bytes was kept: %.80s…", len(field), field)
			}
		}
		if len(f.Message) > progressMessage+len("…") {
			t.Fatalf("a message of %d bytes was kept", len(f.Message))
		}
	}
	if data, _ := json.Marshal(r); len(data) > 300<<10 {
		t.Fatalf("the summary is %d bytes", len(data))
	}
}

func TestStoppedTestRunKeepsTheTestsThatFinished(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cancel bool
		reason string
	}{
		{"call closed", true, "the call that started the test run was closed"},
		{"engine died", false, "engine lost its device"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			b := &scriptedTestBackend{run: func(ctx context.Context, _ backend.TestRequest, w io.Writer) (backend.TestOutput, error) {
				writeInPieces(t, w, xctestStopped)
				if tc.cancel {
					cancel()
					<-ctx.Done()
					return backend.TestOutput{}, ctx.Err()
				}
				return backend.TestOutput{}, errors.New("engine lost its device")
			}}
			m := newTestManager(t, b)
			s := up(t, m)
			result, err := m.Test(ctx, agent, s.ID, TestOptions{}, nil)
			if err == nil || result == nil || !result.Partial || result.Passed != 2 || result.Failed != 1 || result.Skipped != 1 ||
				len(result.Failures) != 1 || result.Failures[0].Test != "testLogout" {
				t.Fatalf("stopped run lost its finished tests: %+v, %v", result, err)
			}
			if !strings.Contains(result.Error, "stopped after 4 finished tests") || !strings.Contains(result.Error, tc.reason) || result.JUnit != "" {
				t.Fatalf("error does not say what ran and why it stopped: %q", result.Error)
			}
			if tc.cancel && !errors.Is(err, context.Canceled) {
				t.Fatalf("cancelled run error = %v", err)
			}
			latest, err := m.LatestTest(s.ID)
			if err != nil || latest.ID != result.ID || !latest.Partial || latest.Passed != 2 {
				t.Fatalf("partial result not saved: %+v, %v", latest, err)
			}
		})
	}
}

func TestStoppedTestRunWithAnEngineReportIsPartial(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	b := &scriptedTestBackend{run: func(ctx context.Context, _ backend.TestRequest, _ io.Writer) (backend.TestOutput, error) {
		cancel()
		<-ctx.Done()
		// Android's engine reports the tests that finished before it was stopped.
		return backend.TestOutput{JUnit: []byte(`<testsuite><testcase name="a"/><testcase name="b"/></testsuite>`)}, ctx.Err()
	}}
	m := newTestManager(t, b)
	s := up(t, m)
	result, err := m.Test(ctx, agent, s.ID, TestOptions{}, nil)
	if !errors.Is(err, context.Canceled) || result == nil || !result.Partial || result.Passed != 2 || result.JUnit != "junit.xml" ||
		!strings.Contains(result.Error, "stopped after 2 finished tests") {
		t.Fatalf("stopped run with a report not marked partial: %+v, %v", result, err)
	}
}

// An assertion goes with the failed test of the same full name: two tests whose names share the kept prefix do not
// swap their assertions.
func TestTestProgressMatchesAssertionsOnFullNames(t *testing.T) {
	prefix := strings.Repeat("p", progressName+10)
	var p testProgress
	writeInPieces(t, &p, "/src/A.swift:3: error: -[M.C "+prefix+"One] : the first\n"+
		"Test Case '-[M.C "+prefix+"Two]' failed (0.1 seconds).\n")
	var r TestResult
	p.fill(&r)
	if len(r.Failures) != 1 || r.Failures[0].Message == "the first" || r.Failures[0].File != "" {
		t.Fatalf("another test's assertion was attached: %+v", r.Failures)
	}
}
