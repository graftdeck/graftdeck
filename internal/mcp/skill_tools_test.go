package mcp

import (
	"context"
	"encoding/json"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/projects"
	"github.com/graftdeck/graftdeck/internal/session"
	"github.com/graftdeck/graftdeck/internal/store"
	"github.com/graftdeck/graftdeck/internal/vault"
	"github.com/graftdeck/graftdeck/skills"
)

// x86simTools are the x86sim MCP tools that take a phone (the ones Graftdeck can bind to a session) in x86sim
// v0.23.0, the version config pins: every {"name": ...} in tools/launcher/core/src/bin/mcp_parts/*.rs at tag v0.23.0
// whose definition has a "phone" property, less the flow tools the backend never offers (x86simFlowTools). Graftdeck reads the real list from the engine at run time
// (X86Sim.DeviceTools); this stands in for it.
var x86simTools = strings.Fields(`aot_status app_install app_launch app_list app_logs app_state app_terminate
	app_uninstall ax_action ax_audit ax_inspect batch debug_command debug_start debug_stop drag expect feature_get
	feature_set features_list features_preset fill key long_press net_capture net_log net_mock net_request open_url
	phone_park phone_release pinch press profile_start profile_stop screen_compare screenshot scroll scroll_to
	set_value sim_addmedia sim_appinfo sim_biometric sim_button sim_capture sim_clone sim_crown sim_delete sim_diagnose
	sim_documents sim_env sim_erase sim_fidelity sim_fold sim_gamepad sim_getenv sim_gpu sim_install_app_data
	sim_keyboard sim_keychain_reset sim_limits sim_locale sim_location sim_logverbose sim_memory_warning
	sim_orientation sim_pair sim_pasteboard sim_pause sim_pointer sim_privacy sim_processes sim_push sim_record_audio
	sim_record_video sim_recover sim_restart sim_resume sim_saved sim_screenshot sim_shake sim_start sim_status_bar sim_stop sim_system
	sim_timezone sim_translator sim_ui sim_upgrade snapshot swipe tap type wait wait_for web_console web_dom web_eval
	web_network web_targets x86sim xctest_run`)

// x86simEngine offers those tools less Graftdeck's default deny list, as X86Sim.DeviceTools does.
type x86simEngine struct{ *fake }

func (x86simEngine) DeviceTools(context.Context) ([]backend.ToolDef, error) {
	deny := append(config.Default().Backend.X86Sim.DenyTools, "phone_take", "phone_release", "phone_park", "pool_status")
	var out []backend.ToolDef
	for _, n := range x86simTools {
		if !slices.Contains(deny, n) {
			out = append(out, backend.ToolDef{Name: n, InputSchema: json.RawMessage(`{"type":"object","properties":{"phone":{"type":"string"}}}`)})
		}
	}
	return out, nil
}

// skillToolName: the tool names a text can mention (argument names such as timeout_s or test_bundle have none of
// these prefixes); a trailing * names a family (device_web_*).
var skillToolName = regexp.MustCompile(`\b((?:sessions?|devices?|states?|upload|hosted|xcodes|logs|config)_[a-z0-9_]*)(\*?)`)

func skillToolNames(text string) (exact, families []string) {
	for _, m := range skillToolName.FindAllStringSubmatch(text, -1) {
		if m[2] == "*" {
			families = append(families, m[1])
		} else {
			exact = append(exact, m[1])
		}
	}
	return exact, families
}

// TestSkillNamesOnlyRealTools: every tool the shipped skill (skills/graftdeck/SKILL.md) names is one an installation
// admin is offered with every optional tool on and both engines' device tools, so the skill cannot send an agent to a
// tool that does not exist.
func TestSkillNamesOnlyRealTools(t *testing.T) {
	st, _ := store.New(t.TempDir())
	files := t.TempDir()
	acfg := config.Default().Backend.Android
	acfg.ImageDir, acfg.Workspace = filepath.Join(files, "image"), filepath.Join(files, "workspace")
	m := &session.Manager{Store: st, Default: "x86sim", Backends: map[string]backend.Backend{
		"x86sim":  x86simEngine{&fake{}},
		"android": backend.NewAndroid(acfg, filepath.Join(files, "state"), false, 4096)}}
	s := New("graftdeck", "test", Instructions)
	s.AllowAdmin = true
	secrets, err := vault.Open(t.TempDir()) // the secrets tools are offered when the vault opened
	if err != nil {
		t.Fatal(err)
	}
	Register(s, Deps{Manager: m, ProjectsDir: t.TempDir(), DefaultDevice: "iPhone 17 Pro", ConfigFile: filepath.Join(files, "graftdeck.json"),
		Uploads: &projects.Store{Root: t.TempDir(), Limits: projects.DefaultLimits}, Restart: func() error { return nil }, AllowExec: true,
		Secrets: secrets})
	known := toolNames(t, s, local("skill-test"))
	for _, n := range []string{"upload_start", "restart", "session_exec", "device_snapshot", "device_tap", "device_fill", "device_key", "device_type_secret", "session_replay"} {
		if known[n] == nil {
			t.Fatalf("the full tool list lacks %s: the test does not see every tool", n)
		}
	}

	text := string(skills.Graftdeck)
	exact, families := skillToolNames(text)
	for _, n := range exact {
		if known[n] == nil {
			t.Errorf("SKILL.md names %s, which Graftdeck does not offer", n)
		}
	}
	for _, p := range families {
		found := false
		for n := range known {
			found = found || strings.HasPrefix(n, p)
		}
		if !found {
			t.Errorf("SKILL.md names %s*, and no tool starts with %s", p, p)
		}
	}
	// the lifecycle the skill teaches, so a parser that finds nothing cannot pass
	for _, n := range []string{"session_open", "session_wait", "session_run", "device_snapshot", "device_tap", "session_test", "session_close", "upload_start", "state_save"} {
		if !slices.Contains(exact, n) {
			t.Errorf("SKILL.md does not teach %s", n)
		}
	}
}

func TestSkillToolNameParser(t *testing.T) {
	exact, families := skillToolNames("call `session_wait {session, timeout_s: 300}`, then device_tap with test_bundle, bundle_id, " +
		"log_url and tool_timeout_sec; the `device_web_*` tools; sessions_list and devices_models.")
	if !slices.Equal(exact, []string{"session_wait", "device_tap", "sessions_list", "devices_models"}) || !slices.Equal(families, []string{"device_web_"}) {
		t.Fatalf("parsed %v and %v", exact, families)
	}
}

// TestSkillFrontMatter: the Agent Skills format Claude Code, Codex and `npx skills add` read: YAML front matter with
// name (lowercase letters, digits and hyphens, at most 64) and description (at most 1024 characters).
func TestSkillFrontMatter(t *testing.T) {
	text := string(skills.Graftdeck)
	head, body, ok := strings.Cut(strings.TrimPrefix(text, "---\n"), "\n---\n")
	if !strings.HasPrefix(text, "---\n") || !ok || strings.TrimSpace(body) == "" {
		t.Fatal("SKILL.md does not start with front matter")
	}
	fields := map[string]string{}
	for _, l := range strings.Split(head, "\n") {
		k, v, _ := strings.Cut(l, ":")
		fields[k] = strings.TrimSpace(v)
	}
	if fields["name"] != "graftdeck" || !regexp.MustCompile(`^[a-z0-9-]{1,64}$`).MatchString(fields["name"]) {
		t.Fatalf("name %q", fields["name"])
	}
	if d := fields["description"]; d == "" || len(d) > 1024 || strings.ContainsAny(d, "\"'#") || strings.Contains(d, ": ") {
		t.Fatalf("description (%d bytes) must be one plain YAML line of at most 1024: %q", len(d), d)
	}
	if n := strings.Count(text, "\n"); n > 250 {
		t.Fatalf("SKILL.md has %d lines; keep it under 250 so it stays cheap to load", n)
	}
}
