package mcp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/logx"
	"github.com/graftdeck/graftdeck/internal/redact"
	"github.com/graftdeck/graftdeck/internal/session"
	"github.com/graftdeck/graftdeck/internal/store"
	"github.com/graftdeck/graftdeck/internal/vault"
)

const typedSecret = "Zq8 vK\"m2#" // no 4 bytes of it are in an ordinary answer (vault.Leaks would hold that back)

// typist is a backend whose type tool echoes what it typed, as x86sim's does ("its value now"), and audits each call
// as the engine's own MCP audit does. Its snapshot shows x86sim's lines: a readable Email field and the focused
// Password securefield.
type typist struct {
	fake
	mu        sync.Mutex
	calls     []string // tool:args
	noTarget  bool
	failTyped bool   // answer isError
	failText  string // with this text ("": one that shows what was typed, as x86sim's answer does)
	audit     []backend.AuditEntry
}

const typistScreen = "@e2 textfield \"Email\" (100,100)\n@e3 securefield \"Password\" [focused] (100,150)"

func (f *typist) DeviceTools(context.Context) ([]backend.ToolDef, error) {
	props := `"phone":{"type":"string"},"text":{"type":"string"},"target":{"type":"string"}`
	if f.noTarget {
		props = `"text":{"type":"string"}`
	}
	return []backend.ToolDef{
		{Name: "type", Description: "Type text", InputSchema: json.RawMessage(`{"type":"object","properties":{` + props + `},"required":["text"]}`)},
		{Name: "tap", Description: "Tap", InputSchema: json.RawMessage(`{"type":"object","properties":{"target":{"type":"string"}}}`)},
		{Name: "snapshot", Description: "Screen", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`)},
	}, nil
}

func (f *typist) CallDeviceTool(_ context.Context, d backend.Device, name string, args map[string]any) (json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, _ := json.Marshal(args)
	f.calls = append(f.calls, name+":"+string(b))
	f.audit = append(f.audit, backend.AuditEntry{Time: time.Now().UTC(), Tool: name, Device: d.ID, Who: "graftdeck"})
	if name == "snapshot" {
		return json.Marshal(map[string]any{"content": []map[string]string{{"type": "text", "text": typistScreen}}})
	}
	text, _ := args["text"].(string)
	msg := "field Password, value now " + text
	if f.failTyped && f.failText != "" {
		msg = f.failText
	}
	answer, _ := json.Marshal(map[string]any{"isError": f.failTyped, "content": []map[string]string{{"type": "text", "text": msg}}})
	return answer, nil
}

func (f *typist) Audit(context.Context) ([]backend.AuditEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]backend.AuditEntry(nil), f.audit...), nil
}

func secretServer(t *testing.T, fb *typist) (*Server, *session.Manager, *vault.Vault, string) {
	t.Helper()
	logs := t.TempDir()
	if err := logx.Init(logs, "debug", "json"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logx.Init("", "info", "json") })
	st, _ := store.New(t.TempDir())
	m := &session.Manager{Store: st, Backends: map[string]backend.Backend{"fake": fb}, Default: "fake"}
	v, err := vault.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := New("graftdeck", "test", Instructions)
	Register(s, Deps{Manager: m, ProjectsDir: t.TempDir(), DefaultDevice: "iPhone 17 Pro", Secrets: v})
	return s, m, v, logs
}

func typeSecretCall(t *testing.T, s *Server, c *Caller, args map[string]any) (string, bool) {
	t.Helper()
	return toolText(t, call(t, s, c, "tools/call", map[string]any{"name": "device_type_secret", "arguments": args}))
}

func TestTypeSecretReachesTheDeviceAndNothingElse(t *testing.T) {
	fb := &typist{}
	s, m, v, logs := secretServer(t, fb)
	if _, err := v.Set("o1", "LOGIN_PASSWORD", typedSecret, "user:u1"); err != nil {
		t.Fatal(err)
	}
	alice := agentTok("t_alice", "alice", identity.Developer)
	x, err := m.Up(t.Context(), store.Actor{Kind: "agent", Name: "alice", Org: "o1", Owner: "token:t_alice"}, "fake", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	txt, isErr := typeSecretCall(t, s, alice, map[string]any{"session": x.ID, "name": "LOGIN_PASSWORD", "target": "@e3"})
	if isErr || txt != "typed secret LOGIN_PASSWORD" {
		t.Fatalf("answer %q %v", txt, isErr)
	}
	// the field was checked on a new snapshot; the value went to the device through its type tool, with the target,
	// and only there
	want, _ := json.Marshal(map[string]any{"target": "@e3", "text": typedSecret})
	if len(fb.calls) != 2 || fb.calls[0] != "snapshot:{}" || fb.calls[1] != "type:"+string(want) {
		t.Fatalf("device calls %q", fb.calls)
	}
	// the timeline says what was typed by name, once (the engine's own audit of the same call is merged away)
	tl, err := m.Timeline(context.Background(), x.ID)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(tl)
	if strings.Contains(string(b), "Zq8") || !strings.Contains(string(b), "typed secret LOGIN_PASSWORD") {
		t.Fatalf("timeline %s", b)
	}
	typed, direct := 0, 0
	for _, e := range tl {
		if strings.Contains(e.Event, "type") {
			typed++
		}
		if strings.HasPrefix(e.Event, "mcp.") {
			direct++
		}
	}
	if typed != 1 || direct != 0 {
		t.Fatalf("%d type entries in the timeline (want 1), %d engine calls of Graftdeck's shown as an agent's: %s", typed, direct, b)
	}
	// neither the session's events nor Graftdeck's log hold it
	for _, f := range []string{filepath.Join(m.Store.Dir(x.ID), "events.jsonl"), filepath.Join(logs, "graftdeck.jsonl")} {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "Zq8") {
			t.Fatalf("%s holds the value: %s", f, raw)
		}
		// the step survives an export's masking (a field named secret= would be masked)
		if masked := redact.New().String(string(raw)); !strings.Contains(masked, "name=LOGIN_PASSWORD") || !strings.Contains(masked, "typed secret LOGIN_PASSWORD") {
			t.Fatalf("%s does not record the step: %s", f, masked)
		}
	}
	// a failure the backend reports with (part of) the text in it is held back; one without it comes through
	fb.failTyped = true
	txt, isErr = typeSecretCall(t, s, alice, map[string]any{"session": x.ID, "name": "LOGIN_PASSWORD"})
	if !isErr || strings.Contains(txt, "Zq8") || !strings.Contains(txt, "typing secret LOGIN_PASSWORD") || !strings.Contains(txt, "withheld") {
		t.Fatalf("failure %q %v", txt, isErr)
	}
	fb.failText = `typed, but the focus moved from "Zq8 v…" to Login`
	if txt, _ = typeSecretCall(t, s, alice, map[string]any{"session": x.ID, "name": "LOGIN_PASSWORD"}); strings.Contains(txt, "Zq8") || !strings.Contains(txt, "withheld") {
		t.Fatalf("a shortened echo came through: %q", txt)
	}
	fb.failText = "cannot type: no focused text field (tap one first, or pass target)"
	if txt, _ = typeSecretCall(t, s, alice, map[string]any{"session": x.ID, "name": "LOGIN_PASSWORD"}); !strings.Contains(txt, "no focused text field") {
		t.Fatalf("a safe failure was held back: %q", txt)
	}
	raw, _ := os.ReadFile(filepath.Join(logs, "graftdeck.jsonl"))
	if strings.Contains(string(raw), "Zq8") {
		t.Fatalf("the failure reached the log with the value: %s", raw)
	}
	// secrets_list gives names only
	txt, _ = toolText(t, call(t, s, alice, "tools/call", map[string]any{"name": "secrets_list", "arguments": map[string]any{}}))
	if !strings.Contains(txt, "LOGIN_PASSWORD") || strings.Contains(txt, "Zq8") {
		t.Fatalf("secrets_list %q", txt)
	}
}

func TestTypeSecretOrganizationsAndRoles(t *testing.T) {
	fb := &typist{}
	s, m, v, _ := secretServer(t, fb)
	v.Set("o1", "O1_ONLY", "first-org-secret", "user:u1")
	v.Set("o2", "O2_ONLY", "second-org-secret", "user:u2")
	alice := agentTok("t_alice", "alice", identity.Developer)
	x, err := m.Up(t.Context(), store.Actor{Kind: "agent", Name: "alice", Org: "o1", Owner: "token:t_alice"}, "fake", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	// a secret of another organization is not there for this session
	if txt, isErr := typeSecretCall(t, s, alice, map[string]any{"session": x.ID, "name": "O2_ONLY"}); !isErr || !strings.Contains(txt, "no secret") {
		t.Fatalf("another organization's secret: %q", txt)
	}
	// an agent of another organization does not reach the session
	eve := agentTok("t_eve", "eve", identity.Admin)
	eve.P.Org, eve.P.Token.Org = "o2", "o2"
	if txt, isErr := typeSecretCall(t, s, eve, map[string]any{"session": x.ID, "name": "O2_ONLY"}); !isErr || !strings.Contains(txt, "no session") {
		t.Fatalf("another organization typed: %q", txt)
	}
	// a developer of the same organization may not drive alice's session; a viewer has no such tool
	bob := agentTok("t_bob", "bob", identity.Developer)
	if txt, isErr := typeSecretCall(t, s, bob, map[string]any{"session": x.ID, "name": "O1_ONLY"}); !isErr || !strings.Contains(txt, "not yours to drive") {
		t.Fatalf("bob typed into alice's session: %q", txt)
	}
	viewer := agentTok("t_v", "watcher", identity.Viewer)
	if _, ok := toolNames(t, s, viewer)["device_type_secret"]; ok {
		t.Fatal("a viewer may type secrets")
	}
	if len(fb.calls) != 0 {
		t.Fatalf("refused calls reached the device: %q", fb.calls)
	}
	// secrets_list shows the caller's organization's names only
	txt, _ := toolText(t, call(t, s, alice, "tools/call", map[string]any{"name": "secrets_list", "arguments": map[string]any{}}))
	if !strings.Contains(txt, "O1_ONLY") || strings.Contains(txt, "O2_ONLY") {
		t.Fatalf("secrets_list %q", txt)
	}
}

// A driver cannot point a secret at a field it can read back: a text field is refused before anything is typed, and so
// is an engine whose type tool cannot name the checked field (a tap, then a type, could land elsewhere).
func TestTypeSecretRefusesReadableFields(t *testing.T) {
	fb := &typist{}
	s, m, v, _ := secretServer(t, fb)
	v.Set("o1", "LOGIN_PASSWORD", typedSecret, "user:u1")
	alice := agentTok("t_alice", "alice", identity.Developer)
	x, err := m.Up(t.Context(), store.Actor{Kind: "agent", Name: "alice", Org: "o1", Owner: "token:t_alice"}, "fake", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	txt, isErr := typeSecretCall(t, s, alice, map[string]any{"session": x.ID, "name": "LOGIN_PASSWORD", "target": "@e2"})
	if !isErr || !strings.Contains(txt, "types only into a password field") || strings.Contains(txt, "Zq8") {
		t.Fatalf("a text field: %q %v", txt, isErr)
	}
	fb.noTarget = true
	if txt, isErr = typeSecretCall(t, s, alice, map[string]any{"session": x.ID, "name": "LOGIN_PASSWORD", "target": "@e3"}); !isErr || !strings.Contains(txt, "cannot show") {
		t.Fatalf("type without target: %q %v", txt, isErr)
	}
	for _, c := range fb.calls {
		if strings.HasPrefix(c, "type:") || strings.HasPrefix(c, "tap:") {
			t.Fatalf("a refused call reached the device: %q", fb.calls)
		}
	}
	tl, _ := m.Timeline(context.Background(), x.ID)
	b, _ := json.Marshal(tl)
	if strings.Contains(string(b), "Zq8") {
		t.Fatalf("the value reached the timeline: %s", b)
	}
}
