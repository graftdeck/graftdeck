package backend

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// biometricEngine is an x86sim MCP server whose phone shows the Face ID prompt from the promptAt-th snapshot on
// (0: never). It records the order of the tool calls.
type biometricEngine struct {
	mu        sync.Mutex
	promptAt  int
	label     string
	failing   bool // every snapshot answers an error
	snapshots int
	calls     []string
}

func (e *biometricEngine) serve(t *testing.T) {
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
		reply := func(result string) (*http.Response, error) {
			h := http.Header{"Content-Type": {"application/json"}, "Mcp-Session-Id": {"s1"}}
			body := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":%s}`, msg.ID, result)
			return &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
		switch msg.Method {
		case "initialize":
			return reply(`{}`)
		case "notifications/initialized":
			return &http.Response{StatusCode: 202, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
		case "tools/list":
			phone := `{"type":"object","properties":{"phone":{"type":"string"},"action":{"type":"string"}}}`
			return reply(`{"tools":[{"name":"sim_biometric","inputSchema":` + phone + `},{"name":"snapshot","inputSchema":` + phone + `}]}`)
		case "tools/call":
			e.mu.Lock()
			defer e.mu.Unlock()
			if msg.Params.Arguments["phone"] != "s1" {
				t.Errorf("%s for phone %v", msg.Params.Name, msg.Params.Arguments["phone"])
			}
			switch msg.Params.Name {
			case "snapshot":
				e.snapshots++
				e.calls = append(e.calls, "snapshot")
				if e.failing {
					return reply(`{"content":[{"type":"text","text":"no answer"}],"isError":true}`)
				}
				els := `{"role":"text","label":"Locked","app":"dev.graftdeck.helloagent","layer":"app"}`
				if e.promptAt > 0 && e.snapshots >= e.promptAt {
					els += `,{"role":"text","label":"` + e.label + `","app":"com.apple.springboard","layer":"overlay"}`
				}
				return reply(`{"content":[],"structuredContent":{"schema":1,"phone":"s1","front":["dev.graftdeck.helloagent"],"elements":[` + els + `]}}`)
			case "sim_biometric":
				e.calls = append(e.calls, "sim_biometric "+fmt.Sprint(msg.Params.Arguments["action"]))
				return reply(`{"content":[{"type":"text","text":"ok"}]}`)
			}
		}
		t.Errorf("unexpected MCP call %s %s", msg.Method, msg.Params.Name)
		return reply(`{}`)
	})
}

func (e *biometricEngine) recorded() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.calls...)
}

// x86sim drops a Face ID or Touch ID answer sent before its prompt is up (a match 2 s after the app's tap, 4 of 4 on
// the Windows test PC), so a match or no-match waits until a snapshot shows the prompt; without one it still goes out
// when the wait ends, and other actions do not wait.
func TestX86SimBiometricAnswerWaitsForThePrompt(t *testing.T) {
	wait, poll := x86simBiometricPromptWait, x86simBiometricPromptPoll
	t.Cleanup(func() { x86simBiometricPromptWait, x86simBiometricPromptPoll = wait, poll })
	x86simBiometricPromptWait, x86simBiometricPromptPoll = 2*time.Second, 10*time.Millisecond
	call := func(e *biometricEngine, action string) (time.Duration, []string) {
		t.Helper()
		x := NewX86Sim(nil, nil, "", time.Minute)
		x.Serve = &X86SimServe{URL: "http://engine.test", token: "test"}
		e.serve(t)
		start := time.Now()
		if _, err := x.CallDeviceTool(context.Background(), Device{ID: "s1"}, "sim_biometric", map[string]any{"action": action, "kind": "face"}); err != nil {
			t.Fatal(err)
		}
		return time.Since(start), e.recorded()
	}

	for _, label := range []string{"Face ID", "Touch ID"} {
		_, calls := call(&biometricEngine{promptAt: 3, label: label}, "match")
		if strings.Join(calls, ",") != "snapshot,snapshot,snapshot,sim_biometric match" {
			t.Fatalf("%s: the match did not wait for the prompt: %v", label, calls)
		}
	}
	if _, calls := call(&biometricEngine{promptAt: 1, label: "Face ID"}, "nomatch"); strings.Join(calls, ",") != "snapshot,sim_biometric nomatch" {
		t.Fatalf("a no-match with the prompt up: %v", calls)
	}
	took, calls := call(&biometricEngine{}, "match")
	if took < x86simBiometricPromptWait || calls[len(calls)-1] != "sim_biometric match" || len(calls) < 3 {
		t.Fatalf("without a prompt the match must still go out when the wait ends: took %s, %v", took, calls)
	}
	if _, calls := call(&biometricEngine{promptAt: 1, label: "Face ID"}, "enroll"); strings.Join(calls, ",") != "sim_biometric enroll" {
		t.Fatalf("an enrollment waited for a prompt: %v", calls)
	}

	// A wait that never sees the prompt says whether its snapshots failed (the log's snapshots and snapshot_err).
	x86simBiometricPromptWait = 200 * time.Millisecond
	for _, e := range []*biometricEngine{{}, {failing: true}} {
		x := NewX86Sim(nil, nil, "", time.Minute)
		x.Serve = &X86SimServe{URL: "http://engine.test", token: "test"}
		e.serve(t)
		w := x.awaitBiometricPrompt(context.Background(), "s1")
		if w.shown || w.snapshots < 2 || w.waited < x86simBiometricPromptWait || (w.lastErr != nil) != e.failing {
			t.Fatalf("failing=%t: %+v", e.failing, w)
		}
	}
}
