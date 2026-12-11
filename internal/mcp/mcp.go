// Package mcp is Graftdeck's MCP server for AI agents: everything the control panel does, as tools. An agent opens a
// session, builds and runs its project, reads the screen and acts on it (the backend's own device tools, bound to the
// agent's session), reads logs and the timeline, and closes the session. Operators' agents can also manage the
// installation: backends, simulators, Xcode versions, Graftdeck's log and its configuration.
//
// Transports: stdio (`graftdeck mcp`, newline-delimited JSON-RPC) and Streamable HTTP at the panel's /mcp (one JSON
// answer per POST, bearer token = the panel token). Every call is logged with the caller's name.
package mcp

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"graftdeck/internal/logx"
)

// ProtocolVersion is the MCP revision this server speaks (it answers the client's when it is one it knows).
const ProtocolVersion = "2025-06-18"

var knownVersions = map[string]bool{"2025-06-18": true, "2025-03-26": true, "2024-11-05": true}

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

// Text and JSON build text content.
func Text(s string) Content { return Content{Type: "text", Text: s} }
func JSON(v any) Content {
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return Text(fmt.Sprint(v))
	}
	return Text(string(b))
}

// Caller is who calls: the MCP client's name (from initialize), the transport, and, for an agent token, its label
// and scope. Scopes, widest first: owner (the panel token), admin, team, agent (only its own sessions).
type Caller struct {
	Client    string
	Transport string
	Label     string // the agent token's label ("" for the owner): the name sessions and timelines record
	Scope     string
}

// Name is how the caller appears as an actor: the token's label, else the client's name.
func (c Caller) Name() string {
	if c.Label != "" {
		return c.Label
	}
	return c.Client
}

var scopeRank = map[string]int{"agent": 0, "team": 1, "admin": 2, "owner": 3}

// May is true when the caller's scope reaches the tool's.
func (c Caller) May(t Tool) bool {
	r := scopeRank[c.Scope]
	if t.Admin {
		return r >= scopeRank["admin"]
	}
	if t.Team {
		return r >= scopeRank["team"]
	}
	return true
}

// AllSessions is true when the caller may act on sessions it did not open.
func (c Caller) AllSessions() bool { return scopeRank[c.Scope] >= scopeRank["team"] }

// Server dispatches JSON-RPC requests to tools. Tools can be added and refreshed while it runs (device tools come
// from the backends and are listed lazily).
type Server struct {
	Name         string
	Version      string
	Instructions string
	AllowAdmin   bool
	// Dynamic returns tools discovered at list time (device tools); they are merged with the static ones.
	Dynamic func(ctx context.Context) []Tool

	mu    sync.Mutex
	tools map[string]Tool
	log   *slog.Logger
}

func New(name, version, instructions string) *Server {
	return &Server{Name: name, Version: version, Instructions: instructions, tools: map[string]Tool{}, log: logx.For("mcp")}
}

func (s *Server) Add(t Tool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tools[t.Name] = t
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
		out = append(out, s.Dynamic(ctx)...)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (s *Server) find(ctx context.Context, c Caller, name string) (Tool, bool) {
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
			c.Client = p.ClientInfo.Name
		}
		if c.Scope == "" {
			c.Scope = "agent"
		}
		v := ProtocolVersion
		if knownVersions[p.ProtocolVersion] {
			v = p.ProtocolVersion
		}
		s.log.Info("agent connected", "event", "mcp.initialize", "client", c.Client, "client_version", p.ClientInfo.Version, "transport", c.Transport,
			"agent", c.Label, "scope", c.Scope)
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
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			resp.Error = &rpcError{-32602, "invalid params: " + err.Error()}
			break
		}
		resp.Result = s.call(ctx, *c, p.Name, p.Arguments)
	default:
		resp.Error = &rpcError{-32601, "method not found: " + req.Method}
	}
	return resp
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
		s.log.Warn("tool failed", "event", "mcp.call", "tool", name, "client", c.Client, "agent", c.Label, "scope", c.Scope, "transport", c.Transport, logx.Since(start), "err", err.Error())
		return
	}
	s.log.Info("tool", "event", "mcp.call", "tool", name, "client", c.Client, "agent", c.Label, "scope", c.Scope, "transport", c.Transport, logx.Since(start))
}

// ServeStdio reads one JSON-RPC message per line and writes one answer per line, until r ends. Calls run one at a
// time in order (an agent's client waits for each answer anyway).
func (s *Server) ServeStdio(ctx context.Context, r io.Reader, w io.Writer, scope string) error {
	c := &Caller{Client: "stdio", Transport: "stdio", Scope: scope}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 32<<20)
	enc := json.NewEncoder(w)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if resp := s.Handle(ctx, c, []byte(line)); resp != nil {
			if err := enc.Encode(resp); err != nil {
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
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
		case http.MethodDelete:
			mu.Lock()
			delete(clients, r.Header.Get("Mcp-Session-Id"))
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		default:
			w.Header().Set("Allow", "POST, DELETE")
			http.Error(w, "POST JSON-RPC messages here (MCP Streamable HTTP)", http.StatusMethodNotAllowed)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 32<<20))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		id := who(r)
		sid := r.Header.Get("Mcp-Session-Id")
		mu.Lock()
		c := clients[sid]
		if c == nil || c.Label != id.Label || c.Scope != id.Scope { // a session id never carries another token's rights
			sid = newSessionID()
			c = &Caller{Client: "http", Transport: "http", Label: id.Label, Scope: id.Scope}
			clients[sid] = c
		}
		mu.Unlock()
		w.Header().Set("Mcp-Session-Id", sid)
		resp := s.Handle(r.Context(), c, body)
		if resp == nil {
			w.WriteHeader(http.StatusAccepted)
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
