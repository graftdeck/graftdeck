package mcp

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/graftdeck/graftdeck/internal/identity"
)

// The installation's log and every engine's devices span all organizations: a team admin's agent does not get them.
func TestInstallationWideToolsAreForInstallationAdminsOnly(t *testing.T) {
	s, _, _ := newServer(t)
	teamAdmin := agentTok("t_ta", "ta", identity.Admin)
	tools := toolNames(t, s, teamAdmin)
	for _, n := range []string{"logs_query", "devices_list", "xcodes_list"} {
		if _, ok := tools[n]; ok {
			t.Errorf("a team admin's agent sees %s", n)
		}
	}
	if _, ok := toolNames(t, s, local("owner"))["logs_query"]; !ok {
		t.Error("the installation's own caller lost logs_query")
	}
}

// Each request without a known session id starts an agent session: the table stays bounded.
func TestHTTPSessionTableIsBounded(t *testing.T) {
	s, _, _ := newServer(t)
	old := MaxHTTPSessions
	MaxHTTPSessions = 5
	defer func() { MaxHTTPSessions = old }()
	h := s.HTTP(func(*http.Request) Caller { return *agentTok("t_a", "a", identity.Developer) })
	post := func(sid string) string {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		if sid != "" {
			r.Header.Set("Mcp-Session-Id", sid)
		}
		h.ServeHTTP(w, r)
		return w.Header().Get("Mcp-Session-Id")
	}
	first := post("")
	if post(first) != first {
		t.Fatal("a known session was not kept")
	}
	for i := 0; i < 40; i++ {
		post("")
	}
	newest := post("")
	if post(newest) != newest {
		t.Fatal("a recent session was dropped")
	}
	if post(first) == first { // 40 newer sessions with room for 5: the first one is gone, so the table did not grow
		t.Fatal("the oldest of 42 sessions is still kept with a limit of 5")
	}
}
