package session

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
)

type scriptedTestBackend struct {
	fakeBackend
	run func(context.Context, backend.TestRequest, io.Writer) (backend.TestOutput, error)
}

func (b *scriptedTestBackend) Test(ctx context.Context, _ backend.Device, req backend.TestRequest, w io.Writer) (backend.TestOutput, error) {
	return b.run(ctx, req, w)
}

func TestTestRunReportsInvalidOrMissingJUnit(t *testing.T) {
	const valid = `<testsuite><testcase name="testLaunch"/></testsuite>`
	engineErr := errors.New("engine disconnected")
	for _, tc := range []struct {
		name, junit, message string
		engineErr            error
	}{
		{"missing", "", "did not return a JUnit report", nil},
		{"malformed", "<testsuite><testcase/>", "JUnit", nil},
		{"over inspection budget", valid + strings.Repeat(" ", 512), "exceeds the upload inspection limit", nil},
		{"engine failed", "", engineErr.Error(), engineErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &scriptedTestBackend{run: func(_ context.Context, _ backend.TestRequest, w io.Writer) (backend.TestOutput, error) {
				_, _ = io.WriteString(w, "runner output")
				return backend.TestOutput{JUnit: []byte(tc.junit)}, tc.engineErr
			}}
			m := newTestManager(t, b)
			m.InspectBytes = 256
			s := up(t, m)
			var streamed bytes.Buffer
			result, err := m.Test(t.Context(), agent, s.ID, TestOptions{}, &streamed)
			if err == nil || !strings.Contains(err.Error(), tc.message) || tc.engineErr != nil && !errors.Is(err, tc.engineErr) {
				t.Fatalf("run error = %v, want %q", err, tc.message)
			}
			if result == nil || result.ID == "" || !strings.Contains(result.Error, tc.message) || result.JUnit != "" {
				t.Fatalf("invalid report produced a verdict or lost the error: %+v", result)
			}
			latest, err := m.LatestTest(s.ID)
			if err != nil || latest.ID != result.ID || latest.Error != result.Error || latest.Passed != 0 {
				t.Fatalf("run failure not persisted: %+v, %v", latest, err)
			}
			if f, err := m.TestArtifact(s.ID, result.ID, "junit.xml"); !errors.Is(err, fs.ErrNotExist) {
				if f != nil {
					f.Close()
				}
				t.Fatalf("invalid JUnit became a downloadable artifact: %v", err)
			}
			log, err := os.ReadFile(filepath.Join(m.Store.Dir(s.ID), "logs", result.Log))
			// the engine's output stays between the log's header and its closing line, which says why it failed
			if err != nil || !strings.HasPrefix(string(log), "== graftdeck test · session "+s.ID) || !strings.Contains(string(log), "\nrunner output\n== graftdeck test failed after ") ||
				!strings.HasSuffix(string(log), result.Error+"\n") || streamed.String() != "runner output\n" {
				t.Fatalf("failure lost the diagnostic log: stored %q, streamed %q, %v", log, streamed.String(), err)
			}
		})
	}
}

func TestTestRunKeepsAnInterruptedExitAsAnErrorDespiteFailedAssertions(t *testing.T) {
	b := &scriptedTestBackend{run: func(context.Context, backend.TestRequest, io.Writer) (backend.TestOutput, error) {
		return backend.TestOutput{JUnit: []byte(x86JUnit)}, backend.TestVerdictExit{Code: 130}
	}}
	m := newTestManager(t, b)
	s := up(t, m)
	result, err := m.Test(t.Context(), agent, s.ID, TestOptions{}, nil)
	var exit backend.TestVerdictExit
	if !errors.As(err, &exit) || exit.Code != 130 || result == nil || result.Failed != 2 || result.JUnit != "junit.xml" || result.Error == "" {
		t.Fatalf("interrupted run reported as a completed verdict: %+v, %v", result, err)
	}
}

func TestTestRunDeadlineNamesTheBuildBudgetAndAllowsRetry(t *testing.T) {
	b := &scriptedTestBackend{run: func(ctx context.Context, _ backend.TestRequest, _ io.Writer) (backend.TestOutput, error) {
		<-ctx.Done()
		return backend.TestOutput{}, ctx.Err()
	}}
	m := newTestManager(t, b)
	s := up(t, m)
	m.Timeouts.Build = 30 * time.Millisecond
	first, err := m.Test(t.Context(), agent, s.ID, TestOptions{}, nil)
	if !errors.Is(err, context.DeadlineExceeded) || first == nil || !strings.Contains(first.Error, "session.timeouts.build") {
		t.Fatalf("test deadline did not name the build budget: %+v, %v", first, err)
	}
	b.run = func(context.Context, backend.TestRequest, io.Writer) (backend.TestOutput, error) {
		return backend.TestOutput{JUnit: []byte(`<testsuite><testcase name="testLaunch"/></testsuite>`)}, nil
	}
	m.Timeouts.Build = time.Second
	second, err := m.Test(t.Context(), agent, s.ID, TestOptions{}, nil)
	if err != nil || second.ID == first.ID || second.Passed != 1 {
		t.Fatalf("retry did not complete: %+v, %v", second, err)
	}
	if latest, err := m.LatestTest(s.ID); err != nil || latest.ID != second.ID || latest.Error != "" {
		t.Fatalf("latest report still shows the timed-out run: %+v, %v", latest, err)
	}
}

func TestTestRunRejectsPrebuiltInputsOutsideTheUpload(t *testing.T) {
	b := &scriptedTestBackend{run: func(context.Context, backend.TestRequest, io.Writer) (backend.TestOutput, error) {
		t.Error("runner received an invalid prebuilt input")
		return backend.TestOutput{}, nil
	}}
	m := newTestManager(t, b)
	s := up(t, m)
	if err := m.SetPrebuilt(s.ID, "Sample.app", "sample.app"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(s.Project, "Sample.app"), 0700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "External.xctest")
	if err := os.WriteFile(outside, []byte("external"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(s.Project, "External.xctest")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		opts TestOptions
		want string
	}{
		{"app traversal", TestOptions{App: "../Sample.app"}, "must be paths inside the uploaded bundle"},
		{"bundle traversal", TestOptions{TestBundle: "../Tests.xctest"}, "must be paths inside the uploaded bundle"},
		{"external symlink", TestOptions{TestBundle: "External.xctest"}, `missing or invalid test input "External.xctest"`},
		{"missing bundle", TestOptions{TestBundle: "Missing.xctest"}, `missing or invalid test input "Missing.xctest"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := m.Test(t.Context(), agent, s.ID, tc.opts, nil)
			if result != nil || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("rejected test input returned %+v, %v, want %q", result, err, tc.want)
			}
		})
	}
	if result, err := m.LatestTest(s.ID); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("rejected input left a test run: %+v, %v", result, err)
	}
}
