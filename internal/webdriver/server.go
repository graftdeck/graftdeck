// Package webdriver adapts the WebDriver HTTP protocol to broker-managed devices.
package webdriver

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"
)

const bodyReadTimeout = 10 * time.Second
const maxRecordPathBytes = 256

// Caller is the opaque identity returned by the authorization function.
type Caller any

// Capabilities are the merged capabilities of one session candidate.
type Capabilities map[string]any

// Driven describes a broker-managed automation endpoint.
type Driven struct {
	Session  string                      // Graftdeck and outer WebDriver session ID.
	Platform string                      // "ios" or "android".
	Inner    string                      // Base URL of WDA or UiAutomator2.
	Attached bool                        // Close stops only the automation server.
	App      string                      // The app under test (bundle ID or package) when the broker knows it.
	Extra    map[string]any              // Capabilities to report to the client.
	Stop     func(context.Context) error // Stops this allocation's automation server, if started.
}

// ErrSessionNotReady reports that the underlying allocation cannot be driven anymore.
var ErrSessionNotReady = errors.New("Graftdeck session is not ready")

// Broker owns device allocation, authorization and teardown. Open must acquire
// the automation endpoint exclusively for the returned Session until Close.
// Open calls track once it has an ID, before starting automation. After track
// succeeds, the gateway calls Close on failure as well as after a regular session.
// Check returns ErrSessionNotReady for a missing or non-ready allocation.
type Broker interface {
	Open(ctx context.Context, c Caller, caps Capabilities, track func(Driven) error) (Driven, error)
	Close(ctx context.Context, c Caller, d Driven) error
	Check(ctx context.Context, c Caller, session string) error
	// BeginCommand admits a command; reads: it only looks at the device. ErrDeviceHeld says a person has the device.
	BeginCommand(ctx context.Context, c Caller, session string, reads bool) (finish func(), err error)
	Biometric(ctx context.Context, c Caller, session, action, kind string) error
	Tool(ctx context.Context, c Caller, session, name string, args map[string]any) (json.RawMessage, error)
	Record(ctx context.Context, c Caller, session, method, path string, status int, took time.Duration)
}

// Options configures the gateway. Zero values require authorization and use a
// 64 MiB request and response limit.
type Options struct {
	Version          string // Build version reported by /status. Defaults to "dev".
	PublicStatus     bool   // Allow GET /status without successful authorization.
	MaxBodyBytes     int64  // A smaller request body limit in bytes, when positive.
	MaxResponseBytes int64  // Inner response limit. Defaults to MaxBodyBytes.
}

// Server implements the WebDriver routes at the root and under /wd/hub.
type Server struct {
	broker    Broker
	authorize func(*http.Request) (Caller, error)
	opts      Options
	client    *http.Client

	mu            sync.Mutex
	sessions      map[string]*session
	opening       map[string]*sessionOpen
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
	if opts.MaxResponseBytes <= 0 || opts.MaxResponseBytes > maxBodyBytes {
		opts.MaxResponseBytes = opts.MaxBodyBytes
	}
	if opts.Version == "" {
		opts.Version = "dev"
	}
	openContext, cancelOpens := context.WithCancel(context.Background())
	return &Server{
		broker: b, authorize: authorize, opts: opts, client: newInnerClient(),
		sessions: make(map[string]*session), opening: make(map[string]*sessionOpen), openContext: openContext,
		cancelOpens: cancelOpens, shutdownDone: make(chan struct{}),
	}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Body != nil && r.Body != http.NoBody {
		controller := http.NewResponseController(w)
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			// Prevent net/http from draining an ignored body before writing the response.
			_ = controller.EnableFullDuplex()
		}
		if err := controller.SetReadDeadline(time.Now().Add(bodyReadTimeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			writeError(w, "invalid argument", "could not read request body")
			return
		}
	}
	path := r.URL.EscapedPath()
	if strings.HasPrefix(path, "/wd/hub/") {
		path = strings.TrimPrefix(path, "/wd/hub")
	}
	status := path == "/status" && r.Method == http.MethodGet

	caller, ok := s.authorizeRequest(w, r, s.opts.PublicStatus && status)
	if !ok {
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
	caller, body, ok := s.readAuthorizedBody(w, r, caller)
	if !ok {
		return
	}
	s.createSession(w, r, caller, body)
}

func (s *Server) authorizeRequest(w http.ResponseWriter, r *http.Request, public bool) (Caller, bool) {
	if s.authorize != nil {
		if caller, err := s.authorize(r); err == nil {
			return caller, true
		}
	}
	if public {
		return nil, true
	}
	w.Header().Add("WWW-Authenticate", `Bearer realm="Graftdeck"`)
	w.Header().Add("WWW-Authenticate", `Basic realm="Graftdeck"`)
	writeValue(w, http.StatusUnauthorized, errorValue{"unknown error", "authorization required", ""})
	return nil, false
}

func (s *Server) readAuthorizedBody(w http.ResponseWriter, r *http.Request, caller Caller) (Caller, []byte, bool) {
	if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Body == nil || r.Body == http.NoBody {
		return caller, nil, true
	}
	if r.ContentLength > s.opts.MaxBodyBytes {
		writeError(w, "invalid argument", "request body exceeds size limit")
		return nil, nil, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, s.opts.MaxBodyBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, "invalid argument", "request body exceeds size limit")
		} else {
			writeError(w, "invalid argument", "could not read request body")
		}
		return nil, nil, false
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Time{})
	caller, ok := s.authorizeRequest(w, r, false)
	return caller, body, ok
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
	commandPath, err := url.PathUnescape(suffix)
	if err != nil || encodedPathSeparator(suffix) || !validCommandPath(commandPath) {
		writeError(w, "invalid argument", "invalid WebDriver command path")
		return
	}
	commandPath = strings.TrimRight(path.Clean("/"+commandPath), "/")
	trailingSlash := commandPath != "" && strings.HasSuffix(suffix, "/")
	suffix = (&url.URL{Path: commandPath}).EscapedPath()
	if trailingSlash {
		suffix += "/" // Retain a custom upstream route's trailing delimiter.
	}

	caller, body, ok := s.readAuthorizedBody(w, r, caller)
	if !ok {
		return
	}
	if err := s.broker.Check(r.Context(), caller, id); err != nil || d == nil {
		if d != nil && errors.Is(err, ErrSessionNotReady) {
			s.endStale(context.WithoutCancel(r.Context()), d)
		}
		writeError(w, "invalid session id", "unknown WebDriver session")
		return
	}
	started := time.Now()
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

	if !s.beginCommand(d, r.Method+" "+truncatePath(commandPath)) {
		writeError(w, "invalid session id", "unknown WebDriver session")
		return
	}
	defer s.endCommand(d)
	ctx, cancel := context.WithCancel(r.Context())
	stop := context.AfterFunc(d.commandContext, cancel)
	defer stop()
	defer cancel()
	finish, err := s.broker.BeginCommand(ctx, caller, id, commandReads(r.Method, commandPath))
	if held := (ErrDeviceHeld{}); errors.As(err, &held) { // the session lives on: only this command is refused
		s.record(r.WithContext(ctx), caller, id, writeError(w, "unknown error", held.Error()), started)
		return
	}
	if err != nil {
		writeError(w, "invalid session id", "WebDriver command could not be admitted")
		return
	}
	defer finish()

	status, handled := 0, false
	if r.Method == http.MethodPost && (commandPath == "/execute/sync" || commandPath == "/execute") {
		status, handled = s.biometric(w, r.WithContext(ctx), caller, d, body)
	}
	if !handled && d.driven.Platform == "android" {
		status, handled = s.uiautomator2State(w, r.WithContext(ctx), d, commandPath)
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
	s.record(r.WithContext(ctx), caller, id, status, started)
}

// ErrDeviceHeld is a broker's answer to a command while a person has the device; Why is for the client.
type ErrDeviceHeld struct{ Why string }

func (e ErrDeviceHeld) Error() string { return e.Why }

// commandReads says whether a command only looks at the device: a GET, or a search for elements.
func commandReads(method, path string) bool {
	return method == http.MethodGet || method == http.MethodPost && (strings.HasSuffix(path, "/element") || strings.HasSuffix(path, "/elements"))
}

func validID(id string) bool {
	return id != "" && id != "." && id != ".." && !strings.ContainsAny(id, "/\\")
}

func validCommandPath(path string) bool {
	if strings.ContainsRune(path, '\\') {
		return false
	}
	if strings.Contains(strings.ToLower(path), "%2e") || encodedPathSeparator(path) {
		return false
	}
	for _, part := range strings.Split(path, "/") {
		if part == "." || part == ".." {
			return false
		}
	}
	return true
}

func encodedPathSeparator(path string) bool {
	path = strings.ToLower(path)
	return strings.Contains(path, "%2f") || strings.Contains(path, "%5c")
}

func (s *Server) record(r *http.Request, caller Caller, id string, status int, started time.Time) {
	ctx, cancel := context.WithTimeout(r.Context(), cleanupTimeout)
	defer cancel()
	path := truncatePath(r.URL.Path)
	s.broker.Record(ctx, caller, id, r.Method, path, status, time.Since(started))
}

type errorValue struct {
	Error      string `json:"error"`
	Message    string `json:"message"`
	Stacktrace string `json:"stacktrace"`
}

func setResponseHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
}

func writeValue(w http.ResponseWriter, status int, value any) int {
	setResponseHeaders(w)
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
