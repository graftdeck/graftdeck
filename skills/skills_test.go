package skills

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func readJSON(t *testing.T, rel string, v any) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", rel))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("%s: %v", rel, err)
	}
}

// TestPluginManifests: the repository root is one plugin for Claude Code (.claude-plugin) and Codex (.codex-plugin,
// which Codex reads before .claude-plugin: openai/codex DISCOVERABLE_PLUGIN_MANIFEST_PATHS), listed by a marketplace
// for each.
func TestPluginManifests(t *testing.T) {
	var claude struct {
		Name       string
		MCPServers map[string]struct {
			Type, URL string
			Headers   map[string]string
		}
	}
	readJSON(t, ".claude-plugin/plugin.json", &claude)
	gd := claude.MCPServers["graftdeck"]
	if claude.Name != "graftdeck" || gd.Type != "http" || gd.URL != "${GRAFTDECK_URL:-http://127.0.0.1:7390}/mcp" ||
		gd.Headers["Authorization"] != "Bearer ${GRAFTDECK_TOKEN}" || len(gd.Headers) != 1 {
		t.Fatalf("Claude Code plugin: %+v", claude)
	}

	var codex struct {
		Name, Skills string
		MCPServers   any `json:"mcpServers"`
	}
	readJSON(t, ".codex-plugin/plugin.json", &codex)
	// No server for Codex in the plugin: its plugin MCP settings take a fixed url (no variables), and every
	// installation has its own; graftdeck init --client codex writes it into config.toml instead.
	if codex.Name != "graftdeck" || codex.Skills != "./skills/" || codex.MCPServers != nil {
		t.Fatalf("Codex plugin: %+v", codex)
	}
	if _, err := os.Stat(filepath.Join("..", ".mcp.json")); err == nil {
		t.Fatal("a root .mcp.json would be both plugins' default server file and the project's own MCP settings")
	}

	var cm struct {
		Name    string
		Plugins []struct{ Name, Source string }
	}
	readJSON(t, ".claude-plugin/marketplace.json", &cm)
	var xm struct {
		Name    string
		Plugins []struct {
			Name   string
			Source struct{ Source, Path string }
		}
	}
	readJSON(t, ".agents/plugins/marketplace.json", &xm)
	if len(cm.Plugins) != 1 || cm.Plugins[0].Name != "graftdeck" || cm.Plugins[0].Source != "./" ||
		len(xm.Plugins) != 1 || xm.Plugins[0].Name != "graftdeck" || xm.Plugins[0].Source.Source != "local" || xm.Plugins[0].Source.Path != "./" {
		t.Fatalf("marketplaces: %+v %+v", cm, xm)
	}
}
