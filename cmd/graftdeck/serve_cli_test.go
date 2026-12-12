package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestMCPStdioAdvertisesInstallationToolsOnlyWhenEnabled(t *testing.T) {
	const input = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","clientInfo":{"name":"cli-test"}}}
{"jsonrpc":"2.0","method":"notifications/initialized"}
{"jsonrpc":"2.0","id":2,"method":"tools/list"}
`
	for _, tc := range []struct {
		name string
		env  []string
	}{
		{"organization tools", nil},
		{"installation tools", []string{"GRAFTDECK_MCP_ADMIN=1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, _, _, _ := setupCLIAccounts(t)
			out, diagnostics, status := runCLI(t, "", cfg.Paths.Home, input, tc.env, "mcp")
			if status != 0 {
				t.Fatalf("mcp exited %d: %s", status, diagnostics)
			}
			dec := json.NewDecoder(strings.NewReader(out))
			var initialize struct {
				ID     int
				Result struct {
					ServerInfo struct{ Name, Version string }
				}
			}
			if err := dec.Decode(&initialize); err != nil {
				t.Fatalf("MCP initialize response: %v\n%s", err, out)
			}
			info := initialize.Result.ServerInfo
			if initialize.ID != 1 || info.Name != "Graftdeck" || info.Version != version {
				t.Fatalf("unexpected MCP server information: %+v", initialize)
			}
			var list struct {
				ID     int
				Result struct{ Tools []struct{ Name string } }
			}
			if err := dec.Decode(&list); err != nil {
				t.Fatalf("MCP tools response: %v\n%s", err, out)
			}
			var names []string
			for _, tool := range list.Result.Tools {
				names = append(names, tool.Name)
			}
			admin := len(tc.env) > 0
			if list.ID != 2 || !slices.Contains(names, "session_open") || slices.Contains(names, "config_set") != admin {
				t.Fatalf("unexpected MCP tools for installation access=%v: %v", admin, names)
			}
			if err := dec.Decode(new(json.RawMessage)); !errors.Is(err, io.EOF) {
				t.Fatalf("MCP sent more than the two requested replies: %v\n%s", err, out)
			}
		})
	}
}

func TestServeReportsInvalidListenAddressAfterCreatingSetupKey(t *testing.T) {
	home := t.TempDir()
	const addr = "127.0.0.1:-1" // rejected during address parsing, before any bind
	out, diagnostics, status := runCLI(t, "", home, "", []string{"GRAFTDECK_PANEL_LISTEN=" + addr}, "serve")
	if status != 1 || out != "" || !strings.Contains(diagnostics, "listen "+addr) || !strings.Contains(diagnostics, "invalid port") {
		t.Fatalf("serve did not report invalid port: status=%d stdout=%q diagnostics=%q", status, out, diagnostics)
	}
	path := filepath.Join(home, "panel.token")
	key, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(strings.TrimSpace(string(key))) < 16 || info.Mode().Perm() != 0600 {
		t.Fatalf("serve did not create a private setup key: size=%d mode=%v", len(key), info.Mode().Perm())
	}
}
