package session

import (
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
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/projects"
	"github.com/graftdeck/graftdeck/internal/store"
)

type TestOptions struct {
	Scheme     string `json:"scheme"`
	Target     string `json:"target"`
	App        string `json:"app"`
	TestBundle string `json:"test_bundle"`
	Component  string `json:"component"`
}

type TestFailure struct {
	Class   string `json:"class"`
	Test    string `json:"test"`
	Message string `json:"message"`
	File    string `json:"file,omitempty"`
	Line    int    `json:"line,omitempty"`
}

type TestResult struct {
	ID           string        `json:"id"`
	Passed       int           `json:"passed"`
	Failed       int           `json:"failed"`
	Skipped      int           `json:"skipped"`
	DurationMS   int64         `json:"duration_ms"`
	Failures     []TestFailure `json:"failures"`
	JUnit        string        `json:"junit,omitempty"`
	Screenshots  []string      `json:"screenshots,omitempty"`
	Log          string        `json:"log"`
	LogTruncated bool          `json:"log_truncated,omitempty"`
	Error        string        `json:"error,omitempty"`
}

const testDir = "tests"
const testJUnit = "junit.xml"
const testSummary = "summary.json"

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
	if op.s.Project == "" {
		return nil, errors.New("open a session with a project or app/test bundle first")
	}
	ctx, cancel := context.WithTimeout(backend.WithLeaseSession(ctx, id), m.TestTimeout())
	defer cancel()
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
	var log io.Writer = logFile
	if out != nil {
		log = io.MultiWriter(logFile, out)
	}
	capped := &testLog{w: log, left: limit}
	m.touch(id, nil)
	start := time.Now()
	op.l.Info("tests started", "event", "test.start", "run", run, "log", result.Log)
	engine, runErr := m.runTests(ctx, op, runner, req, capped)
	if out != nil {
		fmt.Fprintln(out) // show the engine's last line even when it had no newline
	}
	result.LogTruncated = capped.truncated
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		runErr = fmt.Errorf("test did not finish within its build deadline (session.timeouts.build): %w", context.DeadlineExceeded)
	} else if ctx.Err() != nil {
		runErr = ctx.Err()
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
		}
	} else if runErr == nil {
		runErr = errors.New("the engine did not return a JUnit report")
	}
	if result.Failed > 0 {
		runErr = errors.Join(runErr, result.saveScreenshots(runDir, engine.Screenshots, limit))
	}
	runErr = errors.Join(runErr, logFile.Close())
	if runErr != nil {
		result.Error = runErr.Error()
	}
	saveErr := saveTestResult(dir, runDir, result)
	m.touch(id, nil)
	op.l.Info("tests finished", "event", "test.end", "run", run, "ok", runErr == nil && saveErr == nil && result.Failed == 0,
		"passed", result.Passed, "failed", result.Failed, "skipped", result.Skipped, "duration_ms", result.DurationMS)
	return result, errors.Join(runErr, saveErr)
}

func (m *Manager) testRequest(op *op, options TestOptions, limit int64) (backend.TestRequest, error) {
	req := backend.TestRequest{Session: op.s.ID, Scheme: options.Scheme, Target: options.Target,
		Bundle: options.TestBundle, Component: options.Component, MaxBytes: limit}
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

func (m *Manager) runTests(ctx context.Context, op *op, runner backend.TestRunner, req backend.TestRequest, log io.Writer) (backend.TestOutput, error) {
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
	return runner.Test(ctx, op.d, req, log)
}

type testLog struct {
	w         io.Writer
	left      int64
	truncated bool
}

func (w *testLog) Write(p []byte) (int, error) {
	n := min(int64(len(p)), w.left)
	w.truncated = w.truncated || n < int64(len(p))
	if n > 0 {
		if _, err := w.w.Write(p[:n]); err != nil {
			return 0, err
		}
		w.left -= n
	}
	return len(p), nil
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
	data, err := os.ReadFile(filepath.Join(m.Store.Dir(id), testDir, "latest.json"))
	if err != nil {
		return nil, err
	}
	var result TestResult
	err = json.Unmarshal(data, &result)
	return &result, err
}

func (m *Manager) TestArtifact(id, run, name string) (*os.File, error) {
	if !store.ValidID(run) || !strings.HasPrefix(run, "test-") ||
		(name != testJUnit && name != testSummary && !testScreenshotName(name)) {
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
