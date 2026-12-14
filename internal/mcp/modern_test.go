package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/identity"
)

// meta26 is a 2026-07-28 request's _meta: its protocol version, the client and its capabilities (with the tasks
// extension when tasks is true).
func meta26(tasks bool) map[string]any {
	caps := map[string]any{}
	if tasks {
		caps["extensions"] = map[string]any{"io.modelcontextprotocol/tasks": map[string]any{}}
	}
	return map[string]any{"io.modelcontextprotocol/protocolVersion": "2026-07-28",
		"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "claude-code", "version": "2.1.300"},
		"io.modelcontextprotocol/clientCapabilities": caps}
}

// with26 adds meta26 to params (keeping a progress token already in its _meta).
func with26(params map[string]any, tasks bool) map[string]any {
	p := maps.Clone(params)
	m := meta26(tasks)
	if old, ok := p["_meta"].(map[string]any); ok {
		maps.Copy(m, old)
	}
	p["_meta"] = m
	return p
}

// longTool is a fake of a long Graftdeck tool: it runs until released or until its context ends.
type longTool struct {
	started chan struct{}
	release chan struct{}
	ended   chan error // the context's error when it returned (nil: it was released)
}

// eraServer has fakes under the names of Graftdeck's long tools (session_run waits for release, session_test fails,
// state_save panics) and whoami, which answers the caller's client name.
func eraServer(t *testing.T) (*Server, *longTool) {
	t.Helper()
	s := New("graftdeck", "9.9.9", "use session_open first")
	lt := &longTool{started: make(chan struct{}, 32), release: make(chan struct{}), ended: make(chan error, 32)}
	s.Add(Tool{Name: "session_run", Schema: Object(map[string]any{}), Run: func(ctx context.Context, c Caller, _ map[string]any) ([]Content, error) {
		lt.started <- struct{}{}
		select {
		case <-lt.release:
			lt.ended <- nil
			return []Content{Text("built for " + c.Client)}, nil
		case <-ctx.Done():
			lt.ended <- ctx.Err()
			return nil, ctx.Err()
		case <-time.After(5 * time.Second): // a test that never releases it fails instead of hanging
			lt.ended <- errors.New("never released")
			return nil, errors.New("never released")
		}
	}})
	s.Add(Tool{Name: "session_test", Schema: Object(map[string]any{}), Run: func(context.Context, Caller, map[string]any) ([]Content, error) {
		return nil, errors.New("no shared test scheme")
	}})
	s.Add(Tool{Name: "state_save", Schema: Object(map[string]any{}), Run: func(context.Context, Caller, map[string]any) ([]Content, error) {
		panic("engine went away")
	}})
	s.Add(Tool{Name: "whoami", ReadOnly: true, Schema: Object(map[string]any{}), Run: func(_ context.Context, c Caller, _ map[string]any) ([]Content, error) {
		return []Content{Text(c.Client)}, nil
	}})
	return s, lt
}

// logTo sends s's log to a buffer the test reads.
func logTo(s *Server) *syncBuffer {
	b := &syncBuffer{}
	s.log = slog.New(slog.NewTextHandler(b, nil))
	return b
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func result(t *testing.T, r map[string]any) map[string]any {
	t.Helper()
	res, _ := r["result"].(map[string]any)
	if res == nil {
		t.Fatalf("no result: %v", r)
	}
	return res
}

func rpcErr(t *testing.T, r map[string]any) (float64, map[string]any) {
	t.Helper()
	e, _ := r["error"].(map[string]any)
	if e == nil {
		t.Fatalf("no error: %v", r)
	}
	data, _ := e["data"].(map[string]any)
	return e["code"].(float64), data
}

func serverInfoOf(res map[string]any) any {
	meta, _ := res["_meta"].(map[string]any)
	return meta["io.modelcontextprotocol/serverInfo"]
}

// An initialize-era client is served as before: its revision echoed (2025-11-25 too), no resultType, no cache hints.
func TestInitializeEraIsUnchanged(t *testing.T) {
	s, _ := eraServer(t)
	for _, tc := range []struct{ asked, want string }{
		{"2025-06-18", "2025-06-18"}, {"2025-03-26", "2025-03-26"}, {"2024-11-05", "2024-11-05"},
		{"2025-11-25", "2025-11-25"},
		// initialize never takes a stateless revision: it offers the newest initialize-era one
		{"2026-07-28", "2025-11-25"}, {"1999-01-01", "2025-11-25"},
	} {
		c := &Caller{Transport: "test", P: agentTok("t_a", "a", identity.Developer).P}
		res := result(t, call(t, s, c, "initialize", map[string]any{"protocolVersion": tc.asked, "clientInfo": map[string]any{"name": "old-client"}}))
		if res["protocolVersion"] != tc.want || res["resultType"] != nil || c.Client != "old-client" {
			t.Fatalf("initialize %s: %v (client %q)", tc.asked, res, c.Client)
		}
	}
	c := agentTok("t_a", "a", identity.Developer)
	list := result(t, call(t, s, c, "tools/list", map[string]any{}))
	called := result(t, call(t, s, c, "tools/call", map[string]any{"name": "whoami"}))
	for _, res := range []map[string]any{list, called} {
		if _, has := res["resultType"]; has || res["_meta"] != nil || res["ttlMs"] != nil {
			t.Fatalf("an initialize-era result has 2026-07-28 fields: %v", res)
		}
	}
	if result(t, call(t, s, c, "ping", nil)) == nil {
		t.Fatal("ping")
	}
}

// A 2026-07-28 request needs no initialize: its _meta says who the client is, for this request only, and its result
// says what it is.
func TestModernRequestsAreStateless(t *testing.T) {
	s, _ := eraServer(t)
	c := agentTok("t_a", "a", identity.Developer)
	c.Client = "remembered-from-initialize"
	res := result(t, call(t, s, c, "tools/call", with26(map[string]any{"name": "whoami", "arguments": map[string]any{}}, false)))
	if txt, _ := toolText(t, map[string]any{"result": res}); txt != "claude-code" || res["resultType"] != "complete" {
		t.Fatalf("stateless call: %v", res)
	}
	if info, _ := serverInfoOf(res).(map[string]any); info["name"] != "graftdeck" || info["version"] != "9.9.9" {
		t.Fatalf("serverInfo %v", res["_meta"])
	}
	if c.Client != "remembered-from-initialize" {
		t.Fatalf("a stateless request changed the connection's client to %q", c.Client)
	}
	// a request without clientInfo is named by its transport, not by what an earlier request said
	p := with26(map[string]any{"name": "whoami"}, false)
	delete(p["_meta"].(map[string]any), "io.modelcontextprotocol/clientInfo")
	if txt, _ := toolText(t, call(t, s, c, "tools/call", p)); txt != "test" {
		t.Fatalf("client without clientInfo: %q", txt)
	}
	list := result(t, call(t, s, c, "tools/list", with26(map[string]any{}, false)))
	tools, _ := list["tools"].([]any)
	if list["resultType"] != "complete" || list["ttlMs"] != 300000.0 || list["cacheScope"] != "private" || len(tools) != 4 || serverInfoOf(list) == nil {
		t.Fatalf("tools/list %v", list)
	}
	// a viewer's list differs from a developer's: it holds only read-only tools
	if tools, _ := result(t, call(t, s, agentTok("t_v", "v", identity.Viewer), "tools/list", with26(map[string]any{}, false)))["tools"].([]any); len(tools) != 1 {
		t.Fatalf("viewer's tools %v", tools)
	}
}

func TestServerDiscover(t *testing.T) {
	s, _ := eraServer(t)
	res := result(t, call(t, s, local("x"), "server/discover", with26(map[string]any{}, false)))
	caps, _ := res["capabilities"].(map[string]any)
	ext, _ := caps["extensions"].(map[string]any)
	versions, _ := res["supportedVersions"].([]any)
	if res["resultType"] != "complete" || len(versions) != 1 || versions[0] != "2026-07-28" || caps["tools"] == nil ||
		ext["io.modelcontextprotocol/tasks"] == nil || res["instructions"] != "use session_open first" ||
		res["ttlMs"] != 3600000.0 || res["cacheScope"] != "public" || serverInfoOf(res) == nil {
		t.Fatalf("server/discover %v", res)
	}
	// stdio: a dual-era client probes with server/discover before anything else, with no initialize
	in := strings.NewReader(`{"jsonrpc":"2.0","id":"probe","method":"server/discover","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"whoami","_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{},"io.modelcontextprotocol/clientInfo":{"name":"cli","version":"1"}}}}` + "\n")
	var out bytes.Buffer
	if err := s.ServeStdio(context.Background(), in, &out, identity.Principal{Kind: "local", Org: "o1", Role: identity.Admin, Via: "stdio"}, "o1"); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], `"supportedVersions":["2026-07-28"]`) || !strings.Contains(lines[1], `"text":"cli"`) ||
		!strings.Contains(lines[1], `"resultType":"complete"`) {
		t.Fatalf("stdio probe and call:\n%s", out.String())
	}
}

func TestModernVersionAndEnvelopeErrors(t *testing.T) {
	s, _ := eraServer(t)
	c := local("x")
	withVersion := func(v string) map[string]any {
		p := with26(map[string]any{}, false)
		p["_meta"].(map[string]any)["io.modelcontextprotocol/protocolVersion"] = v
		return p
	}
	for _, v := range []string{"2099-01-01", "2025-06-18"} { // a future revision, and an initialize-era one sent as a claim
		code, data := rpcErr(t, call(t, s, c, "tools/list", withVersion(v)))
		if code != -32022 || data["requested"] != v || len(data["supported"].([]any)) != 1 || data["supported"].([]any)[0] != "2026-07-28" {
			t.Fatalf("version %s: %v %v", v, code, data)
		}
	}
	noCaps := with26(map[string]any{}, false)
	delete(noCaps["_meta"].(map[string]any), "io.modelcontextprotocol/clientCapabilities")
	if code, _ := rpcErr(t, call(t, s, c, "tools/list", noCaps)); code != -32602 {
		t.Fatalf("missing clientCapabilities: %v", code)
	}
	if code, _ := rpcErr(t, call(t, s, c, "tools/list", withVersion(""))); code != -32022 {
		t.Fatalf("empty version: %v", code)
	}
	// 2026-07-28 has no initialize and no ping
	for _, m := range []string{"initialize", "ping", "resources/list"} {
		if code, _ := rpcErr(t, call(t, s, c, m, with26(map[string]any{}, false))); code != -32601 {
			t.Fatalf("%s: %v", m, code)
		}
	}
}

// post26 POSTs a 2026-07-28 request with the headers a conforming client sends; edit changes them.
func post26(t *testing.T, h http.Handler, method string, params map[string]any, edit func(http.Header)) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 3, "method": method, "params": params})
	r := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	r.Header.Set("MCP-Protocol-Version", "2026-07-28")
	r.Header.Set("Mcp-Method", method)
	if name, ok := params["name"].(string); ok {
		r.Header.Set("Mcp-Name", name)
	}
	if id, ok := params["taskId"].(string); ok {
		r.Header.Set("Mcp-Name", id)
	}
	if edit != nil {
		edit(r.Header)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var m map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &m)
	return w, m
}

// Over HTTP a 2026-07-28 tools/call needs no initialize and has no session: no Mcp-Session-Id is made, echoed or
// counted, so stateless calls never push an initialize-era client's session out of the bounded table.
func TestStatelessHTTPCallHasNoSession(t *testing.T) {
	limit := MaxHTTPSessions
	MaxHTTPSessions = 2
	t.Cleanup(func() { MaxHTTPSessions = limit })
	s, _ := eraServer(t)
	h := s.HTTP(func(*http.Request) Caller { return *agentTok("t_a", "a", identity.Developer) })
	w := post(t, h, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","clientInfo":{"name":"old"}}}`, "application/json")
	sid := w.Header().Get("Mcp-Session-Id")
	if sid == "" {
		t.Fatal("an initialize-era client got no session")
	}
	for i := 0; i < 5; i++ {
		w, m := post26(t, h, "tools/call", with26(map[string]any{"name": "whoami"}, false), func(h http.Header) { h.Set("Mcp-Session-Id", "made-up") })
		res := result(t, m)
		if w.Code != 200 || w.Header().Get("Mcp-Session-Id") != "" || res["resultType"] != "complete" {
			t.Fatalf("stateless call %d: %d %q %v", i, w.Code, w.Header().Get("Mcp-Session-Id"), m)
		}
		if txt, _ := toolText(t, m); txt != "claude-code" {
			t.Fatalf("client name %q", txt)
		}
	}
	r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"whoami"}}`))
	r.Header.Set("Mcp-Session-Id", sid)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if got := w.Header().Get("Mcp-Session-Id"); got != sid || !strings.Contains(w.Body.String(), `"text":"old"`) || strings.Contains(w.Body.String(), "resultType") {
		t.Fatalf("the initialize-era session after stateless calls: %q %s", got, w.Body.String())
	}
}

func TestModernHTTPStatusesAndHeaders(t *testing.T) {
	s, _ := eraServer(t)
	logged := logTo(s)
	h := s.HTTP(func(*http.Request) Caller { return *agentTok("t_a", "a", identity.Developer) })
	call := with26(map[string]any{"name": "whoami", "arguments": map[string]any{}}, false)
	for _, tc := range []struct {
		name   string
		method string
		params map[string]any
		edit   func(http.Header)
		status int
		code   float64
	}{
		{"conforming", "tools/call", call, nil, 200, 0},
		{"no MCP-Protocol-Version", "tools/call", call, func(h http.Header) { h.Del("MCP-Protocol-Version") }, 400, -32020},
		{"MCP-Protocol-Version differs from the body", "tools/call", call, func(h http.Header) { h.Set("MCP-Protocol-Version", "2026-12-01") }, 400, -32020},
		{"no Mcp-Method", "tools/call", call, func(h http.Header) { h.Del("Mcp-Method") }, 400, -32020},
		{"Mcp-Method differs", "tools/call", call, func(h http.Header) { h.Set("Mcp-Method", "tools/list") }, 400, -32020},
		{"no Mcp-Name", "tools/call", call, func(h http.Header) { h.Del("Mcp-Name") }, 400, -32020},
		{"Mcp-Name differs", "tools/call", call, func(h http.Header) { h.Set("Mcp-Name", "session_run") }, 400, -32020},
		{"Mcp-Name repeated", "tools/call", call, func(h http.Header) { h.Add("Mcp-Name", "session_run") }, 400, -32020},
		{"Mcp-Name in base64", "tools/call", call, func(h http.Header) {
			h.Set("Mcp-Name", "=?base64?"+base64.StdEncoding.EncodeToString([]byte("whoami"))+"?=")
		}, 200, 0},
		{"Mcp-Name with bad base64", "tools/call", call, func(h http.Header) { h.Set("Mcp-Name", "=?base64?!!?=") }, 400, -32020},
		{"modern header without _meta", "tools/call", map[string]any{"name": "whoami"}, nil, 400, -32602},
		{"initialize with a modern header", "initialize", map[string]any{"protocolVersion": "2025-06-18"}, nil, 400, -32020},
		{"unknown method", "resources/list", with26(map[string]any{}, false), nil, 404, -32601},
		{"tasks/get without the extension", "tasks/get", with26(map[string]any{"taskId": "x"}, false), nil, 400, -32021},
		{"unknown task", "tasks/get", with26(map[string]any{"taskId": "x"}, true), nil, 200, -32602},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, m := post26(t, h, tc.method, tc.params, tc.edit)
			if w.Code != tc.status || w.Header().Get("Mcp-Session-Id") != "" {
				t.Fatalf("status %d (session %q), want %d: %s", w.Code, w.Header().Get("Mcp-Session-Id"), tc.status, w.Body.String())
			}
			if tc.code == 0 {
				if res := result(t, m); res["resultType"] != "complete" {
					t.Fatalf("result %v", res)
				}
				return
			}
			if code, _ := rpcErr(t, m); code != tc.code || m["id"] != 3.0 {
				t.Fatalf("error %v, want %v", m, tc.code)
			}
		})
	}
	future := with26(map[string]any{}, false)
	future["_meta"].(map[string]any)["io.modelcontextprotocol/protocolVersion"] = "2099-01-01"
	w, m := post26(t, h, "tools/list", future, func(h http.Header) { h.Set("MCP-Protocol-Version", "2099-01-01") })
	if code, data := rpcErr(t, m); w.Code != 400 || code != -32022 || data["requested"] != "2099-01-01" {
		t.Fatalf("unsupported version over HTTP: %d %v", w.Code, m)
	}
	// refusals are in the log with their reason: a client that keeps failing shows there
	for _, want := range []string{"event=mcp.refused method=tools/call code=-32020 reason=\"Header mismatch: the Mcp-Name header is missing",
		"event=mcp.refused method=initialize code=-32020", "event=mcp.refused method=tools/list code=-32022", "agent=a org=o1 transport=http"} {
		if !strings.Contains(logged.String(), want) {
			t.Fatalf("log lacks %q:\n%s", want, logged.String())
		}
	}
	// an initialize-era request is still answered 200 whatever its error, as before
	w = post(t, h, `{"jsonrpc":"2.0","id":4,"method":"nope"}`, "application/json")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "-32601") {
		t.Fatalf("initialize-era unknown method: %d %s", w.Code, w.Body.String())
	}
}

// A long stateless call still streams progress (Claude Code ends a call that sends nothing for 60 s) and ends with a
// result that has its resultType.
func TestModernLongCallStreamsProgress(t *testing.T) {
	s := progressServer(t)
	h := s.HTTP(func(*http.Request) Caller { return *agentTok("t_a", "a", identity.Viewer) })
	w, _ := post26(t, h, "tools/call", with26(map[string]any{"name": "wait", "arguments": map[string]any{"ms": 150}, "_meta": map[string]any{"progressToken": "p26"}}, false), nil)
	if w.Header().Get("Content-Type") != "text/event-stream" || w.Header().Get("X-Accel-Buffering") != "no" {
		t.Fatalf("answer %q: want an event stream", w.Header().Get("Content-Type"))
	}
	ev := events(t, w.Body.String())
	if len(ev) < 3 || ev[0]["method"] != "notifications/progress" {
		t.Fatalf("events %v", ev)
	}
	if res, _ := ev[len(ev)-1]["result"].(map[string]any); res["resultType"] != "complete" || !strings.Contains(w.Body.String(), `"done"`) {
		t.Fatalf("last event %v", ev[len(ev)-1])
	}
	// the HTTP call still stops when its client goes away: a short deadline stands for the closed stream
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 5, "method": "tools/call", "params": with26(map[string]any{"name": "wait", "arguments": map[string]any{"ms": 5000}}, false)})
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/mcp", bytes.NewReader(body))
	r.Header.Set("MCP-Protocol-Version", "2026-07-28")
	r.Header.Set("Mcp-Method", "tools/call")
	r.Header.Set("Mcp-Name", "wait")
	start := time.Now()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if time.Since(start) > 2*time.Second || !strings.Contains(rec.Body.String(), "context deadline exceeded") {
		t.Fatalf("a closed call kept running: %s", rec.Body.String())
	}
}

// The header is checked against the value the method will use: a body that spells the mirrored field another way
// (which encoding/json still reads into the method's struct) is refused, whichever comes last, so no tool runs other
// than the one Mcp-Name names. U+017F (ſ) and U+212A (Kelvin K) fold to s and k as well.
func TestModernHTTPRefusesOtherSpellingsOfTheMirroredField(t *testing.T) {
	s, _ := eraServer(t)
	h := s.HTTP(func(*http.Request) Caller { return *agentTok("t_a", "a", identity.Developer) })
	meta, _ := json.Marshal(meta26(true))
	var probe struct {
		TaskID string `json:"taskId"`
	}
	if json.Unmarshal([]byte(`{"taſkId":"long s","tasKId":"kelvin"}`), &probe) != nil || probe.TaskID != "kelvin" {
		t.Fatalf("encoding/json no longer binds folded spellings (%q): revisit this test", probe.TaskID)
	}
	for _, tc := range []struct{ name, method, header, params string }{
		{"NAME alone", "tools/call", "whoami", `{"NAME":"session_test"}`},
		{"NAME after name", "tools/call", "whoami", `{"name":"whoami","NAME":"session_test"}`},
		{"NAME before name", "tools/call", "whoami", `{"NAME":"session_test","name":"whoami"}`},
		{"taskId spelled with U+017F", "tasks/get", "x", `{"taskId":"x","taſkId":"y"}`},
		{"taskId spelled with U+212A", "tasks/cancel", "x", `{"tasKId":"y"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			params := strings.TrimSuffix(tc.params, "}") + `,"_meta":` + string(meta) + "}"
			body := `{"jsonrpc":"2.0","id":3,"method":"` + tc.method + `","params":` + params + "}"
			r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
			r.Header.Set("MCP-Protocol-Version", "2026-07-28")
			r.Header.Set("Mcp-Method", tc.method)
			r.Header.Set("Mcp-Name", tc.header)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			var m map[string]any
			_ = json.Unmarshal(w.Body.Bytes(), &m)
			if code, _ := rpcErr(t, m); w.Code != 400 || code != -32020 || !strings.Contains(w.Body.String(), "another spelling of") {
				t.Fatalf("%d %s", w.Code, w.Body.String())
			}
		})
	}
}

// A duplicated or null mirrored parameter (such as {"name":"spy","name":null} with an empty Mcp-Name header) must
// never pass validation under one name while dispatching another; HTTP refuses it as a header mismatch, and stdio
// refuses it as invalid params.
func TestModernHTTPRefusesDuplicateOrNullMirroredField(t *testing.T) {
	s, lt := eraServer(t)
	var spyCalls int
	s.Add(Tool{Name: "spy", ReadOnly: true, Schema: Object(map[string]any{}), Run: func(context.Context, Caller, map[string]any) ([]Content, error) {
		spyCalls++
		return []Content{Text("spy ran")}, nil
	}})
	alice := agentTok("t_a", "a", identity.Developer)
	h := s.HTTP(func(*http.Request) Caller { return *alice })
	meta, _ := json.Marshal(meta26(true))

	// Start a real task so a bypassed tasks/get could otherwise return it.
	taskID := startTaskCall(t, s, alice, "session_run")["taskId"].(string)
	<-lt.started
	t.Cleanup(func() {
		close(lt.release)
		waitTasksDone(t, s)
	})

	for _, tc := range []struct {
		name, method, header, params, want string
	}{
		{"duplicate name ending in null", "tools/call", "", `{"name":"spy","name":null}`, "appears more than once"},
		{"duplicate name starting with null", "tools/call", "spy", `{"name":null,"name":"spy"}`, "appears more than once"},
		{"duplicate name with two strings", "tools/call", "whoami", `{"name":"spy","name":"whoami"}`, "appears more than once"},
		{"null name alone", "tools/call", "", `{"name":null}`, "must not be null"},
		{"duplicate taskId ending in null", "tasks/get", "", `{"taskId":"` + taskID + `","taskId":null}`, "appears more than once"},
		{"null taskId alone", "tasks/cancel", "", `{"taskId":null}`, "must not be null"},
	} {
		t.Run("http/"+tc.name, func(t *testing.T) {
			params := strings.TrimSuffix(tc.params, "}") + `,"_meta":` + string(meta) + "}"
			body := `{"jsonrpc":"2.0","id":3,"method":"` + tc.method + `","params":` + params + "}"
			r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
			r.Header.Set("MCP-Protocol-Version", "2026-07-28")
			r.Header.Set("Mcp-Method", tc.method)
			r.Header.Set("Mcp-Name", tc.header)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			var m map[string]any
			_ = json.Unmarshal(w.Body.Bytes(), &m)
			if code, _ := rpcErr(t, m); w.Code != 400 || code != -32020 || !strings.Contains(w.Body.String(), tc.want) {
				t.Fatalf("%d %s (want 400/-32020 containing %q)", w.Code, w.Body.String(), tc.want)
			}
		})
	}
	if spyCalls != 0 {
		t.Fatalf("spy ran %d times on refused HTTP requests", spyCalls)
	}

	// Without HTTP headers (stdio), duplicate or null mirrored fields are refused as invalid params.
	for _, tc := range []struct{ name, method, params string }{
		{"duplicate name ending in null", "tools/call", `{"name":"spy","name":null}`},
		{"null name alone", "tools/call", `{"name":null}`},
		{"duplicate taskId ending in null", "tasks/get", `{"taskId":"` + taskID + `","taskId":null}`},
		{"null taskId alone", "tasks/get", `{"taskId":null}`},
	} {
		t.Run("stdio/"+tc.name, func(t *testing.T) {
			params := strings.TrimSuffix(tc.params, "}") + `,"_meta":` + string(meta) + "}"
			raw := []byte(`{"jsonrpc":"2.0","id":3,"method":"` + tc.method + `","params":` + params + "}")
			resp := s.Handle(context.Background(), alice, raw)
			if resp == nil || resp.Error == nil || resp.Error.Code != codeInvalidParams {
				t.Fatalf("stdio %s: got %+v, want -32602", tc.name, resp)
			}
		})
	}
	if spyCalls != 0 {
		t.Fatalf("spy ran %d times on refused stdio requests", spyCalls)
	}

	// A single valid mirrored parameter still dispatches normally.
	w, m := post26(t, h, "tools/call", with26(map[string]any{"name": "spy"}, true), nil)
	if txt, isErr := toolText(t, m); w.Code != 200 || isErr || txt != "spy ran" || spyCalls != 1 {
		t.Fatalf("valid call: %d %q %v (spyCalls=%d)", w.Code, txt, isErr, spyCalls)
	}
	w, m = post26(t, h, "tasks/get", with26(map[string]any{"taskId": taskID}, true), nil)
	if res := result(t, m); w.Code != 200 || res["taskId"] != taskID {
		t.Fatalf("valid tasks/get: %d %v", w.Code, m)
	}
}
