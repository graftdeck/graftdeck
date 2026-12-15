package mcp

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/projects"
	"github.com/graftdeck/graftdeck/internal/session"
	"github.com/graftdeck/graftdeck/internal/store"
)

func callTool(t *testing.T, s *Server, c *Caller, name string, args map[string]any) map[string]any {
	t.Helper()
	return call(t, s, c, "tools/call", map[string]any{"name": name, "arguments": args})
}

func requireToolError(t *testing.T, s *Server, c *Caller, name string, args map[string]any, want string) {
	t.Helper()
	reply := callTool(t, s, c, name, args)
	if txt, failed := toolText(t, reply); !failed || !strings.Contains(txt, want) {
		t.Fatalf("%s: want MCP error containing %q, got %v", name, want, reply)
	}
}

func openToolSession(t *testing.T, m *session.Manager, c *Caller, project string) *store.Session {
	t.Helper()
	x, err := m.Up(t.Context(), store.Actor{Kind: "agent", Name: c.Name(), Org: c.P.Org, Owner: c.P.Subject()}, "", backend.Target{}, project)
	if err != nil {
		t.Fatal(err)
	}
	return x
}

func TestToolCallRejectsNonObjectArgumentsAsInvalidParams(t *testing.T) {
	s, _, _ := newServer(t)
	reply := call(t, s, local("admin"), "tools/call", map[string]any{"name": "session_open", "arguments": []any{"fake"}})
	rpcErr, ok := reply["error"].(map[string]any)
	if !ok || rpcErr["code"] != float64(-32602) || reply["result"] != nil {
		t.Fatalf("malformed tool arguments: %v", reply)
	}
}

func TestSessionToolsRequireAStringSessionID(t *testing.T) {
	s, m, _ := newServer(t)
	Register(s, Deps{Manager: m, AllowExec: true})
	for _, name := range []string{
		"session_wait", "session_get", "session_run", "session_test", "session_screenshot", "session_apps",
		"session_app", "session_app_log", "session_timeline", "session_log", "session_live_link", "session_record",
		"session_close", "session_exec", "state_save", "device_tap",
	} {
		t.Run(name, func(t *testing.T) {
			for _, args := range []map[string]any{nil, {"session": ""}, {"session": 42}} {
				requireToolError(t, s, local("admin"), name, args, `argument "session" is required`)
			}
		})
	}
}

func TestToolSpecificArgumentsReturnErrors(t *testing.T) {
	s, m, _ := newServer(t)
	uploads := &projects.Store{Root: t.TempDir(), Limits: projects.DefaultLimits}
	Register(s, Deps{Manager: m, Uploads: uploads, CheckoutsDir: t.TempDir()})
	m.Backends["mac"] = &hostedFake{fake: &fake{}}
	admin := local("admin")
	x := openToolSession(t, m, admin, "")
	for _, tc := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"session_open", map[string]any{"backend": "missing"}, "backend"},
		{"session_open", map[string]any{"git": "not-a-repository-url"}, "https"},
		{"session_open", map[string]any{"git": "https://[::ffff:127.0.0.1]/project"}, "loopback"},
		{"state_save", map[string]any{"session": x.ID, "title": false}, `argument "title" is required`},
		{"state_delete", map[string]any{"state": ""}, `argument "state" is required`},
		{"upload_start", map[string]any{"name": "App.zip", "size": "100"}, "an upload needs its size"},
		{"session_app", map[string]any{"session": x.ID, "action": "erase", "bundle_id": "sample.app"}, "unknown app action"},
		{"device_power", map[string]any{"backend": "missing", "device": "test", "action": "start"}, "backend"},
		{"hosted_screen", map[string]any{"backend": "missing"}, "backend"},
		{"hosted_input", map[string]any{"backend": "mac", "events": "click"}, "events:"},
		{"config_set", map[string]any{"text": "{", "dry_run": true}, "unexpected EOF"},
	} {
		t.Run(tc.name+"/"+tc.want, func(t *testing.T) {
			requireToolError(t, s, admin, tc.name, tc.args, tc.want)
		})
	}
	if got, err := m.Store.List(false); err != nil || len(got) != 1 || got[0].ID != x.ID {
		t.Fatalf("invalid tool calls created a session: %v, %v", got, err)
	}
	if entries, err := os.ReadDir(uploads.Root); err != nil || len(entries) != 0 {
		t.Fatalf("invalid upload left files: %v, %v", entries, err)
	}
}

type controlToolBackend struct {
	*fake
	running   bool
	recording bool
}

func (b *controlToolBackend) StartDevice(context.Context, string) error {
	b.running = true
	return nil
}

func (b *controlToolBackend) StopDevice(context.Context, string) error {
	b.running = false
	return nil
}

func (b *controlToolBackend) RecordStart(context.Context, backend.Device, int) error {
	b.recording = true
	return nil
}

func (b *controlToolBackend) RecordStop(_ context.Context, _ backend.Device, w io.Writer) error {
	b.recording = false
	_, err := io.WriteString(w, "recorded media")
	return err
}

func TestSessionRecordInvalidActionLeavesRecordingRunning(t *testing.T) {
	s, m, f := newServer(t)
	b := &controlToolBackend{fake: f}
	m.Backends["fake"] = b
	admin := local("admin")
	x := openToolSession(t, m, admin, "")
	if txt, failed := toolText(t, callTool(t, s, admin, "session_record", map[string]any{"session": x.ID, "action": "start"})); failed || !b.recording {
		t.Fatalf("start recording = %q, recording=%t", txt, b.recording)
	}
	for _, action := range []any{nil, 3, "pause"} {
		t.Run(toJSON(t, action), func(t *testing.T) {
			requireToolError(t, s, admin, "session_record", map[string]any{"session": x.ID, "action": action}, "action")
			if !b.recording {
				t.Fatal("invalid action stopped the recording")
			}
		})
	}
	files, err := os.ReadDir(filepath.Join(m.Store.Dir(x.ID), "recordings"))
	if (err != nil && !os.IsNotExist(err)) || len(files) != 0 {
		t.Fatalf("invalid action saved a recording: %v, %v", files, err)
	}
	if txt, failed := toolText(t, callTool(t, s, admin, "session_record", map[string]any{"session": x.ID, "action": "stop"})); failed || b.recording || !strings.Contains(txt, ".mp4") {
		t.Fatalf("explicit stop = %q, recording=%t", txt, b.recording)
	}
}

func TestDevicePowerInvalidActionLeavesDeviceRunning(t *testing.T) {
	s, m, f := newServer(t)
	b := &controlToolBackend{fake: f, running: true}
	m.Backends["fake"] = b
	admin := local("admin")
	for _, action := range []any{nil, false, "restart"} {
		t.Run(toJSON(t, action), func(t *testing.T) {
			requireToolError(t, s, admin, "device_power", map[string]any{"backend": "fake", "device": "test", "action": action}, "action")
			if !b.running {
				t.Fatal("invalid action stopped the device")
			}
		})
	}
	if txt, failed := toolText(t, callTool(t, s, admin, "device_power", map[string]any{"backend": "fake", "device": "test", "action": "stop"})); failed || b.running {
		t.Fatalf("explicit stop = %q, running=%t", txt, b.running)
	}
}

func TestConfigSetMissingTextPreservesTheCurrentFile(t *testing.T) {
	_, m, _ := newServer(t)
	s := New("graftdeck", "test", Instructions)
	s.AllowAdmin = true
	path := filepath.Join(t.TempDir(), "graftdeck.json")
	original := []byte(`{"session":{"default_device":"My Phone"}}`)
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	Register(s, Deps{Manager: m, ConfigFile: path})
	for _, args := range []map[string]any{nil, {"text": 123}, {"text": ""}, {"dry_run": true}} {
		t.Run(toJSON(t, args), func(t *testing.T) {
			requireToolError(t, s, local("admin"), "config_set", args, `argument "text" is required`)
			if got, err := os.ReadFile(path); err != nil || string(got) != string(original) {
				t.Fatalf("invalid call replaced config with %q: %v", got, err)
			}
		})
	}
	if _, err := os.Stat(path + ".bak"); !os.IsNotExist(err) {
		t.Fatalf("invalid config call created a backup: %v", err)
	}
}

func TestToolsRefuseCallersWhoCannotListThem(t *testing.T) {
	s, m, _ := newServer(t)
	Register(s, Deps{Manager: m, AllowExec: true, Uploads: &projects.Store{Root: t.TempDir()},
		Restart: func() error { t.Error("refused restart reached the callback"); return nil }})
	admin, teamAdmin := local("admin"), agentTok("team", "Team admin", identity.Admin)
	viewer := agentTok("viewer", "Viewer", identity.Viewer)
	anonymous := &Caller{}

	cases := []struct {
		name   string
		caller *Caller
		tools  []string
	}{
		{"anonymous", anonymous, []string{"status", "backends", "sessions_list", "states_list", "devices_models",
			"session_get", "session_wait", "session_apps", "session_app_log", "session_timeline", "session_log"}},
		{"viewer", viewer, []string{"session_open", "upload_start", "session_run", "session_test", "session_screenshot",
			"session_app", "session_live_link", "session_record", "session_close", "state_save", "state_delete", "device_tap"}},
		{"team admin", teamAdmin, []string{"devices_list", "device_power", "hosted_screen", "hosted_input", "xcodes_list",
			"logs_query", "config_get", "config_set", "restart", "session_exec"}},
	}
	all := toolNames(t, s, admin)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			visible := toolNames(t, s, tc.caller)
			for _, name := range tc.tools {
				t.Run(name, func(t *testing.T) {
					if all[name] == nil || visible[name] != nil {
						t.Fatalf("%s must be available to an installation admin and hidden from %s", name, tc.name)
					}
					requireToolError(t, s, tc.caller, name, nil, "unknown tool "+name+" (")
				})
			}
		})
	}
}

func toJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
