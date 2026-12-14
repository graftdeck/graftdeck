// Package webdriver adapts the WebDriver HTTP protocol to broker-managed devices.
package webdriver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Caller is the opaque identity returned by the authorization function.
type Caller any

// Capabilities are the merged capabilities of one session candidate.
type Capabilities map[string]any

// Driven describes a broker-managed automation endpoint.
type Driven struct {
	Session  string         // Graftdeck and outer WebDriver session ID.
	Platform string         // "ios" or "android".
	Inner    string         // Base URL of WDA or UiAutomator2.
	Attached bool           // Close stops only the automation server.
	App      string         // The app under test (bundle ID or package) when the broker knows it.
	Extra    map[string]any // Capabilities to report to the client.
}

// Broker owns device allocation, authorization and teardown. Open must acquire
// the automation endpoint exclusively for the returned Session until Close.
// Check verifies that the caller may drive the specified Graftdeck session.
type Broker interface {
	Open(ctx context.Context, c Caller, caps Capabilities) (Driven, error)
	Close(ctx context.Context, c Caller, d Driven) error
	Check(ctx context.Context, c Caller, session string) error
	Biometric(ctx context.Context, c Caller, session, action, kind string) error
	Tool(ctx context.Context, c Caller, session, name string, args map[string]any) (json.RawMessage, error)
	Record(ctx context.Context, c Caller, session, method, path string, status int, took time.Duration)
}

// Options configures the gateway. Zero values require authorization and use a
// 64 MiB request and response limit.
type Options struct {
	Version      string // Build version reported by /status. Defaults to "dev".
	PublicStatus bool   // Allow GET /status without successful authorization.
	MaxBodyBytes int64  // A smaller body limit in bytes, when positive.
}

// Server implements the WebDriver routes at the root and under /wd/hub.
type Server struct {
	broker    Broker
	authorize func(*http.Request) (Caller, error)
	opts      Options
	client    *http.Client

	mu            sync.Mutex
	sessions      map[string]*session
	stopping      bool
	openContext   context.Context
	cancelOpens   context.CancelFunc
	pending       sync.WaitGroup
	shutdownDone  chan struct{}
	shutdownError error
}

// New creates a gateway. Authorize receives the original request, including any
// Bearer or Basic credentials, and may be called concurrently.
func New(b Broker, authorize func(*http.Request) (Caller, error), opts Options) *Server {
	if opts.MaxBodyBytes <= 0 || opts.MaxBodyBytes > maxBodyBytes {
		opts.MaxBodyBytes = maxBodyBytes
	}
	if opts.Version == "" {
		opts.Version = "dev"
	}
	openContext, cancelOpens := context.WithCancel(context.Background())
	return &Server{
		broker: b, authorize: authorize, opts: opts, client: newInnerClient(),
		sessions: make(map[string]*session), openContext: openContext,
		cancelOpens: cancelOpens, shutdownDone: make(chan struct{}),
	}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.EscapedPath()
	if strings.HasPrefix(path, "/wd/hub/") {
		path = strings.TrimPrefix(path, "/wd/hub")
	}
	status := path == "/status" && r.Method == http.MethodGet

	var caller Caller
	authorized := false
	if s.authorize != nil {
		var err error
		caller, err = s.authorize(r)
		authorized = err == nil
	}
	if !authorized && !(s.opts.PublicStatus && status) {
		w.Header().Add("WWW-Authenticate", `Bearer realm="Graftdeck"`)
		w.Header().Add("WWW-Authenticate", `Basic realm="Graftdeck"`)
		writeValue(w, http.StatusUnauthorized, errorValue{"unknown error", "authorization required", ""})
		return
	}

	if rest, ok := strings.CutPrefix(path, "/session/"); ok {
		id, suffix, found := strings.Cut(rest, "/")
		if found {
			suffix = "/" + suffix
		}
		id, _ = url.PathUnescape(id)
		s.serveSession(w, r, caller, id, suffix)
		return
	}

	create := path == "/session" && r.Method == http.MethodPost
	if !status && !create {
		writeError(w, "unknown command", "unknown WebDriver route")
		return
	}
	body, ok := s.requestBody(w, r)
	if !ok {
		return
	}
	if status {
		s.mu.Lock()
		ready := !s.stopping
		s.mu.Unlock()
		writeValue(w, http.StatusOK, map[string]any{
			"ready": ready, "message": "Graftdeck WebDriver gateway",
			"build": map[string]string{"version": s.opts.Version},
		})
		return
	}
	s.createSession(w, r, caller, body)
}

func (s *Server) requestBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	if r.Body == nil {
		return nil, true
	}
	body, err := readBody(r.Body, r.ContentLength, s.opts.MaxBodyBytes)
	switch err {
	case nil:
		return body, true
	case errBodyTooLarge:
		writeError(w, "invalid argument", "request body exceeds size limit")
	default:
		writeError(w, "invalid argument", "could not read request body")
	}
	return nil, false
}

func (s *Server) serveSession(w http.ResponseWriter, r *http.Request, caller Caller, id, suffix string) {
	if !validID(id) {
		writeError(w, "invalid session id", "unknown WebDriver session")
		return
	}
	// Snapshot the allocation before checking access. If it is replaced
	// during the check, the authorization cannot carry over to the new one.
	s.mu.Lock()
	d := s.sessions[id]
	s.mu.Unlock()
	if err := s.broker.Check(r.Context(), caller, id); err != nil || d == nil {
		writeError(w, "invalid session id", "unknown WebDriver session")
		return
	}
	commandPath, _ := url.PathUnescape(suffix)
	if !validCommandPath(commandPath) {
		writeError(w, "invalid argument", "invalid WebDriver command path")
		return
	}

	body, ok := s.requestBody(w, r)
	if !ok {
		return
	}
	started := time.Now()
	commandPath = strings.TrimRight(commandPath, "/")
	if r.Method == http.MethodDelete && commandPath == "" {
		s.mu.Lock()
		claimed := s.claimCloseLocked(d)
		s.mu.Unlock()
		if !claimed {
			writeError(w, "invalid session id", "unknown WebDriver session")
			return
		}
		status := http.StatusOK
		if err := s.closeSession(context.WithoutCancel(r.Context()), caller, d); err != nil {
			status = writeError(w, "unknown error", "could not close the device automation session")
		} else {
			writeValue(w, status, nil)
		}
		s.record(r, caller, id, status, started)
		return
	}

	if !s.beginCommand(d) {
		writeError(w, "invalid session id", "unknown WebDriver session")
		return
	}
	defer s.endCommand(d)
	ctx, cancel := context.WithCancel(r.Context())
	stop := context.AfterFunc(d.commandContext, cancel)
	defer stop()
	defer cancel()

	status, handled := 0, false
	if r.Method == http.MethodPost && (commandPath == "/execute/sync" || commandPath == "/execute") {
		status, handled = s.biometric(w, r.WithContext(ctx), caller, d, body)
	}
	if !handled && d.driven.Platform == "android" {
		if inner, translated, ok := uiautomator2Find(r.Method, commandPath, body); ok {
			suffix, body = inner, translated
		}
	}
	if !handled && d.driven.Platform == "ios" {
		if translated, ok := wdaFind(r.Method, commandPath, body); ok {
			body = translated
		}
	}
	if !handled {
		status, handled = s.appium(w, r.WithContext(ctx), caller, d, commandPath, body)
	}
	if !handled {
		status = s.proxy(w, r.WithContext(ctx), d, suffix, body)
	}
	s.record(r, caller, id, status, started)
}

func validID(id string) bool {
	return id != "" && id != "." && id != ".." && !strings.ContainsAny(id, "/\\")
}

func validCommandPath(path string) bool {
	if strings.ContainsRune(path, '\\') {
		return false
	}
	for _, part := range strings.Split(path, "/") {
		if part == "." || part == ".." {
			return false
		}
	}
	return true
}

func (s *Server) record(r *http.Request, caller Caller, id string, status int, started time.Time) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), cleanupTimeout)
	defer cancel()
	s.broker.Record(ctx, caller, id, r.Method, r.URL.Path, status, time.Since(started))
}

type errorValue struct {
	Error      string `json:"error"`
	Message    string `json:"message"`
	Stacktrace string `json:"stacktrace"`
}

func writeValue(w http.ResponseWriter, status int, value any) int {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(struct {
		Value any `json:"value"`
	}{value})
	return status
}

func writeError(w http.ResponseWriter, code, message string) int {
	return writeValue(w, errorStatus(code, http.StatusInternalServerError), errorValue{code, message, ""})
}

func errorStatus(code string, fallback int) int {
	switch code {
	case "invalid session id", "unknown command", "no such context":
		return http.StatusNotFound
	case "invalid argument":
		return http.StatusBadRequest
	case "session not created", "unknown error", "unsupported operation":
		return http.StatusInternalServerError
	default:
		return fallback
	}
}
