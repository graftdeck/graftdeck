package session

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/logx"
	"github.com/graftdeck/graftdeck/internal/projects"
	"github.com/graftdeck/graftdeck/internal/store"
)

type TestOptions struct {
	Scheme     string `json:"scheme"`
	Target     string `json:"target"`
	App        string `json:"app"`
	TestBundle string `json:"test_bundle"`
	Component  string `json:"component"`
	Record     bool   `json:"record"`
	// RetryFailed runs each test that failed up to this many times more (at most maxTestRetries), alone; one that
	// passes on a retry counts as passed and is listed in Flaky.
	RetryFailed int `json:"retry_failed"`
	// Flow runs a Maestro flow file or folder of the upload or project instead (Android), with Env as its variables
	// (${NAME}); their values never reach the test log.
	Flow string            `json:"flow"`
	Env  map[string]string `json:"env"`
}

// maxTestRetries bounds RetryFailed, and maxRetriedTests the failed tests retried in one run: each retry is a run of
// its own (an incremental build first on iOS), inside the test run's deadline.
const (
	maxTestRetries  = 3
	maxRetriedTests = 20
)

// TestRetry is what retrying one failed test gave.
type TestRetry struct {
	Class    string `json:"class"`
	Test     string `json:"test"`
	Attempts int    `json:"attempts"`
	Passed   bool   `json:"passed"`            // it passed on a retry: flaky
	Skipped  string `json:"skipped,omitempty"` // why it was not retried
}

type TestFailure struct {
	Class   string `json:"class"`
	Test    string `json:"test"`
	Message string `json:"message"`
	File    string `json:"file,omitempty"`
	Line    int    `json:"line,omitempty"`
}

type TestResult struct {
	ID      string    `json:"id"`
	Error   string    `json:"error,omitempty"` // why the run gave no verdict (failed assertions are Failures, not an error)
	Kind    string    `json:"kind,omitempty"`
	Started time.Time `json:"started,omitzero"`
	// Errors are the run log's first error lines (logx.ErrorLines) when the run failed: the reason is often thousands
	// of lines before the log's end.
	Errors       []string      `json:"errors,omitempty"`
	Passed       int           `json:"passed"`
	Failed       int           `json:"failed"`
	Skipped      int           `json:"skipped"`
	DurationMS   int64         `json:"duration_ms"`
	Failures     []TestFailure `json:"failures"`
	JUnit        string        `json:"junit,omitempty"`
	Screenshots  []string      `json:"screenshots,omitempty"`
	Log          string        `json:"log"`
	LogTruncated bool          `json:"log_truncated,omitempty"`

	Video         string `json:"video,omitempty"`
	RecordingNote string `json:"recording_note,omitempty"`

	// Partial: the run stopped before it finished (its call was closed, its deadline passed, its engine died), so the
	// counts and failures are the tests that had finished: from the engine's report when it gave one when stopped
	// (Android), else read from the run's output.
	Partial bool `json:"partial,omitempty"`
	// Retries are the failed tests retried (retry_failed), and Flaky the ones among them that passed on a retry. The
	// JUnit report is the first run's.
	Retries []TestRetry `json:"retries,omitempty"`
	Flaky   int         `json:"flaky,omitempty"`
}

// TestKind names the runner used for a session's test.
func TestKind(backendName string, maestro bool) string {
	switch {
	case maestro:
		return "maestro"
	case backendName == "android":
		return "instrumentation"
	default:
		return "xctest"
	}
}

const testDir = "tests"
const testJUnit = "junit.xml"
const testSummary = "summary.json"
const testVideo = "video.mp4"

const testRecordingMaxSeconds = 300
const testRecordingStopTimeout = 25 * time.Second

// A test run shares the source build budget. Always bound tests, including on
// installations that disabled the build deadline.
func (m *Manager) TestTimeout() time.Duration {
	if m.Timeouts.Build > 0 {
		return m.Timeouts.Build
	}
	return config.Dur(config.Default().Session.Timeouts.Build)
}

func (m *Manager) Test(ctx context.Context, actor store.Actor, id string, options TestOptions, out io.Writer) (*TestResult, error) {
	op, err := m.begin(id, "test", actor)
	if err != nil {
		return nil, err
	}
	defer op.done()
	runner, ok := op.b.(backend.TestRunner)
	if !ok {
		return nil, ErrNotSupported{op.b.Name(), "test runs"}
	}
	var recorder backend.Recorder
	if options.Record {
		recorder, ok = op.b.(backend.Recorder)
		if !ok {
			return nil, ErrNotSupported{op.b.Name(), "screen recording"}
		}
	}
	if op.s.Project == "" {
		return nil, errors.New("open a session with a project or app/test bundle first")
	}
	ctx, cancel := context.WithTimeout(backend.WithLeaseSession(ctx, id), m.TestTimeout())
	defer cancel()
	ctx, endOp := m.endsWithSession(ctx, id)
	defer endOp()
	limit := m.InspectBytes
	if limit <= 0 {
		limit = config.DefaultInspectBytes
	}
	req, err := m.testRequest(op, options, limit)
	if err != nil {
		return nil, err
	}

	dir := filepath.Join(m.Store.Dir(id), testDir)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	runDir, err := os.MkdirTemp(dir, "test-")
	if err != nil {
		return nil, err
	}
	run := filepath.Base(runDir)
	req.Run = run
	result := &TestResult{ID: run, Log: run + ".log", Failures: []TestFailure{}}
	logFile, err := os.OpenFile(filepath.Join(m.Store.Dir(id), "logs", result.Log), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	start := time.Now().UTC()
	result.Started, result.Kind = start, TestKind(op.b.Name(), req.Flow != "")
	// The header and the closing line are part of the stored log and count against its cap; the panel streams only
	// the engine's output.
	var header bytes.Buffer
	writeLogHeader(&header, "test", op.s, m.Versions, testDetail(req))
	if _, err := logFile.Write(header.Bytes()); err != nil {
		logFile.Close()
		return nil, err
	}
	capped := newTestLog(logFile, out, max(limit/2, limit-int64(header.Len())-testLogFooterRoom))
	errs := &logx.ErrorLines{} // reads all of the output, also what the cap leaves out
	progress := &testProgress{}
	m.touch(id, nil)
	op.l.Info("tests started", "event", "test.start", "run", run, "log", result.Log)
	var beforeTest, stopRecording func()
	if recorder != nil {
		if op.s.Stats["recording"] != nil {
			result.RecordingNote = "The test was not recorded because a session recording is already active."
		} else {
			beforeTest = func() { stopRecording = m.startTestRecording(ctx, op, recorder, runDir, result) }
		}
	}
	engine, runErr := m.runTests(ctx, op, runner, req, io.MultiWriter(errs, progress, capped), beforeTest)
	runErr = errors.Join(runErr, capped.finish())
	if out != nil {
		fmt.Fprintln(out) // show the engine's last line even when it had no newline
	}
	result.LogTruncated = capped.truncated
	stopped := ctx.Err() != nil
	if cause := context.Cause(ctx); stopped && cause != nil && !errors.Is(cause, context.Canceled) && !errors.Is(cause, context.DeadlineExceeded) {
		// a caller that ended the run with a reason (an MCP task whose credential expired or was revoked) says why
		runErr = fmt.Errorf("the test run was stopped: %w", cause)
	} else if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		runErr = fmt.Errorf("test did not finish within its build deadline (session.timeouts.build): %w", context.DeadlineExceeded)
	} else if ctx.Err() != nil {
		if _, err := m.live(id); err != nil {
			runErr = fmt.Errorf("the session was closed while the test ran, so the run was stopped: %w", ctx.Err())
		} else {
			runErr = fmt.Errorf("the call that started the test run was closed before the run finished (its client cancelled it or reached its own time limit): %w", ctx.Err())
		}
	}
	result.DurationMS = time.Since(start).Milliseconds()

	var verdict backend.TestVerdictExit
	if len(engine.JUnit) > 0 {
		if int64(len(engine.JUnit)) > limit {
			runErr = errors.Join(runErr, errors.New("JUnit report exceeds the upload inspection limit"))
		} else if err := result.readJUnit(engine.JUnit); err != nil {
			runErr = errors.Join(runErr, err)
		} else {
			// A failing assertion is a completed run. Other nonzero exits
			// (such as a cancelled or interrupted engine) remain job errors.
			if errors.As(runErr, &verdict) && (verdict.Code == 1 || verdict.Code == 65) && result.Failed > 0 && ctx.Err() == nil {
				runErr = nil
			}
			if err := os.WriteFile(filepath.Join(runDir, testJUnit), engine.JUnit, 0600); err != nil {
				runErr = errors.Join(runErr, err)
			} else {
				result.JUnit = testJUnit
			}
			// An engine that reports the tests run so far when it is stopped (Android) gave a partial report.
			result.Partial = stopped
		}
	} else if progress.finished() > 0 {
		// The engine stopped before it wrote its report: keep what had finished instead of 0/0.
		progress.fill(result)
		if runErr == nil {
			runErr = errors.New("the engine did not return a JUnit report")
		}
	} else if runErr == nil {
		runErr = errors.New("the engine did not return a JUnit report")
	}
	if options.RetryFailed > 0 && result.Failed > 0 && !result.Partial && ctx.Err() == nil && (runErr == nil || errors.As(runErr, &verdict)) {
		m.retryFailedTests(ctx, op, runner, req, options, result, io.MultiWriter(errs, capped), limit)
		if result.Failed == 0 {
			runErr = nil
		}
	}
	if stopRecording != nil {
		stopRecording()
	}
	if result.Partial {
		runErr = fmt.Errorf("the run stopped after %d finished tests (%d passed, %d failed, %d skipped): %w",
			result.Passed+result.Failed+result.Skipped, result.Passed, result.Failed, result.Skipped, runErr)
	}
	// XCTest's pictures matter when a test failed; a Maestro flow's takeScreenshot was asked for, so a passing flow's
	// pictures are kept too.
	if result.Failed > 0 || req.Flow != "" {
		runErr = errors.Join(runErr, result.saveScreenshots(runDir, engine.Screenshots, limit))
	}
	footerErr := runErr
	if footerErr != nil {
		footerErr = withErrorLines(errs.Lines(), footerErr)
	}
	writeLogFooter(logFile, "test", start, fmt.Sprintf("%d passed, %d failed, %d skipped", result.Passed, result.Failed, result.Skipped), footerErr, testLogFooterRoom)
	runErr = errors.Join(runErr, logFile.Close())
	if runErr != nil {
		result.Errors = errs.Lines()
		runErr = withErrorLines(result.Errors, runErr)
		result.Error = runErr.Error()
	}
	saveErr := saveTestResult(dir, runDir, result)
	m.touch(id, nil)
	level, attrs := slog.LevelInfo, []any{"event", "test.end", "run", run, "ok", runErr == nil && saveErr == nil && result.Failed == 0,
		"passed", result.Passed, "failed", result.Failed, "skipped", result.Skipped, "partial", result.Partial, "duration_ms", result.DurationMS, "log", result.Log}
	if err := errors.Join(runErr, saveErr); err != nil {
		level, attrs = slog.LevelError, append(attrs, "err", err.Error())
		if len(result.Errors) > 0 {
			attrs = append(attrs, "first_error", result.Errors[0], "errors", result.Errors)
		}
	}
	op.l.Log(context.Background(), level, "tests finished", attrs...)
	return result, errors.Join(runErr, saveErr)
}

func (m *Manager) testRequest(op *op, options TestOptions, limit int64) (backend.TestRequest, error) {
	if options.RetryFailed < 0 || options.RetryFailed > maxTestRetries {
		return backend.TestRequest{}, fmt.Errorf("retry_failed must be 0 to %d", maxTestRetries)
	}
	req := backend.TestRequest{Session: op.s.ID, Scheme: options.Scheme, Target: options.Target,
		Bundle: options.TestBundle, Component: options.Component, Flow: options.Flow, Env: options.Env, MaxBytes: limit}
	if err := m.checkFlow(op, options); err != nil {
		return req, err
	}
	prebuilt, _ := op.s.Stats[StatPrebuiltApp].(string)
	if prebuilt == "" {
		if options.App != "" || options.TestBundle != "" {
			return req, errors.New("app and test_bundle paths apply only to prebuilt app uploads")
		}
		if req.Scheme == "" && op.b.Name() == "x86sim" {
			req.Scheme, _ = op.s.Stats[StatScheme].(string)
		}
		return req, nil
	}
	req.App = prebuilt
	if options.App != "" {
		req.App = options.App
	}
	root, err := os.OpenRoot(op.s.Project)
	if err != nil {
		return req, err
	}
	defer root.Close()
	for _, file := range []string{req.App, req.Bundle} {
		if file == "" {
			continue
		}
		if file == "." || !fs.ValidPath(file) || strings.ContainsAny(file, "\\\x00\r\n") {
			return req, errors.New("app and test_bundle must be paths inside the uploaded bundle")
		}
		info, statErr := root.Stat(file)
		if statErr != nil || !info.IsDir() && !info.Mode().IsRegular() {
			return req, fmt.Errorf("missing or invalid test input %q in the upload", file)
		}
	}
	app, err := projects.ProjectAppInfo(op.s.Project, req.App, limit)
	if err != nil {
		return req, err
	}
	if err := m.appCompatibility(op.b, filepath.Base(req.App), app.Platform); err != nil {
		return req, err
	}
	if app.Platform == "device" {
		return req, errors.New("built XCTest inputs must be built for the simulator")
	}
	return req, nil
}

func (m *Manager) runTests(ctx context.Context, op *op, runner backend.TestRunner, req backend.TestRequest, log io.Writer, beforeTest func()) (backend.TestOutput, error) {
	workspace, err := m.takeProject(op.s, op.b, op.l)
	if err != nil {
		return backend.TestOutput{}, err
	}
	defer workspace.finish(op.l)
	if err := m.sync(ctx, op.b, op.s, op.l, &workspace); err != nil {
		return backend.TestOutput{}, err
	}
	// The runner can replace installed apps. Run must recheck its install
	// fingerprint even when tests or installation failed partway through.
	if _, err = m.live(op.s.ID); err != nil {
		return backend.TestOutput{}, err
	}
	if err := m.rememberInstall(op.s, ""); err != nil {
		return backend.TestOutput{}, err
	}
	req.Workspace = op.s.Endpoints["workspace"]
	if beforeTest != nil {
		beforeTest()
	}
	return runner.Test(ctx, op.d, req, log)
}

func (m *Manager) startTestRecording(ctx context.Context, op *op, recorder backend.Recorder, dir string, result *TestResult) func() {
	id := op.s.ID
	done := make(chan struct{})
	m.testRecordings.Store(id, done)
	finish := func() {
		close(done)
		m.testRecordings.Delete(id)
	}
	if _, err := m.live(id); err != nil || ctx.Err() != nil {
		finish()
		result.RecordingNote = "The test stopped before recording could start."
		return nil
	}
	f, err := os.CreateTemp(dir, ".video-")
	if err != nil {
		finish()
		result.RecordingNote = fmt.Sprintf("Could not create the test video: %v", err)
		return nil
	}
	if err := recorder.RecordStart(ctx, op.d, testRecordingMaxSeconds); err != nil {
		f.Close()
		os.Remove(f.Name())
		finish()
		result.RecordingNote = fmt.Sprintf("Could not start test recording: %v", err)
		return nil
	}
	started := time.Now()
	return func() {
		defer finish()
		defer os.Remove(f.Name())
		limited := time.Since(started) >= testRecordingMaxSeconds*time.Second
		stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), testRecordingStopTimeout)
		defer cancel()
		stopErr := recorder.RecordStop(stop, op.d, f)
		info, statErr := f.Stat()
		err := errors.Join(stopErr, statErr, f.Close())
		if err == nil && info.Size() == 0 {
			err = errors.New("the recording is empty")
		}
		if err == nil {
			err = os.Rename(f.Name(), filepath.Join(dir, testVideo))
		}
		if err != nil {
			result.RecordingNote = fmt.Sprintf("Could not save the test video: %v", err)
			return
		}
		result.Video = testVideo
		if limited {
			result.RecordingNote = fmt.Sprintf("The test exceeded the %d-second recording limit. The video covers only the start of the run.", testRecordingMaxSeconds)
		}
	}
}

// testLog keeps a test run's output within limit bytes. Up to the limit it is written as it comes, to the log file
// and the live view (the panel's job). Past it, only the newest bytes are held, and finish cuts the file to its first
// quarter, one line that says how much was left out, and the newest bytes: the reason a run gave no verdict is
// usually at its end (Windows stranger test, P14). The live view, which cannot be cut, gets the same line and end.
// Memory: the newest bytes, about three quarters of the limit (uploads.inspect_bytes), while a run is going.
type testLog struct {
	file      *os.File
	out       io.Writer // nil: no live view
	limit     int64
	head      int64     // bytes the file keeps from the start
	tail      logx.Tail // the newest bytes after the head
	n         int64     // bytes written
	truncated bool
}

// testLogMarker is the line between the head and the newest bytes of a capped log; testLogRoom is its room.
const testLogMarker = "\n… %d bytes left out (uploads.inspect_bytes caps a test log) …\n"
const testLogRoom = 128

func newTestLog(file *os.File, out io.Writer, limit int64) *testLog {
	head := limit / 4
	tail := limit - head - testLogRoom
	if tail <= 0 { // too small to keep an end
		head, tail = limit, 0
	}
	return &testLog{file: file, out: out, limit: limit, head: head, tail: logx.Tail{Limit: int(tail)}}
}

func (w *testLog) Write(p []byte) (int, error) {
	if live := w.limit - w.n; live > 0 {
		k := min(int64(len(p)), live)
		if _, err := w.file.Write(p[:k]); err != nil {
			return 0, err
		}
		if w.out != nil {
			if _, err := w.out.Write(p[:k]); err != nil {
				return 0, err
			}
		}
	}
	if skip := w.head - w.n; skip < int64(len(p)) {
		w.tail.Write(p[max(skip, 0):])
	}
	w.n += int64(len(p))
	return len(p), nil
}

// finish replaces what a capped log left out with the marker line and the newest bytes.
func (w *testLog) finish() error {
	if w.n <= w.limit {
		return nil
	}
	w.truncated = true
	if w.tail.Limit == 0 {
		return nil
	}
	kept := int64(w.tail.Len())
	if err := w.file.Truncate(w.head); err != nil {
		return err
	}
	if _, err := w.file.Seek(w.head, io.SeekStart); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w.file, testLogMarker, w.n-w.head-kept); err != nil {
		return err
	}
	if _, err := w.tail.WriteTo(w.file); err != nil {
		return err
	}
	if w.out == nil {
		return nil
	}
	// the live view has the first limit bytes; the newest ones may begin before that
	if from := w.n - kept; from > w.limit {
		if _, err := fmt.Fprintf(w.out, testLogMarker, from-w.limit); err != nil {
			return err
		}
		_, err := w.tail.WriteTo(w.out)
		return err
	}
	_, err := w.tail.WriteTo(&skipWriter{w: w.out, skip: w.limit - (w.n - kept)})
	return err
}

// skipWriter drops the first skip bytes written to it.
type skipWriter struct {
	w    io.Writer
	skip int64
}

func (s *skipWriter) Write(p []byte) (int, error) {
	n := len(p)
	if s.skip >= int64(n) {
		s.skip -= int64(n)
		return n, nil
	}
	p, s.skip = p[s.skip:], 0
	if _, err := s.w.Write(p); err != nil {
		return 0, err
	}
	return n, nil
}

func (r *TestResult) saveScreenshots(dir string, shots [][]byte, limit int64) error {
	for _, shot := range shots {
		limit -= int64(len(shot))
		if limit < 0 {
			return errors.New("test screenshots exceed the upload inspection limit")
		}
		_, format, err := image.DecodeConfig(bytes.NewReader(shot))
		if err != nil || format != "png" && format != "jpeg" {
			continue
		}
		name := fmt.Sprintf("screenshot-%d.%s", len(r.Screenshots)+1, format)
		if err := os.WriteFile(filepath.Join(dir, name), shot, 0600); err != nil {
			return err
		}
		r.Screenshots = append(r.Screenshots, name)
	}
	return nil
}

func saveTestResult(dir, runDir string, result *TestResult) error {
	data, err := json.Marshal(result)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(runDir, testSummary), data, 0600); err != nil {
		return err
	}
	// Readers of latest.json either see the previous run or the complete new run.
	tmp, err := os.CreateTemp(dir, ".latest-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, "latest.json"))
}

func (m *Manager) LatestTest(id string) (*TestResult, error) {
	f, err := os.Open(filepath.Join(m.Store.Dir(id), testDir, "latest.json"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	var result TestResult
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, err
	}
	if result.Started.IsZero() {
		if info, err := f.Stat(); err == nil {
			result.Started = info.ModTime().UTC().Add(-time.Duration(result.DurationMS) * time.Millisecond)
		}
		m.readLegacyTestHeader(id, &result)
	}
	return &result, nil
}

// Older summaries kept the start time and the Maestro flow only in the test log header.
func (m *Manager) readLegacyTestHeader(id string, result *TestResult) {
	if result.Log == "" {
		return
	}
	log, err := m.Log(id, result.Log)
	if err != nil {
		return
	}
	defer log.Close()
	lines := bufio.NewScanner(log)
	if !lines.Scan() || !strings.HasPrefix(lines.Text(), "== graftdeck test · ") {
		return
	}
	if i := strings.LastIndex(lines.Text(), " · started "); i >= 0 {
		if started, err := time.Parse(time.RFC3339, lines.Text()[i+len(" · started "):]); err == nil {
			result.Started = started
		}
	}
	if lines.Scan() && strings.HasPrefix(lines.Text(), "== engine ") && strings.Contains(lines.Text(), " · Maestro flow ") {
		result.Kind = "maestro"
	}
}

func (m *Manager) TestArtifact(id, run, name string) (*os.File, error) {
	if !store.ValidID(run) || !strings.HasPrefix(run, "test-") ||
		(name != testJUnit && name != testSummary && name != testVideo && !testScreenshotName(name)) {
		return nil, fs.ErrNotExist
	}
	root, err := os.OpenRoot(filepath.Join(m.Store.Dir(id), testDir))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.Open(filepath.Join(run, name))
}

func testScreenshotName(name string) bool {
	ext := filepath.Ext(name)
	number, ok := strings.CutPrefix(strings.TrimSuffix(name, ext), "screenshot-")
	return ok && number != "" && strings.Trim(number, "0123456789") == "" && (ext == ".png" || ext == ".jpeg")
}

// testLogFooterRoom is what a test log keeps free under its cap for the closing line.
const testLogFooterRoom = 512

// testDetail names what a test run runs, for its log's header.
// checkFlow refuses a Maestro flow where it cannot run, before anything is synced or installed.
func (m *Manager) checkFlow(op *op, options TestOptions) error {
	if options.Flow == "" {
		if len(options.Env) > 0 {
			return errors.New("env holds a Maestro flow's variables: set flow too")
		}
		return nil
	}
	if op.b.Name() != "android" {
		return errors.New("Maestro flows run on Android sessions")
	}
	if options.RetryFailed > 0 {
		return errors.New("retry_failed retries test methods, not Maestro flows")
	}
	if options.TestBundle != "" || options.Scheme != "" || options.Target != "" || options.Component != "" {
		return errors.New("a Maestro flow takes flow, env and app; leave scheme, target, test_bundle and component empty")
	}
	if err := backend.MaestroVars(options.Env); err != nil {
		return err
	}
	flow := path.Clean(options.Flow)
	if flow == "." || !fs.ValidPath(flow) || strings.ContainsAny(flow, "\\\x00\r\n") {
		return errors.New("flow must be a Maestro flow file or folder inside the upload or project")
	}
	root, err := os.OpenRoot(op.s.Project)
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := root.Stat(flow)
	if err != nil || !info.IsDir() && !info.Mode().IsRegular() {
		return fmt.Errorf("no Maestro flow %q in the upload or project", flow)
	}
	return nil
}

func testDetail(req backend.TestRequest) string {
	var parts []string
	for _, p := range [][2]string{{"scheme", req.Scheme}, {"target", req.Target}, {"app", req.App}, {"test bundle", req.Bundle}, {"runner", req.Component}, {"Maestro flow", req.Flow}} {
		if p[1] != "" {
			parts = append(parts, p[0]+" "+p[1])
		}
	}
	return strings.Join(parts, " · ")
}

// retryFailedTests runs each failed test of result again, alone, up to options.RetryFailed times, and moves one that
// passes from Failed to Passed, listing it in Flaky. A test the engine's report does not name precisely enough to run
// alone is left failed, with why.
func (m *Manager) retryFailedTests(ctx context.Context, op *op, runner backend.TestRunner, req backend.TestRequest, options TestOptions,
	result *TestResult, log io.Writer, limit int64) {
	passed := map[string]bool{}
	seen := map[string]bool{}
	for _, f := range result.Failures {
		key := f.Class + "\x00" + f.Test
		if f.Test == "" || seen[key] {
			continue
		}
		seen[key] = true
		retry := TestRetry{Class: f.Class, Test: f.Test}
		target, why := retryTarget(op.b.Name(), options.Target, f)
		switch {
		case why != "":
			retry.Skipped = why
		case len(result.Retries) >= maxRetriedTests:
			retry.Skipped = fmt.Sprintf("only the first %d failed tests are retried", maxRetriedTests)
		}
		for retry.Skipped == "" && retry.Attempts < options.RetryFailed && !retry.Passed && ctx.Err() == nil {
			retry.Attempts++
			fmt.Fprintf(log, "\n== retry %d of %s\n", retry.Attempts, target)
			one := req
			one.Target = target
			engine, err := m.runTests(ctx, op, runner, one, log, nil)
			var verdict backend.TestVerdictExit
			if err != nil && !errors.As(err, &verdict) || len(engine.JUnit) == 0 || int64(len(engine.JUnit)) > limit {
				continue
			}
			var again TestResult
			if again.readJUnit(engine.JUnit) == nil && again.Failed == 0 && again.Passed > 0 {
				retry.Passed = true
			}
		}
		result.Retries = append(result.Retries, retry)
		if retry.Passed {
			passed[key] = true
			result.Flaky++
			result.Failed--
			result.Passed++
		}
	}
	// a test with several failure entries keeps them all unless it passed on a retry
	failures := []TestFailure{}
	for _, f := range result.Failures {
		if !passed[f.Class+"\x00"+f.Test] {
			failures = append(failures, f)
		}
	}
	result.Failures = failures
	op.l.Info("failed tests retried", "event", "test.retry", "retried", len(result.Retries), "flaky", result.Flaky, "still_failed", result.Failed)
}

// retryTestName is what a retried test's target may hold: the engines pass it on as one argument, never to a shell.
var retryTestName = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$.]*$`)

// retryTarget names one failed test the way the engine's target runs it alone: Android's `class#method`, and on
// iOS xcodebuild's `-only-testing` form `TestTarget/Class/method`. XCTest reports name the class with its module
// (`AppTests.LoginTests`) or not; without one the test target comes from the run's own target (`AppTests/...`).
func retryTarget(engine, runTarget string, f TestFailure) (string, string) {
	method := strings.TrimSuffix(f.Test, "()")
	if !retryTestName.MatchString(method) || !retryTestName.MatchString(f.Class) {
		return "", "its class or test name cannot be run alone"
	}
	if engine == "android" {
		if !strings.Contains(f.Class, ".") {
			return "", "the report does not give the test's full class name"
		}
		return f.Class + "#" + method, ""
	}
	if module, class, ok := strings.Cut(f.Class, "."); ok && !strings.Contains(class, ".") {
		return module + "/" + class + "/" + f.Test, ""
	}
	if target, _, ok := strings.Cut(runTarget, "/"); ok && retryTestName.MatchString(target) {
		return target + "/" + f.Class + "/" + f.Test, ""
	}
	return "", "the report names no test target for it (give target as TestTarget/... to retry)"
}
