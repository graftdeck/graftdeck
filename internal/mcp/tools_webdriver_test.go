package mcp

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/session"
	"github.com/graftdeck/graftdeck/internal/store"
	"github.com/graftdeck/graftdeck/internal/webdriver"
)

type fakeGateway struct {
	mu       sync.Mutex
	sessions []webdriver.SessionInfo
	ended    []string
}

func (g *fakeGateway) Sessions() []webdriver.SessionInfo {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.sessions)
}

func (g *fakeGateway) End(_ context.Context, id string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	for i, s := range g.sessions {
		if s.Session == id {
			g.sessions = slices.Delete(g.sessions, i, i+1)
			g.ended = append(g.ended, id)
			return true
		}
	}
	return false
}

func webdriverServer(t *testing.T, gw WebDriverGateway) (*Server, *session.Manager) {
	t.Helper()
	st, _ := store.New(t.TempDir())
	m := &session.Manager{Store: st, Backends: map[string]backend.Backend{"fake": &fake{}}, Default: "fake"}
	s := New("graftdeck", "test", Instructions)
	d := Deps{Manager: m, ProjectsDir: t.TempDir(), PanelURL: "https://panel.example/",
		AutomationVersions: map[string]string{"ios": "17.1.11", "android": "11.6.1"}}
	if gw != nil {
		d.WebDriver = func() WebDriverGateway { return gw }
	}
	Register(s, d)
	return s, m
}

func structuredOf(t *testing.T, r map[string]any) map[string]any {
	t.Helper()
	res, _ := r["result"].(map[string]any)
	out, _ := res["structuredContent"].(map[string]any)
	if out == nil {
		t.Fatalf("no structured content: %v", r)
	}
	return out
}

// webdriver_info tells an agent where to point a test client and what the gateway serves, from its own tables.
func TestWebDriverInfoDescribesTheGateway(t *testing.T) {
	s, _ := webdriverServer(t, &fakeGateway{})
	dev := agentTok("t_dev", "dev", identity.Viewer) // read-only: a viewer may read it
	r := call(t, s, dev, "tools/call", map[string]any{"name": "webdriver_info", "arguments": map[string]any{}})
	txt, isErr := toolText(t, r)
	got := structuredOf(t, r)
	urls, _ := got["urls"].(map[string]any)
	commands, _ := got["commands"].(map[string]any)
	ios, _ := commands["ios"].([]any)
	if isErr || got["available"] != true || urls["appium_1"] != "https://panel.example/wd/hub" || urls["appium_2_plus"] != "https://panel.example" ||
		!strings.Contains(txt, "https://panel.example/wd/hub") || !slices.Contains(ios, any("activateApp")) {
		t.Fatalf("info %v %v: %s", isErr, got, txt)
	}
	servers, _ := got["servers"].(map[string]any)
	if v := servers["ios"].(map[string]any)["version"]; v != "17.1.11" {
		t.Errorf("WDA version %v", v)
	}
	caps, _ := got["capabilities"].([]any)
	names := []string{}
	for _, c := range caps {
		cap := c.(map[string]any)
		names = append(names, cap["name"].(string))
		if notes, ok := cap["notes"].(string); !ok || notes == "" || len(cap) != 3 {
			t.Errorf("capability shape %v, want name, required and notes", cap)
		}
	}
	if !slices.Contains(names, "graftdeck:session") || !slices.Contains(names, "platformName") {
		t.Errorf("capabilities %v", names)
	}

	// the stdio server has no gateway and says where it is
	s, _ = webdriverServer(t, nil)
	r = call(t, s, dev, "tools/call", map[string]any{"name": "webdriver_info", "arguments": map[string]any{}})
	txt, _ = toolText(t, r)
	if structuredOf(t, r)["available"] != false || !strings.Contains(txt, "graftdeck serve") {
		t.Fatalf("without a gateway: %s", txt)
	}
}

// webdriver_sessions lists only sessions the caller can see; webdriver_end needs control and leaves the session open.
func TestWebDriverSessionsAndEnd(t *testing.T) {
	gw := &fakeGateway{}
	s, m := webdriverServer(t, gw)
	mine, err := m.Up(t.Context(), store.Actor{Kind: "agent", Name: "dev", Org: "o1", Owner: "token:t_dev"}, "fake", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	other, err := m.Up(t.Context(), store.Actor{Kind: "agent", Name: "x", Org: "o2", Owner: "token:t_x"}, "fake", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	gw.sessions = []webdriver.SessionInfo{{Session: mine.ID, Platform: "ios", Ready: true, Commands: 3, LastCommand: "POST /element"},
		{Session: other.ID, Platform: "android", Ready: true}}
	dev := agentTok("t_dev", "dev", identity.Developer)
	r := call(t, s, dev, "tools/call", map[string]any{"name": "webdriver_sessions", "arguments": map[string]any{}})
	listed, _ := structuredOf(t, r)["sessions"].([]any)
	if len(listed) != 1 || listed[0].(map[string]any)["session"] != mine.ID {
		t.Fatalf("listed %v, want only the caller's organization's session", listed)
	}

	viewer := agentTok("t_view", "view", identity.Viewer)
	end := func(c *Caller, id string) (string, bool) {
		return toolText(t, call(t, s, c, "tools/call", map[string]any{"name": "webdriver_end", "arguments": map[string]any{"session": id}}))
	}
	if txt, isErr := end(viewer, mine.ID); !isErr || len(gw.ended) != 0 {
		t.Fatalf("a viewer ended a WebDriver session: %q", txt)
	}
	// a developer of the same organization sees the session but does not drive someone else's
	if txt, isErr := end(agentTok("t_dev2", "dev2", identity.Developer), mine.ID); !isErr || len(gw.ended) != 0 {
		t.Fatalf("another developer ended the session: %q", txt)
	}
	if txt, isErr := end(dev, other.ID); !isErr || len(gw.ended) != 0 {
		t.Fatalf("another organization's session was ended: %q", txt)
	}
	if txt, isErr := end(dev, mine.ID); isErr || !strings.Contains(txt, "stays open") || !slices.Equal(gw.ended, []string{mine.ID}) {
		t.Fatalf("end %q %v, ended %v", txt, isErr, gw.ended)
	}
	if x, _ := m.Store.Get(mine.ID); x.State != store.Ready {
		t.Fatalf("the Graftdeck session is %s after webdriver_end", x.State)
	}
	if txt, isErr := end(dev, mine.ID); !isErr || !strings.Contains(txt, "no WebDriver session") {
		t.Fatalf("ending again: %q", txt)
	}
}
