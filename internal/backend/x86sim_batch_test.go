package backend

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// batchEngine is an x86sim MCP server that runs batches as x86sim 0.23.0 does: a cancelled call is noticed only by a
// `wait`, a failed step ends the batch unless stop_on_error is false, and one line per step comes back.
type batchEngine struct {
	mu        sync.Mutex
	noWait    bool
	onStep    func(target string) // runs while a tap is under way
	taps      []string
	afters    []any
	calls     int
	cancelled map[int]bool
	ended     chan struct{} // closed when a cancelled batch has ended
}

func (e *batchEngine) isCancelled(id int) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.cancelled[id]
}

func (e *batchEngine) tapped() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.taps)
}

func (e *batchEngine) run(id int, a map[string]any) string {
	steps := a["steps"].([]any)
	var lines []string
	failed := 0
	for i, st := range steps {
		s := st.(map[string]any)
		if s["bad"] != nil {
			return fmt.Sprintf(`{"content":[{"type":"text","text":"tap (batch step %d): no argument \"bad\"; nothing ran (every step is checked before the first one runs)"}],"isError":true}`, i+1)
		}
	}
	for i, st := range steps {
		s := st.(map[string]any)
		target := fmt.Sprint(s["target"])
		ans, bad := "tapped "+target, false
		switch {
		case s["tool"] == "wait":
			if ans = "waited 0 s"; e.isCancelled(id) {
				ans, bad = "ERROR cancelled", true
			}
		case s["tool"] == "snapshot":
			ans = "screen\n1. tap (not a step of the batch"
		case strings.HasPrefix(target, "missing"):
			ans, bad = "ERROR nothing matches", true
		default:
			e.mu.Lock()
			e.taps = append(e.taps, target)
			e.mu.Unlock()
			if e.onStep != nil {
				e.onStep(target)
			}
		}
		lines = append(lines, fmt.Sprintf("%d. %s (5 ms): %s", i+1, s["tool"], ans))
		if bad {
			if failed++; a["stop_on_error"] != false {
				break
			}
		}
	}
	text, _ := json.Marshal(fmt.Sprintf("batch: %d of %d step(s) ran, %d failed (0.1 s)\n%s\nHome screen", len(lines), len(steps), failed, strings.Join(lines, "\n")))
	return fmt.Sprintf(`{"content":[{"type":"text","text":%s},{"type":"image","data":"x"}],"isError":%t}`, text, failed > 0 && a["stop_on_error"] != false)
}

func (e *batchEngine) start(t *testing.T) *X86Sim {
	t.Helper()
	e.cancelled, e.ended = map[int]bool{}, make(chan struct{})
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	http.DefaultTransport = engineTransport(func(r *http.Request) (*http.Response, error) {
		var msg struct {
			Method string
			ID     int
			Params struct {
				Name      string
				RequestID int
				Arguments map[string]any
			}
		}
		_ = json.NewDecoder(r.Body).Decode(&msg)
		reply := func(result string) (*http.Response, error) {
			h := http.Header{"Content-Type": {"application/json"}, "Mcp-Session-Id": {"s1"}}
			body := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":%s}`, msg.ID, result)
			return &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
		switch msg.Method {
		case "initialize":
			return reply(`{}`)
		case "notifications/cancelled":
			e.mu.Lock()
			e.cancelled[msg.Params.RequestID] = true
			e.mu.Unlock()
			fallthrough
		case "notifications/initialized":
			return &http.Response{StatusCode: 202, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
		case "tools/list":
			schema := `,"inputSchema":{"type":"object","properties":{"phone":{"type":"string"}}}}`
			tools := `{"name":"batch"` + schema + `,{"name":"tap"` + schema + `,{"name":"snapshot"` + schema
			if !e.noWait {
				tools += `,{"name":"wait"` + schema
			}
			return reply(`{"tools":[` + tools + `]}`)
		}
		if msg.Params.Arguments["phone"] != "s1" {
			t.Errorf("a batch for phone %v", msg.Params.Arguments["phone"])
		}
		e.mu.Lock()
		e.calls++
		e.afters = append(e.afters, msg.Params.Arguments["after"])
		e.mu.Unlock()
		// as x86sim: the batch runs on when its caller has gone
		done := make(chan string, 1)
		go func() {
			done <- e.run(msg.ID, msg.Params.Arguments)
			if e.isCancelled(msg.ID) {
				close(e.ended)
			}
		}()
		select {
		case res := <-done:
			return reply(res)
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	})
	x := NewX86Sim(nil, nil, "", time.Minute)
	x.Serve = &X86SimServe{URL: "http://engine.test", token: "test"}
	return x
}

func tapSteps(targets ...string) []any {
	var out []any
	for _, t := range targets {
		out = append(out, map[string]any{"tool": "tap", "target": t})
	}
	return out
}

func batchText(t *testing.T, r json.RawMessage, err error) (string, bool) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	var res struct {
		Content []struct{ Type, Text string }
		IsError bool
	}
	if err := json.Unmarshal(r, &res); err != nil || len(res.Content) == 0 {
		t.Fatalf("%s: %v", r, err)
	}
	return res.Content[0].Text, res.IsError
}

// A batch whose call ends (a person takes the device over, the agent leaves) stops after the step under way, whether
// it stops at failures or goes on, and with an x86sim that has no wait tool.
func TestX86SimBatchStopsWithItsCall(t *testing.T) {
	for name, c := range map[string]struct {
		noWait bool
		args   map[string]any
	}{
		"stops at a failure":  {},
		"goes on after one":   {args: map[string]any{"stop_on_error": false}},
		"an engine, no waits": {noWait: true},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			e := &batchEngine{noWait: c.noWait}
			x := e.start(t)
			e.onStep = func(target string) {
				if target != "b" {
					return
				}
				cancel()
				for i := 0; i < 500; i++ { // the tap under way ends after the cancellation arrived
					e.mu.Lock()
					n := len(e.cancelled)
					e.mu.Unlock()
					if n > 0 {
						return
					}
					time.Sleep(10 * time.Millisecond)
				}
				t.Error("x86sim was not told that the call ended")
			}
			args := map[string]any{"steps": tapSteps("a", "b", "c", "d")}
			for k, v := range c.args {
				args[k] = v
			}
			if _, err := x.CallDeviceTool(ctx, Device{ID: "s1"}, "batch", args); err == nil {
				t.Fatal("an ended call answered")
			}
			<-e.ended
			if got := e.tapped(); !slices.Equal(got, []string{"a", "b"}) {
				t.Fatalf("taps after the call ended: %v", got)
			}
		})
	}
}

// The caller sees x86sim's answer about its own steps: no waits, its own numbers, a snapshot's lines as they are.
func TestX86SimBatchAnswer(t *testing.T) {
	e := &batchEngine{}
	x := e.start(t)
	run := func(args map[string]any) (string, bool) {
		t.Helper()
		e.calls, e.afters, e.taps = 0, nil, nil
		r, err := x.CallDeviceTool(t.Context(), Device{ID: "s1"}, "batch", args)
		return batchText(t, r, err)
	}
	steps := append(tapSteps("a"), map[string]any{"tool": "snapshot"}, map[string]any{"tool": "tap", "target": "b"})
	text, isErr := run(map[string]any{"steps": steps, "after": "diff"})
	head, rest, _ := strings.Cut(text, "\n")
	if isErr || !strings.HasPrefix(head, "batch: 3 of 3 step(s) ran, 0 failed (") || e.calls != 1 || e.afters[0] != "diff" ||
		rest != "1. tap (5 ms): tapped a\n2. snapshot (5 ms): screen\n1. tap (not a step of the batch\n3. tap (5 ms): tapped b\nHome screen" {
		t.Fatalf("answer (%d calls, after %v): %s", e.calls, e.afters, text)
	}

	text, isErr = run(map[string]any{"steps": tapSteps("a", "missing", "b")})
	if !isErr || !strings.HasPrefix(text, "batch: 2 of 3 step(s) ran, 1 failed, stopped at the failure (") ||
		!strings.Contains(text, "\n2. tap (5 ms): ERROR nothing matches\n") || strings.Contains(text, "wait") {
		t.Fatalf("a failed step: %v %s", isErr, text)
	}

	text, isErr = run(map[string]any{"steps": tapSteps("a", "missing", "b"), "stop_on_error": false, "after": "diff"})
	if isErr || !strings.HasPrefix(text, "batch: 3 of 3 step(s) ran, 1 failed (") || !strings.Contains(text, "\n3. tap (5 ms): tapped b\n") ||
		!slices.Equal(e.afters, []any{"none", "none", "full"}) {
		t.Fatalf("going on after a failure (after %v): %v %s", e.afters, isErr, text)
	}

	// A step x86sim refuses: the caller's number, and what had run before it.
	bad := append(tapSteps("a", "b"), map[string]any{"tool": "tap", "bad": 1})
	if text, isErr = run(map[string]any{"steps": bad}); !isErr || !strings.HasPrefix(text, "tap (batch step 3): no argument") || !strings.Contains(text, "nothing ran") || len(e.taps) != 0 {
		t.Fatalf("a refused step: %v %s", isErr, text)
	}
	if text, isErr = run(map[string]any{"steps": bad, "stop_on_error": false}); !isErr || !strings.HasPrefix(text, "tap (batch step 3): no argument") ||
		strings.Contains(text, "nothing ran") || !strings.Contains(text, "before this, 2 of 3 step(s) ran:\n1. tap") {
		t.Fatalf("a refused step after others: %v %s", isErr, text)
	}

	// More steps than fit with the waits between them go in two parts; x86sim's own limit stays its own answer.
	var many []string
	for i := range 60 {
		many = append(many, fmt.Sprintf("t%d", i+1))
	}
	if text, isErr = run(map[string]any{"steps": tapSteps(many...)}); isErr || e.calls != 2 || !slices.Equal(e.taps, many) ||
		!strings.HasPrefix(text, "batch: 60 of 60 step(s) ran, 0 failed (") || !strings.Contains(text, "\n60. tap (5 ms): tapped t60\n") {
		t.Fatalf("60 steps (%d calls): %v %s", e.calls, isErr, text)
	}
}
