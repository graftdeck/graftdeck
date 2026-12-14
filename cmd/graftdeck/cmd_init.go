package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/skills"
)

// graftdeck init connects the AI agents on this machine to a Graftdeck panel. Each client gets the entry the panel's
// Agents › Connect an agent dialog shows for it (internal/panel/web/js/agents.js), written into the client's own user
// settings file; Cursor, which the dialog leaves to "Another client", gets its documented url + headers form (the
// shape the add-mcp tool writes, neon-solutions/add-mcp src/agents.ts transformCursorConfig, 14 Dec 2026).

// initEnv is what init reads of the machine, so tests run against a temporary home.
type initEnv struct {
	home     string
	goos     string
	getenv   func(string) string
	lookPath func(string) (string, error)
	now      func() time.Time
	out      io.Writer
}

type initClient struct {
	id, name string
	// where says where the client was seen ("" : not on this machine)
	where func(e initEnv) string
	file  func(e initEnv) string
	// key: the JSON object of the settings file that holds the servers; "" : Codex's TOML
	key    string
	entry  func(mcpURL, token string) any
	skills func(e initEnv) string // the client's user skills folder ("" : none)
	after  string                 // what the person does next
}

// mcpHTTPEntry is a Streamable HTTP server as the clients' settings files write it.
type mcpHTTPEntry struct {
	Type    string            `json:"type,omitempty"`
	URL     string            `json:"url,omitempty"`
	HTTPURL string            `json:"httpUrl,omitempty"`
	Headers map[string]string `json:"headers"`
}

func bearer(token string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + token}
}

func existsAt(p string) string {
	if _, err := os.Stat(p); err == nil {
		return p
	}
	return ""
}

func codexHome(e initEnv) string {
	if d := e.getenv("CODEX_HOME"); d != "" {
		return d
	}
	return filepath.Join(e.home, ".codex")
}

// vscodeUser is VS Code's user folder, whose mcp.json holds the user's servers (the same "servers" form as the
// panel's .vscode/mcp.json; the folder per system as add-mcp finds it, src/agents.ts getPlatformPaths).
func vscodeUser(e initEnv) string {
	switch e.goos {
	case "windows":
		if d := e.getenv("APPDATA"); d != "" {
			return filepath.Join(d, "Code", "User")
		}
		return filepath.Join(e.home, "AppData", "Roaming", "Code", "User")
	case "darwin":
		return filepath.Join(e.home, "Library", "Application Support", "Code", "User")
	}
	if d := e.getenv("XDG_CONFIG_HOME"); d != "" {
		return filepath.Join(d, "Code", "User")
	}
	return filepath.Join(e.home, ".config", "Code", "User")
}

func initClients() []initClient {
	return []initClient{
		{id: "claude", name: "Claude Code", key: "mcpServers",
			// the user scope of `claude mcp add -s user`: the top-level mcpServers of ~/.claude.json
			file: func(e initEnv) string { return filepath.Join(e.home, ".claude.json") },
			where: func(e initEnv) string {
				if p := existsAt(filepath.Join(e.home, ".claude.json")); p != "" {
					return p
				}
				if p, err := e.lookPath("claude"); err == nil {
					return p
				}
				return ""
			},
			entry:  func(u, t string) any { return mcpHTTPEntry{Type: "http", URL: u, Headers: bearer(t)} },
			skills: func(e initEnv) string { return filepath.Join(e.home, ".claude", "skills") },
			after:  "start a new Claude Code session: a running one loads MCP servers only when it starts"},
		{id: "codex", name: "Codex",
			file:  func(e initEnv) string { return filepath.Join(codexHome(e), "config.toml") },
			where: func(e initEnv) string { return existsAt(codexHome(e)) },
			// Codex's user skills folder (openai/codex codex-rs/ext/skills/src/host_roots.rs: ~/.agents/skills)
			skills: func(e initEnv) string { return filepath.Join(e.home, ".agents", "skills") },
			after:  "Codex reads the token from GRAFTDECK_TOKEN: set it in the shell that starts Codex"},
		{id: "gemini", name: "Gemini CLI", key: "mcpServers",
			file:  func(e initEnv) string { return filepath.Join(e.home, ".gemini", "settings.json") },
			where: func(e initEnv) string { return existsAt(filepath.Join(e.home, ".gemini")) },
			entry: func(u, t string) any { return mcpHTTPEntry{HTTPURL: u, Headers: bearer(t)} },
			after: "start a new Gemini CLI session"},
		{id: "vscode", name: "VS Code", key: "servers",
			file:  func(e initEnv) string { return filepath.Join(vscodeUser(e), "mcp.json") },
			where: func(e initEnv) string { return existsAt(vscodeUser(e)) },
			entry: func(u, t string) any { return mcpHTTPEntry{Type: "http", URL: u, Headers: bearer(t)} },
			after: "check it with MCP: List Servers in VS Code"},
		{id: "cursor", name: "Cursor", key: "mcpServers",
			file:  func(e initEnv) string { return filepath.Join(e.home, ".cursor", "mcp.json") },
			where: func(e initEnv) string { return existsAt(filepath.Join(e.home, ".cursor")) },
			entry: func(u, t string) any { return mcpHTTPEntry{URL: u, Headers: bearer(t)} },
			after: "restart Cursor"},
	}
}

func cmdInit(cfg config.Config, args []string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	return runInit(initEnv{home: home, goos: runtime.GOOS, getenv: os.Getenv, lookPath: exec.LookPath, now: time.Now, out: os.Stdout}, cfg, args)
}

func runInit(e initEnv, cfg config.Config, args []string) error {
	clients := initClients()
	ids := make([]string, len(clients))
	for i, c := range clients {
		ids[i] = c.id
	}
	fset := flag.NewFlagSet("init", flag.ContinueOnError)
	var picked []string
	fset.Func("client", "a client to connect: "+strings.Join(ids, ", ")+" (repeat it, or separate with commas)", func(v string) error {
		for _, id := range strings.Split(v, ",") {
			if id = strings.TrimSpace(id); id != "" {
				picked = append(picked, id)
			}
		}
		return nil
	})
	all := fset.Bool("all", false, "connect every client found on this machine")
	dry := fset.Bool("dry-run", false, "only show what would change")
	defaultURL := ""
	if !cfg.Panel.PublicURLDefault {
		defaultURL = cfg.Panel.PublicURL
	}
	rawURL := fset.String("url", defaultURL, "the panel's address, e.g. https://graftdeck.example (default: this machine's panel.public_url when it is set)")
	tokenFile := fset.String("token-file", "", "a file holding the token (default: $GRAFTDECK_TOKEN); make one under Agents › Connect an agent")
	force := fset.Bool("force", false, "replace a different graftdeck entry or skill (after a backup)")
	skill := fset.Bool("skill", false, "also install the Graftdeck agent skill for Claude Code and Codex")
	insecure := fset.Bool("insecure", false, "accept an http:// address of another machine: the token then crosses the network unencrypted")
	if err := fset.Parse(args); err != nil {
		return err
	}
	if fset.NArg() > 0 {
		// the stray word is not repeated: it may be a token pasted in the wrong place, and errors are logged
		return errors.New("init takes flags only (see graftdeck init -h)")
	}
	byID := map[string]initClient{}
	for _, c := range clients {
		byID[c.id] = c
	}
	for _, id := range picked {
		if _, ok := byID[id]; !ok {
			return errors.New("unknown --client: use " + strings.Join(ids, ", "))
		}
	}

	if len(picked) == 0 && !*all && !*skill {
		fmt.Fprintln(e.out, "MCP clients on this machine:")
		for _, c := range clients {
			if w := c.where(e); w != "" {
				fmt.Fprintf(e.out, "  %-7s %-12s found: %s\n", c.id, c.name, w)
			} else {
				fmt.Fprintf(e.out, "  %-7s %-12s not found\n", c.id, c.name)
			}
		}
		fmt.Fprintln(e.out, "Connect them with --client NAME (or --all), --url and a token (--token-file FILE or GRAFTDECK_TOKEN);")
		fmt.Fprintln(e.out, "--dry-run shows the changes first, --skill also installs the agent skill.")
		return nil
	}

	var sel []initClient
	failed := 0
	if *all {
		for _, c := range clients {
			if c.where(e) != "" {
				sel = append(sel, c)
			}
		}
		if len(sel) == 0 {
			return errors.New("no MCP client found on this machine (" + strings.Join(ids, ", ") + ")")
		}
	} else {
		done := map[string]bool{}
		for _, id := range picked {
			c := byID[id]
			if done[id] {
				continue
			}
			done[id] = true
			if c.where(e) == "" {
				fmt.Fprintf(e.out, "%s: not found on this machine (looked for %s); nothing changed\n", c.name, c.file(e))
				failed++
				continue
			}
			sel = append(sel, c)
		}
	}

	if len(picked) > 0 || *all {
		var mcpURL, token string
		needToken := false
		for _, c := range sel {
			needToken = needToken || c.key != ""
		}
		if len(sel) > 0 {
			u, err := initMCPURL(*rawURL, *insecure)
			if err != nil {
				return err
			}
			mcpURL = u
			// a token file is read even for Codex alone, whose settings only name GRAFTDECK_TOKEN: init repeats the
			// file's path in its advice, and a token typed where the path belongs must fail here, unrepeated
			if needToken || *tokenFile != "" {
				if token, err = initToken(e, *tokenFile); err != nil {
					return err
				}
			}
			fmt.Fprintf(e.out, "Graftdeck MCP address: %s\n", mcpURL)
		}
		for _, c := range sel {
			var msg string
			var err error
			if c.key == "" {
				msg, err = initCodex(e, c, mcpURL, *tokenFile, *dry, *force)
			} else {
				msg, err = initJSONClient(e, c, mcpURL, token, *dry, *force)
			}
			if err != nil {
				fmt.Fprintf(e.out, "%s: %v\n", c.name, err)
				failed++
				continue
			}
			fmt.Fprintf(e.out, "%s: %s\n", c.name, msg)
		}
	}

	if *skill {
		targets := sel
		if len(picked) == 0 && !*all {
			for _, c := range clients {
				if c.skills != nil && c.where(e) != "" {
					targets = append(targets, c)
				}
			}
		}
		n := 0
		for _, c := range targets {
			if c.skills == nil {
				continue
			}
			n++
			msg, err := initSkill(e, c.skills(e), *dry, *force)
			if err != nil {
				fmt.Fprintf(e.out, "%s skill: %v\n", c.name, err)
				failed++
				continue
			}
			fmt.Fprintf(e.out, "%s skill: %s\n", c.name, msg)
		}
		if n == 0 {
			fmt.Fprintln(e.out, "skill: only Claude Code and Codex take it here (none chosen or found); copy skills/graftdeck/SKILL.md into your agent's skills folder")
			failed++
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d step(s) not done (see above)", failed)
	}
	return nil
}

// initMCPURL is the panel's MCP endpoint: the address as a person gives it (with or without /mcp). It is never
// repeated in an error: a URL can carry a password. Every client sends the token in each request's Authorization
// header, so plain http is for this machine only unless insecure says the network is trusted.
func initMCPURL(raw string, insecure bool) (string, error) {
	bad := errors.New("--url must be the panel's address over https (http only for this machine), without a user, query or fragment, e.g. https://graftdeck.example or http://localhost:7390")
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("--url is required: the panel's address, e.g. https://graftdeck.example (the panel shows it on Agents)")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" ||
		u.Fragment != "" || u.Opaque != "" || strings.ContainsAny(raw, "\"\\ \t\r\n") {
		return "", bad
	}
	if u.Scheme == "http" && !insecure && !loopbackHost(u.Hostname()) {
		return "", errors.New("--url is http:// on another machine: every client would send the token unencrypted. Use the panel's https address, or pass --insecure on a network you trust")
	}
	// Preserve escapes in the prefix, including escaped slashes that are part of a segment.
	path := strings.TrimRight(u.EscapedPath(), "/")
	if slash := strings.LastIndexByte(path, '/'); slash >= 0 {
		if last, _ := url.PathUnescape(path[slash+1:]); last == "mcp" {
			path = path[:slash]
		}
	}
	out := u.Scheme + "://" + u.Host + path + "/mcp"
	// u.Host is decoded as well, and an IPv6 zone may decode to a quote (url.Parse takes "[fe80::1%25%22]")
	if strings.ContainsFunc(out, func(r rune) bool { return r <= ' ' || r == 0x7f || r == '"' || r == '\\' }) {
		return "", bad
	}
	return out, nil
}

// loopbackHost: the name or address is this machine, without asking DNS (localhost and *.localhost are loopback by
// RFC 6761 section 6.3).
func loopbackHost(h string) bool {
	h = strings.ToLower(strings.TrimSuffix(h, "."))
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

var tokenText = regexp.MustCompile(`^[\x21-\x7e]+$`)

// initToken reads the token from --token-file or GRAFTDECK_TOKEN; no error repeats it.
func initToken(e initEnv, file string) (string, error) {
	var t string
	if file != "" {
		b, err := os.ReadFile(file)
		if err != nil {
			// without the path: a token typed in its place must not reach the output or the log
			var pe *fs.PathError
			if errors.As(err, &pe) {
				err = pe.Err
			}
			return "", fmt.Errorf("--token-file could not be read: %v", err)
		}
		t = strings.TrimSpace(string(b))
	} else {
		t = strings.TrimSpace(e.getenv("GRAFTDECK_TOKEN"))
	}
	if t == "" {
		return "", errors.New("no token: pass --token-file FILE or set GRAFTDECK_TOKEN (make one on the panel under Agents › Connect an agent)")
	}
	if len(t) < 8 || len(t) > 4096 || !tokenText.MatchString(t) {
		return "", errors.New("the token is not one Graftdeck makes (8 to 4096 printable characters, no spaces)")
	}
	return t, nil
}

func marshalPlain(v any) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v) // the values are strings and maps of strings
	return bytes.TrimRight(b.Bytes(), "\n")
}

// jsonObject is a JSON object with its members in file order and their values untouched, so a merge changes only
// the graftdeck entry.
type jsonObject []jsonMember

type jsonMember struct {
	key string
	val json.RawMessage
}

func parseJSONObject(b []byte) (jsonObject, error) {
	b = bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))
	if t := bytes.TrimSpace(b); len(t) == 0 || string(t) == "null" {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	if t, err := dec.Token(); err != nil {
		return nil, err
	} else if t != json.Delim('{') {
		return nil, errors.New("not a JSON object")
	}
	var o jsonObject
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, err
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		o = append(o, jsonMember{t.(string), v})
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("more text after the JSON object")
	}
	return o, nil
}

func (o jsonObject) get(k string) (json.RawMessage, bool) {
	for _, m := range o {
		if m.key == k {
			return m.val, true
		}
	}
	return nil, false
}

func (o jsonObject) set(k string, v json.RawMessage) jsonObject {
	for i, m := range o {
		if m.key == k {
			o[i].val = v
			return o
		}
	}
	return append(o, jsonMember{k, v})
}

func (o jsonObject) encode() json.RawMessage {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, m := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(marshalPlain(m.key))
		b.WriteByte(':')
		b.Write(m.val)
	}
	b.WriteByte('}')
	return b.Bytes()
}

func sameJSON(a, b []byte) bool {
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && reflect.DeepEqual(x, y)
}

// initJSONClient merges the graftdeck entry into a JSON settings file. A file that is not plain JSON (comments,
// trailing commas) is left alone: rewriting it would drop what the person wrote.
func initJSONClient(e initEnv, c initClient, mcpURL, token string, dry, force bool) (string, error) {
	path := c.file(e)
	old, err := os.ReadFile(path)
	exists := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	top, err := parseJSONObject(old)
	if err != nil {
		return "", fmt.Errorf("%s is not plain JSON (%v); nothing changed: add the graftdeck entry by hand", path, err)
	}
	raw, _ := top.get(c.key)
	servers, err := parseJSONObject(raw)
	if err != nil {
		return "", fmt.Errorf("%s: %s is not a JSON object; nothing changed", path, c.key)
	}
	want := marshalPlain(c.entry(mcpURL, token))
	private := "" // what privateSettings did (or, dry, would do)
	if cur, ok := servers.get("graftdeck"); ok {
		// the entry already there holds a token too: its file is made private whether or not init replaces it
		if private, err = privateSettings(e, path, dry); err != nil {
			return "", err
		}
		if sameJSON(cur, want) {
			if private == "" {
				return path + ": graftdeck is already set; nothing changed", nil
			}
			return path + ": graftdeck is already set" + private, nil
		}
		if !force {
			return "", fmt.Errorf("%s already has a different graftdeck entry; nothing changed (--force replaces it after a backup)%s", path, private)
		}
	} else if dry && exists {
		if private, err = privateSettings(e, path, true); err != nil {
			return "", err
		}
	}
	if dry {
		note := ""
		if exists {
			note = " (after a backup)" + private
		}
		return fmt.Sprintf("would set %s.graftdeck in %s%s:\n  %s", c.key, path, note, marshalPlain(c.entry(mcpURL, "<token>"))), nil
	}
	servers = servers.set("graftdeck", want)
	top = top.set(c.key, servers.encode())
	var out bytes.Buffer
	if err := json.Indent(&out, top.encode(), "", "  "); err != nil {
		return "", err
	}
	out.WriteByte('\n')
	saved, err := replaceFile(e, path, old, exists, out.Bytes(), 0o600, true)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("set graftdeck in %s%s%s; %s", path, saved, private, c.after), nil
}

// codexBlock is the panel's Codex settings (agents.js), the token left in GRAFTDECK_TOKEN.
func codexBlock(mcpURL string) string {
	return "[mcp_servers.graftdeck]\nurl = " + tomlString(mcpURL) + "\nbearer_token_env_var = \"GRAFTDECK_TOKEN\"\n" +
		"# builds and test runs can take longer than Codex's 300 s default\ntool_timeout_sec = 3600\n"
}

// tomlString is s as a TOML basic string: TOML v1.0.0 ("Basic strings") lets any character stand as it is except the
// quotation mark, the backslash and the control characters, which are escaped.
func tomlString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\u%04X`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

var tomlHeader = regexp.MustCompile(`^\s*\[\[?([^\[\]]*)\]\]?\s*(#.*)?$`)

// tomlName is a dotted TOML name with its quotes and spaces taken out.
func tomlName(s string) string {
	parts := strings.Split(s, ".")
	for i, p := range parts {
		parts[i] = strings.Trim(strings.TrimSpace(p), `"'`)
	}
	return strings.Join(parts, ".")
}

// tomlScalar is a simple TOML value: a string's text or a bare value without its comment.
func tomlScalar(v string) string {
	v = strings.TrimSpace(v)
	if len(v) > 0 && (v[0] == '"' || v[0] == '\'') {
		if end := strings.IndexByte(v[1:], v[0]); end >= 0 {
			return v[1 : end+1]
		}
		return v
	}
	if i := strings.IndexByte(v, '#'); i >= 0 {
		v = v[:i]
	}
	return strings.TrimSpace(v)
}

// codexTable finds [mcp_servers.graftdeck] (with its subtables) in config.toml's lines: its first line and the line
// after it. other: graftdeck is named some other way (a dotted key, an inline table, a second table), which init does
// not edit, because Codex refuses a config.toml that defines a server twice.
func codexTable(lines []string) (start, end int, other bool) {
	start, end = -1, -1
	const name = "mcp_servers.graftdeck"
	table, ours := "", false
	for i, l := range lines {
		if m := tomlHeader.FindStringSubmatch(strings.TrimRight(l, "\r\n")); m != nil {
			table = tomlName(m[1])
			ours = table == name || strings.HasPrefix(table, name+".")
			switch {
			case table == name && start < 0:
				start = i
			case table == name || ours && (start < 0 || end >= 0):
				other = true
			case !ours && start >= 0 && end < 0:
				end = i
			}
			continue
		}
		t := strings.TrimSpace(l)
		k, v, ok := strings.Cut(t, "=")
		if !ok || t == "" || t[0] == '#' || ours {
			continue
		}
		full := tomlName(k)
		if table != "" {
			full = table + "." + full
		}
		if full == name || strings.HasPrefix(full, name+".") || full == "mcp_servers" && strings.Contains(v, "graftdeck") {
			other = true
		}
	}
	if start >= 0 && end < 0 {
		end = len(lines)
	}
	for end > start+1 && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	return start, end, other
}

// codexSame: the table holds exactly the panel's three settings. initMCPURL's address keeps its escapes, so it has no
// character tomlString escapes and the text between the quotes is the address itself.
func codexSame(lines []string, mcpURL string) bool {
	got := map[string]string{}
	for _, l := range lines[1:] {
		t := strings.TrimSpace(l)
		if t == "" || t[0] == '#' {
			continue
		}
		k, v, ok := strings.Cut(t, "=")
		if !ok {
			return false // a subtable or a value over several lines
		}
		got[tomlName(k)] = tomlScalar(v)
	}
	return reflect.DeepEqual(got, map[string]string{"url": mcpURL, "bearer_token_env_var": "GRAFTDECK_TOKEN", "tool_timeout_sec": "3600"})
}

func initCodex(e initEnv, c initClient, mcpURL, tokenFile string, dry, force bool) (string, error) {
	path := c.file(e)
	old, err := os.ReadFile(path)
	exists := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	block := codexBlock(mcpURL)
	after := c.after
	if tokenFile != "" {
		after += ` (export GRAFTDECK_TOKEN="$(cat "` + tokenFile + `")")`
	}
	lines := strings.SplitAfter(string(old), "\n")
	start, end, other := codexTable(lines)
	if other {
		return "", fmt.Errorf("%s names graftdeck in a form init does not edit; nothing changed: make it this block by hand:\n%s", path, block)
	}
	var text string
	if start >= 0 {
		if codexSame(lines[start:end], mcpURL) {
			return path + ": graftdeck is already set; nothing changed; " + after, nil
		}
		if !force {
			return "", fmt.Errorf("%s already has a different [mcp_servers.graftdeck]; nothing changed (--force replaces it after a backup)", path)
		}
		text = strings.Join(lines[:start], "") + block + strings.Join(lines[end:], "")
	} else {
		text = string(old)
		if text != "" && !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		if text != "" {
			text += "\n"
		}
		text += block
	}
	if dry {
		note := ""
		if exists {
			note = " (after a backup)"
		}
		return fmt.Sprintf("would write [mcp_servers.graftdeck] in %s%s:\n  %s", path, note, strings.ReplaceAll(strings.TrimSpace(block), "\n", "\n  ")), nil
	}
	saved, err := replaceFile(e, path, old, exists, []byte(text), 0o600, false)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("set [mcp_servers.graftdeck] in %s%s; %s", path, saved, after), nil
}

func initSkill(e initEnv, dir string, dry, force bool) (string, error) {
	path := filepath.Join(dir, "graftdeck", "SKILL.md")
	old, err := os.ReadFile(path)
	exists := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if exists {
		if bytes.Equal(old, skills.Graftdeck) {
			return path + " is already this version; nothing changed", nil
		}
		if !force {
			return "", fmt.Errorf("%s is a different version; nothing changed (--force replaces it after a backup)", path)
		}
	}
	if dry {
		return "would install " + path, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	saved, err := replaceFile(e, path, old, exists, skills.Graftdeck, 0o644, false)
	if err != nil {
		return "", err
	}
	return "installed " + path + saved + "; it loads in the agent's next session", nil
}

// replaceFile writes data over path through a temporary file and a rename, so a reader never sees half a file. An
// existing file is first copied to <path>.bak-<time> (mode 0600: it may hold a token) and keeps its mode, unless the
// data holds a token (private): that file gets mode, and the note says when it was open to others before. A symbolic
// link (a dotfiles folder) keeps pointing at the file it names, which the note names when the token goes there. It
// returns the note for the message.
func replaceFile(e initEnv, path string, old []byte, exists bool, data []byte, mode fs.FileMode, private bool) (string, error) {
	note := ""
	if exists {
		link := path
		if real, err := filepath.EvalSymlinks(path); err == nil {
			path = real
		}
		if st, err := os.Stat(path); err == nil {
			if !private {
				mode = st.Mode().Perm()
			} else if was := st.Mode().Perm(); was&0o077 != 0 && e.goos != "windows" {
				note = fmt.Sprintf("; it holds the token, so it is now private (mode %04o, was %04o)", mode, was)
			}
		}
		if lst, err := os.Lstat(link); err == nil && lst.Mode()&fs.ModeSymlink != 0 && private {
			note += "; the token is in " + path + ", the file " + link + " links to"
		}
		b, err := backupFile(e, path, old)
		if err != nil {
			return "", fmt.Errorf("backup of %s: %w; nothing changed", path, err)
		}
		note = " (backup: " + b + ")" + note
	} else if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return "", err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(mode)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return "", err
	}
	return note, nil
}

// privateSettings makes a settings file that holds a token (the file a link names) readable and writable by its owner
// only, and says so when it was not (dry: what init would do). On Windows a file's access is its ACL, which Go's mode
// bits do not show, so it is left as it is there.
func privateSettings(e initEnv, path string, dry bool) (string, error) {
	if e.goos == "windows" {
		return "", nil
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(real)
	if err != nil {
		return "", err
	}
	was := st.Mode().Perm()
	if was&0o077 == 0 {
		return "", nil
	}
	if dry {
		return fmt.Sprintf("; %s holds the token: init would make it private (mode 0600, now %04o)", real, was), nil
	}
	if err := os.Chmod(real, 0o600); err != nil {
		return "", fmt.Errorf("%s holds the token and is open to others (mode %04o), but could not be made private: %w", real, was, err)
	}
	return fmt.Sprintf("; %s holds the token, so it is now private (mode 0600, was %04o)", real, was), nil
}

func backupFile(e initEnv, path string, data []byte) (string, error) {
	base := path + ".bak-" + e.now().Format("20060102-150405")
	for i := 1; ; i++ {
		name := base
		if i > 1 {
			name = fmt.Sprintf("%s-%d", base, i)
		}
		f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) && i < 100 {
			continue
		}
		if err != nil {
			return "", err
		}
		_, err = f.Write(data)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = os.Remove(name)
			return "", err
		}
		return name, nil
	}
}
