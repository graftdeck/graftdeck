package panel

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/store"
)

type nfcPanelBackend struct {
	*fake
	call toolCall
}

func (b *nfcPanelBackend) DeviceTools(context.Context) ([]backend.ToolDef, error) { return nil, nil }

func (b *nfcPanelBackend) CallDeviceTool(_ context.Context, _ backend.Device, name string, args map[string]any) (json.RawMessage, error) {
	b.call = toolCall{name, args}
	var value string
	switch name {
	case backend.NFCPanelTagTool:
		tag := "null"
		if args["action"] == "present" {
			if args["seconds"] == 301 {
				return nil, backend.NFCArgumentError{Err: fmt.Errorf("seconds out of range")}
			}
			tag = `{"id":"n1","uid":"04A1B2C3","ndef":[],"writable":false,"presented_at":"2026-12-15T00:00:00Z","expires_at":"2026-12-15T00:00:03Z"}`
		}
		value = `{"engine":"cuttlefish","supported":{"tag":true,"apdu":true,"tag_io":true},"note":"Cuttlefish NFC","tag":` + tag + `,"events":[],"writes":[]}`
	case "nfc_apdu":
		value = `{"responses":["504F4E479000","6A82"]}`
	case "nfc_tag":
		value = `{"engine":"cuttlefish","delivered":"radio","id":"n1","events":[],"writes":[]}`
	default:
		return nil, fmt.Errorf("unexpected tool %s", name)
	}
	return json.RawMessage(`{"content":[],"structuredContent":` + value + `}`), nil
}

func TestPanelNFCControlRoutesAndShapes(t *testing.T) {
	e := newInspectEnv(t, &inspectFake{fake: &fake{}})
	b := &nfcPanelBackend{fake: &fake{}}
	e.server.Manager.Backends["android"] = b
	id := e.open(t)
	if _, err := e.server.Manager.Store.Update(id, func(s *store.Session) error { s.Backend = "android"; return nil }); err != nil {
		t.Fatal(err)
	}
	viewer := e.viewer(t)
	base := "/api/sessions/" + id
	for _, tc := range []struct {
		method, path, tool string
		in, args           map[string]any
		want               string
	}{
		{"GET", "/nfc", backend.NFCPanelTagTool, nil, map[string]any{"action": "status"}, `{"engine":"cuttlefish","supported":{"tag":true,"apdu":true,"tag_io":true},"note":"Cuttlefish NFC","tag":null,"events":[],"writes":[]}`},
		{"POST", "/nfc/tag", backend.NFCPanelTagTool, map[string]any{"seconds": 3, "package": "dev.graftdeck.app", "tag": map[string]any{"uid": "04A1B2C3", "writable": false}},
			map[string]any{"action": "present", "seconds": 3, "package": "dev.graftdeck.app", "tag": map[string]any{"uid": "04A1B2C3", "writable": false}},
			`{"engine":"cuttlefish","supported":{"tag":true,"apdu":true,"tag_io":true},"note":"Cuttlefish NFC","tag":{"id":"n1","uid":"04A1B2C3","ndef":[],"writable":false,"presented_at":"2026-12-15T00:00:00Z","expires_at":"2026-12-15T00:00:03Z"},"events":[],"writes":[]}`},
		{"DELETE", "/nfc/tag", backend.NFCPanelTagTool, nil, map[string]any{"action": "remove"}, `{"engine":"cuttlefish","supported":{"tag":true,"apdu":true,"tag_io":true},"note":"Cuttlefish NFC","tag":null,"events":[],"writes":[]}`},
		{"POST", "/nfc/apdu", "nfc_apdu", map[string]any{"apdus": []string{"80010000", "80020000"}}, map[string]any{"apdus": []string{"80010000", "80020000"}}, `{"responses":["504F4E479000","6A82"],"status_words":["9000","6A82"]}`},
	} {
		t.Run(tc.method+tc.path, func(t *testing.T) {
			b.call = toolCall{}
			res := e.request(t.Context(), viewer, tc.method, base+tc.path, tc.in)
			if res.Code != http.StatusForbidden || b.call.name != "" {
				t.Fatalf("viewer NFC = %d %s, called %s", res.Code, res.Body, b.call.name)
			}
			code, body := e.do(t, tc.method, base+tc.path, tc.in)
			if code != 200 || b.call.name != tc.tool || !reflect.DeepEqual(b.call.args, tc.args) {
				t.Fatalf("NFC = %d %s, backend %+v", code, body, b.call)
			}
			var got, want any
			if json.Unmarshal(body, &got) != nil || json.Unmarshal([]byte(tc.want), &want) != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("NFC JSON = %s, want %s", body, tc.want)
			}
		})
	}
	if code, body := e.do(t, "POST", base+"/nfc/tag", map[string]any{"tag": map[string]any{}, "seconds": 301}); code != 400 ||
		!strings.Contains(string(body), `"error":"seconds out of range"`) {
		t.Fatalf("invalid tag = %d %s", code, body)
	}

	ios := "/api/sessions/" + e.open(t)
	if code, body := e.do(t, "GET", ios+"/nfc", nil); code != 200 || !strings.Contains(string(body), `"engine":"x86sim"`) ||
		!strings.Contains(string(body), `"supported":{"tag":false,"apdu":false,"tag_io":false}`) {
		t.Fatalf("iOS status = %d %s", code, body)
	}
	if code, body := e.do(t, "POST", ios+"/nfc/tag", map[string]any{"tag": map[string]any{}}); code != 501 ||
		!strings.Contains(string(body), "iOS NFC is unsupported") {
		t.Fatalf("iOS tag = %d %s", code, body)
	}

	// The gateway's panel broker allows both NFC device tools after authorizing the session.
	broker := &webdriverBroker{s: e.server}
	caller := identity.Local(e.org, "test")
	if err := broker.Check(t.Context(), caller, id); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"nfc_tag", "nfc_apdu"} {
		if raw, err := broker.Tool(t.Context(), caller, id, tool, nil); err != nil || !json.Valid(raw) || b.call.name != tool {
			t.Fatalf("gateway broker %s = %s, %v", tool, raw, err)
		}
	}
}
