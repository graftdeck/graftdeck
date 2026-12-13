// Package mcp is Graftdeck's MCP server for AI agents: everything the control panel does, as tools. An agent opens a
// session, builds and runs its project, reads the screen and acts on it (the backend's own device tools, bound to the
// agent's session), reads logs and the timeline, and closes the session. Operators' agents can also manage the
// installation: backends, simulators, Xcode versions, Graftdeck's log and its configuration.
//
// Transports: stdio (`graftdeck mcp`, newline-delimited JSON-RPC) and Streamable HTTP at the panel's /mcp (one JSON
// answer per POST; a token or the panel's sign-in). Every call is logged with the caller's name.
package mcp

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/logx"
)

// ProtocolVersion is the MCP revision this server speaks (it answers the client's when it is one it knows).
const ProtocolVersion = "2025-06-18"

var knownVersions = map[string]bool{"2025-06-18": true, "2025-03-26": true, "2024-11-05": true}

// MaxHTTPSessions bounds the agent sessions kept for the HTTP endpoint: each request without a known Mcp-Session-Id
// starts one, so an unbounded table grows with every such request. The least recently used one goes first.
var MaxHTTPSessions = 1000

// Tool is one tool: its MCP definition and the function that runs it. The function gets the caller (for the
// timeline) and returns MCP content items.
type Tool struct {
	Name        string
	Description string
	Schema      map[string]any // JSON schema of the arguments (an object)
	ReadOnly    bool
	Destructive bool
	Admin       bool // changes the installation (config, restart, devices outside sessions): admin scope only
	Team        bool // sees across sessions (Graftdeck's log): team scope or higher
	Run         func(ctx context.Context, c Caller, args map[string]any) ([]Content, error)
	// Raw, when set, returns a complete MCP result (device tools pass the backend's answer through as it is).
	Raw func(ctx context.Context, c Caller, args map[string]any) (json.RawMessage, error)
}

// Content is one item of a tool result.
type Content struct {
	Type     string `json:"type"` // text | image
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

// Text and JSON build text content. JSON keeps <, > and & as they are: answers carry shell commands (upload_start's
// example) and log lines, not HTML.
func Text(s string) Content { return Content{Type: "text", Text: s} }
func JSON(v any) Content {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", " ")
	if err := enc.Encode(v); err != nil {
		return Text(fmt.Sprint(v))
	}
	return Text(strings.TrimSuffix(b.String(), "\n"))
}

// Caller is who calls: the MCP client's name (from initialize), the transport, and the principal the request was let
// in as (a user, a token, or this machine) with its organization and role.
type Caller struct {
	PanelURL, DeviceURL string // validated addresses of this request (empty on stdio)
	Client              string
	Transport           string
	P                   identity.Principal
	// DefaultOrg owns sessions from before organizations existed.
	DefaultOrg string
	legacyOrg  func() string
}

// Name is how the caller appears as an actor: the token's or user's name, else (this machine) the client's name.
func (c Caller) Name() string {
	if c.P.Kind == "local" || c.P.Kind == "" {
		return c.Client
	}
	return c.P.Name()
}

// key binds an MCP session id to the rights it was opened with.
func (c Caller) key() string {
	return fmt.Sprint(c.P.Kind, "|", c.P.Subject(), "|", c.P.Org, "|", c.P.Role, "|", c.P.InstanceAdmin)
}

// May is true when the caller's role reaches the tool's: installation tools need an instance admin, Team tools an
// organization admin, changing tools a developer, read-only tools a viewer.
func (c Caller) May(t Tool) bool {
	switch {
	case t.Admin:
		return c.P.Can(identity.PermInstance)
	case t.Team:
		return c.P.Can(identity.PermManage)
	case !t.ReadOnly:
		return c.P.Can(identity.PermUse)
	}
	return c.P.Can(identity.PermView)
}

// sessionOrg is the organization a session belongs to (old sessions: the first organization).
func (c Caller) sessionOrg(org string) string {
	if org == "" {
		if c.legacyOrg != nil {
			return c.legacyOrg()
		}
		return c.DefaultOrg
	}
	return org
}

// Sees is true when the caller may see a session; Drives when it may act on it.
func (c Caller) Sees(org, owner string) bool   { return c.P.CanSession(c.sessionOrg(org), owner, false) }
func (c Caller) Drives(org, owner string) bool { return c.P.CanSession(c.sessionOrg(org), owner, true) }

// Server dispatches JSON-RPC requests to tools. Tools can be added and refreshed while it runs (device tools come
// from the backends and are listed lazily).
type Server struct {
	Name            string
	Version         string
	Instructions    string
	AllowAdmin      bool
	ClientInfoBytes int
	BuildTailBytes  int
	WatchTools      []string
	// ProgressEvery is how often a long tool call sends progress to a client that asked for it (0: 15 s).
	ProgressEvery time.Duration
	// Dynamic returns tools discovered at list time (device tools); they are merged with the static ones.
	Dynamic func(ctx context.Context) []Tool

	mu    sync.Mutex
	tools map[string]Tool
	log   *slog.Logger
}

func New(name, version, instructions string) *Server {
	cfg := config.Default()
	return &Server{ClientInfoBytes: cfg.Agents.ClientInfoBytes, BuildTailBytes: cfg.Session.BuildTailBytes, WatchTools: cfg.Backend.X86Sim.WatchTools, Name: name, Version: version, Instructions: instructions, tools: map[string]Tool{}, log: logx.For("mcp")}
}

func (s *Server) Add(t Tool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tools[t.Name] = t
}

// ToolInfo is a tool as a page lists it.
type ToolInfo struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	ReadOnly    bool   `json:"read_only"`
	Device      bool   `json:"device"`
}

// Tools lists the tools a caller may use (what tools/list answers it).
func (s *Server) Tools(ctx context.Context, c Caller) []ToolInfo {
	out := []ToolInfo{}
	for _, t := range s.all(ctx, c) {
		out = append(out, ToolInfo{Name: t.Name, Description: t.Description, ReadOnly: t.ReadOnly, Device: strings.HasPrefix(t.Description, "[device]")})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (s *Server) all(ctx context.Context, c Caller) []Tool {
	s.mu.Lock()
	out := make([]Tool, 0, len(s.tools))
	for _, t := range s.tools {
		if t.Admin && !s.AllowAdmin || !c.May(t) {
			continue
		}
		out = append(out, t)
	}
	s.mu.Unlock()
	if s.Dynamic != nil {
		for _, t := range s.Dynamic(ctx) {
			if c.May(t) {
				out = append(out, t)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (s *Server) find(ctx context.Context, c Caller, name string) (Tool, bool) {
	// A static tool can answer without discovering tools on every engine.
	s.mu.Lock()
	t, ok := s.tools[name]
	s.mu.Unlock()
	if ok {
		return t, (!t.Admin || s.AllowAdmin) && c.May(t)
	}
	for _, t := range s.all(ctx, c) {
		if t.Name == name {
			return t, true
		}
	}
	return Tool{}, false
}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// Handle answers one message; a notification (no id) gets nil.
func (s *Server) Handle(ctx context.Context, c *Caller, raw []byte) *response {
	var req request
	if err := json.Unmarshal(raw, &req); err != nil {
		return &response{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{-32700, "parse error: " + err.Error()}}
	}
	if len(req.ID) == 0 {
		return nil // notifications (initialized, cancelled) need no answer
	}
	resp := &response{JSONRPC: "2.0", ID: req.ID}
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
			ClientInfo      struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"clientInfo"`
		}
		_ = json.Unmarshal(req.Params, &p)
		if p.ClientInfo.Name != "" {
			c.Client = s.clientInfo(p.ClientInfo.Name)
		}
		v := ProtocolVersion
		if knownVersions[p.ProtocolVersion] {
			v = p.ProtocolVersion
		}
		s.log.Info("agent connected", "event", "mcp.initialize", "client", c.Client, "client_version", s.clientInfo(p.ClientInfo.Version), "transport", c.Transport,
			"agent", c.Name(), "role", string(c.P.Role), "org", c.P.Org)
		resp.Result = map[string]any{"protocolVersion": v, "capabilities": map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo": map[string]any{"name": s.Name, "version": s.Version}, "instructions": s.Instructions}
	case "ping":
		resp.Result = map[string]any{}
	case "tools/list":
		var list []map[string]any
		for _, t := range s.all(ctx, *c) {
			list = append(list, map[string]any{"name": t.Name, "description": t.Description, "inputSchema": t.Schema,
				"annotations": map[string]any{"readOnlyHint": t.ReadOnly, "destructiveHint": t.Destructive}})
		}
		resp.Result = map[string]any{"tools": list}
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
			Meta      struct {
				ProgressToken json.RawMessage `json:"progressToken"`
			} `json:"_meta"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			resp.Error = &rpcError{-32602, "invalid params: " + err.Error()}
			break
		}
		stop := s.startProgress(ctx, p.Meta.ProgressToken, p.Name)
		resp.Result = s.call(ctx, *c, p.Name, p.Arguments)
		stop()
	default:
		resp.Error = &rpcError{-32601, "method not found: " + req.Method}
	}
	return resp
}

func (s *Server) clientInfo(value string) string {
	if len(value) > s.ClientInfoBytes {
		return strings.Clone(strings.ToValidUTF8(value[:s.ClientInfoBytes], ""))
	}
	return value
}

// call runs a tool; a tool error becomes an MCP error result (isError) the agent can read and act on.
func (s *Server) call(ctx context.Context, c Caller, name string, args map[string]any) any {
	if args == nil {
		args = map[string]any{}
	}
	t, ok := s.find(ctx, c, name)
	if !ok {
		return map[string]any{"isError": true, "content": []Content{Text("unknown tool " + name + " (tools/list shows them)")}}
	}
	start := time.Now()
	if t.Raw != nil {
		r, err := t.Raw(ctx, c, args)
		s.logCall(c, name, start, err)
		if err != nil {
			return map[string]any{"isError": true, "content": []Content{Text(err.Error())}}
		}
		return r
	}
	content, err := t.Run(ctx, c, args)
	s.logCall(c, name, start, err)
	if err != nil {
		return map[string]any{"isError": true, "content": []Content{Text(err.Error())}}
	}
	if content == nil {
		content = []Content{Text("ok")}
	}
	return map[string]any{"content": content}
}

func (s *Server) logCall(c Caller, name string, start time.Time, err error) {
	if err != nil {
		s.log.Warn("tool failed", "event", "mcp.call", "tool", name, "client", c.Client, "agent", c.Name(), "org", c.P.Org, "transport", c.Transport, logx.Since(start), "err", err.Error())
		return
	}
	s.log.Info("tool", "event", "mcp.call", "tool", name, "client", c.Client, "agent", c.Name(), "org", c.P.Org, "transport", c.Transport, logx.Since(start))
}

// ServeStdio reads one JSON-RPC message per line and writes one answer per line, until r ends. Calls run one at a
// time in order (an agent's client waits for each answer anyway).
func (s *Server) ServeStdio(ctx context.Context, r io.Reader, w io.Writer, p identity.Principal, defaultOrg string, legacy ...func() string) error {
	c := &Caller{Client: "stdio", Transport: "stdio", P: p, DefaultOrg: defaultOrg}
	if len(legacy) > 0 {
		c.legacyOrg = legacy[0]
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 32<<20)
	enc := json.NewEncoder(w)
	var mu sync.Mutex // progress notifications and answers share the output
	ctx = withProgressSink(ctx, func(msg []byte) error {
		mu.Lock()
		defer mu.Unlock()
		return enc.Encode(json.RawMessage(msg))
	})
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if resp := s.Handle(ctx, c, []byte(line)); resp != nil {
			mu.Lock()
			err := enc.Encode(resp)
			mu.Unlock()
			if err != nil {
				return err
			}
		}
	}
	return sc.Err()
}

// HTTP serves Streamable HTTP: POST a JSON-RPC message, get its answer as JSON (202 for a notification). The client's
// name is kept per Mcp-Session-Id so the log and the timeline name the agent. Authentication is the caller's: who
// says which token the request carried (its label and scope); a session id is bound to that identity.
func (s *Server) HTTP(who func(*http.Request) Caller) http.Handler {
	var mu sync.Mutex
	clients := map[string]*Caller{}
	used := map[string]time.Time{} // when each session was last used, so a full table drops the oldest
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
		case http.MethodDelete:
			id, sid := who(r), r.Header.Get("Mcp-Session-Id")
			mu.Lock()
			if c := clients[sid]; c != nil && c.key() == id.key() {
				delete(clients, sid)
				delete(used, sid)
			}
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		default:
			w.Header().Set("Allow", "POST, DELETE")
			http.Error(w, "POST JSON-RPC messages here (MCP Streamable HTTP)", http.StatusMethodNotAllowed)
			return
		}
		// The whole body is read before the call runs: a larger one is refused rather than cut, so no unread rest is
		// left for the server to drain while it writes the answer or its progress.
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 32<<20))
		if err != nil {
			status := http.StatusBadRequest
			if errors.As(err, new(*http.MaxBytesError)) {
				status = http.StatusRequestEntityTooLarge
			}
			http.Error(w, err.Error(), status)
			return
		}
		id := who(r)
		sid := r.Header.Get("Mcp-Session-Id")
		mu.Lock()
		c := clients[sid]
		if c == nil || c.key() != id.key() { // a session id never carries another principal's rights
			sid = newSessionID()
			c = &Caller{Client: "http", Transport: "http", P: id.P, DefaultOrg: id.DefaultOrg}
			if len(clients) >= MaxHTTPSessions { // every POST without a known id makes one: keep the table bounded
				oldest, at := "", time.Now()
				for k, t := range used {
					if t.Before(at) {
						oldest, at = k, t
					}
				}
				delete(clients, oldest)
				delete(used, oldest)
			}
			clients[sid] = c
		}
		used[sid] = time.Now()
		caller := *c
		caller.P, caller.DefaultOrg = id.P, id.DefaultOrg
		caller.PanelURL, caller.DeviceURL = id.PanelURL, id.DeviceURL
		oldName := caller.Client
		mu.Unlock()
		w.Header().Set("Mcp-Session-Id", sid)
		// A client that accepts an event stream gets progress while a long call runs: the answer switches to
		// text/event-stream at the first notification; a call that ends before it answers as plain JSON.
		var (
			wmu       sync.Mutex
			streaming bool
		)
		ctx := r.Context()
		flusher, canFlush := w.(http.Flusher)
		rc := http.NewResponseController(w)
		if canFlush && strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
			ctx = withProgressSink(ctx, func(msg []byte) error {
				wmu.Lock()
				defer wmu.Unlock()
				if !streaming {
					w.Header().Set("Content-Type", "text/event-stream")
					w.Header().Set("Cache-Control", "no-cache")
					w.WriteHeader(http.StatusOK)
					streaming = true
				}
				// A client that stops reading must not block this write for good; the deadline is the connection's, so
				// it is cleared again for the rest of the answer.
				if err := rc.SetWriteDeadline(time.Now().Add(progressWriteLimit)); err != nil && !errors.Is(err, http.ErrNotSupported) {
					return err
				}
				_, err := fmt.Fprintf(w, "event: message\ndata: %s\n\n", msg)
				if err == nil {
					err = rc.Flush()
				}
				if clearErr := rc.SetWriteDeadline(time.Time{}); err == nil && !errors.Is(clearErr, http.ErrNotSupported) {
					err = clearErr
				}
				return err
			})
		}
		resp := s.Handle(ctx, &caller, body)
		if caller.Client != oldName {
			mu.Lock()
			c.Client = caller.Client
			mu.Unlock()
		}
		if resp == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		wmu.Lock()
		defer wmu.Unlock()
		if streaming {
			// a client that read the progress and then stopped reading does not hold the answer's write for good
			_ = rc.SetWriteDeadline(time.Now().Add(answerWriteLimit))
			msg, _ := json.Marshal(resp)
			_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", msg)
			flusher.Flush()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	})
}

func newSessionID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Arg helpers: tools read their arguments with these (missing → zero value; wrong type → error).
func Str(args map[string]any, k string) string {
	if v, ok := args[k].(string); ok {
		return v
	}
	return ""
}

func Int(args map[string]any, k string, def int) int {
	switch v := args[k].(type) {
	case float64:
		return int(v)
	case int:
		return v
	}
	return def
}

func Bool(args map[string]any, k string) bool {
	v, _ := args[k].(bool)
	return v
}

// Need returns the string argument k or an error naming it.
func Need(args map[string]any, k string) (string, error) {
	v := Str(args, k)
	if v == "" {
		return "", fmt.Errorf("argument %q is required", k)
	}
	return v, nil
}

// Object builds a JSON schema object from properties ("name": {"type": ..., "description": ...}) and required names.
func Object(props map[string]any, required ...string) map[string]any {
	o := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		o["required"] = required
	}
	return o
}

// P is one schema property.
func P(typ, desc string) map[string]any { return map[string]any{"type": typ, "description": desc} }
