package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"math/big"
	"strings"
	"sync"
	"sync/atomic"
)

// On stdio a client cancels a request with notifications/cancelled naming its id: there is no per-request stream to
// close. The server should stop the work and must not send anything more for it (2026-07-28
// basic/transports/stdio.mdx "Cancellation", basic/patterns/cancellation.mdx; the same rule since 2024-11-05's
// utilities/cancellation). Over Streamable HTTP closing the request's stream is the cancellation, and the call's
// context already ends with it.

// stdioQueue is how many messages ServeStdio reads ahead while a call runs. The reader must keep reading to see a
// cancellation; past this many waiting calls it waits too.
const stdioQueue = 256

type queuedCall struct {
	line   []byte
	ctx    context.Context
	stop   context.CancelFunc
	flight *inflight // nil for a notification
}

// inflight is a request read from stdio that has not been answered yet.
type inflight struct {
	key       string
	stop      context.CancelFunc
	cancelled atomic.Bool
	reason    string // the client's, set with cancelled under inflights.mu
}

func (f *inflight) wasCancelled() bool { return f != nil && f.cancelled.Load() }

type inflights struct {
	mu sync.Mutex
	m  map[string]*inflight
}

// messageHead reads a line's id (as idKey) and whether it is a notifications/cancelled.
func messageHead(line []byte) (id string, cancel bool) {
	var head struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	if json.Unmarshal(line, &head) != nil {
		return "", false
	}
	return idKey(head.ID), len(head.ID) == 0 && head.Method == "notifications/cancelled"
}

// idKey names a request id as JSON-RPC compares them (1 and "1" are different ids); "" for none or an invalid one. A
// number is canonicalized exactly without float64, so equivalent forms (1e3, 1000, 1000.0) share a key while adjacent
// large integers past 2^53 (9007199254740992 and 9007199254740993) stay distinct.
func idKey(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v any
	if d.Decode(&v) != nil {
		return ""
	}
	switch v := v.(type) {
	case string:
		return "s" + v
	case json.Number:
		return "n" + canonicalNumber(v.String())
	}
	return ""
}

// canonicalNumber puts a valid JSON number in a unique exact form: "0" for every zero (-0, 0.0, 0e5), otherwise
// "[-]digits e scale" where digits has no leading or trailing zeros and scale is exact via math/big. This matches
// every equivalent spelling without expanding large exponents or losing precision in float64.
func canonicalNumber(s string) string {
	orig := s
	neg := false
	if strings.HasPrefix(s, "-") {
		neg = true
		s = s[1:]
	}
	mantissa, expPart := s, ""
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		mantissa, expPart = s[:i], s[i+1:]
	}
	intPart, fracPart, _ := strings.Cut(mantissa, ".")
	digits := strings.TrimLeft(intPart+fracPart, "0")
	if digits == "" {
		return "0"
	}
	trimmed := strings.TrimRight(digits, "0")
	scale := new(big.Int)
	if expPart != "" {
		if _, ok := scale.SetString(expPart, 10); !ok {
			return orig
		}
	}
	scale.Add(scale, big.NewInt(int64(len(digits)-len(trimmed)-len(fracPart))))
	if neg {
		return "-" + trimmed + "e" + scale.String()
	}
	return trimmed + "e" + scale.String()
}

// add registers a request so that a later notifications/cancelled finds it (nil for a message without an id).
func (t *inflights) add(key string, stop context.CancelFunc) *inflight {
	if key == "" {
		return nil
	}
	f := &inflight{key: key, stop: stop}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.m == nil {
		t.m = map[string]*inflight{}
	}
	t.m[key] = f
	return f
}

// cancel stops the call a notifications/cancelled names, if it is still running or waiting. One for an unknown or
// finished request, or a malformed one, is ignored (cancellation.mdx "Error Handling").
func (t *inflights) cancel(line []byte) {
	var n struct {
		Params struct {
			RequestID json.RawMessage `json:"requestId"`
			Reason    string          `json:"reason"`
		} `json:"params"`
	}
	if json.Unmarshal(line, &n) != nil {
		return
	}
	t.mu.Lock()
	f := t.m[idKey(n.Params.RequestID)]
	if f != nil && !f.cancelled.Load() {
		f.reason = n.Params.Reason
		f.cancelled.Store(true)
	}
	t.mu.Unlock()
	if f != nil {
		f.stop()
	}
}

// done forgets a call that has ended; it returns the client's reason when the call was cancelled.
func (t *inflights) done(f *inflight) string {
	if f == nil {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.m[f.key] == f {
		delete(t.m, f.key)
	}
	return f.reason
}

func (s *Server) logCancel(c *Caller, reason string) {
	s.log.Info("call cancelled", "event", "mcp.cancel", "client", c.Client, "agent", c.Name(), "org", c.P.Org, "transport", c.Transport,
		"reason", s.clientInfo(reason))
}
