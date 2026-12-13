package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/identity"
)

// progressServer has a tool that takes `ms` milliseconds; it sends progress every 20 ms.
func progressServer(t *testing.T) *Server {
	t.Helper()
	s := New("graftdeck", "test", "")
	s.ProgressEvery = 20 * time.Millisecond
	s.Add(Tool{Name: "wait", ReadOnly: true, Schema: map[string]any{"type": "object"},
		Run: func(ctx context.Context, _ Caller, args map[string]any) ([]Content, error) {
			ms, _ := args["ms"].(float64)
			select {
			case <-time.After(time.Duration(ms) * time.Millisecond):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return []Content{Text("done")}, nil
		}})
	return s
}

func callBody(ms int, token any) string {
	params := map[string]any{"name": "wait", "arguments": map[string]any{"ms": ms}}
	if token != nil {
		params["_meta"] = map[string]any{"progressToken": token}
	}
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 9, "method": "tools/call", "params": params})
	return string(b)
}

func post(t *testing.T, h http.Handler, body, accept string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", accept)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// events splits a text/event-stream body into its JSON messages.
func events(t *testing.T, body string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, block := range strings.Split(strings.TrimSpace(body), "\n\n") {
		var data string
		for _, line := range strings.Split(block, "\n") {
			if d, ok := strings.CutPrefix(line, "data: "); ok {
				data = d
			}
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(data), &m); err != nil {
			t.Fatalf("event %q: %v", block, err)
		}
		out = append(out, m)
	}
	return out
}

func TestLongHTTPCallSendsProgressThenItsAnswer(t *testing.T) {
	s := progressServer(t)
	h := s.HTTP(func(*http.Request) Caller { return *agentTok("t_a", "a", identity.Viewer) })
	w := post(t, h, callBody(150, 7), "application/json, text/event-stream")
	if ct := w.Header().Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("a long call with a progress token answered %q, want an event stream", ct)
	}
	ev := events(t, w.Body.String())
	if len(ev) < 3 {
		t.Fatalf("want at least two progress notifications and the answer, got %d events: %s", len(ev), w.Body.String())
	}
	last := 0.0
	for _, e := range ev[:len(ev)-1] {
		p, _ := e["params"].(map[string]any)
		if e["method"] != "notifications/progress" || p["progressToken"] != 7.0 || p["progress"].(float64) <= last ||
			!strings.Contains(p["message"].(string), "wait is still running") {
			t.Fatalf("bad progress notification %v", e)
		}
		last = p["progress"].(float64)
	}
	answer := ev[len(ev)-1]
	res, _ := answer["result"].(map[string]any)
	if answer["id"] != 9.0 || res == nil || !strings.Contains(w.Body.String(), `"done"`) {
		t.Fatalf("the stream did not end with the call's answer: %v", answer)
	}
}

func TestShortOrUnrequestedCallsAnswerAsJSON(t *testing.T) {
	s := progressServer(t)
	h := s.HTTP(func(*http.Request) Caller { return *agentTok("t_a", "a", identity.Viewer) })
	for _, tc := range []struct {
		name, body, accept string
	}{
		{"short call", callBody(0, 7), "application/json, text/event-stream"},
		{"no progress token", callBody(100, nil), "application/json, text/event-stream"},
		{"client takes no event stream", callBody(100, "tok"), "application/json"},
		// MCP's tokens are strings or numbers; each notification repeats the token, so a long one is not taken
		{"object progress token", callBody(100, map[string]any{"a": "b"}), "application/json, text/event-stream"},
		{"progress token too long", callBody(100, strings.Repeat("x", 300)), "application/json, text/event-stream"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := post(t, h, tc.body, tc.accept)
			var resp map[string]any
			if ct := w.Header().Get("Content-Type"); ct != "application/json" || json.Unmarshal(w.Body.Bytes(), &resp) != nil || resp["id"] != 9.0 ||
				strings.Contains(w.Body.String(), "notifications/progress") {
				t.Fatalf("answer %q (%s), want one JSON answer without progress", w.Body.String(), ct)
			}
		})
	}
}

func TestStdioSendsProgressBeforeTheAnswer(t *testing.T) {
	s := progressServer(t)
	var out bytes.Buffer
	in := strings.NewReader(callBody(150, "p1") + "\n")
	if err := s.ServeStdio(context.Background(), in, &out, identity.Principal{Kind: "local", Org: "o1", Role: identity.Admin, Via: "stdio"}, "o1"); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) < 3 || !strings.Contains(lines[len(lines)-1], `"id":9`) {
		t.Fatalf("stdio output %q: want progress lines, then the answer last", out.String())
	}
	for _, l := range lines[:len(lines)-1] {
		if !strings.Contains(l, `"method":"notifications/progress"`) || !strings.Contains(l, `"progressToken":"p1"`) {
			t.Fatalf("stdio line before the answer is not progress: %s", l)
		}
	}
}

// A progress write has a deadline of its own (a client that stops reading must not hold the call), and it is cleared
// again: the deadline belongs to the connection, and the call's answer can come later than it. (net/http clears it
// itself before the connection's next request.) Here the deadline is shorter than the time between the last
// notification and the answer.
func TestProgressWriteDeadlineIsClearedForTheAnswer(t *testing.T) {
	limit := progressWriteLimit
	progressWriteLimit = 10 * time.Millisecond
	t.Cleanup(func() { progressWriteLimit = limit })
	s := progressServer(t)
	s.ProgressEvery = 50 * time.Millisecond
	srv := httptest.NewServer(s.HTTP(func(*http.Request) Caller { return *agentTok("t_a", "a", identity.Viewer) }))
	defer srv.Close()
	r, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/mcp", strings.NewReader(callBody(90, 7)))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := srv.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if body := string(b); err != nil || !strings.Contains(body, "notifications/progress") || !strings.Contains(body, `"done"`) {
		t.Fatalf("answer after a progress notification: %v\n%s", err, body)
	}
}

// A body above the limit is refused as a whole, rather than cut and answered while its rest is still unread.
func TestOversizedHTTPBodyIsRefused(t *testing.T) {
	s := progressServer(t)
	h := s.HTTP(func(*http.Request) Caller { return *agentTok("t_a", "a", identity.Viewer) })
	w := post(t, h, callBody(0, strings.Repeat("x", 33<<20)), "application/json, text/event-stream")
	if w.Code != http.StatusRequestEntityTooLarge || strings.Contains(w.Body.String(), `"done"`) {
		t.Fatalf("a body above 32 MiB: %d %.200s", w.Code, w.Body.String())
	}
}
