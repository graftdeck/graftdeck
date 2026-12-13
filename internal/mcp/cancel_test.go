package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/identity"
)

// stdioPipe runs ServeStdio on pipes: send writes one line to it, lines yields what it writes, finish ends its input
// and returns ServeStdio's error and the lines not read yet.
func stdioPipe(t *testing.T, s *Server) (send func(string), lines <-chan string, finish func() (error, []string)) {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := s.ServeStdio(context.Background(), inR, outW, identity.Principal{Kind: "local", Org: "o1", Role: identity.Admin, Via: "stdio"}, "o1")
		outW.Close()
		done <- err
	}()
	out := make(chan string, 64)
	go func() {
		sc := bufio.NewScanner(outR)
		for sc.Scan() {
			out <- sc.Text()
		}
		close(out)
	}()
	send = func(line string) {
		if _, err := inW.Write([]byte(line + "\n")); err != nil {
			t.Error(err)
		}
	}
	finish = func() (error, []string) {
		inW.Close()
		var rest []string
		for l := range out {
			rest = append(rest, l)
		}
		select {
		case err := <-done:
			return err, rest
		case <-time.After(5 * time.Second):
			t.Fatal("ServeStdio did not end with its input")
			return nil, nil
		}
	}
	return send, out, finish
}

func lineID(t *testing.T, line string) any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(line), &m); err != nil {
		t.Fatalf("output line %q: %v", line, err)
	}
	return m["id"]
}

// notifications/cancelled on stdio stops the running call: its context ends and it gets no answer, while the next
// request is answered. An id of another type ("5" for 5) names another request.
func TestStdioCancelStopsTheRunningCall(t *testing.T) {
	s, lt := eraServer(t)
	logged := logTo(s)
	send, lines, finish := stdioPipe(t, s)
	send(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"session_run","arguments":{},"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}`)
	<-lt.started
	send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"5"}}`)
	select {
	case err := <-lt.ended:
		t.Fatalf("a cancellation of request \"5\" stopped request 5: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":5,"reason":"the user pressed Esc"}}`)
	select {
	case err := <-lt.ended:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the call ended with %v, want its context cancelled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the cancelled call kept running")
	}
	send(`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"whoami"}}`)
	select {
	case l := <-lines:
		if lineID(t, l) != 6.0 || !strings.Contains(l, `"text":"stdio"`) {
			t.Fatalf("the first answer after the cancellation: %s", l)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no answer after the cancellation")
	}
	err, rest := finish()
	if err != nil || len(rest) != 0 {
		t.Fatalf("ServeStdio %v; more output %q", err, rest)
	}
	if !strings.Contains(logged.String(), `event=mcp.cancel client=stdio`) || !strings.Contains(logged.String(), `reason="the user pressed Esc"`) {
		t.Fatalf("the cancellation is not in the log:\n%s", logged.String())
	}
}

// A request still waiting behind a running call is dropped when cancelled: it never runs and is not answered.
func TestStdioCancelDropsAQueuedCall(t *testing.T) {
	s, lt := eraServer(t)
	var counted atomic.Int32
	s.Add(Tool{Name: "count", ReadOnly: true, Schema: Object(map[string]any{}), Run: func(context.Context, Caller, map[string]any) ([]Content, error) {
		counted.Add(1)
		return []Content{Text("counted")}, nil
	}})
	send, _, finish := stdioPipe(t, s)
	send(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"session_run"}}`)
	<-lt.started
	send(`{"jsonrpc":"2.0","id":"two","method":"tools/call","params":{"name":"count"}}`)
	send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"two"}}`)
	send(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"count"}}`)
	time.Sleep(50 * time.Millisecond) // the reader has taken all three lines while call 1 still runs
	close(lt.release)
	err, out := finish()
	if err != nil || len(out) != 2 || lineID(t, out[0]) != 1.0 || lineID(t, out[1]) != 3.0 || counted.Load() != 1 {
		t.Fatalf("ServeStdio %v, answers %q, count ran %d times (want calls 1 and 3 answered, count once)", err, out, counted.Load())
	}
}

// Ids past 2^53 are distinct requests even where float64 cannot tell them apart: cancelling 9007199254740993 stops that
// call, and 9007199254740992, which waits behind it, still runs and is answered.
func TestStdioCancelKeysLargeIdsExactly(t *testing.T) {
	s, lt := eraServer(t)
	var counted atomic.Int32
	s.Add(Tool{Name: "count", ReadOnly: true, Schema: Object(map[string]any{}), Run: func(context.Context, Caller, map[string]any) ([]Content, error) {
		counted.Add(1)
		return []Content{Text("counted")}, nil
	}})
	send, _, finish := stdioPipe(t, s)
	send(`{"jsonrpc":"2.0","id":9007199254740993,"method":"tools/call","params":{"name":"session_run"}}`)
	<-lt.started
	send(`{"jsonrpc":"2.0","id":9007199254740992,"method":"tools/call","params":{"name":"count"}}`)
	send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":9007199254740993}}`)
	select {
	case err := <-lt.ended:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the call ended with %v, want its context cancelled", err)
		}
	case <-time.After(2 * time.Second):
		close(lt.release)
		t.Fatal("cancelling 9007199254740993 did not stop it")
	}
	err, out := finish()
	if err != nil || len(out) != 1 || !strings.Contains(out[0], `"id":9007199254740992,`) || counted.Load() != 1 {
		t.Fatalf("ServeStdio %v, answers %q, count ran %d times (want only 9007199254740992 answered, count once)", err, out, counted.Load())
	}
}
