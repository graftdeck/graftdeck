// Package panel is Graftdeck's control panel: the one place the person who installed Graftdeck manages everything. It shows
// and drives sessions (live screen with touch, apps, timeline of every step an agent or a person took, logs, media),
// every backend's simulators and hosted macOS, the agents connected through the backends' MCP servers, the Xcode
// versions and runtimes, Graftdeck's own log, and its configuration (edited and validated here).
//
// Access needs the token in <home>/panel.token (made on first start). Actions (POST, PUT) also need the browser's
// Origin to be the panel's own (panel.public_url): another page on the same machine cannot act through the cookie.
package panel

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"graftdeck/internal/backend"
	"graftdeck/internal/hoststat"
	"graftdeck/internal/logx"
	"graftdeck/internal/mcp"
	"graftdeck/internal/session"
	"graftdeck/internal/store"
	"graftdeck/internal/tokens"
)

//go:embed web
var webFS embed.FS

// Server is the panel. Everything it shows comes from the session manager, the backends and the files under Home.
type Server struct {
	Name    string
	Version string
	Manager *session.Manager
	Token   string
	LogsDir string

	XcodesDir   string // Xcode_*.xip files
	CacheDir    string // prepared Xcode parts
	ProjectsDir string // projects a new session can pick (and the only place the panel lets it pick from)
	DefaultDev  string // default device model of a new session

	PublicURL       string // the panel's origin as browsers open it
	DevicePublicURL string // the device UI relay as browsers open it ("" = no relay)
	AllowExec       bool
	Refresh         time.Duration

	ConfigFile string            // the file the settings page edits
	ConfigJSON func() any        // the effective configuration (shown read-only next to the file)
	Restart    func() error      // restarts Graftdeck serve with the saved configuration
	Host       *hoststat.Reader  // the machine Graftdeck runs on
	CheckEvery time.Duration     // device check interval (housekeeping)
	Extra      map[string]string // shown on the overview (paths, versions)
	MCP        http.Handler      // Graftdeck's MCP endpoint for agents (bearer token), mounted at /mcp
	Tokens     *tokens.Store     // agent tokens (accepted at /mcp only)
	log        *slog.Logger
	jobs       jobs
}

const healthTTL = 30 * time.Second

// LoadToken reads the panel token, creating a random one (0600) the first time.
func LoadToken(path string) (string, error) {
	if b, err := os.ReadFile(path); err == nil && len(strings.TrimSpace(string(b))) >= 16 {
		return strings.TrimSpace(string(b)), nil
	}
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	t := hex.EncodeToString(buf)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	return t, os.WriteFile(path, []byte(t+"\n"), 0o600)
}

func (s *Server) Handler() http.Handler {
	s.log = logx.For("panel")
	mux := http.NewServeMux()
	sub, _ := fs.Sub(webFS, "web")
	files := http.FileServer(http.FS(sub))
	// The page names its script and styles with this process's start time, so a browser never runs an old build's
	// script against a new server (it had cached app.js across a restart).
	stamp := fmt.Sprint(time.Now().Unix())
	index, _ := fs.ReadFile(sub, "index.html")
	index = []byte(strings.NewReplacer(`src="app.js"`, `src="app.js?v=`+stamp+`"`, `href="app.css"`, `href="app.css?v=`+stamp+`"`).Replace(string(index)))
	mux.Handle("GET /", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		if r.URL.Path == "/" || r.URL.Path == "/index.html" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write(index)
			return
		}
		files.ServeHTTP(w, r)
	}))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok\n")) })
	a := func(p string, h http.HandlerFunc) { mux.HandleFunc(p, s.auth(h)) }

	a("GET /api/info", s.info)
	a("GET /api/options", s.options)
	a("GET /api/jobs", s.listJobs)

	a("GET /api/sessions", s.sessions)
	a("POST /api/sessions", s.createSession)
	a("GET /api/sessions/{id}", s.session)
	a("GET /api/sessions/{id}/events", s.events)
	a("GET /api/sessions/{id}/timeline", s.timeline)
	a("GET /api/sessions/{id}/files/{kind}/{name}", s.file)
	a("POST /api/sessions/{id}/run", s.run)
	a("POST /api/sessions/{id}/screenshot", s.screenshot)
	a("POST /api/sessions/{id}/down", s.down)
	a("GET /api/sessions/{id}/live", s.live)
	a("GET /api/sessions/{id}/apps", s.apps)
	a("POST /api/sessions/{id}/apps/{bundle}/{action}", s.appAction)
	a("GET /api/sessions/{id}/applog", s.appLog)
	a("POST /api/sessions/{id}/record/{what}", s.record)
	a("POST /api/sessions/{id}/exec", s.exec)

	a("GET /api/devices", s.devices)
	a("POST /api/devices/{backend}/{id}/{action}", s.deviceAction)
	a("GET /api/agents", s.agents)
	a("GET /api/xcodes", s.xcodes)
	a("GET /api/backends", s.backends)
	a("GET /api/backends/{name}/ui", s.backendUI)
	a("GET /api/backends/{name}/extras", s.backendExtras)
	a("GET /api/backends/{name}/screen", s.hostedScreen)
	a("POST /api/backends/{name}/links/{id}/revoke", s.revokeBackendLink)
	a("GET /api/config", s.getConfig)
	a("PUT /api/config", s.putConfig)
	a("POST /api/restart", s.restart)
	a("GET /api/logs", s.graftdeckLog)
	a("GET /api/agent-tokens", s.listTokens)
	a("POST /api/agent-tokens", s.createToken)
	a("POST /api/agent-tokens/{id}/revoke", s.revokeToken)
	if s.MCP != nil {
		mux.HandleFunc("POST /mcp", s.mcpAuth(s.MCP.ServeHTTP))
		mux.HandleFunc("DELETE /mcp", s.mcpAuth(s.MCP.ServeHTTP))
		mux.HandleFunc("GET /mcp", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Allow", "POST, DELETE")
			http.Error(w, "Graftdeck MCP: POST JSON-RPC here with Authorization: Bearer <token>", http.StatusMethodNotAllowed)
		})
	}
	return s.access(mux)
}

// access logs every API request (never the query: tokens travel there) as structured events.
func (s *Server) access(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rw := &statusWriter{ResponseWriter: w, code: 200}
		h.ServeHTTP(rw, r)
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			return
		}
		lvl := slog.LevelDebug
		if r.Method != http.MethodGet || rw.code >= 500 {
			lvl = slog.LevelInfo
		}
		s.log.Log(r.Context(), lvl, "request", "event", "panel.request", "method", r.Method, "path", r.URL.Path, "status", rw.code, logx.Since(start))
	})
}

type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(c int) { w.code = c; w.ResponseWriter.WriteHeader(c) }
func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// auth accepts "Authorization: Bearer <token>", a cookie, or ?t=<token> (which sets the cookie). State-changing
// requests from a browser must come from the panel's own origin.
func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// An explicit token (header or ?t=) is tried before the cookie: after a token change the browser still sends
		// the old cookie, which must not lock out a link with the new token.
		var tries []string
		bearer := false
		if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
			tries, bearer = append(tries, strings.TrimPrefix(h, "Bearer ")), true
		}
		if t := r.URL.Query().Get("t"); t != "" {
			tries = append(tries, t)
		}
		if c, err := r.Cookie("graftdeck_token"); err == nil {
			tries = append(tries, c.Value)
		}
		ok := false
		for _, got := range tries {
			if subtle.ConstantTimeCompare([]byte(got), []byte(s.Token)) == 1 {
				ok = true
				break
			}
		}
		if !ok {
			http.Error(w, "unauthorized: open the panel with ?t=<token from panel.token>", http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !bearer && !s.sameOrigin(r) {
			http.Error(w, "forbidden: actions are accepted only from the panel's own page ("+s.PublicURL+")", http.StatusForbidden)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "graftdeck_token", Value: s.Token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
		next(w, r)
	}
}

type identityKey struct{}

// mcpAuth lets the owner (panel token, bearer or the panel page's cookie) or an agent token reach /mcp, and puts
// who it is into the request for the MCP server.
func (s *Server) mcpAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") && s.Tokens != nil {
			if t, ok := s.Tokens.Check(strings.TrimPrefix(h, "Bearer ")); ok {
				next(w, r.WithContext(context.WithValue(r.Context(), identityKey{}, mcp.Caller{Label: t.Label, Scope: t.Scope})))
				return
			}
		}
		s.auth(func(w http.ResponseWriter, r *http.Request) {
			next(w, r.WithContext(context.WithValue(r.Context(), identityKey{}, mcp.Caller{Scope: "owner"})))
		})(w, r)
	}
}

// MCPIdentity is the caller an /mcp request was let in as (for mcp.Server.HTTP).
func MCPIdentity(r *http.Request) mcp.Caller {
	if c, ok := r.Context().Value(identityKey{}).(mcp.Caller); ok {
		return c
	}
	return mcp.Caller{Scope: "agent"}
}

// sameOrigin: the Origin header (or, without it, the Referer) names the panel's public origin or the address the
// request came to (a panel opened as localhost and as 127.0.0.1 is the same panel).
func (s *Server) sameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		if ref, err := url.Parse(r.Header.Get("Referer")); err == nil && ref.Host != "" {
			o = ref.Scheme + "://" + ref.Host
		}
	}
	if o == "" {
		return false
	}
	return strings.EqualFold(o, s.PublicURL) || strings.EqualFold(o, "http://"+r.Host) || strings.EqualFold(o, "https://"+r.Host)
}

func writeJSON(w http.ResponseWriter, v any) { writeJSONStatus(w, http.StatusOK, v) }

// writeJSONStatus sets the headers before the status line (a header set after WriteHeader is lost).
func writeJSONStatus(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// fail answers an error with the status its kind calls for and the message in JSON.
func fail(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	var busy store.ErrBusy
	var ns session.ErrNotSupported
	var un backend.ErrUnsupported
	switch {
	case errors.As(err, &busy):
		code = http.StatusConflict
	case errors.As(err, &ns), errors.As(err, &un):
		code = http.StatusNotImplemented
	case errors.Is(err, os.ErrNotExist), strings.HasPrefix(err.Error(), "no session "):
		code = http.StatusNotFound
	case strings.Contains(err.Error(), " is not enabled"), strings.Contains(err.Error(), "not ready"), strings.Contains(err.Error(), "lost its device"),
		strings.Contains(err.Error(), "bundle id"), strings.Contains(err.Error(), "unknown app action"), strings.Contains(err.Error(), "already "):
		code = http.StatusBadRequest
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}

func badRequest(w http.ResponseWriter, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// actor is who acts from the panel: a person, named by the panel's ?as= / X-Graftdeck-Actor (default "panel").
func actor(r *http.Request) store.Actor {
	name := r.Header.Get("X-Graftdeck-Actor")
	if name == "" {
		name = "panel"
	}
	return store.Actor{Kind: "human", Name: name}
}

func decode(r *http.Request, v any) error {
	if r.Body == nil {
		return nil
	}
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

// Housekeeping runs until ctx ends: checks live sessions' devices, reaps sessions stuck preparing or closing, and
// prunes old ones every hour.
func (s *Server) Housekeeping(ctx context.Context, stuckAfter, keep time.Duration) {
	l := logx.For("housekeeping")
	every := s.CheckEvery
	if every <= 0 {
		every = 15 * time.Second
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	var lastReap, lastPrune time.Time
	for {
		cctx, cancel := context.WithTimeout(ctx, every+30*time.Second)
		if ch, err := s.Manager.CheckDevices(cctx); err != nil {
			l.Warn("device check failed", "event", "device.check", "err", err.Error())
		} else if len(ch) > 0 {
			l.Info("device check changed sessions", "event", "device.check", "changes", ch)
		}
		cancel()
		if time.Since(lastReap) > time.Minute {
			if n, err := s.Manager.Reap(ctx, stuckAfter); err != nil {
				l.Warn("reap failed", "event", "reap", "err", err.Error())
			} else if n > 0 {
				l.Info("reaped stuck sessions", "event", "reap", "count", n)
			}
			lastReap = time.Now()
		}
		if time.Since(lastPrune) > time.Hour {
			if n, err := s.Manager.Store.Prune(keep); err == nil && n > 0 {
				l.Info("pruned old sessions", "event", "prune", "count", n)
			}
			lastPrune = time.Now()
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
