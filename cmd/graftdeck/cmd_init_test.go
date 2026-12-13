package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/skills"
)

// Tokens are built here, not written out, so the repository's secret scan has nothing to match.
var (
	initToken1 = "gdk_" + strings.Repeat("a1b2", 12)
	initToken2 = "gdk_" + strings.Repeat("c3d4", 12)
)

const initStamp = ".bak-20261214-153000"

type initFixture struct {
	t    *testing.T
	home string
	env  map[string]string
	path map[string]string // what lookPath finds
	cfg  config.Config
}

func newInitFixture(t *testing.T) *initFixture {
	return &initFixture{t: t, home: t.TempDir(), env: map[string]string{}, path: map[string]string{}, cfg: config.Default()}
}

// run runs init and fails the test when the output or the error holds a token.
func (f *initFixture) run(args ...string) (string, error) {
	f.t.Helper()
	var out bytes.Buffer
	e := initEnv{home: f.home, goos: "linux", out: &out,
		getenv: func(k string) string { return f.env[k] },
		lookPath: func(n string) (string, error) {
			if p, ok := f.path[n]; ok {
				return p, nil
			}
			return "", exec.ErrNotFound
		},
		now: func() time.Time { return time.Date(2026, 12, 14, 15, 30, 0, 0, time.UTC) }}
	err := runInit(e, f.cfg, args)
	text := out.String()
	if err != nil {
		text += "\nerror: " + err.Error()
	}
	for _, tok := range []string{initToken1, initToken2} {
		if strings.Contains(text, tok) {
			f.t.Fatalf("init %v printed a token:\n%s", args, text)
		}
	}
	return out.String(), err
}

func (f *initFixture) file(rel string) string { return filepath.Join(f.home, rel) }

func (f *initFixture) write(rel, text string) {
	f.t.Helper()
	writeCLIFixture(f.t, f.file(rel), text, 0o600)
}

func (f *initFixture) read(rel string) string {
	f.t.Helper()
	b, err := os.ReadFile(f.file(rel))
	if err != nil {
		f.t.Fatal(err)
	}
	return string(b)
}

func (f *initFixture) mkdir(rel string) {
	f.t.Helper()
	if err := os.MkdirAll(f.file(rel), 0o700); err != nil {
		f.t.Fatal(err)
	}
}

func decodeJSONFile(t *testing.T, path string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("%s is not JSON after init: %v\n%s", path, err, b)
	}
	return m
}

func backups(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if strings.Contains(e.Name(), ".bak-") {
			out = append(out, e.Name())
		}
	}
	return out
}

func TestInitDetectsEachClient(t *testing.T) {
	f := newInitFixture(t)
	out, err := f.run()
	if err != nil || strings.Count(out, "not found") != 5 {
		t.Fatalf("empty home: %v\n%s", err, out)
	}
	f.write(".claude.json", "{}")
	f.mkdir(".codex")
	f.mkdir(".gemini")
	f.mkdir(".config/Code/User")
	f.mkdir(".cursor")
	out, err = f.run()
	if err != nil || strings.Contains(out, "not found") {
		t.Fatalf("every client present: %v\n%s", err, out)
	}
	for _, want := range []string{".claude.json", ".codex", ".gemini", filepath.Join("Code", "User"), ".cursor"} {
		if !strings.Contains(out, want) {
			t.Fatalf("listing lacks %s:\n%s", want, out)
		}
	}
	if ents, _ := os.ReadDir(f.home); len(ents) != 5 {
		t.Fatalf("listing changed the home folder: %v", ents)
	}

	// Claude Code with only its command on PATH (a fresh install has no ~/.claude.json yet), Codex under CODEX_HOME,
	// VS Code under XDG_CONFIG_HOME.
	g := newInitFixture(t)
	g.path["claude"] = "/usr/local/bin/claude"
	g.env["CODEX_HOME"] = g.file("codex-home")
	g.mkdir("codex-home")
	g.env["XDG_CONFIG_HOME"] = g.file("xdg")
	g.mkdir("xdg/Code/User")
	out, err = g.run()
	if err != nil || !strings.Contains(out, "/usr/local/bin/claude") || !strings.Contains(out, "codex-home") || !strings.Contains(out, filepath.Join("xdg", "Code", "User")) {
		t.Fatalf("PATH, CODEX_HOME and XDG_CONFIG_HOME: %v\n%s", err, out)
	}
}

func TestInitDryRunChangesNothing(t *testing.T) {
	f := newInitFixture(t)
	f.env["GRAFTDECK_TOKEN"] = initToken1
	before := map[string]string{
		".claude.json":                    `{"numStartups": 3, "mcpServers": {"other": {"type": "stdio", "command": "x"}}}`,
		".codex/config.toml":              "model = \"gpt\"\n",
		".gemini/settings.json":           `{"theme": "dark"}`,
		".config/Code/User/mcp.json":      `{"servers": {}}`,
		".cursor/mcp.json":                `{"mcpServers": {}}`,
		".config/Code/User/settings.json": `{}`,
	}
	for rel, text := range before {
		f.write(rel, text)
	}
	out, err := f.run("--all", "--skill", "--dry-run", "--url", "http://192.168.1.20:7390")
	if err != nil {
		t.Fatalf("dry run: %v\n%s", err, out)
	}
	for rel, text := range before {
		if got := f.read(rel); got != text {
			t.Fatalf("dry run changed %s: %s", rel, got)
		}
		if b := backups(t, filepath.Dir(f.file(rel))); len(b) > 0 {
			t.Fatalf("dry run made backups: %v", b)
		}
	}
	for _, p := range []string{".claude/skills", ".agents/skills"} {
		if _, err := os.Stat(f.file(p)); err == nil {
			t.Fatalf("dry run installed the skill in %s", p)
		}
	}
	if strings.Count(out, "would set mcpServers.graftdeck") != 3 || !strings.Contains(out, "would set servers.graftdeck") ||
		!strings.Contains(out, "would write [mcp_servers.graftdeck]") || strings.Count(out, "would install") != 2 ||
		!strings.Contains(out, `"Authorization":"Bearer <token>"`) || !strings.Contains(out, "http://192.168.1.20:7390/mcp") {
		t.Fatalf("dry run output:\n%s", out)
	}
}

func TestInitMergesJSONKeepingEverythingElse(t *testing.T) {
	f := newInitFixture(t)
	tokenFile := f.file("token")
	writeCLIFixture(t, tokenFile, initToken1+"\n", 0o600)
	claude := `{
  "numStartups": 41,
  "projects": {"/work": {"mcpServers": {"local": {"type": "stdio", "command": "srv"}}, "allowedTools": []}},
  "mcpServers": {"serena": {"type": "stdio", "command": "uvx", "args": ["serena"], "env": {"A": "<b>&"}}},
  "userID": "u1"
}`
	f.write(".claude.json", claude)
	f.write(".gemini/settings.json", `{"theme": "dark", "mcpServers": {"other": {"httpUrl": "https://other.example/mcp"}}}`)
	f.mkdir(".config/Code/User")
	f.write(".cursor/mcp.json", `{"mcpServers": {"other": {"url": "https://other.example/mcp"}}}`)
	out, err := f.run("--client", "claude,gemini", "--client", "vscode", "--client", "cursor", "--url", "https://graftdeck.example/mcp/", "--token-file", tokenFile)
	if err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}
	const u = "https://graftdeck.example/mcp"
	auth := map[string]any{"Authorization": "Bearer " + initToken1}

	got := decodeJSONFile(t, f.file(".claude.json"))
	var old map[string]any
	_ = json.Unmarshal([]byte(claude), &old)
	servers := got["mcpServers"].(map[string]any)
	if !reflect.DeepEqual(servers["serena"], old["mcpServers"].(map[string]any)["serena"]) || !reflect.DeepEqual(got["projects"], old["projects"]) ||
		got["numStartups"] != float64(41) || got["userID"] != "u1" {
		t.Fatalf("~/.claude.json lost what it had: %v", got)
	}
	if !reflect.DeepEqual(servers["graftdeck"], map[string]any{"type": "http", "url": u, "headers": auth}) {
		t.Fatalf("Claude Code entry %v", servers["graftdeck"])
	}
	// members stay in the file's order, and HTML characters are not escaped
	text := f.read(".claude.json")
	if !(strings.Index(text, `"numStartups"`) < strings.Index(text, `"projects"`) && strings.Index(text, `"projects"`) < strings.Index(text, `"userID"`) &&
		strings.Index(text, `"serena"`) < strings.Index(text, `"graftdeck"`)) || !strings.Contains(text, `"<b>&"`) {
		t.Fatalf("~/.claude.json reordered or escaped:\n%s", text)
	}
	if b, err := os.ReadFile(f.file(".claude.json" + initStamp)); err != nil || string(b) != claude {
		t.Fatalf("backup of ~/.claude.json: %v %q", err, b)
	}
	if st, _ := os.Stat(f.file(".claude.json")); st.Mode().Perm() != 0o600 {
		t.Fatalf("~/.claude.json mode %v", st.Mode())
	}

	gem := decodeJSONFile(t, f.file(".gemini/settings.json"))
	if gem["theme"] != "dark" || gem["mcpServers"].(map[string]any)["other"] == nil ||
		!reflect.DeepEqual(gem["mcpServers"].(map[string]any)["graftdeck"], map[string]any{"httpUrl": u, "headers": auth}) {
		t.Fatalf("Gemini settings %v", gem)
	}
	vs := decodeJSONFile(t, f.file(".config/Code/User/mcp.json"))
	if !reflect.DeepEqual(vs, map[string]any{"servers": map[string]any{"graftdeck": map[string]any{"type": "http", "url": u, "headers": auth}}}) {
		t.Fatalf("VS Code mcp.json (new file) %v", vs)
	}
	if st, _ := os.Stat(f.file(".config/Code/User/mcp.json")); st.Mode().Perm() != 0o600 {
		t.Fatalf("a new file holding a token is %v", st.Mode())
	}
	cur := decodeJSONFile(t, f.file(".cursor/mcp.json"))["mcpServers"].(map[string]any)
	if cur["other"] == nil || !reflect.DeepEqual(cur["graftdeck"], map[string]any{"url": u, "headers": auth}) {
		t.Fatalf("Cursor mcp.json %v", cur)
	}

	// The same entry again changes nothing and makes no second backup.
	out, err = f.run("--all", "--url", "https://graftdeck.example", "--token-file", tokenFile)
	if err != nil || strings.Count(out, "already set") != 4 {
		t.Fatalf("second run: %v\n%s", err, out)
	}
	if b := backups(t, f.home); len(b) != 1 {
		t.Fatalf("backups after an unchanged run: %v", b)
	}
}

func TestInitRefusesADifferentEntryWithoutForce(t *testing.T) {
	f := newInitFixture(t)
	f.env["GRAFTDECK_TOKEN"] = initToken2
	old := `{"mcpServers": {"graftdeck": {"url": "https://old.example/mcp", "headers": {"Authorization": "Bearer ` + initToken1 + `"}}, "keep": {"url": "https://k.example"}}}`
	f.write(".cursor/mcp.json", old)
	out, err := f.run("--client", "cursor", "--url", "https://new.example")
	if err == nil || !strings.Contains(out, "different graftdeck entry") || !strings.Contains(out, "--force") {
		t.Fatalf("refusal: %v\n%s", err, out)
	}
	if f.read(".cursor/mcp.json") != old || len(backups(t, f.file(".cursor"))) != 0 {
		t.Fatal("a refused run changed the file or made a backup")
	}
	out, err = f.run("--client", "cursor", "--url", "https://new.example", "--force")
	if err != nil {
		t.Fatalf("--force: %v\n%s", err, out)
	}
	cur := decodeJSONFile(t, f.file(".cursor/mcp.json"))["mcpServers"].(map[string]any)
	if cur["keep"] == nil || cur["graftdeck"].(map[string]any)["url"] != "https://new.example/mcp" ||
		cur["graftdeck"].(map[string]any)["headers"].(map[string]any)["Authorization"] != "Bearer "+initToken2 {
		t.Fatalf("after --force %v", cur)
	}
	if b, err := os.ReadFile(f.file(".cursor/mcp.json" + initStamp)); err != nil || string(b) != old {
		t.Fatalf("--force backup: %v %q", err, b)
	}
	if st, _ := os.Stat(f.file(".cursor/mcp.json" + initStamp)); st.Mode().Perm() != 0o600 {
		t.Fatalf("backup mode %v", st.Mode())
	}
}

func TestInitLeavesFilesItCannotReadAlone(t *testing.T) {
	f := newInitFixture(t)
	f.env["GRAFTDECK_TOKEN"] = initToken1
	jsonc := "{\n  // my servers\n  \"servers\": {},\n}\n"
	f.write(".config/Code/User/mcp.json", jsonc)
	f.write(".gemini/settings.json", `{"mcpServers": []}`)
	out, err := f.run("--client", "vscode,gemini", "--url", "https://graftdeck.example", "--force")
	if err == nil || !strings.Contains(out, "not plain JSON") || !strings.Contains(out, "mcpServers is not a JSON object") {
		t.Fatalf("unreadable files: %v\n%s", err, out)
	}
	if f.read(".config/Code/User/mcp.json") != jsonc || f.read(".gemini/settings.json") != `{"mcpServers": []}` {
		t.Fatal("init rewrote a file it could not parse")
	}
}

func TestInitCodexBlock(t *testing.T) {
	f := newInitFixture(t)
	tokenFile := f.file("tok")
	writeCLIFixture(t, tokenFile, initToken1, 0o600)
	before := "model = \"gpt-6\"\n\n[mcp_servers.other]\nurl = \"https://other.example/mcp\"\n\n[profiles.fast]\nmodel = \"x\"\n"
	f.write(".codex/config.toml", before)
	// Codex alone needs no token: it reads GRAFTDECK_TOKEN itself.
	out, err := f.run("--client", "codex", "--url", "http://10.0.0.5:7390")
	if err != nil {
		t.Fatalf("codex: %v\n%s", err, out)
	}
	want := before + "\n[mcp_servers.graftdeck]\nurl = \"http://10.0.0.5:7390/mcp\"\nbearer_token_env_var = \"GRAFTDECK_TOKEN\"\n" +
		"# builds and test runs can take longer than Codex's 300 s default\ntool_timeout_sec = 3600\n"
	if got := f.read(".codex/config.toml"); got != want {
		t.Fatalf("config.toml:\n%s\nwant:\n%s", got, want)
	}
	if !strings.Contains(out, "GRAFTDECK_TOKEN") || backups(t, f.file(".codex"))[0] != "config.toml"+initStamp {
		t.Fatalf("output or backup: %s %v", out, backups(t, f.file(".codex")))
	}
	if out, err = f.run("--client", "codex", "--url", "http://10.0.0.5:7390/", "--token-file", tokenFile); err != nil || !strings.Contains(out, "already set") || !strings.Contains(out, `$(cat "`+tokenFile+`")`) {
		t.Fatalf("same block again: %v\n%s", err, out)
	}
	if _, err = f.run("--client", "codex", "--url", "https://moved.example"); err == nil || f.read(".codex/config.toml") != want {
		t.Fatalf("a different block was replaced without --force: %v", err)
	}
	if out, err = f.run("--client", "codex", "--url", "https://moved.example", "--force"); err != nil {
		t.Fatalf("--force: %v\n%s", err, out)
	}
	got := f.read(".codex/config.toml")
	if !strings.HasPrefix(got, before) || !strings.Contains(got, `url = "https://moved.example/mcp"`) || strings.Count(got, "[mcp_servers.graftdeck]") != 1 ||
		!strings.Contains(got, "tool_timeout_sec = 3600") || strings.Contains(got, initToken1) {
		t.Fatalf("after --force:\n%s", got)
	}

	// A table in the middle is replaced in place, its subtables with it; the tables after it stay.
	mid := "[mcp_servers.graftdeck]\nurl = \"https://old.example/mcp\"\n[mcp_servers.graftdeck.env]\nA = \"1\"\n\n[profiles.x]\nmodel = \"y\"\n"
	f.write(".codex/config.toml", mid)
	if out, err = f.run("--client", "codex", "--url", "https://new.example", "--force"); err != nil {
		t.Fatalf("middle table: %v\n%s", err, out)
	}
	if got := f.read(".codex/config.toml"); got != codexBlock("https://new.example/mcp")+"\n[profiles.x]\nmodel = \"y\"\n" {
		t.Fatalf("middle table replaced as:\n%s", got)
	}

	// Other spellings of the same server are never edited, not even with --force.
	for _, text := range []string{
		"[mcp_servers]\ngraftdeck = { url = \"https://x.example/mcp\" }\n",
		"mcp_servers.graftdeck.url = \"https://x.example/mcp\"\n",
		"[mcp_servers.\"graftdeck\"]\nurl = \"https://x.example/mcp\"\n[mcp_servers.graftdeck]\nurl = \"https://y.example/mcp\"\n",
		"[mcp_servers.graftdeck.env]\nA = \"1\"\n",
	} {
		f.write(".codex/config.toml", text)
		out, err := f.run("--client", "codex", "--url", "https://new.example", "--force")
		if err == nil || !strings.Contains(out, "form init does not edit") || f.read(".codex/config.toml") != text {
			t.Fatalf("%q: %v\n%s", text, err, out)
		}
	}
}

func TestInitSkill(t *testing.T) {
	f := newInitFixture(t)
	f.write(".claude.json", "{}")
	f.mkdir(".codex")
	out, err := f.run("--skill")
	if err != nil {
		t.Fatalf("--skill: %v\n%s", err, out)
	}
	for _, p := range []string{".claude/skills/graftdeck/SKILL.md", ".agents/skills/graftdeck/SKILL.md"} {
		if f.read(p) != string(skills.Graftdeck) {
			t.Fatalf("%s is not the shipped skill", p)
		}
	}
	if f.read(".claude.json") != "{}" {
		t.Fatal("--skill alone changed an MCP setting")
	}
	if out, err = f.run("--skill"); err != nil || strings.Count(out, "already this version") != 2 {
		t.Fatalf("same skill again: %v\n%s", err, out)
	}
	f.write(".claude/skills/graftdeck/SKILL.md", "my notes")
	f.env["GRAFTDECK_TOKEN"] = initToken1
	if out, err = f.run("--skill", "--client", "claude", "--url", "https://g.example"); err == nil || !strings.Contains(out, "different version") ||
		f.read(".claude/skills/graftdeck/SKILL.md") != "my notes" {
		t.Fatalf("an edited skill was replaced without --force: %v\n%s", err, out)
	}
	if out, err = f.run("--skill", "--client", "claude", "--url", "https://g.example", "--force"); err != nil ||
		f.read(".claude/skills/graftdeck/SKILL.md") != string(skills.Graftdeck) || f.read(".claude/skills/graftdeck/SKILL.md"+initStamp) != "my notes" {
		t.Fatalf("--force: %v\n%s", err, out)
	}

	g := newInitFixture(t)
	g.mkdir(".gemini")
	if out, err := g.run("--skill"); err == nil || !strings.Contains(out, "only Claude Code and Codex") {
		t.Fatalf("no skill client: %v\n%s", err, out)
	}
}

func TestInitArgumentsAndToken(t *testing.T) {
	f := newInitFixture(t)
	f.mkdir(".cursor")
	f.mkdir(".codex")
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--client", "cursor"}, "--url is required"},
		{[]string{"--client", "cursor", "--url", "ftp://g.example"}, "--url must be"},
		{[]string{"--client", "cursor", "--url", "https://user:" + initToken1 + "@g.example"}, "--url must be"},
		{[]string{"--client", "cursor", "--url", "https://g.example/?t=" + initToken1}, "--url must be"},
		{[]string{"--client", "cursor", "--url", "https://g.example"}, "no token"},
		{[]string{"--client", "cursor", "--url", "https://g.example", "--token-file", f.file("missing")}, "--token-file"},
		{[]string{"--client", "cursor", "--url", "https://g.example", "--token-file", initToken1}, "--token-file"},
		{[]string{"--client", "codex", "--url", "https://g.example", "--token-file", initToken1}, "--token-file"},
		{[]string{"--client", "nope"}, "unknown --client"},
		{[]string{"--client", "cursor", initToken1}, "flags only"},
	} {
		out, err := f.run(c.args...)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%v: %v, want %q\n%s", c.args, err, c.want, out)
		}
	}
	f.env["GRAFTDECK_TOKEN"] = "short"
	if _, err := f.run("--client", "cursor", "--url", "https://g.example"); err == nil || !strings.Contains(err.Error(), "not one Graftdeck makes") {
		t.Fatalf("short token: %v", err)
	}
	if _, err := os.Stat(f.file(".cursor/mcp.json")); err == nil {
		t.Fatal("a failed run wrote the client's settings")
	}

	// A client asked for by name but missing here fails; the others still get their entry.
	f.env["GRAFTDECK_TOKEN"] = initToken1
	out, err := f.run("--client", "gemini,cursor", "--url", "https://g.example")
	if err == nil || !strings.Contains(out, "Gemini CLI: not found") || !strings.Contains(out, "Cursor: set graftdeck") {
		t.Fatalf("missing client: %v\n%s", err, out)
	}

	// On the Graftdeck machine itself the configured panel address is the default.
	f.cfg.Panel.PublicURL = "https://panel.example.test"
	if out, err := f.run("--client", "cursor", "--force"); err != nil || !strings.Contains(out, "https://panel.example.test/mcp") {
		t.Fatalf("default --url: %v\n%s", err, out)
	}
}

func TestInitVSCodeUserFolder(t *testing.T) {
	for _, c := range []struct {
		goos string
		env  map[string]string
		want string
	}{
		{"darwin", nil, "/h/Library/Application Support/Code/User"},
		{"windows", map[string]string{"APPDATA": "/h/AppData/Roaming2"}, "/h/AppData/Roaming2/Code/User"},
		{"windows", nil, "/h/AppData/Roaming/Code/User"},
		{"linux", map[string]string{"XDG_CONFIG_HOME": "/x"}, "/x/Code/User"},
		{"linux", nil, "/h/.config/Code/User"},
	} {
		e := initEnv{home: "/h", goos: c.goos, getenv: func(k string) string { return c.env[k] }}
		if got := vscodeUser(e); got != filepath.FromSlash(c.want) {
			t.Errorf("%s %v: %s, want %s", c.goos, c.env, got, c.want)
		}
	}
}

func TestInitKeepsALinkedSettingsFile(t *testing.T) {
	f := newInitFixture(t)
	f.env["GRAFTDECK_TOKEN"] = initToken1
	f.write("dotfiles/cursor-mcp.json", `{"mcpServers": {}}`)
	f.mkdir(".cursor")
	if err := os.Symlink(f.file("dotfiles/cursor-mcp.json"), f.file(".cursor/mcp.json")); err != nil {
		t.Skip("no symbolic links here:", err)
	}
	if out, err := f.run("--client", "cursor", "--url", "https://g.example"); err != nil {
		t.Fatalf("linked file: %v\n%s", err, out)
	}
	if st, err := os.Lstat(f.file(".cursor/mcp.json")); err != nil || st.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link was replaced by a file: %v", err)
	}
	if !strings.Contains(f.read("dotfiles/cursor-mcp.json"), `"graftdeck"`) {
		t.Fatal("the linked file did not get the entry")
	}
}
