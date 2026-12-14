// Package panel is Graftdeck's control panel: the one place the person who installed Graftdeck manages everything. It shows
// and drives sessions (live screen with touch, apps, timeline of every step an agent or a person took, logs, media),
// every backend's simulators and hosted macOS, the agents connected through the backends' MCP servers, the Xcode
// versions and runtimes, Graftdeck's own log, and its configuration (edited and validated here).
//
// People sign in with an account (identity package): the first one is made on the setup page with the setup key in
// <home>/panel.token. Every API route declares the permission it needs (auth.go). Actions (POST, PUT, DELETE) from a
// browser also need its Origin to be the panel's own: another page on the same machine cannot act through the cookie.
package panel

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/audit"
	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/hoststat"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/logx"
	"github.com/graftdeck/graftdeck/internal/mcp"
	"github.com/graftdeck/graftdeck/internal/projects"
	"github.com/graftdeck/graftdeck/internal/session"
	"github.com/graftdeck/graftdeck/internal/store"
	"github.com/graftdeck/graftdeck/internal/vault"
)

//go:embed web
var webFS embed.FS

// assetRef finds the page's own scripts and styles (js/*.js, app.css) in index.html.
var assetRef = regexp.MustCompile(`((?:src|href)=")((?:js/)?[a-z]+\.(?:js|css))"`)

// Server is the panel. Everything it shows comes from the session manager, the backends and the files under Home.
type Server struct {
	Name    string
	Version string
	Manager *session.Manager
	LogsDir string

	Identity         *identity.Store // users, organizations, members, sessions, tokens
	Audit            *audit.Log      // who changed what
	SetupKey         string          // creates the first account; afterwards a local admin key (bearer only)
	SetupKeyFile     string          // where the setup key is kept (named on the setup page)
	LegacyTokensFile string          // agent-tokens.json from before accounts (moved into the first organization)
	Uploads          *projects.Store // apps and projects sent from browsers and agents
	CheckoutsDir     string          // git repositories fetched for sessions
	StreamRecheck    time.Duration
	ChunkIdle        time.Duration
	KeepUploads      time.Duration // uploads and checkouts older than this are removed (0: kept)
	MaxXipBytes      int64         // largest Xcode .xip the library takes
	HTTPClient       *http.Client  // for downloads (nil: http.DefaultClient)
	CIMDClient       *http.Client  // fetches OAuth client metadata documents (nil: a guarded client; tests set one)
	OAuthAccessTTL   time.Duration // lifetime of an access token from the MCP sign-in (refresh tokens renew it)
	MaxTokenDays     int           // longest lifetime of a token or an MCP sign-in
	TrustedProxies   []*net.IPNet  // reverse proxies whose X-Forwarded-For names the client

	// CI sign-in with GitHub Actions OIDC (api_ci.go): the aud a token must carry ("" = PublicURL), and its checker
	// (nil: GitHub's keys; tests set one).
	CIAudience string
	CIVerifier *identity.OIDCVerifier
	// Secrets: organizations' secrets for device_type_secret (api_secrets.go; nil: the vault is not open)
	Secrets          *vault.Vault
	SecretsOpenError error // an unavailable vault prevents exports that require masking

	XcodesDir   string // Xcode_*.xip files
	CacheDir    string // prepared Xcode parts
	ProjectsDir string // projects a new session can pick (and the only place the panel lets it pick from)
	DefaultDev  string // default device model of a new session

	Listen                             string
	PublicURLDefault, DeviceURLDefault bool
	PublicURL                          string // the panel's origin as browsers open it
	DevicePublicURL                    string // the device UI relay as browsers open it ("" = no relay)
	// DeviceViewerPath: where the relay serves Graftdeck's own device viewer ("" = a live screen opens the device
	// server's own page).
	DeviceViewerPath  string
	AllowExec         bool
	Metrics           string // Prometheus metrics access at GET /metrics: off (default), local or token
	Refresh           time.Duration
	HealthEvery       time.Duration // how often an engine's health check may run
	X86SimListen      string        // x86sim's own hub address, on the engine machine
	EngineTimeout     time.Duration // longest background query of an engine (0: 3 minutes)
	HostedTimeout     time.Duration // longest wait for one picture of, or one batch of input to, a hosted system (0: DefaultHostedTimeout)
	PoolStatusTimeout time.Duration // longest wait for ready-device status (0: 3 seconds)
	PoolStatusTTL     time.Duration // how long to reuse ready-device status (0: 5 seconds)
	// PretranslationStall: an engine's pre-translation without progress for this long is shown as stuck (0: 5 minutes).
	PretranslationStall time.Duration

	ConfigFile string            // the file the settings page edits
	ConfigJSON func() any        // the effective configuration (shown read-only next to the file)
	Restart    func() error      // restarts Graftdeck serve with the saved configuration
	Host       *hoststat.Reader  // the machine Graftdeck runs on
	CheckEvery time.Duration     // device check interval (housekeeping)
	Extra      map[string]string // shown on the overview (paths, versions)
	MCP        http.Handler      // Graftdeck's MCP endpoint for agents (bearer token), mounted at /mcp
	MCPServer  *mcp.Server       // the same server, for the tool list the Agents page shows
	log        *slog.Logger
	started    string
	startedAt  time.Time
	jobs       jobs
	routes     []routeInfo
	limits     throttle
	oauth      oauthState
	pretrans   pretransTracker // each engine's last pre-translation answer, and since when a run stands still
	pools      poolCache
	thumbs     thumbCache // device thumbnails, a few seconds each
}

// defaultHealthEvery is used when HealthEvery is not set.
const defaultHealthEvery = 2 * time.Minute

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
	if s.EngineTimeout > 0 {
		engineTimeout = s.EngineTimeout
	}
	mux := http.NewServeMux()
	for _, name := range s.Manager.Names() {
		b, _ := s.Manager.Backend(name)
		if live, ok := b.(backend.SessionLiveRelay); ok {
			h := live.LiveRelay(s.FrameAncestors())
			mux.Handle("GET "+live.LiveRelayPath(), h)
			mux.Handle("POST "+live.LiveRelayPath(), h)
		}
	}
	sub, _ := fs.Sub(webFS, "web")
	files := http.FileServer(http.FS(sub))
	// The page names its script and styles with this process's start time, so a browser never runs an old build's
	// script against a new server (it had cached app.js across a restart).
	now := time.Now()
	stamp := fmt.Sprint(now.UnixNano())
	s.started = stamp
	if s.startedAt.IsZero() {
		s.startedAt = now
	}
	index, _ := fs.ReadFile(sub, "index.html")
	index = assetRef.ReplaceAll(index, []byte(`$1$2?v=`+stamp+`"`))
	mux.Handle("GET /", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		s.pageHeaders(w, r)
		if r.URL.Path == "/" || r.URL.Path == "/index.html" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write(index)
			return
		}
		files.ServeHTTP(w, r)
	}))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /metrics", s.metrics)
	s.routes = nil
	pub, in, sess := identity.PermPublic, identity.PermSignedIn, s.handleSession
	h := func(pattern string, perm identity.Perm, fn http.HandlerFunc) { s.handle(mux, pattern, perm, fn) }

	// signing in
	h("GET /api/auth/state", pub, s.authState)
	h("POST /api/auth/setup", pub, s.setup)
	h("POST /api/auth/login", pub, s.login)
	h("POST /api/auth/logout", pub, s.logout)
	h("POST /api/auth/invite", pub, s.inviteLookup)
	h("POST /api/auth/invite/accept", pub, s.inviteAccept)
	h("POST /api/auth/reset", pub, s.resetLookup)
	h("POST /api/auth/reset/use", pub, s.resetUse)

	browser := func(fn http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if principalOf(r).Kind != "user" {
				writeError(w, http.StatusForbidden, "sign in with a browser")
				return
			}
			fn(w, r)
		}
	}
	// the signed-in user
	h("GET /api/me", in, s.me)
	h("PUT /api/me", in, browser(s.updateMe))
	h("POST /api/me/password", in, browser(s.changePassword))
	h("GET /api/me/browsers", in, browser(s.myBrowsers))
	h("POST /api/me/browsers/{bid}/end", in, browser(s.endBrowser))
	h("POST /api/me/org", in, browser(s.switchOrg))
	h("POST /api/me/leave", identity.PermView, browser(s.leaveOrg))
	h("GET /api/tokens", in, s.tokens)
	h("POST /api/tokens", in, s.createTokenFor)
	h("POST /api/tokens/{tid}/revoke", in, s.revokeTokenByID)

	// the organization
	h("GET /api/org", identity.PermView, s.orgInfo)
	h("PUT /api/org", identity.PermOrg, s.renameOrg)
	h("PUT /api/org/members/{uid}", identity.PermMembers, s.setMemberRole)
	h("DELETE /api/org/members/{uid}", identity.PermMembers, s.removeMember)
	h("GET /api/org/invites", identity.PermMembers, s.invites)
	h("POST /api/org/invites", identity.PermMembers, s.createInvite)
	h("POST /api/org/invites/{iid}/revoke", identity.PermMembers, s.revokeInvite)
	h("GET /api/audit", identity.PermMembers, s.auditLog)

	// the installation (instance admins)
	h("GET /api/admin/users", identity.PermInstance, s.adminUsers)
	h("POST /api/admin/users", identity.PermInstance, s.adminCreateUser)
	h("PUT /api/admin/users/{uid}", identity.PermInstance, s.adminUpdateUser)
	h("POST /api/admin/users/{uid}/reset", identity.PermInstance, s.adminResetUser)
	h("DELETE /api/admin/users/{uid}", identity.PermInstance, s.adminDeleteUser)
	h("GET /api/admin/orgs", identity.PermInstance, s.adminOrgs)
	h("POST /api/admin/orgs", identity.PermInstance, s.adminCreateOrg)
	h("PUT /api/admin/orgs/{oid}", identity.PermInstance, s.adminSetOrg)
	h("DELETE /api/admin/orgs/{oid}", identity.PermInstance, s.adminDeleteOrg)

	h("GET /api/info", identity.PermView, s.info)
	h("GET /api/docs", identity.PermView, s.docs)
	h("GET /api/docs/{name}", identity.PermView, s.doc)
	h("GET /api/options", identity.PermView, s.options)
	h("GET /api/jobs", identity.PermView, s.listJobs)

	h("POST /api/uploads", identity.PermUse, s.startUpload)
	h("GET /api/uploads/{uid}", identity.PermUse, s.uploadState)
	h("PUT /api/uploads/{uid}", identity.PermUse, s.uploadChunk)

	h("GET /api/apps", identity.PermUse, s.appLibrary)
	h("POST /api/apps/platform", identity.PermUse, s.appPlatform)
	h("DELETE /api/apps/{id}", identity.PermUse, s.appDelete)

	h("GET /api/sessions", identity.PermView, s.sessions)
	h("POST /api/sessions", identity.PermUse, s.createSession)
	h("GET /api/states", identity.PermView, s.savedStates)
	h("DELETE /api/states/{state}", identity.PermUse, s.deleteState)
	sess(mux, "GET /api/sessions/{id}", false, s.session)
	sess(mux, "GET /api/sessions/{id}/events", false, s.events)
	sess(mux, "GET /api/sessions/{id}/timeline", false, s.timeline)
	sess(mux, "GET /api/sessions/{id}/test-export", false, s.testExport)
	sess(mux, "GET /api/sessions/{id}/export", false, s.exportSession)
	sess(mux, "GET /api/sessions/{id}/files/{kind}/{name}", false, s.file)
	sess(mux, "POST /api/sessions/{id}/run", true, s.run)
	sess(mux, "POST /api/sessions/{id}/state", true, s.saveState)
	sess(mux, "POST /api/sessions/{id}/test", true, s.runTest)
	sess(mux, "GET /api/sessions/{id}/test", false, s.testResult)
	sess(mux, "GET /api/sessions/{id}/test/{run}/{file}", false, s.testArtifact)
	sess(mux, "POST /api/sessions/{id}/screenshot", true, s.screenshot)
	sess(mux, "POST /api/sessions/{id}/down", true, s.down)
	sess(mux, "POST /api/sessions/{id}/live", false, s.live)
	sess(mux, "GET /api/sessions/{id}/thumb", false, s.thumb)
	sess(mux, "GET /api/sessions/{id}/apps", false, s.apps)
	sess(mux, "POST /api/sessions/{id}/apps/{bundle}/{action}", true, s.appAction)
	sess(mux, "GET /api/sessions/{id}/applog", false, s.appLog)
	sess(mux, "GET /api/sessions/{id}/foreground", false, s.foregroundApp)
	sess(mux, "POST /api/sessions/{id}/record/{what}", true, s.record)
	sess(mux, "POST /api/sessions/{id}/exec", true, s.exec)
	sess(mux, "POST /api/sessions/{id}/adb", true, s.adbTunnel)

	h("GET /api/xcodes", identity.PermInstance, s.xcodes)
	h("POST /api/xcodes/uploads", identity.PermInstance, s.xcodeUploadStart)
	h("GET /api/xcodes/uploads/{uid}", identity.PermInstance, s.xcodeUploadChunk)
	h("PUT /api/xcodes/uploads/{uid}", identity.PermInstance, s.xcodeUploadChunk)
	h("POST /api/xcodes/add", identity.PermInstance, s.xcodeFetch)
	h("DELETE /api/xcodes/files/{file}", identity.PermInstance, s.xcodeDelete)
	h("POST /api/engines/{name}/xcode/install", identity.PermInstance, s.xcodeInstall)
	h("POST /api/engines/{name}/xcode/download", identity.PermInstance, s.xcodeDownload)
	h("GET /api/engines/{name}/account", identity.PermInstance, s.appleAccount)
	h("GET /api/engine-settings", identity.PermInstance, s.engineSettings)
	h("POST /api/engine-settings/check", identity.PermInstance, s.checkEngineSettings)
	h("POST /api/engine-settings", identity.PermInstance, s.addEngine)
	h("POST /api/engine-settings/remove", identity.PermInstance, s.removeEngine)
	h("PUT /api/engine-settings/pools", identity.PermInstance, s.setPoolSize)
	h("PUT /api/engine-settings/defaults", identity.PermInstance, s.setDeviceDefaults)
	h("POST /api/engines/{name}/image/fetch", identity.PermInstance, s.fetchImage)
	h("GET /api/engines/{name}/runtimes", identity.PermInstance, s.runtimes)
	h("POST /api/engines/{name}/runtimes/{build}/{action}", identity.PermInstance, s.runtimeAction)
	h("GET /api/engines/{name}/pretranslation", identity.PermInstance, s.pretranslation)
	h("POST /api/engines/{name}/pretranslation/{action}", identity.PermInstance, s.pretranslationAction)
	h("GET /api/engines/{name}/overview", identity.PermView, s.engineOverview)
	h("GET /api/jobs/{jid}", identity.PermView, s.jobDetail)
	h("GET /api/devices", identity.PermInstance, s.devices)
	h("POST /api/devices/{backend}/{id}/{action}", identity.PermInstance, s.deviceAction)
	h("GET /api/agents", identity.PermInstance, s.agents)
	h("GET /api/agents/tools", identity.PermView, s.agentTools)
	h("GET /api/backends", identity.PermInstance, s.backends)
	h("POST /api/backends/{name}/ui", identity.PermInstance, s.backendUI)
	h("GET /api/backends/{name}/extras", identity.PermInstance, s.backendExtras)
	h("GET /api/backends/{name}/screen", identity.PermInstance, s.hostedScreen)
	h("GET /api/backends/{name}/log", identity.PermInstance, s.hostedLog)
	s.hostedRoutes(h)
	h("POST /api/backends/{name}/links/{id}/revoke", identity.PermInstance, s.revokeBackendLink)
	h("GET /api/config", identity.PermInstance, s.getConfig)
	h("PUT /api/config", identity.PermInstance, s.putConfig)
	h("POST /api/restart", identity.PermInstance, s.restart)
	h("GET /api/logs", identity.PermInstance, s.graftdeckLog)
	h("GET /api/logs/export", identity.PermInstance, s.exportLogs)
	// MCP sign-in (OAuth 2.1): public discovery and token endpoints, the consent page's API for signed-in users
	h("GET /.well-known/oauth-protected-resource", pub, s.resourceMetadata)
	h("GET /.well-known/oauth-protected-resource/mcp", pub, s.resourceMetadata)
	h("GET /.well-known/oauth-authorization-server", pub, s.authServerMetadata)
	h("POST /oauth/register", pub, s.oauthRegister)
	h("GET /oauth/authorize", pub, s.oauthAuthorize)
	h("POST /oauth/token", pub, s.oauthToken)
	h("POST /api/oauth/consent", in, s.oauthConsentInfo)
	h("POST /api/oauth/decide", in, s.oauthDecide)
	s.ciRoutes(h)     // CI sign-in with GitHub Actions OIDC (api_ci.go)
	s.secretRoutes(h) // the organization's secrets (api_secrets.go)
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

// pageHeaders go out with the page and its files. Scripts and styles come only from this server (so text that
// reaches the page from an app's log, a file name or a device cannot run as script), frames only from the device
// relay, and the page itself is never shown inside another site's frame.
func (s *Server) pageHeaders(w http.ResponseWriter, r *http.Request) {
	frames, connect := "'self'", "'self'"
	if u, err := url.Parse(s.deviceBase(r)); err == nil && u.Host != "" {
		frames += " " + u.Scheme + "://" + u.Host
		if s.localAliases() && s.DeviceURLDefault && loopback(u.Hostname()) {
			connect = frames
		}
	}
	for _, name := range s.Manager.Names() {
		b, _ := s.Manager.Backend(name)
		if live, ok := b.(backend.SessionLiveRelay); ok {
			if u, err := url.Parse(live.LiveRelayBase()); err == nil && u.Host != "" {
				frames += " " + u.Scheme + "://" + u.Host
			}
		}
	}
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; "+
		"media-src 'self' blob:; connect-src "+connect+"; frame-src "+frames+"; frame-ancestors 'none'; base-uri 'none'; form-action 'self'; object-src 'none'")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
}

// access logs every API request (never the query: tokens travel there) as structured events. Every answer tells the
// browser to keep to the declared content type: a session's log or an uploaded file's name is never read as a page.
func (s *Server) access(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if len(r.CookiesNamed(s.cookieFor(r))) > 1 {
			s.clearSessionCookie(w, r)
			// Public recovery routes never authenticate either conflicting cookie.
			switch r.URL.Path {
			case "/api/auth/state", "/api/auth/login", "/api/auth/logout":
			default:
				if strings.HasPrefix(r.URL.Path, "/api/") {
					writeError(w, http.StatusUnauthorized, "conflicting session cookies, clear cookies for this site and its parent domain")
					return
				}
			}
		}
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

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *statusWriter) WriteHeader(c int)           { w.code = c; w.ResponseWriter.WriteHeader(c) }
func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

type identityKey struct{}

// mcpAuth lets a token (bearer) reach /mcp and puts who it is into the request for the MCP server. Browsers' cookies
// are not accepted here: an MCP client always carries its own credential.
func (s *Server) mcpAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, bearer, err := s.resolve(r)
		if !bearer || p.Kind == "" {
			msg := "sign in: your MCP client opens the browser, or use a token from the Agents page (Authorization: Bearer <token>)"
			if err != nil {
				msg = err.Error()
			}
			s.challenge401(w, r, msg)
			return
		}
		c := mcp.Caller{P: p, DefaultOrg: s.Identity.LegacyOrg(), PanelURL: s.base(r), DeviceURL: s.deviceBase(r),
			Holds: func() bool { return s.Identity.Holds(p) }}
		next(w, r.WithContext(context.WithValue(r.Context(), identityKey{}, c)))
	}
}

// MCPIdentity is the caller an /mcp request was let in as (for mcp.Server.HTTP).
func MCPIdentity(r *http.Request) mcp.Caller {
	if c, ok := r.Context().Value(identityKey{}).(mcp.Caller); ok {
		return c
	}
	return mcp.Caller{}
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
	case errors.As(err, &busy), errors.Is(err, backend.ErrSavedStateLimit), errors.Is(err, backend.ErrSavedStateBusy):
		code = http.StatusConflict
	case errors.As(err, &ns), errors.As(err, &un):
		code = http.StatusNotImplemented
	case errors.Is(err, os.ErrNotExist), errors.Is(err, backend.ErrSavedStateNotFound), strings.HasPrefix(err.Error(), "no session "):
		code = http.StatusNotFound
	case errors.Is(err, backend.ErrSavedStateTitle), strings.Contains(err.Error(), " is not enabled"), strings.Contains(err.Error(), "not ready"), strings.Contains(err.Error(), "lost its device"),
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

// actor is who acts: the signed-in person (or the token) the request was let in as, with the organization a session
// they open belongs to and its owner.
func actor(r *http.Request) store.Actor {
	p := principalOf(r)
	return store.Actor{Kind: p.ActorKind(), Name: p.Name(), Org: p.Org, Owner: p.Subject()}
}

const panelJSONBytes = 1 << 20

func decode(r *http.Request, v any) error {
	if r.Body == nil {
		return nil
	}
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, panelJSONBytes))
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
		s.watchPretranslation(ctx) // a run that got stuck while nobody looked is known, and logged, as stuck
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
			if n := s.pruneUploads(); n > 0 {
				l.Info("removed old uploads and checkouts", "event", "prune.uploads", "count", n)
			}
			if err := s.pruneSavedStates(ctx); err != nil {
				l.Warn("saved state housekeeping failed", "event", "state.prune", "err", err.Error())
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
