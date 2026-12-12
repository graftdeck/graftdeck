package mcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/session"
	"github.com/graftdeck/graftdeck/internal/store"
)

func TestSessionListCanIncludeArchivesWithoutCrossingOrganizations(t *testing.T) {
	s, m, _ := newServer(t)
	owner := agentTok("owner", "Owner", identity.Developer)
	other := agentTok("other", "Other", identity.Developer)
	other.P.Org, other.P.Token.Org = "o2", "o2"
	live := openToolSession(t, m, owner, "")
	archive := openToolSession(t, m, owner, "")
	openToolSession(t, m, other, "")
	if err := m.Down(t.Context(), store.Actor{}, archive.ID, "finished"); err != nil {
		t.Fatal(err)
	}
	viewer := agentTok("viewer", "Viewer", identity.Viewer)
	for _, tc := range []struct {
		name string
		args map[string]any
		want []string
	}{
		{"default", nil, []string{live.ID}},
		{"with archives", map[string]any{"live": false}, []string{live.ID, archive.ID}},
		{"non-boolean keeps default", map[string]any{"live": "false"}, []string{live.ID}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg, failed := toolText(t, callTool(t, s, viewer, "sessions_list", tc.args))
			var rows []struct {
				ID string `json:"session"`
			}
			if err := json.Unmarshal([]byte(msg), &rows); failed || err != nil {
				t.Fatalf("session list = %q, MCP error=%t, decode error=%v", msg, failed, err)
			}
			ids := make([]string, 0, len(rows))
			for _, row := range rows {
				ids = append(ids, row.ID)
			}
			slices.Sort(ids)
			want := slices.Clone(tc.want)
			slices.Sort(want)
			if !slices.Equal(ids, want) {
				t.Fatalf("session list = %v, want %v", ids, want)
			}
		})
	}
}

func TestSessionTimelineLimitKeepsTheNewestEntry(t *testing.T) {
	s, m, _ := newServer(t)
	owner := agentTok("owner", "Owner", identity.Developer)
	x := openToolSession(t, m, owner, "")
	if err := m.Down(t.Context(), store.Actor{}, x.ID, "finished"); err != nil {
		t.Fatal(err)
	}
	viewer := agentTok("viewer", "Viewer", identity.Viewer)
	for _, limit := range []int{1, -10} {
		msg, failed := toolText(t, callTool(t, s, viewer, "session_timeline", map[string]any{"session": x.ID, "limit": limit}))
		var timeline []session.Entry
		if err := json.Unmarshal([]byte(msg), &timeline); failed || err != nil || len(timeline) != 1 || timeline[0].Event != "session.closed" {
			t.Fatalf("timeline with limit %d: %q, MCP error=%t, decode error=%v", limit, msg, failed, err)
		}
	}
}

func TestLogsQueryFiltersAndLimitsInstallationLogs(t *testing.T) {
	s, m, _ := newServer(t)
	logDir := t.TempDir()
	Register(s, Deps{Manager: m, LogsDir: logDir})
	const newest = `{"component":"session","session_id":"mine","level":"ERROR","msg":"Latest build failure"}`
	logs := `{"component":"session","session_id":"mine","level":"WARN","msg":"Earlier build warning"}
` + newest + `
{"component":"session","session_id":"mine","level":"INFO","msg":"Build started"}
{"component":"session","session_id":"other","level":"ERROR","msg":"Another build failure"}
{"component":"mcp","session_id":"mine","level":"ERROR","msg":"Build tool failed"}
{"component":"session","session_id":"mine","level":"ERROR","msg":"Device disconnected"}
`
	if err := os.WriteFile(filepath.Join(logDir, "graftdeck.jsonl"), []byte(logs), 0600); err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"q": "BUILD", "session": "mine", "component": "session", "level": "WARN", "limit": 1}
	if msg, failed := toolText(t, callTool(t, s, local("admin"), "logs_query", args)); failed || msg != newest {
		t.Fatalf("filtered logs = %q, MCP error=%t", msg, failed)
	}
}
