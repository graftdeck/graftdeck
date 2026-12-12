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
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/graftdeck/graftdeck/internal/logx"
)

// Option changes what New builds.
type Option func(*options)

const DefaultLogPathBytes = 256
const DefaultErrorKeys = 256
const DefaultErrorInterval = time.Minute

type options struct {
	viewer               Viewer
	pathBytes, errorKeys int
	errorInterval        time.Duration
}

func WithErrorLog(pathBytes, keys int, interval time.Duration) Option {
	return func(o *options) { o.pathBytes, o.errorKeys, o.errorInterval = pathBytes, keys, interval }
}

// WithViewer also serves Graftdeck's own device viewer under v.Path (see Viewer). A path that cannot be one is
// reported in the log and leaves the relay without a viewer.
func WithViewer(v Viewer) Option { return func(o *options) { o.viewer = v } }

// New returns a handler that relays every request to target and lets only frameAncestors frame its pages.
func New(target *url.URL, frameAncestors []string, opts ...Option) http.Handler {
	l := logx.For("relay")
	o := options{pathBytes: DefaultLogPathBytes, errorKeys: DefaultErrorKeys, errorInterval: DefaultErrorInterval}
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
		r.Header.Del("Clear-Site-Data")
		Reframe(r.Header, frameAncestors)
		DropPanelSetCookies(r.Header)
		return nil
	}
	var mu sync.Mutex
	recent := map[[3]string]time.Time{}
	p.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		path := shortPath(r.URL.Path, o.pathBytes)
		key := [3]string{r.Method, path, err.Error()}
		mu.Lock()
		now := time.Now()
		logIt := now.Sub(recent[key]) >= o.errorInterval
		if logIt {
			if _, ok := recent[key]; !ok && len(recent) >= o.errorKeys {
				for k := range recent {
					delete(recent, k)
					break
				}
			}
			recent[key] = now
		}
		mu.Unlock()
		if logIt {
			l.Warn("relay failed", "event", "relay.error", "method", r.Method, "path", path, "err", key[2])
		}
		http.Error(w, "the device server does not answer", http.StatusBadGateway)
	}
	h := logRequests(l, p, o.pathBytes)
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

var frameAncestorOrigin = regexp.MustCompile(`^(?i:http)[sS]?://[a-zA-Z0-9-]+(?:\.[a-zA-Z0-9-]+)*\.?(?::[0-9]+)?$`)

// FrameAncestorSources keeps HTTP(S) origins that can be serialized as CSP host sources, plus 'self' for
// same-origin relays. CSP's host grammar excludes IPv6 literals, even when they are valid browser origins.
func FrameAncestorSources(origins []string) []string {
	var sources []string
	for _, origin := range origins {
		if origin == "'self'" || frameAncestorOrigin.MatchString(origin) {
			sources = append(sources, origin)
		}
	}
	return sources
}

func frameAncestorsDirective(origins []string) string {
	if sources := FrameAncestorSources(origins); len(sources) > 0 {
		return "frame-ancestors " + strings.Join(sources, " ")
	}
	return "frame-ancestors 'none'"
}

// Reframe drops X-Frame-Options and sets frame-ancestors in Content-Security-Policy to the given origins (keeping the
// policy's other directives). With no origins it leaves a policy that allows no framing at all.
func Reframe(h http.Header, origins []string) {
	h.Del("X-Frame-Options")
	fa := frameAncestorsDirective(origins)
	policies := h.Values("Content-Security-Policy")
	h.Del("Content-Security-Policy")
	if len(policies) == 0 {
		h.Set("Content-Security-Policy", fa)
	}
	for _, header := range policies {
		parts := strings.Split(header, ",")
		for i, policy := range parts {
			parts[i] = reframePolicy(policy, fa)
		}
		h.Add("Content-Security-Policy", strings.Join(parts, ", "))
	}
}

func reframePolicy(csp, fa string) string {
	var out []string
	replaced := false
	for _, d := range strings.Split(csp, ";") {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		if strings.EqualFold(strings.Fields(d)[0], "frame-ancestors") {
			d, replaced = fa, true
		}
		out = append(out, d)
	}
	if !replaced {
		out = append(out, fa)
	}
	return strings.Join(out, "; ")
}

func shortPath(path string, limit int) string {
	if len(path) > limit {
		return strings.Clone(strings.ToValidUTF8(path[:limit], ""))
	}
	return path
}

// logRequests records each relayed request without its query (tokens travel there).
func logRequests(l *slog.Logger, h http.Handler, pathBytes int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		h.ServeHTTP(w, r)
		if r.Header.Get("Upgrade") != "" || strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/mcp" {
			l.Debug("relayed", "event", "relay.request", "method", r.Method, "path", shortPath(r.URL.Path, pathBytes), "upgrade", r.Header.Get("Upgrade"), logx.Since(start))
		}
	})
}
