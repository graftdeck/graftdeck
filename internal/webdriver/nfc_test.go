package webdriver

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/graftdeck/graftdeck/internal/backend"
)

func TestWebDriverNFC(t *testing.T) {
	inner := startInner(t, nil)
	b := inner.broker()
	s := testServer(t, b, Options{})
	android, ios := create(t, s, "/session", androidRequest), create(t, s, "/session", iosRequest)
	command := func(id, route, name, args, token string) *httptest.ResponseRecorder {
		return call(s, http.MethodPost, "/session/"+id+route, mobileScript(name, args), token)
	}
	for _, tc := range []struct{ name, args, tool, sent, structured string }{
		{"nfcPresentTag", `[{"uid":"04A1B2C3","writable":false}]`, "nfc_tag", `{"action":"present","tag":{"uid":"04A1B2C3","writable":false}}`, `{"engine":"emulator","delivered":"intent","id":"n1","events":[],"writes":[]}`},
		{"nfcRemoveTag", `[]`, "nfc_tag", `{"action":"remove"}`, `{"engine":"emulator","delivered":"intent","id":"n1","events":[],"writes":[]}`},
		{"nfcStatus", `[]`, "nfc_tag", `{"action":"status"}`, `{"engine":"emulator","delivered":"intent","id":"n1","events":[],"writes":[]}`},
		{"nfcSendApdu", `[{"apdus":["80010000"]}]`, "nfc_apdu", `{"apdus":["80010000"]}`, `{"responses":["504F4E479000"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !slices.Contains(Describe().Android, tc.name) {
				t.Fatalf("%s missing from webdriver_info", tc.name)
			}
			b.toolResult = json.RawMessage(`{"content":[],"structuredContent":` + tc.structured + `}`)
			count := len(b.tools)
			got := command(ios, "/execute/sync", tc.name, tc.args, "Bearer alpha")
			if got.Code != 500 || !strings.Contains(got.Body.String(), "iOS NFC is unsupported") {
				t.Fatalf("iOS %s = %d %s", tc.name, got.Code, got.Body)
			}
			got = command(android, "/execute/sync", tc.name, tc.args, "Bearer beta")
			assertError(t, got, 404, "invalid session id")
			got = command(android, "/execute/sync", tc.name, tc.args, "Bearer alpha")
			if got.Code != 200 || len(b.tools) != count+1 || b.tools[count].name != tc.tool {
				t.Fatalf("Android %s = %d %s, tools %+v", tc.name, got.Code, got.Body, b.tools)
			}
			assertJSON(t, got.Body.String(), `{"value":`+tc.structured+`}`)
			args, _ := json.Marshal(b.tools[count].args)
			assertJSON(t, string(args), tc.sent)
		})
	}
	b.toolError = backend.ErrUnsupported{Backend: "android", Op: "send NFC APDUs", Why: "Cuttlefish required"}
	res := command(android, "/execute", "nfcSendApdu", `[{"apdus":["80010000"]}]`, "Bearer alpha")
	if !strings.Contains(res.Body.String(), "Cuttlefish required") {
		t.Fatalf("engine error = %s", res.Body)
	}
	b.toolError = backend.ErrNFCNoHCE
	res = command(android, "/execute", "nfcSendApdu", `[{"apdus":["80010000"]}]`, "Bearer alpha")
	if !strings.Contains(res.Body.String(), "HostApduService installed and the screen on") {
		t.Fatalf("missing HCE guidance: %s", res.Body)
	}
	b.toolError = errors.New("private backend detail")
	res = command(android, "/execute", "nfcSendApdu", `[{"apdus":["80010000"]}]`, "Bearer alpha")
	if res.Code != 500 || strings.Contains(res.Body.String(), "private backend detail") {
		t.Fatalf("gateway disclosed an internal error: %d %s", res.Code, res.Body)
	}
	res = command(android, "/execute", "nfcSendApdu", `[null]`, "Bearer alpha")
	assertError(t, res, 400, "invalid argument")
	if len(inner.requests()) != 2 {
		t.Fatalf("mobile NFC commands leaked to automation server: %v", inner.requests())
	}
}
