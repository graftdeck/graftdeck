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

const (
	launchScreen = `{"animating":true,"elements":[{"label":"7:14 AM","app":"com.apple.springboard","layer":"status"}]}`
	appOpening   = `{"animating":true,"elements":[{"label":"Tap me","app":"dev.graftdeck.helloagent","layer":"app"}]}`
	appOpen      = `{"animating":false,"elements":[{"label":"Tap me","app":"dev.graftdeck.helloagent","layer":"app"}]}`
)

// launchEngine is an x86sim MCP server whose snapshots go through screens (the last one stays) and that notes each call.
type launchEngine struct {
	mu      sync.Mutex
	noWait  bool
	screens []string
	onShot  func()
	calls   []string
}

func (e *launchEngine) start(t *testing.T) *X86Sim {
	t.Helper()
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	http.DefaultTransport = engineTransport(func(r *http.Request) (*http.Response, error) {
		var msg struct {
			Method string
			ID     int
			Params struct {
				Name      string
				Arguments map[string]any
			}
		}
		_ = json.NewDecoder(r.Body).Decode(&msg)
		if err := r.Context().Err(); err != nil {
			return nil, err
		}
		answer := func(result string) (*http.Response, error) {
			h := http.Header{"Content-Type": {"application/json"}, "Mcp-Session-Id": {"s1"}}
			return &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":%s}`, msg.ID, result)))}, nil
		}
		switch msg.Method {
		case "tools/list":
			var tools []string
			for _, n := range []string{"app_launch", "batch", "expect", "snapshot", "swipe", "tap", "wait"} {
				if n != "wait" || !e.noWait {
					tools = append(tools, `{"name":"`+n+`","inputSchema":{"type":"object","properties":{"phone":{"type":"string"}}}}`)
				}
			}
			return answer(`{"tools":[` + strings.Join(tools, ",") + `]}`)
		case "tools/call":
		case "initialize":
			return answer(`{}`)
		default:
			return &http.Response{StatusCode: 202, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		a := msg.Params.Arguments
		call := msg.Params.Name
		switch {
		case call == "wait":
			call = fmt.Sprintf("wait still=%v", a["still"])
		case call == "batch":
			var lines []string
			for i, st := range a["steps"].([]any) {
				tool := st.(map[string]any)["tool"].(string)
				lines, call = append(lines, fmt.Sprintf("%d. %s (5 ms): done", i+1, tool)), call+" "+tool
			}
			e.calls = append(e.calls, call)
			text, _ := json.Marshal(fmt.Sprintf("batch: %d of %d step(s) ran, 0 failed (0.1 s)\n%s", len(lines), len(lines), strings.Join(lines, "\n")))
			return answer(`{"content":[{"type":"text","text":` + string(text) + `}]}`)
		}
		e.calls = append(e.calls, call)
		if call == "snapshot" {
			s := e.screens[0]
			if len(e.screens) > 1 {
				e.screens = e.screens[1:]
			}
			if e.onShot != nil {
				e.onShot()
			}
			return answer(`{"content":[],"structuredContent":` + s + `}`)
		}
		return answer(`{"content":[{"type":"text","text":"ok"}]}`)
	})
	x := NewX86Sim([]string{"true"}, nil, "", time.Minute)
	x.Serve = &X86SimServe{URL: "http://engine.test", token: "test"}
	return x
}

func (e *launchEngine) took() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	calls := e.calls
	e.calls = nil
	return strings.Join(calls, ", ")
}

func fastLaunchSettle(t *testing.T, settle time.Duration) {
	t.Helper()
	s, p := x86simLaunchSettle, x86simLaunchPoll
	t.Cleanup(func() { x86simLaunchSettle, x86simLaunchPoll = s, p })
	x86simLaunchSettle, x86simLaunchPoll = settle, 5*time.Millisecond
}

// iOS gives touches to SpringBoard until an app's launch transition has ended, so the first touch after a launch waits
// for the app's elements, then for a still screen; later touches, and calls that touch nothing, do not wait.
func TestX86SimFirstTouchWaitsForTheLaunch(t *testing.T) {
	fastLaunchSettle(t, 20*time.Second)
	d := Device{ID: "s1"}
	settled := []string{launchScreen, appOpening, appOpen}
	const waited = "snapshot, snapshot, snapshot, wait still=true, "
	call := func(t *testing.T, x *X86Sim, tool string, args map[string]any) string {
		t.Helper()
		r, err := x.CallDeviceTool(t.Context(), d, tool, args)
		text, _ := batchText(t, r, err)
		return text
	}
	t.Run("launched by Graftdeck", func(t *testing.T) {
		e := &launchEngine{screens: settled}
		x := e.start(t)
		call(t, x, "tap", nil)
		if got := e.took(); got != "tap" {
			t.Fatalf("a tap without a launch: %s", got)
		}
		if err := x.Launch(t.Context(), d, "dev.graftdeck.helloagent"); err != nil {
			t.Fatal(err)
		}
		call(t, x, "expect", nil)
		if got := e.took(); got != "expect" {
			t.Fatalf("a look after the launch: %s", got)
		}
		call(t, x, "tap", nil)
		if got := e.took(); got != waited+"tap" {
			t.Fatalf("the first tap after the launch: %s", got)
		}
		call(t, x, "swipe", nil)
		if got := e.took(); got != "swipe" {
			t.Fatalf("the second touch: %s", got)
		}
	})
	t.Run("another phone's launch", func(t *testing.T) {
		e := &launchEngine{screens: settled}
		x := e.start(t)
		if err := x.Launch(t.Context(), Device{ID: "s2"}, "dev.graftdeck.helloagent"); err != nil {
			t.Fatal(err)
		}
		call(t, x, "tap", nil)
		if got := e.took(); got != "tap" {
			t.Fatalf("calls: %s", got)
		}
	})
	t.Run("a failed launch", func(t *testing.T) {
		e := &launchEngine{screens: settled}
		x := e.start(t)
		x.Command = []string{"false"}
		if err := x.Launch(t.Context(), d, "dev.graftdeck.helloagent"); err == nil {
			t.Fatal("the launch did not fail")
		}
		call(t, x, "tap", nil)
		if got := e.took(); got != "tap" {
			t.Fatalf("calls: %s", got)
		}
	})
	t.Run("launched by the device tool, no wait tool", func(t *testing.T) {
		e := &launchEngine{screens: settled, noWait: true}
		x := e.start(t)
		call(t, x, "app_launch", nil)
		call(t, x, "tap", nil)
		if got := e.took(); got != "app_launch, snapshot, snapshot, snapshot, tap" {
			t.Fatalf("calls: %s", got)
		}
	})
	t.Run("in a batch", func(t *testing.T) {
		e := &launchEngine{screens: settled}
		x := e.start(t)
		step := func(tool string) any { return map[string]any{"tool": tool} }
		text := call(t, x, "batch", map[string]any{"steps": []any{step("tap"), step("app_launch"), step("expect"), step("tap")}})
		if got := e.took(); got != "batch tap wait app_launch, "+waited+"batch expect wait tap" {
			t.Fatalf("calls: %s", got)
		}
		_, lines, _ := strings.Cut(text, "\n")
		if !strings.HasPrefix(text, "batch: 4 of 4 step(s) ran, 0 failed (") ||
			lines != "1. tap (5 ms): done\n2. app_launch (5 ms): done\n3. expect (5 ms): done\n4. tap (5 ms): done" {
			t.Fatalf("answer: %s", text)
		}
		call(t, x, "app_launch", nil)
		e.screens = slices.Clone(settled)
		call(t, x, "batch", map[string]any{"steps": []any{step("tap")}})
		if got := e.took(); got != "app_launch, "+waited+"batch tap" {
			t.Fatalf("a batch after a launch: %s", got)
		}
	})
	t.Run("an ended call", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		e := &launchEngine{screens: []string{launchScreen}, onShot: cancel}
		x := e.start(t)
		call(t, x, "app_launch", nil)
		if _, err := x.CallDeviceTool(ctx, d, "tap", nil); err == nil {
			t.Fatal("an ended call tapped")
		}
		if got := e.took(); strings.Contains(got, "tap") {
			t.Fatalf("calls: %s", got)
		}
		e.screens, e.onShot = slices.Clone(settled), nil
		call(t, x, "tap", nil)
		if got := e.took(); got != waited+"tap" {
			t.Fatalf("the tap after the ended one: %s", got)
		}
	})
}

// A game or a video never stands still, and an app may show no elements at all: its first touch comes late, not never.
func TestX86SimFirstTouchGoesOutWhenTheAppNeverSettles(t *testing.T) {
	fastLaunchSettle(t, 150*time.Millisecond)
	e := &launchEngine{screens: []string{appOpening}}
	x := e.start(t)
	if _, err := x.CallDeviceTool(t.Context(), Device{ID: "s1"}, "app_launch", nil); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := x.CallDeviceTool(t.Context(), Device{ID: "s1"}, "tap", nil); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took < 100*time.Millisecond || took > 10*time.Second {
		t.Fatalf("the tap waited %s", took)
	}
	if got := e.took(); !strings.HasPrefix(got, "app_launch, snapshot, snapshot") || !strings.HasSuffix(got, "snapshot, tap") {
		t.Fatalf("calls: %s", got)
	}
}
