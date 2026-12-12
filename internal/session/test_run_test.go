package session

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/store"
)

const x86JUnit = `<?xml version="1.0" encoding="UTF-8"?>
<testsuites time="0.527">
  <testsuite name="LoginTests" tests="4" failures="2" skipped="1">
    <testcase classname="LoginTests" name="testOpens" time="0.010"/>
    <testcase classname="LoginTests" name="testBadPassword" time="0.030">
      <failure type="XCTestFailure" message="XCTAssertEqual failed: &quot;retry&quot; != &quot;denied&quot;">/project/LoginTests.swift:42: XCTAssertEqual failed</failure>
      <failure message="No alert" file="Alerts.swift" line="51"/>
    </testcase>
    <testcase classname="LoginTests" name="testBiometrics" time="0.001"><skipped/></testcase>
    <testcase classname="LoginTests" name="testResponse" time="0.052"><error message="No response"/></testcase>
  </testsuite>
</testsuites>`

func TestJUnitSummary(t *testing.T) {
	var result TestResult
	if err := result.readJUnit([]byte(x86JUnit)); err != nil {
		t.Fatal(err)
	}
	if result.Passed != 1 || result.Failed != 2 || result.Skipped != 1 || result.DurationMS != 527 || len(result.Failures) != 3 {
		t.Fatalf("summary: %+v", result)
	}
	failure := result.Failures[0]
	if failure.Class != "LoginTests" || failure.Test != "testBadPassword" ||
		failure.File != "/project/LoginTests.swift" || failure.Line != 42 || !strings.Contains(failure.Message, `"retry" != "denied"`) ||
		result.Failures[1].File != "Alerts.swift" || result.Failures[1].Line != 51 {
		t.Fatalf("failures: %+v", result.Failures)
	}
	for _, xml := range []string{
		"<testsuite/>",
		"<html><testsuite><testcase/></testsuite></html>",
		"<testsuite><testcase/></testsuite><testsuite/>",
		"<testsuite><testcase/></testsuite>not XML",
		"<testsuite><testcase/>",
		`<!DOCTYPE testsuite SYSTEM "file:///etc/passwd"><testsuite><testcase/></testsuite>`,
	} {
		if err := result.readJUnit([]byte(xml)); err == nil {
			t.Fatalf("invalid report was accepted: %s", xml)
		}
	}
}

type fakeTestRunner struct {
	fakeBackend
	started chan backend.TestRequest
	release chan struct{}
	shot    []byte
}

func (f *fakeTestRunner) Test(ctx context.Context, d backend.Device, req backend.TestRequest, w io.Writer) (backend.TestOutput, error) {
	if d.ID != "dev-"+req.Session {
		return backend.TestOutput{}, errors.New("test received the wrong device")
	}
	io.WriteString(w, "test started\n")
	io.WriteString(w, strings.Repeat("x", int(req.MaxBytes)))
	f.started <- req
	select {
	case <-ctx.Done():
		return backend.TestOutput{}, ctx.Err()
	case <-f.release:
	}
	return backend.TestOutput{JUnit: []byte(x86JUnit), Screenshots: [][]byte{[]byte("not an image"), f.shot}}, backend.TestVerdictExit{Code: 1}
}

func TestRunStoresArtifactsUnderSessionAndExcludesOtherOperations(t *testing.T) {
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var pngData bytes.Buffer
	if err := png.Encode(&pngData, image.NewRGBA(image.Rect(0, 0, 2, 3))); err != nil {
		t.Fatal(err)
	}
	runner := &fakeTestRunner{started: make(chan backend.TestRequest, 2), release: make(chan struct{}), shot: pngData.Bytes()}
	m := &Manager{Store: st, Backends: map[string]backend.Backend{"fake": runner}, Default: "fake", InspectBytes: 2048, Timeouts: Timeouts{Build: 5 * time.Second}}
	s, err := m.Up(t.Context(), store.Actor{}, "", backend.Target{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := m.rememberInstall(s, "old-install"); err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		*TestResult
		err error
	}
	finished := make(chan outcome, 1)
	go func() {
		result, err := m.Test(t.Context(), store.Actor{}, s.ID, TestOptions{Scheme: "CI", Target: "LoginTests"}, nil)
		finished <- outcome{result, err}
	}()
	select {
	case req := <-runner.started:
		if req.Workspace != "/remote/"+filepath.Base(s.Project) || req.Scheme != "CI" || req.Target != "LoginTests" {
			t.Fatalf("test request: %+v", req)
		}
	case <-time.After(time.Second):
		t.Fatal("test did not start")
	}
	if _, err := m.Run(t.Context(), store.Actor{}, s.ID, "", nil); err == nil || !strings.Contains(err.Error(), "busy: test") {
		t.Fatalf("build ran concurrently: %v", err)
	}
	close(runner.release)
	var result *TestResult
	select {
	case done := <-finished:
		if done.err != nil {
			t.Fatal(done.err)
		}
		result = done.TestResult
	case <-time.After(time.Second):
		t.Fatal("test did not finish")
	}
	if result.Failed != 2 || result.JUnit != "junit.xml" || len(result.Screenshots) != 1 || !result.LogTruncated {
		t.Fatalf("result: %+v", result)
	}
	for name, want := range map[string][]byte{
		result.JUnit:          []byte(x86JUnit),
		result.Screenshots[0]: pngData.Bytes(),
	} {
		f, err := m.TestArtifact(s.ID, result.ID, name)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(f)
		f.Close()
		if err != nil || !bytes.Equal(want, data) {
			t.Fatalf("artifact %s: incorrect content, %v", name, err)
		}
	}
	// a capped log keeps its start, a line that says what was left out, and its end (TestTestLogKeepsHeadAndTail)
	if log, err := os.ReadFile(filepath.Join(st.Dir(s.ID), "logs", result.Log)); err != nil || int64(len(log)) > m.InspectBytes ||
		!bytes.HasPrefix(log, []byte("== graftdeck test · ")) || !bytes.Contains(log, []byte("\ntest started\n")) || !bytes.Contains(log, []byte(" bytes left out ")) ||
		!bytes.Contains(log, []byte("\n== graftdeck test ")) {
		t.Fatalf("stored log cap: %d bytes, %v", len(log), err)
	}
	s, err = st.Get(s.ID)
	if err != nil || s.Stats[statInstalledApp] != nil {
		t.Fatalf("test run retained a stale install: %v", err)
	}
	if err := m.Down(t.Context(), store.Actor{}, s.ID, "test finished"); err != nil {
		t.Fatal(err)
	}
	reopened := &Manager{Store: st}
	if got, err := reopened.LatestTest(s.ID); err != nil || got.ID != result.ID || got.Failed != 2 {
		t.Fatalf("closed session lost its durable results: %+v, %v", got, err)
	}
	if _, err := m.TestArtifact(s.ID, result.ID, "../../session.json"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("artifact outside its directory could be opened: %v", err)
	}
}
