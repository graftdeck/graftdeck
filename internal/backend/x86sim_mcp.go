package backend

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// ToolDef is one device tool a backend's MCP server offers (name, description, JSON schema of its arguments).
type ToolDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
	Annotations json.RawMessage `json:"annotations,omitempty"`
}

// DeviceTools is a backend whose own MCP server drives devices (snapshot, tap, type, swipe, app logs, ...). Graftdeck
// offers those tools to agents through its own MCP endpoint, bound to the agent's session: the agent names a session,
// Graftdeck fills in the device, so an agent never holds the backend's tokens and can only reach its own device.
type DeviceTools interface {
	DeviceTools(ctx context.Context) ([]ToolDef, error)
	// CallDeviceTool calls a tool on device d and returns the MCP result object (content list, isError).
	CallDeviceTool(ctx context.Context, d Device, name string, args map[string]any) (json.RawMessage, error)
}

// mcpClient speaks MCP's Streamable HTTP to x86sim serve's /mcp with the control token.
type mcpClient struct {
	mu      sync.Mutex
	session string
	nextID  int
	tools   []ToolDef
	toolsAt time.Time
}

func (x *X86Sim) mcp() *mcpClient {
	x.mcpOnce.Do(func() { x.mcpc = &mcpClient{} })
	return x.mcpc
}

// rpc posts one JSON-RPC message; answers may come as JSON or as an event stream (x86sim streams progress, then the
// result). A notification (id < 0) expects no answer.
func (x *X86Sim) rpc(ctx context.Context, method string, params any, id int) (json.RawMessage, error) {
	s, err := x.serve()
	if err != nil {
		return nil, err
	}
	c := x.mcp()
	msg := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		msg["params"] = params
	}
	if id >= 0 {
		msg["id"] = id
	}
	body, _ := json.Marshal(msg)
	for attempt := 0; attempt < 2; attempt++ {
		tok, err := x.serveToken(ctx, attempt > 0)
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(s.URL, "/")+"/mcp", bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("User-Agent", "graftdeck")
		c.mu.Lock()
		if c.session != "" && method != "initialize" {
			req.Header.Set("Mcp-Session-Id", c.session)
		}
		c.mu.Unlock()
		resp, err := (&http.Client{CheckRedirect: refuseRedirect}).Do(req) // no client timeout: long tools (wait_for, batch) run under ctx
		if err != nil {
			return nil, fmt.Errorf("x86sim MCP %s: %w", method, err)
		}
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			resp.Body.Close()
			continue
		}
		if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
			c.mu.Lock()
			c.session = sid
			c.mu.Unlock()
		}
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound && method != "initialize" {
			return nil, errSessionGone
		}
		if resp.StatusCode/100 != 2 {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			return nil, fmt.Errorf("x86sim MCP %s: %d %s", method, resp.StatusCode, truncate(strings.TrimSpace(string(b)), 300))
		}
		if id < 0 {
			return nil, nil
		}
		return readRPCResult(resp, id, x.MCPEventBytes)
	}
	return nil, fmt.Errorf("x86sim MCP %s: token refused", method)
}

var errSessionGone = errors.New("x86sim MCP session expired")

// readRPCResult finds the answer with the request's id in a JSON body or an event stream.
func readRPCResult(resp *http.Response, id, limit int) (json.RawMessage, error) {
	type answer struct {
		ID     *int            `json:"id"`
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	pick := func(b []byte) (json.RawMessage, bool, error) {
		var a answer
		if json.Unmarshal(b, &a) != nil || a.ID == nil || *a.ID != id {
			return nil, false, nil
		}
		if a.Error != nil {
			return nil, true, fmt.Errorf("x86sim MCP error %d: %s", a.Error.Code, a.Error.Message)
		}
		return a.Result, true, nil
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
		if err != nil {
			return nil, err
		}
		r, ok, err := pick(b)
		if !ok && err == nil {
			err = errors.New("x86sim MCP: no answer for the request")
		}
		return r, err
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, min(64<<10, limit)), limit)
	size := 0
	var data bytes.Buffer
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) > 0 {
			if len(line) >= limit-size {
				return nil, fmt.Errorf("x86sim MCP event exceeds %d bytes", limit)
			}
			size += len(line) + 1
		}
		switch {
		case bytes.HasPrefix(line, []byte("data:")):
			data.Write(bytes.TrimPrefix(line[len("data:"):], []byte(" ")))
		case len(line) == 0:
			size = 0
			if data.Len() > 0 {
				if r, ok, err := pick(data.Bytes()); ok {
					return r, err
				}
				data.Reset()
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if data.Len() > 0 {
		if r, ok, err := pick(data.Bytes()); ok {
			return r, err
		}
	}
	return nil, errors.New("x86sim MCP: the stream ended without an answer")
}

func (x *X86Sim) mcpInit(ctx context.Context) error {
	c := x.mcp()
	c.mu.Lock()
	ready := c.session != ""
	c.mu.Unlock()
	if ready {
		return nil
	}
	params := map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "graftdeck", "version": "1"}}
	if _, err := x.rpc(ctx, "initialize", params, x.nextID()); err != nil {
		return err
	}
	_, err := x.rpc(ctx, "notifications/initialized", nil, -1)
	return err
}

func (x *X86Sim) nextID() int {
	c := x.mcp()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nextID++
	return c.nextID
}

// call runs one request, starting a new MCP session once if x86sim forgot the old one (serve restarted).
func (x *X86Sim) mcpCall(ctx context.Context, method string, params any) (json.RawMessage, error) {
	for attempt := 0; attempt < 2; attempt++ {
		if err := x.mcpInit(ctx); err != nil {
			return nil, err
		}
		id := x.nextID()
		r, err := x.rpc(ctx, method, params, id)
		if err != nil && ctx.Err() != nil && method == "tools/call" {
			x.cancelCall(ctx, id)
		}
		if errors.Is(err, errSessionGone) && attempt == 0 {
			c := x.mcp()
			c.mu.Lock()
			c.session = ""
			c.mu.Unlock()
			continue
		}
		return r, err
	}
	return nil, errSessionGone
}

// DeviceTools lists x86sim's tools that act on one device (they take `phone`), without those in DenyTools (host
// level or destructive ones Graftdeck does itself: start, stop, erase, delete, sharing, its own build pipeline).
func (x *X86Sim) DeviceTools(ctx context.Context) ([]ToolDef, error) {
	c := x.mcp()
	c.mu.Lock()
	if c.tools != nil && time.Since(c.toolsAt) < 10*time.Minute {
		t := c.tools
		c.mu.Unlock()
		return t, nil
	}
	c.mu.Unlock()
	r, err := x.mcpCall(ctx, "tools/list", map[string]any{})
	if err != nil {
		return nil, err
	}
	tools, err := deviceToolsFrom(r, x.DenyTools)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.tools, c.toolsAt = tools, time.Now()
	c.mu.Unlock()
	return tools, nil
}

// x86simFlowTools (from x86sim 0.19) are never offered, whatever deny_tools says: flow_shrink's `check` is a shell command
// that x86sim runs on the host, a flow's setup restores saved states of the whole engine and erases the phone, and a
// flow reads and writes files on the host. Its steps would also miss the timeline and the masking of secrets.
// Graftdeck has its own: batch, session_replay and session_export_test.
var x86simFlowTools = []string{"flow_run", "flow_shrink", "flow_record"}

func deviceToolsFrom(r json.RawMessage, deny []string) ([]ToolDef, error) {
	var l struct {
		Tools []ToolDef `json:"tools"`
	}
	if err := json.Unmarshal(r, &l); err != nil {
		return nil, err
	}
	// Pool leases belong to Graftdeck's session manager even when a custom
	// deny_tools list replaces the defaults from an older installation.
	denied := map[string]bool{"phone_take": true, "phone_release": true, "phone_park": true, "pool_status": true}
	for _, n := range x86simFlowTools {
		denied[n] = true
	}
	for _, d := range deny {
		denied[d] = true
	}
	var out []ToolDef
	for _, t := range l.Tools {
		var schema struct {
			Properties map[string]json.RawMessage `json:"properties"`
		}
		if json.Unmarshal(t.InputSchema, &schema) != nil || schema.Properties["phone"] == nil || denied[t.Name] {
			continue
		}
		out = append(out, t)
	}
	return out, nil
}

// CallDeviceTool calls a device tool with `phone` set to the session's device (whatever the caller passed).
func (x *X86Sim) CallDeviceTool(ctx context.Context, d Device, name string, args map[string]any) (json.RawMessage, error) {
	tools, err := x.DeviceTools(ctx)
	if err != nil {
		return nil, err
	}
	offered := map[string]bool{}
	for _, t := range tools {
		offered[t.Name] = true
	}
	if !offered[name] {
		return nil, fmt.Errorf("%s is not a device tool Graftdeck offers (see backend.x86sim.deny_tools)", name)
	}
	a := map[string]any{}
	for k, v := range args {
		a[k] = v
	}
	a["phone"] = d.ID
	var steps []any
	if name == "batch" {
		if steps, err = x.scopeBatch(a["steps"], offered); err != nil {
			return nil, err
		}
		a["steps"] = steps
	}
	ctx, done, err := x.poolDeviceContext(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	defer done()
	if name == "sim_biometric" && (a["action"] == "match" || a["action"] == "nomatch") {
		w := x.awaitBiometricPrompt(ctx, d.ID)
		attrs := []any{"event", "x86sim.biometric_prompt", "device", d.ID, "action", a["action"], "shown", w.shown,
			"waited_ms", w.waited.Milliseconds(), "snapshots", w.snapshots}
		if w.lastErr != nil {
			attrs = append(attrs, "snapshot_err", truncate(w.lastErr.Error(), 300))
		}
		x.log.Info("x86sim biometric prompt", attrs...)
	}
	if name == "batch" {
		return x.runBatch(ctx, a, steps, offered["wait"])
	}
	return x.mcpCall(ctx, "tools/call", map[string]any{"name": name, "arguments": a})
}

// x86simBiometricPromptWait bounds how long a Face ID or Touch ID answer waits for the system prompt, and
// x86simBiometricPromptPoll is how often it looks (one structured snapshot each).
var x86simBiometricPromptWait, x86simBiometricPromptPoll = 6 * time.Second, 250 * time.Millisecond

// promptWait is what awaitBiometricPrompt saw: whether the prompt showed, after how long, in how many snapshots,
// and the last snapshot error (so a wait that never saw the prompt says whether the snapshots failed or were slow).
type promptWait struct {
	shown     bool
	waited    time.Duration
	snapshots int
	lastErr   error
}

// awaitBiometricPrompt waits until the phone shows its Face ID or Touch ID prompt, at most x86simBiometricPromptWait,
// so a match or no-match answers the prompt instead of being lost. x86sim drops an answer that comes before the prompt
// is up: on the Windows test PC (x86sim 0.13.3, iOS 27.3, 15 Dec 2026) a match 2 s after the app's tap was dropped in
// 4 of 4 tries, and once in a while the prompt then ended with LocalAuthentication error -1000, while a match sent
// 3.6 s or later unlocked 22 of 22. The prompt showed in snapshots 1.5 to 3.4 s after the tap. Without a prompt the
// answer is still sent when the wait ends.
func (x *X86Sim) awaitBiometricPrompt(ctx context.Context, phone string) promptWait {
	start := time.Now()
	wait, cancel := context.WithTimeout(ctx, x86simBiometricPromptWait)
	defer cancel()
	tick := time.NewTicker(x86simBiometricPromptPoll)
	defer tick.Stop()
	var w promptWait
	for {
		w.snapshots++
		shown, err := x.biometricPromptShown(wait, phone)
		if err != nil {
			w.lastErr = err
		}
		if shown {
			w.shown, w.waited = true, time.Since(start)
			return w
		}
		select {
		case <-wait.Done():
			w.waited = time.Since(start)
			return w
		case <-tick.C:
		}
	}
}

func (x *X86Sim) biometricPromptShown(ctx context.Context, phone string) (bool, error) {
	r, err := x.mcpCall(ctx, "tools/call", map[string]any{"name": "snapshot", "arguments": map[string]any{"phone": phone, "json": true}})
	if err != nil {
		return false, err
	}
	var res struct {
		Structured json.RawMessage `json:"structuredContent"`
		IsError    bool            `json:"isError"`
	}
	if err := json.Unmarshal(r, &res); err != nil {
		return false, err
	}
	if res.IsError {
		return false, errors.New("the snapshot answered an error")
	}
	// Any layer: the prompt is SpringBoard's, over the app (uitree keeps only the front app and system alerts).
	var snap struct {
		Elements []struct{ Label string } `json:"elements"`
	}
	if err := json.Unmarshal(res.Structured, &snap); err != nil {
		return false, err
	}
	for _, e := range snap.Elements {
		if l := strings.TrimSpace(e.Label); l == "Face ID" || l == "Touch ID" {
			return true, nil
		}
	}
	return false, nil
}

// scopeBatch keeps a batch on the session's device and within the offered tools: x86sim gives each step the call's
// phone "unless it names one", and a step may name any tool, so a step's own phone is removed and a step whose tool
// is not offered (deny_tools, or not a device tool) refuses the whole batch. offered: the device tools Graftdeck
// passes through (DeviceTools); a tool outside it (an engine-wide one) is refused even when no deny rule names it.
func (x *X86Sim) scopeBatch(v any, offered map[string]bool) ([]any, error) {
	steps, ok := v.([]any)
	if !ok {
		return nil, errors.New("batch: steps must be a list")
	}
	denied := map[string]bool{}
	for _, d := range x.DenyTools {
		denied[d] = true
	}
	out := make([]any, 0, len(steps))
	for i, st := range steps {
		m, ok := st.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("batch: step %d is not an object", i+1)
		}
		tool, _ := m["tool"].(string)
		if tool == "" || tool == "batch" || denied[tool] || !offered[tool] {
			return nil, fmt.Errorf("batch: step %d uses %q, which Graftdeck does not offer", i+1, tool)
		}
		c := map[string]any{}
		for k, val := range m {
			if k != "phone" {
				c[k] = val
			}
		}
		out = append(out, c)
	}
	return out, nil
}

var _ DeviceTools = (*X86Sim)(nil)
