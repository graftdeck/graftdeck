package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/store"
)

type nfcMCPBackend struct {
	*fake
	tool, device, lease string
	args                map[string]any
}

func (b *nfcMCPBackend) DeviceTools(context.Context) ([]backend.ToolDef, error) {
	return backend.NFCDeviceTools(), nil
}

func (b *nfcMCPBackend) CallDeviceTool(ctx context.Context, d backend.Device, tool string, args map[string]any) (json.RawMessage, error) {
	b.tool, b.device, b.lease, b.args = tool, d.ID, backend.LeaseSession(ctx), args
	if tool == "nfc_apdu" {
		return json.RawMessage(`{"content":[],"structuredContent":{"responses":["9000"]}}`), nil
	}
	return json.RawMessage(`{"content":[],"structuredContent":{"engine":"emulator","delivered":"library","id":"n1","events":[],"writes":[]}}`), nil
}

func TestMCPSessionNFC(t *testing.T) {
	s, m, _ := newServer(t)
	lead := agentTok("nfc", "lead", identity.Developer)
	open := func(engine string, stats map[string]any) string {
		t.Helper()
		x := &store.Session{ID: store.NewID(), Backend: engine, State: store.Ready, Endpoints: map[string]string{"device": "test-device"},
			Owner: lead.P.Subject(), Org: lead.P.Org, Stats: stats}
		if err := m.Store.Create(x); err != nil {
			t.Fatal(err)
		}
		return x.ID
	}
	invoke := func(c *Caller, tool, id string, args map[string]any) map[string]any {
		t.Helper()
		args["session"] = id
		return call(t, s, c, "tools/call", map[string]any{"name": tool, "arguments": args})
	}
	ios := open("fake", nil)
	msg, failed := toolText(t, invoke(lead, "device_nfc_tag", ios, map[string]any{"action": "status"}))
	if !failed || !strings.Contains(msg, "iOS NFC is unsupported") {
		t.Fatalf("iOS-only installation returned %q", msg)
	}

	b := &nfcMCPBackend{fake: &fake{}}
	m.Backends["android"] = b
	id := open("android", map[string]any{"app": "dev.graftdeck.built", "app_bundles": []string{"dev.graftdeck.launched", "dev.graftdeck.built"}})
	defs := toolNames(t, s, lead)
	viewerDefs := toolNames(t, s, agentTok("view", "viewer", identity.Viewer))
	for _, name := range []string{"device_nfc_tag", "device_nfc_apdu"} {
		def := defs[name]
		description, _ := def["description"].(string)
		if !strings.Contains(description, "Cuttlefish") || !strings.Contains(description, "Emulator") ||
			!strings.Contains(description, "real tag or reader") || viewerDefs[name] != nil {
			t.Fatalf("%s declaration or viewer permission: %v, %v", name, def, viewerDefs[name])
		}
	}
	other := agentTok("another", "other", identity.Developer)
	msg, failed = toolText(t, invoke(other, "device_nfc_tag", id, map[string]any{"action": "status"}))
	if !failed || !strings.Contains(msg, "not yours to drive") || b.tool != "" {
		t.Fatalf("another agent reached the NFC device: %q, %s", msg, b.tool)
	}
	for _, request := range []struct {
		args map[string]any
		pkg  string
	}{
		{map[string]any{"action": "present", "tag": map[string]any{}}, "dev.graftdeck.launched"},
		{map[string]any{"action": "present", "tag": map[string]any{}, "package": "dev.graftdeck.override"}, "dev.graftdeck.override"},
	} {
		got := invoke(lead, "device_nfc_tag", id, request.args)
		result := got["result"].(map[string]any)["structuredContent"].(map[string]any)
		if result["delivered"] != "library" || b.tool != "nfc_tag" || b.device != "test-device" || b.lease != id ||
			b.args["package"] != request.pkg || b.args["session"] != nil {
			t.Fatalf("tag call: %v, backend %+v", got, b)
		}
	}
	legacy := open("android", map[string]any{"app": "dev.graftdeck.legacy"})
	invoke(lead, "device_nfc_tag", legacy, map[string]any{"action": "present", "tag": map[string]any{}})
	if b.args["package"] != "dev.graftdeck.legacy" {
		t.Fatalf("legacy session app = %v", b.args)
	}
	got := invoke(lead, "device_nfc_apdu", id, map[string]any{"apdus": []string{"00A40400"}})
	contents := got["result"].(map[string]any)["structuredContent"].(map[string]any)
	if b.tool != "nfc_apdu" || contents["responses"].([]any)[0] != "9000" {
		t.Fatalf("APDU call: %v, backend %+v", got, b)
	}
	msg, failed = toolText(t, invoke(lead, "device_nfc_apdu", ios, map[string]any{"apdus": []string{"00A40400"}}))
	if !failed || !strings.Contains(msg, "iOS NFC is unsupported") {
		t.Fatalf("iOS APDU returned %q", msg)
	}
}
