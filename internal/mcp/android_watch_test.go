package mcp

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/store"
)

// Android has device tools of x86sim's names (snapshot, app_logs, wait_for, expect, screenshot): the joined tool
// must keep x86sim's watch rights for an iOS session (backend.x86sim.watch_tools) while an Android session's
// tool needs drive rights (it takes the device lock and replaces the driver's refs).
func TestSharedDeviceToolKeepsEachEngineRights(t *testing.T) {
	s, m, _ := newServer(t)
	m.Backends["fake"] = &hintedBackend{} // snapshot and app_logs are default watch tools
	m.Backends["android"] = backend.NewAndroid(config.Default().Backend.Android, filepath.Join(t.TempDir(), "state"), false, 4096)
	alice := agentTok("alice", "alice", identity.Developer)
	bob := agentTok("bob", "bob", identity.Developer)
	ios, err := m.Up(t.Context(), store.Actor{Org: alice.P.Org, Owner: alice.P.Subject(), Name: "alice"}, "", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	android := &store.Session{ID: store.NewID(), Backend: "android", State: store.Ready, Org: alice.P.Org, Owner: alice.P.Subject(),
		Actor: store.Actor{Org: alice.P.Org, Owner: alice.P.Subject(), Name: "alice"}}
	if err := m.Store.Create(android); err != nil {
		t.Fatal(err)
	}
	if def := toolNames(t, s, agentTok("viewer", "viewer", identity.Viewer))["device_app_logs"]; def == nil {
		t.Fatal("a watch tool Android shares is no longer offered to viewers")
	}
	for _, name := range []string{"device_snapshot", "device_app_logs"} {
		txt, bad := toolText(t, call(t, s, bob, "tools/call", map[string]any{"name": name, "arguments": map[string]any{"session": ios.ID, "target": "ok"}}))
		if bad {
			t.Errorf("%s on another developer's iOS session refused: %s", name, txt)
		}
		txt, bad = toolText(t, call(t, s, bob, "tools/call", map[string]any{"name": name, "arguments": map[string]any{"session": android.ID, "bundle_id": "com.example.app"}}))
		if !bad || !strings.Contains(txt, "not yours to drive") {
			t.Errorf("%s on another developer's Android session: %s", name, txt)
		}
	}
}
