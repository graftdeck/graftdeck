package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/session"
	"github.com/graftdeck/graftdeck/internal/store"
)

func useCLIEngine(t *testing.T, cfg *config.Config) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("TEST_GRAFTDECK_ENGINE_DIR", dir)
	script, err := os.ReadFile("testdata/x86sim.sh")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "x86sim")
	writeCLIFixture(t, path, string(script), 0700)
	cfg.Backend.Kind, cfg.Backend.Enabled = "x86sim", []string{"x86sim"}
	cfg.Backend.X86Sim.Command = []string{path}
	cfg.Backend.X86Sim.Shell = []string{path, "shell"}
	cfg.Backend.X86Sim.ShellBin = path
	cfg.Backend.X86Sim.Workspace = filepath.Join(dir, "workspace")
	cfg.Backend.X86Sim.Fidelity = "" // the fixture uses the engine default
	cfg.Backend.X86Sim.HomeReadyTimeout = "2s"
	cfg.Backend.X86Sim.Serve.URL = ""
	return dir
}

func cliSessionStore(t *testing.T, cfg config.Config, records ...store.Session) *store.Store {
	t.Helper()
	st, err := store.New(cfg.Paths.Sessions)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range records {
		if err := st.Create(&s); err != nil {
			t.Fatal(err)
		}
	}
	return st
}

func getCLISession(t *testing.T, st *store.Store, id string) *store.Session {
	t.Helper()
	s, err := st.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSessionsLiveJSONListsOnlyLiveRecordsNewestFirst(t *testing.T) {
	cfg := cliTestConfig(t)
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	cliSessionStore(t, cfg,
		store.Session{ID: "old", State: store.Ready, Created: base},
		store.Session{ID: "archived", State: store.Closed, Created: base.Add(time.Minute)},
		store.Session{ID: "pending", State: store.Releasing, Created: base.Add(2 * time.Minute)},
	)
	out := commandOutput(t, cfg, cmdSessions, "--live", "--json")
	var rows []store.Session
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		t.Fatalf("sessions did not print JSON: %v\n%s", err, out)
	}
	if len(rows) != 2 || rows[0].ID != "pending" || rows[0].State != store.Releasing || rows[1].ID != "old" {
		t.Fatalf("sessions --live --json = %s; want pending release followed by the older live session", out)
	}
}

func TestUpUsesExplicitBackendDeviceRuntimeAndActor(t *testing.T) {
	cfg, _, _, org := setupCLIAccounts(t)
	engine := useCLIEngine(t, &cfg)
	cfg.Backend.Kind = "xnulinux"
	cfg.Backend.Enabled = append(cfg.Backend.Enabled, "xnulinux")
	t.Setenv("GRAFTDECK_ACTOR", "agent:fallback")
	out := commandOutput(t, cfg, cmdUp, "--backend", "x86sim", "--device", "Fixture Phone", "--runtime", "24B8117", "--actor", "ci:smoke:ios")
	id := strings.TrimSpace(out)
	if !store.ValidID(id) {
		t.Fatalf("up stdout = %q, want one session ID", out)
	}
	s := getCLISession(t, cliSessionStore(t, cfg), id)
	if s.State != store.Ready || s.Ready == nil || s.Actor.Kind != "ci" || s.Actor.Name != "smoke:ios" || s.Backend != "x86sim" ||
		s.Org != org.ID || s.Device != "Fixture Phone" || s.Runtime != "24B8117" || s.Endpoints["device"] == "" {
		t.Fatalf("incorrect opened session: %+v", s)
	}
	assertCLIFile(t, filepath.Join(engine, s.Endpoints["device"]), "Fixture Phone\n24B8117\n")
}

func TestUpRejectsAProjectFileBeforeReservingASession(t *testing.T) {
	cfg := cliTestConfig(t)
	engine := useCLIEngine(t, &cfg)
	project := filepath.Join(t.TempDir(), "not-a-project")
	writeCLIFixture(t, project, "file", 0600)
	requireCLIError(t, cmdUp(cfg, []string{"--project", project}), "is not a directory")
	st := cliSessionStore(t, cfg)
	if rows, err := st.List(false); err != nil || len(rows) != 0 {
		t.Fatalf("invalid project published a session: %v, %v", rows, err)
	}
	if entries, err := os.ReadDir(engine); err != nil || len(entries) != 1 || entries[0].Name() != "x86sim" {
		t.Fatalf("invalid project changed the engine: %v, %v", entries, err)
	}
}

func TestUpPrintsTheArchivedSessionIDWhenTheEngineRejectsTheRuntime(t *testing.T) {
	cfg := cliTestConfig(t)
	engine := useCLIEngine(t, &cfg)
	writeCLIFixture(t, filepath.Join(engine, "runtime-unavailable"), "", 0600)
	out := commandOutput(t, cfg, func(cfg config.Config, args []string) error {
		requireCLIError(t, cmdUp(cfg, args), "fixture runtime unavailable")
		return nil
	}, "--runtime", "unknown-build")
	id := strings.TrimSpace(out)
	if !store.ValidID(id) {
		t.Fatalf("failed up stdout = %q, want archived session ID", out)
	}
	s := getCLISession(t, cliSessionStore(t, cfg), id)
	if s.State != store.Failed || s.Closed == nil || s.Endpoints["device"] != "" || !strings.Contains(s.Reason, "fixture runtime unavailable") {
		t.Fatalf("failed up did not archive the diagnostic: %+v", s)
	}
}

func TestDownReleasesTheDeviceAndArchivesTheSession(t *testing.T) {
	cfg := cliTestConfig(t)
	engine := useCLIEngine(t, &cfg)
	const id, phone = "session", "phone"
	device := filepath.Join(engine, phone)
	writeCLIFixture(t, device, "fixture device", 0600)
	st := cliSessionStore(t, cfg, store.Session{ID: id, State: store.Ready, Backend: "x86sim", Endpoints: map[string]string{"device": phone}})
	t.Setenv("GRAFTDECK_ACTOR", "agent:cleanup")
	if err := cmdDown(cfg, []string{id}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(device); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("down did not release the device: %v", err)
	}
	got := getCLISession(t, st, id)
	if got.State != store.Closed || got.Closed == nil || got.Reason != "down" || got.PendingDevice != "" || got.Stats[session.StatReleased] != true {
		t.Fatalf("down did not archive the session: %+v", got)
	}
	timeline := readCLITimeline(t, cfg, id)
	if !slices.ContainsFunc(timeline, func(e session.Entry) bool {
		return e.Event == "session.closed" && e.Actor == "agent:cleanup"
	}) {
		t.Fatalf("down did not record the actor from GRAFTDECK_ACTOR: %+v", timeline)
	}
	requireCLIError(t, cmdDown(cfg, []string{id}), "already closed")
}

func TestDownKeepsTheSessionLiveWhenDeviceReleaseFails(t *testing.T) {
	cfg, engine, st := readyCLIPhone(t)
	writeCLIFixture(t, filepath.Join(engine, "phone.release-blocked"), "", 0600)
	requireCLIError(t, cmdDown(cfg, []string{"test-session", "--actor", "operator"}), "fixture device is still in use")
	assertCLIFile(t, filepath.Join(engine, "phone"), "fixture device")
	got := getCLISession(t, st, "test-session")
	if got.State != store.Releasing || got.PendingDevice != "phone" || got.AfterRelease != store.Closed || got.Closed != nil {
		t.Fatalf("failed release should leave the session live and pending: %+v", got)
	}
}

func TestSessionCommandsRejectMissingArgumentsAndInvalidFlags(t *testing.T) {
	cfg := cliTestConfig(t)
	for _, tc := range []struct {
		name string
		run  func(config.Config, []string) error
		args []string
		want string
	}{
		{"up unknown flag", cmdUp, []string{"--unknown"}, "flag provided but not defined"},
		{"down no session", cmdDown, nil, "usage: down SESSION"},
		{"down flags before session", cmdDown, []string{"--actor", "ci:test", "phone"}, "usage: down SESSION"},
		{"down missing confirmation value", cmdDown, []string{"phone", "--confirm-released"}, "flag needs an argument"},
		{"run missing build scheme value", cmdRun, []string{"phone", "--scheme"}, "flag needs an argument"},
		{"screenshot missing session", cmdScreenshot, nil, "usage: screenshot SESSION"},
		{"apps invalid JSON flag", cmdApps, []string{"phone", "--json=maybe"}, "invalid boolean value"},
		{"app missing bundle", cmdApp, []string{"phone", "launch"}, "usage: app SESSION"},
		{"logs missing bundle", cmdLogs, []string{"phone"}, "usage: logs SESSION"},
		{"logs invalid lines", cmdLogs, []string{"phone", "test.app", "--lines", "recent"}, `invalid value "recent"`},
		{"live missing session", cmdLive, nil, "usage: live SESSION"},
		{"record invalid action", cmdRecord, []string{"phone", "pause"}, "record: start or stop"},
		{"timeline missing session", cmdTimeline, nil, "usage: timeline SESSION"},
		{"sessions invalid live flag", cmdSessions, []string{"--live=maybe"}, "invalid boolean value"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireCLIError(t, tc.run(cfg, tc.args), tc.want)
		})
	}
}

func TestTimelineOrdersArchivedEventsAndPrintsTheirDuration(t *testing.T) {
	cfg := cliTestConfig(t)
	st := cliSessionStore(t, cfg, store.Session{ID: "archive", State: store.Closed})
	writeCLIFixture(t, filepath.Join(st.Dir("archive"), "events.jsonl"),
		`{"ts":"2026-01-01T12:01:00Z","event":"session.closed","level":"INFO","actor":"human:tester","msg":"closed"}`+"\n"+
			"truncated line\n"+
			`{"ts":"2026-01-01T12:00:00Z","event":"app.launch","level":"INFO","actor":"ci:build","msg":"launched","duration_ms":1500}`+"\n", 0600)
	events := readCLITimeline(t, cfg, "archive")
	if len(events) != 2 || events[0].Event != "app.launch" || events[0].MS != 1500 || events[1].Event != "session.closed" {
		t.Fatalf("archived timeline = %+v", events)
	}
	text := commandOutput(t, cfg, cmdTimeline, "archive")
	if !strings.Contains(text, "launched (1.5 s)") || !strings.Contains(text, "ci:build") || !strings.Contains(text, "human:tester") {
		t.Fatalf("archived timeline text = %q", text)
	}
}

func readCLITimeline(t *testing.T, cfg config.Config, id string) []session.Entry {
	t.Helper()
	out := commandOutput(t, cfg, cmdTimeline, id, "--json")
	var events []session.Entry
	if err := json.Unmarshal([]byte(out), &events); err != nil {
		t.Fatalf("timeline is not JSON: %v\n%s", err, out)
	}
	return events
}
