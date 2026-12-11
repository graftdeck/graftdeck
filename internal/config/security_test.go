package config

import (
	"os"
	"slices"
	"strings"
	"testing"
)

func TestPrivateEngineDefaults(t *testing.T) {
	x := Default().Backend.X86Sim
	if !strings.HasPrefix(x.Workspace, "~/") || x.Serve.Listen != "127.0.0.1:7380" {
		t.Fatalf("workspace %q, listen %q", x.Workspace, x.Serve.Listen)
	}
}

func TestSecurityLimitConfiguration(t *testing.T) {
	example, err := os.ReadFile("../../config/graftdeck.example.json")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := Parse(example)
	if err != nil {
		t.Fatal(err)
	}
	def := Default()
	if cfg.Session.BuildTailBytes != def.Session.BuildTailBytes || cfg.Log != def.Log || cfg.Agents.ClientInfoBytes != def.Agents.ClientInfoBytes ||
		cfg.Backend.X86Sim.MCPEventBytes != def.Backend.X86Sim.MCPEventBytes || !slices.Equal(cfg.Backend.X86Sim.WatchTools, def.Backend.X86Sim.WatchTools) ||
		cfg.Panel.RelayErrorKeys != def.Panel.RelayErrorKeys || cfg.Panel.RelayErrorInterval != def.Panel.RelayErrorInterval || cfg.Panel.RelayLogPathBytes != def.Panel.RelayLogPathBytes {
		t.Fatal("example and runtime limits differ")
	}
	for _, key := range []string{"SESSION_BUILD_TAIL_BYTES", "LOG_MAX_BYTES", "LOG_KEEP_FILES", "AGENTS_CLIENT_INFO_BYTES", "BACKEND_X86SIM_MCP_EVENT_BYTES", "PANEL_RELAY_ERROR_KEYS", "PANEL_RELAY_LOG_PATH_BYTES", "PANEL_RELAY_ERROR_INTERVAL"} {
		t.Run(key, func(t *testing.T) {
			t.Setenv("GRAFTDECK_"+key, "0")
			if _, err := Parse(nil); err == nil {
				t.Fatal("zero limit accepted")
			}
		})
	}
	t.Setenv("GRAFTDECK_BACKEND_X86SIM_WATCH_TOOLS", "snapshot")
	cfg, err = Parse(nil)
	if err != nil || !slices.Equal(cfg.Backend.X86Sim.WatchTools, []string{"snapshot"}) {
		t.Fatalf("watch list override %v, %v", cfg.Backend.X86Sim.WatchTools, err)
	}
}
