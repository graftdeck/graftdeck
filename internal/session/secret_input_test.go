package session

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/graftdeck/graftdeck/internal/backend"
)

// typingBackend has device tools: type (with or without a target argument) and tap. Its type answer shows what was
// typed, as x86sim's does.
type typingBackend struct {
	fakeBackend
	withTarget bool
	answer     string // the type tool's isError answer ("" = success)
	callErr    error
	toolCalls  []string
}

func (b *typingBackend) DeviceTools(context.Context) ([]backend.ToolDef, error) {
	props := `"text":{"type":"string"}`
	if b.withTarget {
		props += `,"target":{"type":"string"}`
	}
	return []backend.ToolDef{{Name: "tap"}, {Name: "type", InputSchema: json.RawMessage(`{"type":"object","properties":{` + props + `}}`)}}, nil
}

func (b *typingBackend) CallDeviceTool(_ context.Context, _ backend.Device, name string, args map[string]any) (json.RawMessage, error) {
	a, _ := json.Marshal(args)
	b.toolCalls = append(b.toolCalls, name+" "+string(a))
	if name == "type" && b.callErr != nil {
		return nil, b.callErr
	}
	if name == "type" && b.answer != "" {
		return json.Marshal(map[string]any{"isError": true, "content": []map[string]string{{"type": "text", "text": b.answer}}})
	}
	return json.RawMessage(`{"content":[{"type":"text","text":"done"}]}`), nil
}

func TestTypeSecretRecordsOnlyTheName(t *testing.T) {
	b := &typingBackend{withTarget: true}
	m := newTestManager(t, b)
	s := up(t, m)
	if err := m.TypeSecret(t.Context(), agent, s.ID, "API_KEY", "Kx9-value", "@e2"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(b.toolCalls, ";") != `type {"target":"@e2","text":"Kx9-value"}` {
		t.Fatalf("calls %q", b.toolCalls)
	}
	// Android-like: no target in type's schema, so the target is tapped first
	b.withTarget, b.toolCalls = false, nil
	if err := m.TypeSecret(t.Context(), agent, s.ID, "API_KEY", "Kx9-value", "@e2"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(b.toolCalls, ";") != `tap {"target":"@e2"};type {"text":"Kx9-value"}` {
		t.Fatalf("calls %q", b.toolCalls)
	}
	// failures: an answer showing the value is held back; a transport error without it comes through
	b.answer = "field now Kx9-…"
	if err := m.TypeSecret(t.Context(), agent, s.ID, "API_KEY", "Kx9-value", ""); err == nil || strings.Contains(err.Error(), "Kx9") || !strings.Contains(err.Error(), "withheld") {
		t.Fatalf("echoing failure: %v", err)
	}
	b.answer, b.callErr = "", errors.New("x86sim MCP tools/call: 502 bad gateway")
	if err := m.TypeSecret(t.Context(), agent, s.ID, "API_KEY", "Kx9-value", ""); err == nil || !strings.Contains(err.Error(), "502 bad gateway") {
		t.Fatalf("plain failure: %v", err)
	}
	raw, _ := os.ReadFile(filepath.Join(m.Store.Dir(s.ID), "events.jsonl"))
	if strings.Contains(string(raw), "Kx9") || strings.Count(string(raw), `"msg":"typed secret API_KEY"`) != 2 || strings.Count(string(raw), `"args":"name=API_KEY target=@e2"`) != 2 {
		t.Fatalf("events %s", raw)
	}
	if x, _ := m.Store.Get(s.ID); toInt(x.Stats["tool_calls"]) != 2 {
		t.Fatalf("tool calls %v", x.Stats["tool_calls"])
	}
}

func TestTypeSecretNeedsTypingDeviceTools(t *testing.T) {
	m := newTestManager(t, &fakeBackend{})
	s := up(t, m)
	var ns ErrNotSupported
	if err := m.TypeSecret(t.Context(), agent, s.ID, "API_KEY", "Kx9-value", ""); !errors.As(err, &ns) {
		t.Fatalf("a backend without device tools: %v", err)
	}
}
