// Package relay passes the backend's own device UI (x86sim serve: live screen, touch, keys, buttons, its MCP endpoint
// for agents) through Graftdeck, so the panel can show a session's screen inside its own page.
//
// x86sim's pages refuse to be framed (X-Frame-Options: DENY, Content-Security-Policy frame-ancestors 'none'). The relay
// drops X-Frame-Options and sets frame-ancestors to the panel's origin only, so no other page can frame the screen.
// Everything else passes through unchanged: paths, the Host header (x86sim compares it with Origin), cookies, x86sim's
// own token checks and WebSocket upgrades (the H.264/JPEG stream and the input channel).
package relay

import (
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"graftdeck/internal/logx"
)

// New returns a handler that relays every request to target and lets only frameAncestors frame its pages.
func New(target *url.URL, frameAncestors []string) http.Handler {
	l := logx.For("relay")
	p := httputil.NewSingleHostReverseProxy(target)
	p.FlushInterval = -1 // stream answers (server-sent events, MCP's event stream) without buffering
	p.ModifyResponse = func(r *http.Response) error {
		Reframe(r.Header, frameAncestors)
		return nil
	}
	p.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		l.Warn("relay failed", "event", "relay.error", "method", r.Method, "path", r.URL.Path, "err", err.Error())
		http.Error(w, "the device server does not answer: "+err.Error(), http.StatusBadGateway)
	}
	return logRequests(l, p)
}

// Reframe drops X-Frame-Options and sets frame-ancestors in Content-Security-Policy to the given origins (keeping the
// policy's other directives). With no origins it leaves a policy that allows no framing at all.
func Reframe(h http.Header, origins []string) {
	h.Del("X-Frame-Options")
	fa := "frame-ancestors 'none'"
	if len(origins) > 0 {
		fa = "frame-ancestors " + strings.Join(origins, " ")
	}
	csp := h.Get("Content-Security-Policy")
	if csp == "" {
		h.Set("Content-Security-Policy", fa)
		return
	}
	var out []string
	replaced := false
	for _, d := range strings.Split(csp, ";") {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		if name, _, _ := strings.Cut(d, " "); strings.EqualFold(name, "frame-ancestors") {
			d, replaced = fa, true
		}
		out = append(out, d)
	}
	if !replaced {
		out = append(out, fa)
	}
	h.Set("Content-Security-Policy", strings.Join(out, "; "))
}

// logRequests records each relayed request without its query (tokens travel there).
func logRequests(l *slog.Logger, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		h.ServeHTTP(w, r)
		if r.Header.Get("Upgrade") != "" || strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/mcp" {
			l.Debug("relayed", "event", "relay.request", "method", r.Method, "path", r.URL.Path, "upgrade", r.Header.Get("Upgrade"), logx.Since(start))
		}
	})
}
