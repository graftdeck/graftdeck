package mcp

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// MCP 2026-07-28 has no initialize handshake and no sessions: every request carries its protocol version and the
// client's capabilities in params._meta, and every result says what it is (resultType). Graftdeck serves both eras on
// the same endpoint and stdio process, choosing per message the way the spec describes a dual-era server: "A request
// carrying modern per-request _meta is served statelessly according to this revision. An initialize request selects
// legacy semantics" (modelcontextprotocol/modelcontextprotocol docs/specification/2026-07-28/basic/versioning.mdx).
// A message without that _meta takes the initialize-era path (Handle's switch) exactly as before.

// ModernProtocolVersion is the stateless MCP revision Graftdeck serves to a request that names it in its _meta.
const ModernProtocolVersion = "2026-07-28"

// modernVersions are the revisions server/discover advertises and an unsupported version's error lists: only
// stateless ones, since initialize never offers a modern revision and discover never a legacy one
// (typescript-sdk packages/core-internal/src/shared/protocolEras.ts).
var modernVersions = []string{ModernProtocolVersion}

// The per-request and per-result _meta keys (2026-07-28 basic/index.mdx "_meta").
const (
	metaProtocolVersion    = "io.modelcontextprotocol/protocolVersion"
	metaClientInfo         = "io.modelcontextprotocol/clientInfo"
	metaClientCapabilities = "io.modelcontextprotocol/clientCapabilities"
	metaServerInfo         = "io.modelcontextprotocol/serverInfo"
)

// Error codes of schema/2026-07-28/schema.ts (HEADER_MISMATCH, MISSING_REQUIRED_CLIENT_CAPABILITY,
// UNSUPPORTED_PROTOCOL_VERSION) and JSON-RPC's.
const (
	codeInvalidRequest     = -32600
	codeMethodNotFound     = -32601
	codeInvalidParams      = -32602
	codeInternal           = -32603
	codeHeaderMismatch     = -32020
	codeMissingCapability  = -32021
	codeUnsupportedVersion = -32022
)

// server/discover and tools/list results say how long a client may cache them (CacheableResult in the schema).
const (
	// discoverTTL: the answer is the same for every caller until Graftdeck is upgraded.
	discoverTTL = time.Hour
	// toolsTTL: device tools come from the backends, which can change while Graftdeck runs; an initialize-era client
	// never refreshed its list at all (listChanged false), so minutes are fresh enough.
	toolsTTL = 5 * time.Minute
)

// isModern: revisions are ISO dates, so they order as strings (typescript-sdk protocolEras.ts does the same).
func isModern(version string) bool { return version >= ModernProtocolVersion }

// mcpHeaders are the Streamable HTTP headers that mirror a request's body (nil on stdio, which has no header layer).
type mcpHeaders struct {
	version, method, name          string
	hasVersion, hasMethod, hasName bool
	repeated                       string // a mirrored header sent more than once: which body value it stands for is unclear
}

func headersOf(r *http.Request) *mcpHeaders {
	h := &mcpHeaders{}
	read := func(k string) (string, bool) {
		v := r.Header.Values(k)
		if len(v) > 1 {
			h.repeated = k
		}
		if len(v) == 0 {
			return "", false
		}
		return strings.Trim(v[0], " \t"), true
	}
	h.version, h.hasVersion = read("Mcp-Protocol-Version")
	h.method, h.hasMethod = read("Mcp-Method")
	h.name, h.hasName = read("Mcp-Name")
	return h
}

// envelope is a 2026-07-28 request's protocol fields.
type envelope struct {
	version               string
	client, clientVersion string // clientInfo (self-reported: for the log and the timeline only)
	tasks                 bool   // the request's clientCapabilities declare the tasks extension
}

// inbound is a parsed message and the era it is served in.
type inbound struct {
	req    request
	modern bool
	env    envelope
}

// refusal is a message answered with an error before it is dispatched, with the HTTP status the spec gives it.
type refusal struct {
	resp   *response
	status int
}

func errorResponse(id json.RawMessage, code int, message string, data any) *response {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	return &response{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: code, Message: message, Data: data}}
}

func refuse(id json.RawMessage, status, code int, message string, data any) *refusal {
	return &refusal{resp: errorResponse(id, code, message, data), status: status}
}

// classify decides a message's era body first, as the reference SDK does (typescript-sdk
// packages/core-internal/src/shared/inboundClassification.ts): a params._meta protocol-version claim means 2026-07-28;
// initialize without one, or any message without one, is the initialize era. Headers (h, HTTP only) never change the
// era; they are cross-checked against the body, and a header naming a modern revision on a body without the claim is
// a malformed modern request, not an old one (streamable-http.mdx "Server Validation"; basic/index.mdx: "A request
// missing any required field is malformed; the server MUST reject it with -32602 ... 400 Bad Request").
func (s *Server) classify(req request, h *mcpHeaders) (inbound, *refusal) {
	in := inbound{req: req}
	meta, claim := requestMeta(req.Params)
	headerModern := h != nil && h.hasVersion && isModern(h.version)
	if len(req.ID) == 0 {
		// Notifications: the core protocol defines none from client to server over HTTP (cancelling there is closing
		// the stream), and they are not answered. A claim or a modern header only keeps them out of the session table.
		in.modern = claim || headerModern
		return in, nil
	}
	if req.Method == "initialize" {
		var v string
		if !claim || json.Unmarshal(meta[metaProtocolVersion], &v) != nil || !isModern(v) {
			if headerModern {
				return in, refuse(req.ID, http.StatusBadRequest, codeHeaderMismatch, "initialize (the handshake of revisions up to 2025-11-25) came with a 2026-07-28 MCP-Protocol-Version header", nil)
			}
			return in, nil
		}
	}
	if !claim {
		if headerModern {
			return in, refuse(req.ID, http.StatusBadRequest, codeInvalidParams, "the MCP-Protocol-Version header names a 2026-07-28 revision, but params._meta lacks "+metaProtocolVersion+" and "+metaClientCapabilities,
				map[string]any{"missing": []string{metaProtocolVersion, metaClientCapabilities}})
		}
		return in, nil
	}
	env, problem := s.parseEnvelope(meta)
	if problem != "" {
		return in, refuse(req.ID, http.StatusBadRequest, codeInvalidParams, "invalid params._meta: "+problem, nil)
	}
	if h != nil && h.hasVersion && h.version != env.version {
		return in, refuse(req.ID, http.StatusBadRequest, codeHeaderMismatch, "the MCP-Protocol-Version header does not match params._meta's protocol version", nil)
	}
	if h != nil && h.hasMethod && h.method != req.Method {
		return in, refuse(req.ID, http.StatusBadRequest, codeHeaderMismatch, "the Mcp-Method header does not match the request's method", nil)
	}
	in.modern, in.env = true, env
	return in, nil
}

// requestMeta is params._meta and whether it claims a protocol version.
func requestMeta(params json.RawMessage) (map[string]json.RawMessage, bool) {
	var p struct {
		Meta map[string]json.RawMessage `json:"_meta"`
	}
	if len(params) == 0 || json.Unmarshal(params, &p) != nil {
		return nil, false
	}
	_, claim := p.Meta[metaProtocolVersion]
	return p.Meta, claim
}

func isObject(raw json.RawMessage) bool {
	t := strings.TrimLeft(string(raw), " \t\r\n")
	return strings.HasPrefix(t, "{")
}

// parseEnvelope reads the per-request fields: protocolVersion (a string) and clientCapabilities (an object) are
// required, clientInfo is optional (basic/index.mdx "Per-request protocol fields").
func (s *Server) parseEnvelope(meta map[string]json.RawMessage) (envelope, string) {
	var env envelope
	if json.Unmarshal(meta[metaProtocolVersion], &env.version) != nil {
		return env, metaProtocolVersion + " must be a protocol version string"
	}
	raw, ok := meta[metaClientCapabilities]
	var caps struct {
		Extensions map[string]json.RawMessage `json:"extensions"`
	}
	if !ok || !isObject(raw) || json.Unmarshal(raw, &caps) != nil {
		return env, metaClientCapabilities + " must be an object (an empty one declares no optional capability)"
	}
	env.tasks = isObject(caps.Extensions[tasksExtension])
	if raw, ok := meta[metaClientInfo]; ok {
		var ci struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		}
		if !isObject(raw) || json.Unmarshal(raw, &ci) != nil {
			return env, metaClientInfo + " must be an object with name and version"
		}
		env.client, env.clientVersion = s.clientInfo(ci.Name), s.clientInfo(ci.Version)
	}
	return env, ""
}

// nameSource is the body field each method's Mcp-Name header mirrors (streamable-http.mdx "Standard Request
// Headers"; tasks/* from ext-tasks specification/2026-07-28/tasks.md "Streamable HTTP: Routing Headers").
var nameSource = map[string]string{"tools/call": "name", "prompts/get": "name", "resources/read": "uri",
	"tasks/get": "taskId", "tasks/update": "taskId", "tasks/cancel": "taskId"}

// mirroredValue reads params's exact field key (name, taskId, uri) from a JSON object without encoding/json's
// case-folding, duplicate-key overwriting, or null-into-string no-op rules: another spelling, a repeated key, or a null
// value is reported in problem. When ok is true, value is the single string value of field.
func mirroredValue(params json.RawMessage, field string) (value string, ok bool, problem string) {
	if len(params) == 0 {
		return "", false, ""
	}
	dec := json.NewDecoder(bytes.NewReader(params))
	tok, err := dec.Token()
	if err != nil {
		return "", false, ""
	}
	if delim, isDelim := tok.(json.Delim); !isDelim || delim != '{' {
		return "", false, ""
	}
	seen := 0
	var isNull, isString bool
	for dec.More() {
		ktok, err := dec.Token()
		if err != nil {
			return "", false, ""
		}
		k, isKey := ktok.(string)
		if !isKey {
			return "", false, ""
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return "", false, ""
		}
		if k != field {
			if strings.EqualFold(k, field) {
				return "", false, "params has " + strconv.Quote(k) + ", another spelling of " + field
			}
			continue
		}
		seen++
		if seen > 1 {
			return "", false, "params." + field + " appears more than once"
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			isNull = true
			continue
		}
		var s string
		if json.Unmarshal(trimmed, &s) == nil {
			value, isString = s, true
		}
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return "", false, ""
	}
	if isNull {
		return "", false, "params." + field + " must not be null"
	}
	return value, isString, ""
}

// check is the Streamable HTTP server validation of a 2026-07-28 request: MCP-Protocol-Version and Mcp-Method must be
// there, and Mcp-Name where the method names something, equal to the body (streamable-http.mdx "Server Validation":
// a missing required header or a mismatch is 400 with HeaderMismatch). An intermediary may route on these headers,
// so a body that says something else must not be served. When ok is true, the returned string is the exact body value
// that matched Mcp-Name and should be used for dispatch.
func (h *mcpHeaders) check(req request) (string, bool, string) {
	switch {
	case h.repeated != "":
		return "", false, "the " + h.repeated + " header is repeated"
	case !h.hasVersion:
		return "", false, "the MCP-Protocol-Version header is missing"
	case !h.hasMethod:
		return "", false, "the Mcp-Method header is missing"
	}
	field := nameSource[req.Method]
	if field == "" {
		return "", false, ""
	}
	body, ok, problem := mirroredValue(req.Params, field)
	if problem != "" {
		return "", false, problem
	}
	if !ok {
		return "", false, "" // no such value in the body: the method itself refuses the request
	}
	if !h.hasName {
		return "", false, "the Mcp-Name header is missing (it mirrors params." + field + ")"
	}
	name, valid := headerValue(h.name)
	if !valid {
		return "", false, "the Mcp-Name header has an invalid =?base64?…?= value"
	}
	if name != body {
		return "", false, "the Mcp-Name header does not match params." + field
	}
	return body, true, ""
}

// headerValue decodes a mirrored header: a value that is not plain ASCII comes as =?base64?<its UTF-8 in base64>?=
// (streamable-http.mdx "Value Encoding").
func headerValue(v string) (string, bool) {
	inner, ok := strings.CutPrefix(v, "=?base64?")
	if !ok {
		return v, true
	}
	if inner, ok = strings.CutSuffix(inner, "?="); !ok {
		return v, true
	}
	b, err := base64.StdEncoding.DecodeString(inner)
	if err != nil || !utf8.Valid(b) {
		return "", false
	}
	return string(b), true
}

// modern answers a 2026-07-28 message statelessly: who calls comes from the transport (the bearer token on HTTP)
// and the client's name from this request's own _meta, never from an earlier request. status is the answer's HTTP
// status (streamable-http.mdx: 400 for an unsupported version, a bad header or a missing capability, 404 for an
// unknown method; other errors are answers like any other, 200).
func (s *Server) modern(ctx context.Context, c Caller, in inbound, h *mcpHeaders) (*response, int) {
	req := in.req
	if len(req.ID) == 0 {
		return nil, http.StatusAccepted
	}
	c.Client = cmp.Or(in.env.client, c.Transport)
	refused := func(r *refusal) (*response, int) {
		s.logRefusal(c, req.Method, r.resp.Error)
		return r.resp, r.status
	}
	var id any
	if json.Unmarshal(req.ID, &id) != nil {
		id = nil
	}
	switch id.(type) {
	case string, float64:
	default: // basic/index.mdx: "Requests MUST include a string or integer ID ... the ID MUST NOT be null"
		return refused(refuse(nil, http.StatusBadRequest, codeInvalidRequest, "a request id must be a string or a number", nil))
	}
	if !slices.Contains(modernVersions, in.env.version) {
		return refused(refuse(req.ID, http.StatusBadRequest, codeUnsupportedVersion, "Unsupported protocol version",
			map[string]any{"supported": modernVersions, "requested": s.clientInfo(in.env.version)}))
	}
	var validatedName string
	var hasValidatedName bool
	if h != nil {
		var problem string
		validatedName, hasValidatedName, problem = h.check(req)
		if problem != "" {
			return refused(refuse(req.ID, http.StatusBadRequest, codeHeaderMismatch, "Header mismatch: "+problem, nil))
		}
	}
	ok := func(result any, resultType string) (*response, int) {
		return &response{JSONRPC: "2.0", ID: req.ID, Result: s.decorate(result, resultType)}, http.StatusOK
	}
	switch req.Method {
	case "server/discover":
		s.log.Info("agent discovered", "event", "mcp.discover", "client", c.Client, "client_version", in.env.clientVersion, "transport", c.Transport,
			"agent", c.Name(), "role", string(c.P.Role), "org", c.P.Org)
		return ok(map[string]any{"supportedVersions": modernVersions,
			"capabilities": map[string]any{"tools": map[string]any{}, "extensions": map[string]any{tasksExtension: map[string]any{}}},
			"instructions": s.Instructions, "ttlMs": discoverTTL.Milliseconds(), "cacheScope": "public"}, "complete")
	case "tools/list":
		list := s.toolList(ctx, c)
		if list == nil {
			list = []map[string]any{}
		}
		// the list depends on the caller's role: no shared cache may hand it to another token
		return ok(map[string]any{"tools": list, "ttlMs": toolsTTL.Milliseconds(), "cacheScope": "private"}, "complete")
	case "tools/call":
		p, err := parseCall(req.Params)
		if err != nil {
			return errorResponse(req.ID, codeInvalidParams, "invalid params: "+err.Error(), nil), http.StatusOK
		}
		name := p.Name
		if hasValidatedName {
			name = validatedName
		}
		if in.env.tasks {
			if created := s.startTask(ctx, c, name, p.Arguments); created != nil {
				return ok(created, "task")
			}
		}
		stop := s.startProgress(ctx, p.Meta.ProgressToken, name)
		result := s.call(ctx, c, name, p.Arguments)
		stop()
		return ok(result, "complete")
	case "tasks/get", "tasks/update", "tasks/cancel":
		// tasks.md "Protocol Errors": a client that did not declare the extension on this request gets -32021
		if !in.env.tasks {
			return refused(refuse(req.ID, http.StatusBadRequest, codeMissingCapability, "Missing required client capability",
				map[string]any{"requiredCapabilities": map[string]any{"extensions": map[string]any{tasksExtension: map[string]any{}}}}))
		}
		result, failure := s.taskRequest(c, req, validatedName, hasValidatedName)
		if failure != nil {
			return &response{JSONRPC: "2.0", ID: req.ID, Error: failure}, http.StatusOK
		}
		return ok(result, "complete")
	}
	// ping, initialize, logging/setLevel and the rest are not part of 2026-07-28 or not offered by Graftdeck
	return refused(refuse(req.ID, http.StatusNotFound, codeMethodNotFound, "method not found: "+s.clientInfo(req.Method), nil))
}

// logRefusal records a 2026-07-28 request refused before it ran: a client that keeps failing (a header it does not
// send, a revision or method Graftdeck lacks) shows in the log with the reason, where it would otherwise only see
// the error itself.
func (s *Server) logRefusal(c Caller, method string, e *rpcError) {
	s.log.Warn("request refused", "event", "mcp.refused", "method", s.clientInfo(method), "code", e.Code, "reason", e.Message, "data", e.Data,
		"client", c.Client, "agent", c.Name(), "org", c.P.Org, "transport", c.Transport)
}

// decorate gives a result what every 2026-07-28 result carries: its resultType and the server's identity in _meta
// (schema.ts Result; basic/index.mdx "Per-response protocol fields"). A tool's own _meta is kept.
func (s *Server) decorate(result any, resultType string) any {
	info := map[string]any{"name": s.Name, "version": s.Version}
	if m, ok := result.(map[string]any); ok {
		meta, _ := m["_meta"].(map[string]any)
		if meta == nil {
			meta = map[string]any{}
		}
		meta[metaServerInfo] = info
		m["_meta"], m["resultType"] = meta, resultType
		return m
	}
	// a complete result from a tool (a backend's device tool answers as it is)
	raw, _ := result.(json.RawMessage)
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return s.decorate(map[string]any{"isError": true, "content": []Content{Text("the tool's answer is not a JSON object")}}, resultType)
	}
	var meta map[string]json.RawMessage
	if json.Unmarshal(m["_meta"], &meta) != nil || meta == nil {
		meta = map[string]json.RawMessage{}
	}
	meta[metaServerInfo], _ = json.Marshal(info)
	m["_meta"], _ = json.Marshal(meta)
	m["resultType"], _ = json.Marshal(resultType)
	return m
}
