// Package relay passes the backend's own device UI (x86sim serve: live screen, touch, keys, buttons, its MCP endpoint
// for agents) through Graftdeck, so the panel can show a session's screen inside its own page.
//
// x86sim's pages refuse to be framed (X-Frame-Options: DENY, Content-Security-Policy frame-ancestors 'none'). The relay
// drops X-Frame-Options and sets frame-ancestors to the panel's origin only, so no other page can frame the screen.
// Everything else passes through unchanged: paths, the Host header (x86sim compares it with Origin), cookies, x86sim's
// own token checks and WebSocket upgrades (the H.264/JPEG stream and the input channel).
//
// One path is the relay's own: Graftdeck's device viewer (viewer.go), a page that shows one device's screen without
// x86sim's page around it.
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

// Option changes what New builds.
type Option func(*options)

type options struct{ viewer Viewer }

// WithViewer also serves Graftdeck's own device viewer under v.Path (see Viewer). A path that cannot be one is
// reported in the log and leaves the relay without a viewer.
func WithViewer(v Viewer) Option { return func(o *options) { o.viewer = v } }

// New returns a handler that relays every request to target and lets only frameAncestors frame its pages.
func New(target *url.URL, frameAncestors []string, opts ...Option) http.Handler {
	l := logx.For("relay")
	var o options
	for _, f := range opts {
		f(&o)
	}
	p := httputil.NewSingleHostReverseProxy(target)
	p.FlushInterval = -1 // stream answers (server-sent events, MCP's event stream) without buffering
	direct := p.Director
	p.Director = func(r *http.Request) {
		direct(r)
		DropPanelCookies(r.Header)
	}
	p.ModifyResponse = func(r *http.Response) error {
		Reframe(r.Header, frameAncestors)
		DropPanelSetCookies(r.Header)
		return nil
	}
	p.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		l.Warn("relay failed", "event", "relay.error", "method", r.Method, "path", r.URL.Path, "err", err.Error())
		http.Error(w, "the device server does not answer", http.StatusBadGateway)
	}
	h := logRequests(l, p)
	if o.viewer.Path == "" {
		return h
	}
	vw, err := newViewer(target, frameAncestors, o.viewer, l)
	if err != nil {
		l.Warn("no device viewer", "event", "relay.viewer", "path", o.viewer.Path, "err", err.Error())
		return h
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if vw.owns(r.URL.Path) {
			vw.ServeHTTP(w, r)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// PanelCookie is the prefix of the panel's own cookies. Browsers send a host's cookies to every port of it, so the
// relay (another port of the panel's host) receives the panel's sign-in cookie with each request.
const PanelCookie = "graftdeck_"

// DropPanelCookies removes the panel's cookies from a request before it goes to the device server: that server is an
// engine's, and a panel sign-in is not its to see.
func DropPanelCookies(h http.Header) {
	all := h.Values("Cookie")
	if len(all) == 0 {
		return
	}
	h.Del("Cookie")
	for _, line := range all {
		keep := []string{}
		for _, c := range strings.Split(line, ";") {
			if name, _, _ := strings.Cut(strings.TrimSpace(c), "="); name != "" && !strings.HasPrefix(name, PanelCookie) {
				keep = append(keep, strings.TrimSpace(c))
			}
		}
		if len(keep) > 0 {
			h.Add("Cookie", strings.Join(keep, "; "))
		}
	}
}

// DropPanelSetCookies removes a device server's cookies that carry the panel's names: on the same host they would
// replace the panel's own sign-in.
func DropPanelSetCookies(h http.Header) {
	all := h.Values("Set-Cookie")
	if len(all) == 0 {
		return
	}
	h.Del("Set-Cookie")
	for _, c := range all {
		if name, _, _ := strings.Cut(strings.TrimSpace(c), "="); !strings.HasPrefix(name, PanelCookie) {
			h.Add("Set-Cookie", c)
		}
	}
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
