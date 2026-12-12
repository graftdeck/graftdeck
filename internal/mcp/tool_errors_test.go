package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/session"
	"github.com/graftdeck/graftdeck/internal/store"
)

func TestSessionToolsRefuseForeignOrganizationsAndOtherOwners(t *testing.T) {
	s, m, f := newServer(t)
	alice := agentTok("alice", "Alice", identity.Developer)
	bob := agentTok("bob", "Bob", identity.Developer)
	other := agentTok("other", "Other", identity.Admin)
	other.P.Org, other.P.Token.Org = "o2", "o2"
	x := openToolSession(t, m, alice, "")
	args := map[string]any{"session": x.ID, "target": "OK", "action": "launch", "bundle_id": "sample.app", "title": "Ready"}
	for _, name := range []string{
		"session_wait", "session_get", "session_apps", "session_app_log", "session_timeline", "session_log",
		"session_run", "session_test", "session_screenshot", "session_app", "session_live_link",
		"session_record", "session_close", "state_save", "device_tap",
	} {
		t.Run(name+"/foreign organization", func(t *testing.T) {
			requireToolError(t, s, other, name, args, "no session")
		})
	}
	for _, name := range []string{
		"session_run", "session_test", "session_screenshot", "session_app", "session_live_link",
		"session_record", "session_close", "state_save", "device_tap",
	} {
		t.Run(name+"/other owner", func(t *testing.T) {
			requireToolError(t, s, bob, name, args, "not yours to drive")
		})
	}
	if len(f.calledOn) != 0 {
		t.Fatalf("refused tool touched the device: %v", f.calledOn)
	}
	if got, err := m.Store.Get(x.ID); err != nil || got.State != store.Ready {
		t.Fatalf("refused tool changed session lifecycle: %+v, %v", got, err)
	}
}

func TestToolErrorsExplainUnavailableSessionCapabilities(t *testing.T) {
	s, m, _ := newServer(t)
	admin := local("admin")
	x := openToolSession(t, m, admin, "")
	for _, tc := range []struct {
		name, want string
		args       map[string]any
	}{
		{"states_list", "cannot use saved device states", nil},
		{"state_save", "cannot use saved device states", map[string]any{"session": x.ID, "title": "Ready"}},
		{"state_delete", "cannot use saved device states", map[string]any{"state": "saved"}},
		{"session_test", "test runs", map[string]any{"session": x.ID}},
		{"session_apps", "the app list", map[string]any{"session": x.ID}},
		{"session_app_log", "the app log", map[string]any{"session": x.ID, "bundle_id": "sample.app"}},
		{"session_live_link", "no relay to the device UI", map[string]any{"session": x.ID}},
		{"session_record", "screen recording", map[string]any{"session": x.ID, "action": "start"}},
		{"device_power", "cannot start or stop devices", map[string]any{"backend": "fake", "device": "test", "action": "start"}},
		{"hosted_screen", "hosts no system with a screen", map[string]any{"backend": "fake"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireToolError(t, s, admin, tc.name, tc.args, tc.want)
		})
	}
}

type unavailableToolsBackend struct{ *fake }

func (*unavailableToolsBackend) Health(context.Context) (map[string]string, error) {
	return nil, errors.New("engine offline")
}
func (*unavailableToolsBackend) Toolchain(context.Context) (backend.ToolchainInfo, error) {
	return backend.ToolchainInfo{}, errors.New("SDK missing")
}
func (*unavailableToolsBackend) Models(context.Context) ([]string, error) {
	return nil, errors.New("model list unavailable")
}
func (*unavailableToolsBackend) Devices(context.Context) ([]backend.DeviceState, error) {
	return nil, errors.New("device list unavailable")
}
func (*unavailableToolsBackend) Screenshot(context.Context, backend.Device, io.Writer) error {
	return errors.New("capture lost")
}
func (*unavailableToolsBackend) CallDeviceTool(context.Context, backend.Device, string, map[string]any) (json.RawMessage, error) {
	return json.RawMessage(`{"isError":true,"content":[{"type":"text","text":"element went away"}]}`), nil
}
func (*unavailableToolsBackend) Release(context.Context, backend.Device) error {
	return errors.New("device release unavailable")
}
func (*unavailableToolsBackend) Exec(context.Context, string, io.Writer) (int, error) {
	return -1, errors.New("command transport disconnected")
}
func (*unavailableToolsBackend) Test(context.Context, backend.Device, backend.TestRequest, io.Writer) (backend.TestOutput, error) {
	return backend.TestOutput{}, errors.New("test runner disconnected")
}

func TestInventoryToolsReportPerBackendFailures(t *testing.T) {
	s, m, f := newServer(t)
	m.Backends["fake"] = &unavailableToolsBackend{fake: f}
	admin := local("admin")
	msg, failed := toolText(t, callTool(t, s, admin, "backends", map[string]any{"fresh": true}))
	var inventory []struct {
		Name      string
		Checked   bool
		Health    string `json:"health_error"`
		Toolchain string `json:"toolchain_error"`
	}
	if err := json.Unmarshal([]byte(msg), &inventory); failed || err != nil || len(inventory) != 1 ||
		inventory[0].Name != "fake" || !inventory[0].Checked || inventory[0].Health != "engine offline" || inventory[0].Toolchain != "SDK missing" {
		t.Fatalf("backend diagnostics = %q, MCP error=%t, decode error=%v", msg, failed, err)
	}
	for _, tc := range []struct{ name, want string }{
		{"devices_models", "error: model list unavailable"},
		{"devices_list", "error: device list unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg, failed := toolText(t, callTool(t, s, admin, tc.name, nil))
			var rows map[string]string
			if err := json.Unmarshal([]byte(msg), &rows); failed || err != nil || rows["fake"] != tc.want {
				t.Fatalf("inventory = %q, MCP error=%t, decode error=%v", msg, failed, err)
			}
		})
	}
	msg, failed = toolText(t, callTool(t, s, admin, "devices_models", map[string]any{"backend": "missing"}))
	if failed || msg != "{}" {
		t.Fatalf("unknown backend filter returned another engine: %q, MCP error=%t", msg, failed)
	}
}

func TestFileBackedToolsReportReadAndParseErrors(t *testing.T) {
	s, m, _ := newServer(t)
	dir := t.TempDir()
	cfg := filepath.Join(dir, "graftdeck.json")
	if err := os.WriteFile(cfg, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	Register(s, Deps{Manager: m, ConfigFile: cfg, XcodesDir: cfg, LogsDir: dir})
	admin := local("admin")
	requireToolError(t, s, admin, "logs_query", nil, "graftdeck.jsonl")
	requireToolError(t, s, admin, "xcodes_list", nil, "graftdeck.json")
	msg, failed := toolText(t, callTool(t, s, admin, "config_get", nil))
	var configInfo struct{ Text, Error string }
	if err := json.Unmarshal([]byte(msg), &configInfo); failed || err != nil || configInfo.Text != "{" || !strings.Contains(configInfo.Error, "unexpected EOF") {
		t.Fatalf("invalid config reply = %q, MCP error=%t, decode error=%v", msg, failed, err)
	}
}

func TestSessionToolsReportBackendErrorsWithTheSessionStillRecoverable(t *testing.T) {
	s, m, f := newServer(t)
	m.Backends["fake"] = &unavailableToolsBackend{fake: f}
	Register(s, Deps{Manager: m, AllowExec: true})
	admin := local("admin")
	x := openToolSession(t, m, admin, t.TempDir())
	requireToolError(t, s, admin, "session_screenshot", map[string]any{"session": x.ID}, "capture lost")
	requireToolError(t, s, admin, "session_exec", map[string]any{"session": x.ID, "cmd": "echo example"}, "command transport disconnected")
	requireToolError(t, s, admin, "device_tap", map[string]any{"session": x.ID, "target": "OK"}, "element went away")
	requireToolError(t, s, admin, "session_close", map[string]any{"session": x.ID}, "device release unavailable")
	got, err := m.Store.Get(x.ID)
	if err != nil || got.State != store.Releasing || got.PendingDevice != x.Endpoints["device"] || got.Closed != nil {
		t.Fatalf("failed close lost the pending lease: %+v, %v", got, err)
	}
}

func TestSessionTestExecutionErrorReturnsStructuredReport(t *testing.T) {
	s, m, f := newServer(t)
	m.Backends["fake"] = &unavailableToolsBackend{fake: f}
	admin := local("admin")
	x := openToolSession(t, m, admin, t.TempDir())
	reply := callTool(t, s, admin, "session_test", map[string]any{"session": x.ID})
	msg, failed := toolText(t, reply)
	body, _ := reply["result"].(map[string]any)
	structured, _ := body["structuredContent"].(map[string]any)
	var report session.TestResult
	if err := json.Unmarshal([]byte(msg), &report); !failed || err != nil || report.ID == "" ||
		structured["id"] != report.ID || structured["error"] != report.Error || report.Error != "test runner disconnected" || report.JUnit != "" {
		t.Fatalf("test runner failure reply: %+v, decode error=%v", reply, err)
	}
	latest, err := m.LatestTest(x.ID)
	if err != nil || latest.ID != report.ID || latest.Error != report.Error {
		t.Fatalf("structured error disagrees with saved report: %+v, %v", latest, err)
	}
}
