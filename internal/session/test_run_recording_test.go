package session

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
)

const recordedTestVideo = "test video bytes"

type testRecordingBackend struct {
	scriptedTestBackend
	maxSeconds int
	beforeStop func()
}

func (b *testRecordingBackend) Test(ctx context.Context, d backend.Device, req backend.TestRequest, w io.Writer) (backend.TestOutput, error) {
	b.add("test")
	return b.scriptedTestBackend.Test(ctx, d, req, w)
}

func (b *testRecordingBackend) RecordStart(_ context.Context, _ backend.Device, maxSeconds int) error {
	b.maxSeconds = maxSeconds
	b.add("record start")
	return nil
}

func (b *testRecordingBackend) RecordStop(ctx context.Context, _ backend.Device, w io.Writer) error {
	if b.beforeStop != nil {
		b.beforeStop()
	}
	b.add("record stop")
	if err := ctx.Err(); err != nil {
		return err
	}
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 30*time.Second {
		return errors.New("recording stop needs a short deadline")
	}
	_, err := io.WriteString(w, recordedTestVideo)
	return err
}

func testRecordingPass(context.Context, backend.TestRequest, io.Writer) (backend.TestOutput, error) {
	return backend.TestOutput{JUnit: []byte(`<testsuite><testcase name="testLaunch"/></testsuite>`)}, nil
}

func assertTestVideo(t *testing.T, m *Manager, id string, result *TestResult) {
	t.Helper()
	if result == nil || result.Video != "video.mp4" {
		t.Fatalf("missing test video in result: %+v", result)
	}
	latest, err := m.LatestTest(id)
	if err != nil || latest.ID != result.ID || latest.Video != result.Video || latest.RecordingNote != result.RecordingNote {
		t.Fatalf("recording missing from durable result: %+v, %v", latest, err)
	}
	f, err := m.TestArtifact(id, result.ID, result.Video)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if got, err := io.ReadAll(f); err != nil || string(got) != recordedTestVideo {
		t.Fatalf("test video = %q, %v", got, err)
	}
}

func TestTestRecordingSavesVideoWithResult(t *testing.T) {
	b := &testRecordingBackend{scriptedTestBackend: scriptedTestBackend{run: testRecordingPass}}
	m := newTestManager(t, b)
	s := up(t, m)
	result, err := m.Test(t.Context(), agent, s.ID, TestOptions{Record: true}, nil)
	if err != nil || result.Passed != 1 || result.RecordingNote != "" {
		t.Fatalf("test run: %+v, %v", result, err)
	}
	assertTestVideo(t, m, s.ID, result)
	want := []string{"sync", "record start", "test", "record stop"}
	if got := b.got(); !slices.Equal(got[len(got)-len(want):], want) || b.maxSeconds != 300 {
		t.Fatalf("recording calls = %v, limit = %d seconds", got, b.maxSeconds)
	}
}

func TestTestRecordingStopsAfterFailure(t *testing.T) {
	engineErr := errors.New("engine failed")
	b := &testRecordingBackend{scriptedTestBackend: scriptedTestBackend{
		run: func(context.Context, backend.TestRequest, io.Writer) (backend.TestOutput, error) {
			return backend.TestOutput{}, engineErr
		},
	}}
	m := newTestManager(t, b)
	s := up(t, m)
	result, err := m.Test(t.Context(), agent, s.ID, TestOptions{Record: true}, nil)
	if !errors.Is(err, engineErr) {
		t.Fatalf("test run error = %v, want %v", err, engineErr)
	}
	assertTestVideo(t, m, s.ID, result)
}

func TestTestRecordingCoversRetry(t *testing.T) {
	b := &testRecordingBackend{scriptedTestBackend: scriptedTestBackend{
		run: func(ctx context.Context, req backend.TestRequest, w io.Writer) (backend.TestOutput, error) {
			if req.Target == "UI/Login/testLaunch" {
				return testRecordingPass(ctx, req, w)
			}
			return backend.TestOutput{JUnit: []byte(`<testsuite><testcase classname="UI.Login" name="testLaunch"><failure/></testcase></testsuite>`)}, backend.TestVerdictExit{Code: 1}
		},
	}}
	m := newTestManager(t, b)
	s := up(t, m)
	result, err := m.Test(t.Context(), agent, s.ID, TestOptions{Record: true, RetryFailed: 1}, nil)
	if err != nil || result.Passed != 1 || result.Flaky != 1 {
		t.Fatalf("test retry: %+v, %v", result, err)
	}
	assertTestVideo(t, m, s.ID, result)
	want := []string{"sync", "record start", "test", "sync", "test", "record stop"}
	if got := b.got(); !slices.Equal(got[len(got)-len(want):], want) {
		t.Fatalf("recording calls across retry = %v", got)
	}
}

func TestTestRecordingStopsAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	b := &testRecordingBackend{scriptedTestBackend: scriptedTestBackend{
		run: func(ctx context.Context, _ backend.TestRequest, _ io.Writer) (backend.TestOutput, error) {
			cancel()
			return backend.TestOutput{}, ctx.Err()
		},
	}}
	m := newTestManager(t, b)
	s := up(t, m)
	result, err := m.Test(ctx, agent, s.ID, TestOptions{Record: true}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("test run error = %v, want cancellation", err)
	}
	assertTestVideo(t, m, s.ID, result)
}

func TestTestRecordingStopsBeforeRelease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		running, stopping, finishStop := make(chan struct{}), make(chan struct{}), make(chan struct{})
		b := &testRecordingBackend{scriptedTestBackend: scriptedTestBackend{
			run: func(ctx context.Context, _ backend.TestRequest, _ io.Writer) (backend.TestOutput, error) {
				close(running)
				<-ctx.Done()
				return backend.TestOutput{}, ctx.Err()
			},
		}, beforeStop: func() {
			close(stopping)
			<-finishStop
		}}
		m := newTestManager(t, b)
		s := up(t, m)
		finished, closed := make(chan *TestResult, 1), make(chan error, 1)
		go func() {
			result, err := m.Test(t.Context(), agent, s.ID, TestOptions{Record: true}, nil)
			if !errors.Is(err, context.Canceled) {
				t.Errorf("test run error = %v, want cancellation", err)
			}
			finished <- result
		}()
		<-running
		go func() { closed <- m.Down(t.Context(), agent, s.ID, "closed while recording") }()
		<-stopping
		synctest.Wait()
		if slices.Contains(b.got(), "release") {
			t.Error("device was released before the recording could be saved")
		}
		close(finishStop)
		if err := <-closed; err != nil {
			t.Fatal(err)
		}
		assertTestVideo(t, m, s.ID, <-finished)
	})
}

func TestTestRecordingRequiresRecorder(t *testing.T) {
	b := &scriptedTestBackend{run: func(context.Context, backend.TestRequest, io.Writer) (backend.TestOutput, error) {
		t.Error("started a test with unsupported recording requested")
		return backend.TestOutput{}, nil
	}}
	m := newTestManager(t, b)
	s := up(t, m)
	calls := b.got()
	result, err := m.Test(t.Context(), agent, s.ID, TestOptions{Record: true}, nil)
	var unsupported ErrNotSupported
	if result != nil || !errors.As(err, &unsupported) || unsupported.What != "screen recording" || !slices.Equal(b.got(), calls) {
		t.Fatalf("unsupported recording: result=%+v err=%v calls=%v", result, err, b.got())
	}
	if _, err := m.LatestTest(s.ID); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("unsupported recording created a test result: %v", err)
	}
}

func TestTestRecordingLeavesManualRecordingAlone(t *testing.T) {
	b := &testRecordingBackend{scriptedTestBackend: scriptedTestBackend{run: testRecordingPass}}
	m := newTestManager(t, b)
	s := up(t, m)
	if err := m.RecordStart(t.Context(), agent, s.ID, 20); err != nil {
		t.Fatal(err)
	}
	calls := b.got()
	result, err := m.Test(t.Context(), agent, s.ID, TestOptions{Record: true}, nil)
	if err != nil || result.Passed != 1 || result.Video != "" || !strings.Contains(result.RecordingNote, "already active") {
		t.Fatalf("test during a manual recording: %+v, %v", result, err)
	}
	if got := b.got()[len(calls):]; !slices.Equal(got, []string{"sync", "test"}) {
		t.Fatalf("test interfered with the manual recording: %v", got)
	}
	if stored, err := m.Store.Get(s.ID); err != nil || stored.Stats["recording"] == nil {
		t.Fatalf("manual recording marker lost: %+v, %v", stored, err)
	}
}

func TestTestRecordingKeepsVideoAtLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &testRecordingBackend{scriptedTestBackend: scriptedTestBackend{
			run: func(ctx context.Context, req backend.TestRequest, w io.Writer) (backend.TestOutput, error) {
				time.Sleep(301 * time.Second)
				return testRecordingPass(ctx, req, w)
			},
		}}
		m := newTestManager(t, b)
		m.Timeouts.Build = 10 * time.Minute
		s := up(t, m)
		result, err := m.Test(t.Context(), agent, s.ID, TestOptions{Record: true}, nil)
		if err != nil || result.Passed != 1 || !strings.Contains(result.RecordingNote, "300-second recording limit") {
			t.Fatalf("test exceeded the recording limit: %+v, %v", result, err)
		}
		assertTestVideo(t, m, s.ID, result)
	})
}
