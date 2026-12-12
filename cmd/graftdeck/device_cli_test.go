package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/session"
	"github.com/graftdeck/graftdeck/internal/store"
)

func readyCLIPhone(t *testing.T) (config.Config, string, *store.Store) {
	t.Helper()
	cfg := cliTestConfig(t)
	engine := useCLIEngine(t, &cfg)
	writeCLIFixture(t, filepath.Join(engine, "phone"), "fixture device", 0600)
	st := cliSessionStore(t, cfg, store.Session{
		ID: "test-session", State: store.Ready, Backend: "x86sim", Endpoints: map[string]string{"device": "phone"},
	})
	return cfg, engine, st
}

func TestAppsListsInstalledAppsAsTextAndJSON(t *testing.T) {
	cfg, engine, _ := readyCLIPhone(t)
	fixture, err := os.ReadFile("../../internal/backend/testdata/x86sim-listapps.json")
	if err != nil {
		t.Fatal(err)
	}
	writeCLIFixture(t, filepath.Join(engine, "apps.json"), string(fixture), 0600)
	out := commandOutput(t, cfg, cmdApps, "test-session", "--json")
	var apps []backend.App
	if err := json.Unmarshal([]byte(out), &apps); err != nil {
		t.Fatalf("apps did not print JSON: %v\n%s", err, out)
	}
	if !slices.ContainsFunc(apps, func(a backend.App) bool {
		return a.BundleID == "com.apple.Preferences" && a.Name == "Settings" && a.Version == "1.0" && a.Type == "System"
	}) {
		t.Fatalf("apps output missing Settings: %+v", apps)
	}
	text := strings.Join(strings.Fields(commandOutput(t, cfg, cmdApps, "test-session")), " ")
	if !strings.Contains(text, "BUNDLE ID NAME VERSION TYPE") || !strings.Contains(text, "com.apple.Preferences Settings 1.0 System") {
		t.Fatalf("apps table = %q", text)
	}
}

func TestAppTerminateActsOnTheBundleAndRecordsTheActor(t *testing.T) {
	cfg, engine, _ := readyCLIPhone(t)
	const bundle = "example.fixture.app"
	if err := cmdApp(cfg, []string{"test-session", "terminate", bundle, "--actor", "agent:tester"}); err != nil {
		t.Fatal(err)
	}
	assertCLIFile(t, filepath.Join(engine, "phone.terminated"), bundle+"\n")
	events := readCLITimeline(t, cfg, "test-session")
	if !slices.ContainsFunc(events, func(e session.Entry) bool {
		return e.Event == "app.terminate" && e.Actor == "agent:tester" && e.OK != nil && *e.OK && e.Fields["bundle_id"] == bundle
	}) {
		t.Fatalf("terminate did not record successful action by agent:tester: %+v", events)
	}
}

func TestLogsPrintsRequestedHistoryForTheBundle(t *testing.T) {
	cfg, _, _ := readyCLIPhone(t)
	out := commandOutput(t, cfg, cmdLogs, "test-session", "example.fixture.app", "--lines", "17")
	if want := "example.fixture.app: last 17 lines\n"; out != want {
		t.Fatalf("logs output = %q, want %q", out, want)
	}
}

func TestScreenshotPrintsPathToTheSavedPNG(t *testing.T) {
	cfg, engine, st := readyCLIPhone(t)
	t.Setenv("TMPDIR", t.TempDir())
	var fixture bytes.Buffer
	if err := png.Encode(&fixture, image.NewRGBA(image.Rect(0, 0, 4, 2))); err != nil {
		t.Fatal(err)
	}
	writeCLIFixture(t, filepath.Join(engine, "screen.png"), fixture.String(), 0600)
	out := commandOutput(t, cfg, cmdScreenshot, "test-session", "--actor", "human:tester")
	path := strings.TrimSpace(out)
	if filepath.Dir(path) != filepath.Join(st.Dir("test-session"), "screenshots") || filepath.Ext(path) != ".png" {
		t.Fatalf("screenshot printed unexpected path %q", out)
	}
	assertCLIFile(t, path, fixture.String())
}

func TestRunRejectsBuildSchemeForAPrebuiltApp(t *testing.T) {
	cfg, _, st := readyCLIPhone(t)
	if _, err := st.Update("test-session", func(s *store.Session) error {
		s.Stats[session.StatPrebuiltApp] = "Fixture.app"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	requireCLIError(t, cmdRun(cfg, []string{"test-session", "--scheme", "Debug"}), "prebuilt apps have no build scheme")
	logs, err := os.ReadDir(filepath.Join(st.Dir("test-session"), "logs"))
	if err != nil || len(logs) != 0 {
		t.Fatalf("run produced build logs for the rejected scheme: %v, %v", logs, err)
	}
}

func TestRecordStartUsesTheMaximumDuration(t *testing.T) {
	cfg, engine, st := readyCLIPhone(t)
	if err := cmdRecord(cfg, []string{"test-session", "start", "--max", "17"}); err != nil {
		t.Fatal(err)
	}
	assertCLIFile(t, filepath.Join(engine, "phone.recording"), "17\n")
	s := getCLISession(t, st, "test-session")
	recording, _ := s.Stats["recording"].(string)
	if recording == "" {
		t.Fatalf("record start did not mark the session as recording: %+v", s)
	}
}

func TestRecordStopKeepsNoEmptyMovieOnEngineFailure(t *testing.T) {
	cfg, _, st := readyCLIPhone(t)
	requireCLIError(t, cmdRecord(cfg, []string{"test-session", "stop"}), "fixture encoder failed")
	recordings, err := os.ReadDir(filepath.Join(st.Dir("test-session"), "recordings"))
	if err != nil || len(recordings) != 0 {
		t.Fatalf("failed recording left movie files: %v, %v", recordings, err)
	}
}

func fakeCLIEngineHTTP(t *testing.T, cfg *config.Config, response func(*http.Request) (string, error)) {
	t.Helper()
	cfg.Backend.X86Sim.Serve.URL = "http://engine.example.test"
	cfg.Backend.X86Sim.Serve.TokensFile = filepath.Join(cfg.Paths.Home, "engine-tokens.json")
	writeCLIFixture(t, cfg.Backend.X86Sim.Serve.TokensFile, `[{"role":"control","token":"fixture-control"}]`, 0600)
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	http.DefaultTransport = updateTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "engine.example.test" || r.Header.Get("Authorization") != "Bearer fixture-control" {
			return nil, fmt.Errorf("unexpected engine target or authentication for %s", r.URL)
		}
		body, err := response(r)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
}

func TestLivePrintsPublicViewerLinkForTheSessionDevice(t *testing.T) {
	cfg, _, _ := readyCLIPhone(t)
	cfg.Panel.DevicePublicURL = "https://viewer.example.test"
	cfg.Panel.DeviceViewerPath = "/viewer"
	fakeCLIEngineHTTP(t, &cfg, func(r *http.Request) (string, error) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/me":
			return `{}`, nil
		case "GET /api/links":
			return `[]`, nil
		case "POST /api/links":
			var request struct{ Phone, Role string }
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				return "", err
			}
			if request.Phone != "phone" || request.Role != "control" {
				return "", fmt.Errorf("wrong viewer request: %+v", request)
			}
			return `{"expires":1893456000,"urls":[{"kind":"local","url":"http://engine.example.test/?t=fixture-link&phone=phone"}]}`, nil
		default:
			return "", fmt.Errorf("unexpected engine request: %s %s", r.Method, r.URL)
		}
	})
	out := commandOutput(t, cfg, cmdLive, "test-session", "--actor", "ci:viewer")
	address, info, _ := strings.Cut(out, "\n")
	got, err := url.Parse(address)
	if err != nil {
		t.Fatalf("invalid device viewer URL %q: %v", address, err)
	}
	if got.Scheme != "https" || got.Host != "viewer.example.test" || got.Path != "/viewer/" ||
		got.Query().Get("phone") != "phone" || got.Query().Get("t") != "fixture-link" || !strings.Contains(info, "expires ") {
		t.Fatalf("live viewer output = %q", out)
	}
}
