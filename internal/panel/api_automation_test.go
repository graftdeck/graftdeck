package panel

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/session"
	"github.com/graftdeck/graftdeck/internal/store"
	"github.com/graftdeck/graftdeck/internal/webdriver"
)

type automationGatewayStub struct {
	webdriverGateway
	sessions []webdriver.SessionInfo
	ended    []string
}

func (g *automationGatewayStub) Sessions() []webdriver.SessionInfo { return g.sessions }

func (g *automationGatewayStub) End(_ context.Context, id string) bool {
	for i, item := range g.sessions {
		if item.Session == id {
			g.sessions = slices.Delete(g.sessions, i, i+1)
			g.ended = append(g.ended, id)
			return true
		}
	}
	return false
}

func assertAutomationKeys(t *testing.T, got map[string]any, keys ...string) {
	t.Helper()
	slices.Sort(keys)
	if actual := slices.Sorted(maps.Keys(got)); !slices.Equal(actual, keys) {
		t.Fatalf("keys %v, want %v", actual, keys)
	}
}

func automationResponse(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return out
}

func TestAutomationRoutePermissions(t *testing.T) {
	f := fixture(t)
	want := []routeInfo{
		{Pattern: "GET /api/automation", Perm: identity.PermView},
		{Pattern: "GET /api/automation/sessions", Perm: identity.PermView},
		{Pattern: "POST /api/automation/sessions/{id}/end", Perm: identity.PermUse, Session: 2},
		{Pattern: "GET /api/automation/runs", Perm: identity.PermView},
	}
	for _, rt := range want {
		if !slices.Contains(f.routes, rt) {
			t.Errorf("missing route %+v", rt)
		}
		method, path, _ := strings.Cut(rt.Pattern, " ")
		path = strings.ReplaceAll(path, "{id}", "missing")
		if w := f.call(method, path, "", ""); w.Code != http.StatusUnauthorized {
			t.Errorf("%s without sign-in: %d %s", rt.Pattern, w.Code, w.Body)
		}
	}
}

func TestAutomationInfoPlatformsAndShape(t *testing.T) {
	f := fixture(t)
	_, viewer := f.member(t, identity.Viewer)
	for _, tt := range []struct {
		name, android string
		ios           bool
	}{
		{"no automation on xnulinux", "", false},
		{"x86sim only", "", true},
		{"cuttlefish only", config.AndroidCuttlefish, false},
		{"emulator and x86sim", config.AndroidEmulatorEngine, true},
		{"physical only", config.AndroidPhysicalEngine, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config.Default()
			cfg.Backend.X86Sim.Automation.Version, cfg.Backend.Android.Automation.Version = "1.2.3", "4.5.6"
			f.ConfigJSON = func() any { return cfg }
			f.Manager.Backends = map[string]backend.Backend{"xnulinux": &backend.XNULinux{}}
			if tt.ios {
				f.Manager.Backends["x86sim"] = &backend.X86Sim{}
			}
			if tt.android != "" {
				cfg.Backend.Android.Engine = tt.android
				f.Manager.Backends["android"] = backend.NewAndroid(cfg.Backend.Android, t.TempDir(), false, 0)
			}
			w := f.call(http.MethodGet, "/api/automation", viewer, "")
			if w.Code != http.StatusOK {
				t.Fatalf("info: %d %s", w.Code, w.Body)
			}
			got := automationResponse(t, w.Body.Bytes())
			assertAutomationKeys(t, got, "available", "urls", "auth", "capabilities", "session_url", "servers", "commands", "lifecycle", "guide", "platforms", "examples")
			platforms := got["platforms"].(map[string]any)
			assertAutomationKeys(t, platforms, "ios", "android")
			for name, engine := range map[string]string{"ios": map[bool]string{true: "x86sim"}[tt.ios], "android": tt.android} {
				p := platforms[name].(map[string]any)
				assertAutomationKeys(t, p, "enabled", "engine")
				if p["enabled"] != (engine != "") || p["engine"] != engine {
					t.Errorf("platform %s: %v, want engine %q", name, p, engine)
				}
			}
			urls := got["urls"].(map[string]any)
			assertAutomationKeys(t, urls, "appium_1", "appium_2_plus")
			servers := got["servers"].(map[string]any)
			assertAutomationKeys(t, servers, "ios", "android")
			for name, version := range map[string]string{"ios": "1.2.3", "android": "4.5.6"} {
				server := servers[name].(map[string]any)
				assertAutomationKeys(t, server, "server", "version")
				if server["version"] != version || server["server"] == "" {
					t.Errorf("%s automation server: %v", name, server)
				}
			}
			cap := got["capabilities"].([]any)[0].(map[string]any)
			assertAutomationKeys(t, cap, "name", "required", "notes")
			if got["available"] != true || urls["appium_1"] != f.PublicURL+"/wd/hub" || urls["appium_2_plus"] != f.PublicURL ||
				cap["name"] != "platformName" || cap["required"] != true || cap["notes"] == "" {
				t.Fatalf("unexpected gateway info %v", got)
			}
			var names []string
			for _, e := range got["examples"].([]any) {
				item := e.(map[string]any)
				assertAutomationKeys(t, item, "name", "path", "what")
				names = append(names, item["name"].(string))
				path, _, _ := strings.Cut(item["path"].(string), "#")
				if _, err := os.Stat(filepath.Join("..", "..", path)); err != nil || item["what"] == "" {
					t.Errorf("example %v: %v", item, err)
				}
			}
			if !slices.Equal(names, []string{"HelloAgent Python", "HelloAgent WebdriverIO", "HelloAgent Java", "HelloAgent Robot Framework", "HelloNFC"}) {
				t.Errorf("examples %v", names)
			}
		})
	}
}

func automationSessionRecord(t *testing.T, f *panelFixture, id, org, owner, backendName string, state store.State) *store.Session {
	t.Helper()
	x := &store.Session{ID: id, Org: org, Owner: owner, Backend: backendName, State: state,
		Device: "Test device", Actor: store.Actor{Name: "Test owner"}, Created: time.Now().UTC()}
	if err := os.MkdirAll(f.Manager.Store.Dir(id), 0700); err != nil {
		t.Fatal(err)
	}
	if err := f.Manager.Store.Save(x); err != nil {
		t.Fatal(err)
	}
	return x
}

func TestAutomationSessionsAreScopedAndNewestFirst(t *testing.T) {
	f := fixture(t)
	dev, developer := f.member(t, identity.Developer)
	_, viewer := f.member(t, identity.Viewer)
	other, err := f.Identity.CreateOrg("Other", f.owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	foreign, _, err := f.Identity.CreateToken(identity.Agent, other.ID, f.owner.ID, "other", identity.Viewer, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	mine := automationSessionRecord(t, f, "mine", f.org, "user:"+dev.ID, "x86sim", store.Ready)
	automationSessionRecord(t, f, "legacy", "", "", "android", store.Ready)
	automationSessionRecord(t, f, "hidden", other.ID, "user:"+dev.ID, "android", store.Ready)
	idle := time.Now().UTC().Truncate(time.Second)
	f.webdriver = &automationGatewayStub{sessions: []webdriver.SessionInfo{
		{Session: "legacy", Platform: "android", IdleUntil: idle},
		{Session: "missing", Platform: "android", IdleUntil: idle},
		{Session: "hidden", Platform: "android", IdleUntil: idle},
		{Session: mine.ID, Platform: "ios", Attached: true, Commands: 3, LastCommand: "GET /source", IdleUntil: idle},
	}}
	for _, tt := range []struct {
		cred   string
		ids    []string
		canEnd bool
	}{
		{developer, []string{"mine", "legacy"}, true},
		{viewer, []string{"mine", "legacy"}, false},
		{foreign, []string{"hidden"}, false},
	} {
		w := f.call(http.MethodGet, "/api/automation/sessions", tt.cred, "")
		if w.Code != http.StatusOK {
			t.Fatalf("sessions: %d %s", w.Code, w.Body)
		}
		got := automationResponse(t, w.Body.Bytes())
		assertAutomationKeys(t, got, "available", "sessions")
		items := got["sessions"].([]any)
		if got["available"] != true || len(items) != len(tt.ids) {
			t.Fatalf("sessions: %v, want %v", got, tt.ids)
		}
		for i, value := range items {
			row := value.(map[string]any)
			assertAutomationKeys(t, row, "session", "platform", "attached", "commands", "last_command", "idle_ends", "device", "owner", "can_end")
			if row["session"] != tt.ids[i] || row["idle_ends"] != idle.Format(time.RFC3339) ||
				row["device"] != mine.Device || row["owner"] != mine.Actor.Name || row["can_end"] != (tt.canEnd && i == 0) {
				t.Errorf("unexpected session %v", row)
			}
			if row["session"] == "mine" && (row["platform"] != "ios" || row["commands"] != float64(3) ||
				row["attached"] != true || row["last_command"] != "GET /source") {
				t.Errorf("missing gateway detail: %v", row)
			}
		}
	}
}

func TestAutomationEndRequiresSessionControl(t *testing.T) {
	f := fixture(t)
	dev, developer := f.member(t, identity.Developer)
	_, viewer := f.member(t, identity.Viewer)
	other, err := f.Identity.CreateOrg("Other", f.owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	mine := automationSessionRecord(t, f, "mine", f.org, "user:"+dev.ID, "x86sim", store.Ready)
	automationSessionRecord(t, f, "theirs", f.org, "user:another", "x86sim", store.Ready)
	automationSessionRecord(t, f, "hidden", other.ID, "user:"+dev.ID, "x86sim", store.Ready)
	g := &automationGatewayStub{sessions: []webdriver.SessionInfo{{Session: "mine"}, {Session: "theirs"}, {Session: "hidden"}}}
	f.webdriver = g
	for _, tt := range []struct {
		cred, id string
		status   int
	}{
		{viewer, "mine", http.StatusForbidden},
		{developer, "theirs", http.StatusForbidden},
		{developer, "hidden", http.StatusNotFound},
		{developer, "mine", http.StatusOK},
		{developer, "mine", http.StatusNotFound},
	} {
		w := f.call(http.MethodPost, "/api/automation/sessions/"+tt.id+"/end", tt.cred, "")
		if w.Code != tt.status {
			t.Fatalf("end %s: %d %s, want %d", tt.id, w.Code, w.Body, tt.status)
		}
		body := automationResponse(t, w.Body.Bytes())
		if tt.status == http.StatusOK {
			assertAutomationKeys(t, body, "ended")
			if body["ended"] != true {
				t.Fatalf("end response %v", body)
			}
		} else {
			assertAutomationKeys(t, body, "error")
			if tt.id == "mine" && tt.status == http.StatusNotFound && !strings.Contains(body["error"].(string), "no WebDriver session") {
				t.Fatalf("wrong error: %v", body)
			}
		}
	}
	if x, err := f.Manager.Store.Get(mine.ID); err != nil || x.State != store.Ready || !slices.Equal(g.ended, []string{mine.ID}) {
		t.Fatalf("end state %v, %v, gateway calls %v", x, err, g.ended)
	}
}

func automationTestRecord(t *testing.T, f *panelFixture, id string, result session.TestResult) {
	t.Helper()
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(f.Manager.Store.Dir(id), "tests")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "latest.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func automationRunRows(t *testing.T, f *panelFixture, cred, query string) []any {
	t.Helper()
	w := f.call(http.MethodGet, "/api/automation/runs"+query, cred, "")
	if w.Code != http.StatusOK {
		t.Fatalf("runs: %d %s", w.Code, w.Body)
	}
	got := automationResponse(t, w.Body.Bytes())
	assertAutomationKeys(t, got, "runs")
	return got["runs"].([]any)
}

func TestAutomationRunsScopeShapeAndLimit(t *testing.T) {
	f := fixture(t)
	_, viewer := f.member(t, identity.Viewer)
	other, err := f.Identity.CreateOrg("Other", f.owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	otherToken, _, err := f.Identity.CreateToken(identity.Agent, other.ID, f.owner.ID, "other", identity.Viewer, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	for i := range 33 {
		id := fmt.Sprintf("20260101-%06d-archive", i)
		automationSessionRecord(t, f, id, f.org, "user:someone", "x86sim", store.Closed)
		automationTestRecord(t, f, id, session.TestResult{Started: now.Add(-time.Duration(i) * time.Hour), Kind: "xctest", Passed: 3})
	}
	legacy := automationSessionRecord(t, f, "20260101-000034-legacy", "", "", "android", store.Closed)
	automationTestRecord(t, f, legacy.ID, session.TestResult{Log: "test-legacy.log", Failed: 1, Skipped: 2, DurationMS: 345})
	dir := filepath.Join(f.Manager.Store.Dir(legacy.ID), "logs")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	started := now.Add(time.Hour).Format(time.RFC3339)
	log := "== graftdeck test · session " + legacy.ID + " · started " + started + "\n== engine android · Maestro flow flows/login.yaml\n"
	if err := os.WriteFile(filepath.Join(dir, "test-legacy.log"), []byte(log), 0600); err != nil {
		t.Fatal(err)
	}
	hidden := automationSessionRecord(t, f, "20260101-000035-other", other.ID, "user:someone", "android", store.Closed)
	automationTestRecord(t, f, hidden.ID, session.TestResult{Started: now.Add(2 * time.Hour), Error: "engine failed\nsecond line"})

	for _, q := range []string{"?limit=0", "?limit=101", "?limit=-1", "?limit=abc", "?limit=2.5", "?limit=", "?limit=1&limit=2", "?limit=%FF"} {
		w := f.call(http.MethodGet, "/api/automation/runs"+q, viewer, "")
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", q, w.Code, w.Body)
		}
	}
	for _, tt := range []struct {
		query string
		count int
	}{{"", 30}, {"?limit=1", 1}, {"?limit=100", 34}} {
		runs := automationRunRows(t, f, viewer, tt.query)
		if len(runs) != tt.count {
			t.Fatalf("%s: got %d runs, want %d", tt.query, len(runs), tt.count)
		}
		row := runs[0].(map[string]any)
		assertAutomationKeys(t, row, "session", "device", "platform", "kind", "status", "passed", "failed", "skipped", "started", "duration_ms", "summary")
		if row["session"] != legacy.ID || row["device"] != legacy.Device || row["platform"] != "android" ||
			row["kind"] != "maestro" || row["started"] != started || row["status"] != "failed" ||
			row["passed"] != float64(0) || row["failed"] != float64(1) || row["skipped"] != float64(2) ||
			row["duration_ms"] != float64(345) || row["summary"] != "0 passed, 1 failed, 2 skipped" {
			t.Errorf("newest run: %v", row)
		}
		for i, value := range runs[1:] {
			older := value.(map[string]any)
			if older["session"] != fmt.Sprintf("20260101-%06d-archive", i) || older["status"] != "passed" {
				t.Errorf("run %d: %v", i+1, older)
			}
		}
	}
	foreignRuns := automationRunRows(t, f, otherToken, "")
	if len(foreignRuns) != 1 {
		t.Fatalf("other org runs: %v", foreignRuns)
	}
	if row := foreignRuns[0].(map[string]any); row["session"] != hidden.ID || row["kind"] != "instrumentation" ||
		row["status"] != "error" || row["summary"] != "engine failed" {
		t.Errorf("other org run: %v", row)
	}
}

func TestAutomationRunsBoundsArchivedReads(t *testing.T) {
	f := fixture(t)
	x := automationSessionRecord(t, f, "20260101-000000-archived", f.org, "", "x86sim", store.Closed)
	dir := filepath.Join(f.Manager.Store.Dir(x.ID), "tests")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	// Reading the old session's invalid summary would fail the request.
	if err := os.WriteFile(filepath.Join(dir, "latest.json"), []byte("invalid summary"), 0600); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 200; i++ {
		id := fmt.Sprintf("20260101-%06d-new", i)
		automationSessionRecord(t, f, id, f.org, "", "x86sim", store.Closed)
	}
	if runs := automationRunRows(t, f, f.cookie, "?limit=100"); len(runs) != 0 {
		t.Fatalf("runs outside the window: %v", runs)
	}
	automationTestRecord(t, f, x.ID, session.TestResult{Started: time.Now(), Kind: "xctest", Passed: 1})
	j := f.jobs.start("test", x.ID, "Run tests", time.Second, func(context.Context, *job) (any, error) {
		return nil, nil
	})
	select {
	case <-j.Done():
	case <-time.After(time.Second):
		t.Fatal("test job did not finish")
	}
	if runs := automationRunRows(t, f, f.cookie, "?limit=1"); len(runs) != 1 || runs[0].(map[string]any)["session"] != x.ID {
		t.Fatalf("recent job on an older session: %v", runs)
	}
}
