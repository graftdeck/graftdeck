package mcp

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/graftdeck/graftdeck/internal/audit"
	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/session"
	"github.com/graftdeck/graftdeck/internal/store"
)

type mcpSavedBackend struct {
	*fake
	backend.StateSaver
	state backend.SavedState
}

func (*mcpSavedBackend) Name() string { return "x86sim" }

func (b *mcpSavedBackend) SaveState(_ context.Context, _ backend.Device, org, title, by string) (backend.SavedState, error) {
	if org != "o1" {
		return backend.SavedState{}, backend.ErrSavedStateNotFound
	}
	state := b.state
	state.Title, state.SavedBy = title, by
	return state, nil
}

func (b *mcpSavedBackend) ListSavedStates(org string) ([]backend.SavedState, error) {
	if org == "o1" {
		return []backend.SavedState{b.state}, nil
	}
	return []backend.SavedState{}, nil
}

func (b *mcpSavedBackend) FindSavedState(org, id string, _ backend.Target) (backend.SavedState, error) {
	if org != "o1" || id != b.state.ID {
		return backend.SavedState{}, backend.ErrSavedStateNotFound
	}
	return b.state, nil
}

func (b *mcpSavedBackend) RestoreState(_ context.Context, org, id, _ string, target backend.Target) (backend.Device, error) {
	if _, err := b.FindSavedState(org, id, target); err != nil {
		return backend.Device{}, err
	}
	return backend.Device{ID: "restored-device"}, nil
}

func (*mcpSavedBackend) ClearRestoredClipboard(context.Context, backend.Device) error { return nil }

func (b *mcpSavedBackend) DeleteState(_ context.Context, org, id string) error {
	_, err := b.FindSavedState(org, id, backend.Target{})
	return err
}

func TestSavedStateMCPToolsRespectRoleAndOrg(t *testing.T) {
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fb := &mcpSavedBackend{fake: &fake{}, state: backend.SavedState{ID: "example", Title: "Signed in", Backend: "x86sim", Model: "iPhone 17 Pro", Runtime: "24B8117"}}
	m := &session.Manager{Store: st, Default: "android", Backends: map[string]backend.Backend{"x86sim": fb, "android": &backend.Android{}}}
	s := New("graftdeck", "test", Instructions)
	aud := &audit.Log{Path: filepath.Join(t.TempDir(), "audit.jsonl")}
	Register(s, Deps{Manager: m, Audit: aud})
	dev, viewer, other := agentTok("dev", "Dev", identity.Developer), agentTok("viewer", "Viewer", identity.Viewer), agentTok("other", "Other", identity.Admin)
	other.P.Org, other.P.Token.Org = "o2", "o2"

	source, err := m.Up(t.Context(), store.Actor{Kind: "agent", Name: dev.Name(), Org: dev.P.Org, Owner: dev.P.Subject()}, "x86sim", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	invoke := func(c *Caller, name string, args map[string]any, wantErr bool) string {
		t.Helper()
		result, isErr := toolText(t, call(t, s, c, "tools/call", map[string]any{"name": name, "arguments": args}))
		if isErr != wantErr {
			t.Fatalf("%s as %s: %s (error %v)", name, c.Name(), result, isErr)
		}
		return result
	}
	for _, tool := range []string{"state_save", "state_delete", "session_open"} {
		if _, ok := toolNames(t, s, viewer)[tool]; ok {
			t.Fatalf("viewer advertised %s", tool)
		}
	}
	save := map[string]any{"session": source.ID, "title": "Ready"}
	state := map[string]any{"state": fb.state.ID}
	invoke(viewer, "state_save", save, true)
	invoke(other, "state_save", save, true)
	invoke(viewer, "state_delete", state, true)
	invoke(other, "state_delete", state, true)
	invoke(other, "session_open", state, true)
	if result := invoke(dev, "session_open", map[string]any{"backend": "android", "state": fb.state.ID}, true); !strings.Contains(result, "not supported yet") {
		t.Fatalf("Android error: %s", result)
	}
	if result := invoke(dev, "state_save", save, false); !strings.Contains(result, `"title": "Ready"`) {
		t.Fatalf("saved state response %s", result)
	}
	if result := invoke(viewer, "states_list", nil, false); !strings.Contains(result, fb.state.Title) {
		t.Fatalf("viewer list: %s", result)
	}
	if result := invoke(other, "states_list", nil, false); result != "[]" {
		t.Fatalf("cross-org list: %s", result)
	}
	var opened struct{ Session string }
	if result := invoke(dev, "session_open", state, false); json.Unmarshal([]byte(result), &opened) != nil || opened.Session == "" {
		t.Fatalf("open from state response: %s", result)
	}
	waitReady(t, m, opened.Session)
	got, err := st.Get(opened.Session)
	if err != nil || got.Endpoints["device"] != "restored-device" || got.Runtime != fb.state.Runtime || got.Device != fb.state.Model {
		t.Fatalf("restored session %+v, %v", got, err)
	}
	invoke(dev, "state_delete", state, false)
	entries, err := aud.Query("o1", 10)
	if err != nil || len(entries) != 2 || entries[0].Action != "state.delete" || entries[1].Action != "state.save" || entries[1].Actor != dev.P.Subject() {
		t.Fatalf("audit %+v, %v", entries, err)
	}
}
