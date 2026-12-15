package session

import (
	"bytes"
	"context"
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

type flowRunner struct {
	fakeBackend
	got []backend.TestRequest
}

func (*flowRunner) Name() string { return "android" }
func (f *flowRunner) Test(_ context.Context, _ backend.Device, req backend.TestRequest, _ io.Writer) (backend.TestOutput, error) {
	f.got = append(f.got, req)
	var shot bytes.Buffer
	_ = png.Encode(&shot, image.NewRGBA(image.Rect(0, 0, 2, 2)))
	return backend.TestOutput{JUnit: []byte(`<testsuites><testsuite name="Test Suite" tests="1" failures="0"><testcase name="login" classname="login" time="1"/></testsuite></testsuites>`),
		Screenshots: [][]byte{shot.Bytes()}}, nil
}

// session_test {flow, env} reaches an Android engine with the flow and its variables; a flow that is not in the
// project, a flow with test-method inputs or retries, variables without a flow and a flow on another engine are refused
// before anything runs.
func TestMaestroFlowOptions(t *testing.T) {
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	runner := &flowRunner{}
	m := &Manager{Store: st, Backends: map[string]backend.Backend{"android": runner}, Default: "android", Timeouts: Timeouts{Build: 5 * time.Second}}
	project := t.TempDir()
	if err := os.MkdirAll(filepath.Join(project, "flows"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "flows", "login.yaml"), []byte("appId: com.example\n---\n- launchApp\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := m.Up(t.Context(), store.Actor{}, "", backend.Target{}, project)
	if err != nil {
		t.Fatal(err)
	}
	before := time.Now()
	result, err := m.Test(t.Context(), store.Actor{}, s.ID, TestOptions{Flow: "flows/login.yaml", Env: map[string]string{"PASSWORD": "hunter2-secret"}}, nil)
	if err != nil || result.Passed != 1 || len(result.Screenshots) != 1 || len(runner.got) != 1 || runner.got[0].Flow != "flows/login.yaml" || runner.got[0].Env["PASSWORD"] != "hunter2-secret" {
		t.Fatalf("flow run: %+v, %v, %+v", result, err, runner.got)
	}
	latest, err := m.LatestTest(s.ID)
	if err != nil || result.Kind != "maestro" || result.Started.Before(before) ||
		latest.Kind != result.Kind || !latest.Started.Equal(result.Started) {
		t.Fatalf("saved flow metadata: run %+v, latest %+v, error %v", result, latest, err)
	}
	for name, options := range map[string]TestOptions{
		"no such flow":       {Flow: "flows/missing.yaml"},
		"outside":            {Flow: "../flows/login.yaml"},
		"with a target":      {Flow: "flows/login.yaml", Target: "com.example.LoginTest"},
		"with retries":       {Flow: "flows/login.yaml", RetryFailed: 1},
		"env without a flow": {Env: map[string]string{"PASSWORD": "x"}},
		"bad variable name":  {Flow: "flows/login.yaml", Env: map[string]string{"pass word": "x"}},
	} {
		if _, err := m.Test(t.Context(), store.Actor{}, s.ID, options, nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if len(runner.got) != 1 {
		t.Fatalf("a refused flow reached the engine: %+v", runner.got[1:])
	}

	ios := newTestManager(t, &fakeTestRunner{started: make(chan backend.TestRequest, 1), release: make(chan struct{})})
	x := up(t, ios)
	if _, err := ios.Test(t.Context(), store.Actor{}, x.ID, TestOptions{Flow: "flows/login.yaml"}, nil); err == nil || !strings.Contains(err.Error(), "Android sessions") {
		t.Fatalf("a flow on another engine: %v", err)
	}
}
