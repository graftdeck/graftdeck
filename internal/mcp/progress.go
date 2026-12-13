package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"
)

// DefaultProgressEvery is how often a tool call that is still running tells a client that asked for progress
// (params._meta.progressToken) that it is alive. Claude Code 2.1 ends a Streamable HTTP tool call that sends nothing
// for 60 s with "The operation timed out" (a stub server, 13 Dec 2026); builds and test runs take minutes.
const DefaultProgressEvery = 15 * time.Second

// progressSink sends one notifications/progress message to the client of the request being answered.
type progressSink func(msg []byte) error

type progressKey struct{}

func withProgressSink(ctx context.Context, sink progressSink) context.Context {
	return context.WithValue(ctx, progressKey{}, sink)
}

func (s *Server) progressEvery() time.Duration {
	if s.ProgressEvery > 0 {
		return s.ProgressEvery
	}
	return DefaultProgressEvery
}

// startProgress sends a progress notification for the call every progressEvery while it runs, when the client gave a
// progress token and the transport can send notifications. stop ends it and returns once no notification is being
// written, so none follows the answer.
func (s *Server) startProgress(ctx context.Context, token json.RawMessage, tool string) (stop func()) {
	sink, _ := ctx.Value(progressKey{}).(progressSink)
	if sink == nil || len(token) == 0 || string(token) == "null" {
		return func() {}
	}
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		start := time.Now()
		t := time.NewTicker(s.progressEvery())
		defer t.Stop()
		for k := 1; ; k++ {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-t.C:
			}
			msg, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "notifications/progress", "params": map[string]any{
				"progressToken": token, "progress": k,
				"message": fmt.Sprintf("%s is still running (%s)", tool, time.Since(start).Round(time.Second))}})
			if err := sink(msg); err != nil {
				return // the client is gone; the call itself sees its context end
			}
		}
	}()
	return func() {
		close(done)
		wg.Wait()
	}
}
