// Package skills holds the agent skills Graftdeck ships. They live at the repository root (skills/<name>/SKILL.md)
// because that is where Claude Code and Codex plugins and `npx skills add` look for them; the binary embeds them so
// `graftdeck init --skill` can install them without a checkout (go:embed cannot reach outside a package's folder).
package skills

import _ "embed"

// Graftdeck is skills/graftdeck/SKILL.md: how an agent drives Graftdeck's MCP tools.
//
//go:embed graftdeck/SKILL.md
var Graftdeck []byte
