package backend

import (
	"bytes"
	"context"
	"crypto/rand"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/relay"
)

//go:embed android_viewer/*
var androidViewer embed.FS

const androidRelayPath = "/android-live/"

func (*Android) DeviceUI() string                     { return androidRelayPath }
func (*Android) EnsureDeviceUI(context.Context) error { return nil }
func (*Android) LiveRelayPath() string                { return androidRelayPath }
func (a *Android) LiveRelayBase() string              { return a.cfg.LiveScreenURL }

type androidLiveGrant struct {
	Label   string
	Expires time.Time
	Control bool
	// Session is the session the link was made for: the relay's device calls carry it, so they stop at the device's
	// lease (checkLease) once the session has ended, even before its grant files are gone.
	Session string `json:",omitempty"`
}

// androidGrantWithoutSession stands for the session of a grant made before grants named theirs: it matches no lease,
// so such a link keeps working on a device outside the pool only.
const androidGrantWithoutSession = "grant-without-session"

func (g androidLiveGrant) leaseSession() string {
	if g.Session == "" {
		return androidGrantWithoutSession
	}
	return g.Session
}

var androidLiveToken = regexp.MustCompile(`^[A-Z2-7]{26,64}$`)

func (a *Android) linksDir(group string) string {
	return filepath.Join(a.state, "live", group)
}

func readAndroidGrant(path string) (androidLiveGrant, error) {
	var g androidLiveGrant
	f, err := os.Open(path)
	if err != nil {
		return g, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 2048))
	if err == nil {
		err = json.Unmarshal(b, &g)
	}
	return g, err
}

func (a *Android) LiveLink(ctx context.Context, d Device, label string, ttl time.Duration, control bool) (LiveLink, error) {
	if !a.owns(d.ID) || ttl <= 0 || len(label) > 512 {
		return LiveLink{}, errors.New("invalid Android live link parameters")
	}
	unlock, err := a.lock(ctx, d.ID, true)
	if err != nil {
		return LiveLink{}, err
	}
	defer unlock()
	if leaseSession(ctx) == "" {
		// a link for a pool device names the session it is for; one without would outlive the lease's checks
		if spares, err := a.readSpareRecords(); err != nil {
			return LiveLink{}, err
		} else if _, pooled := spares[d.ID]; pooled {
			return LiveLink{}, errors.New("a live link for an Android pool device needs its session")
		}
	}
	if _, err := a.transport(ctx, d); err != nil {
		return LiveLink{}, err
	}
	dir := a.linksDir(d.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return LiveLink{}, err
	}
	count, err := a.pruneLinks(dir, "")
	if err != nil {
		return LiveLink{}, err
	}
	if count >= 256 {
		return LiveLink{}, errors.New("too many active live links on this Android device")
	}
	expires := time.Now().Add(ttl).UTC()
	b, err := json.Marshal(androidLiveGrant{Label: label, Expires: expires, Control: control, Session: leaseSession(ctx)})
	if err != nil {
		return LiveLink{}, err
	}
	token := rand.Text()
	if err := os.WriteFile(filepath.Join(dir, token), b, 0o600); err != nil {
		return LiveLink{}, err
	}
	query := url.Values{"d": {d.ID}, "t": {token}}
	return LiveLink{Path: androidRelayPath + "?" + query.Encode(), Expires: expires}, nil
}

func (a *Android) RevokeLinks(ctx context.Context, d Device, label string) error {
	if !a.owns(d.ID) || label == "" {
		return errors.New("invalid Android live link revocation")
	}
	unlock, err := a.lock(ctx, d.ID, true)
	if err != nil {
		return err
	}
	defer unlock()
	_, err = a.pruneLinks(a.linksDir(d.ID), label)
	return err
}

func (a *Android) pruneLinks(dir, label string) (int, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	count := 0
	now := time.Now()
	for _, e := range entries {
		if !e.Type().IsRegular() || !androidLiveToken.MatchString(e.Name()) {
			continue
		}
		p := filepath.Join(dir, e.Name())
		grant, err := readAndroidGrant(p)
		revoke := label != "" && (grant.Label == label || strings.HasPrefix(grant.Label, label+"-"))
		if err != nil || !now.Before(grant.Expires) || revoke {
			if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
				return count, err
			}
			cancelAndroidGrant(p)
			continue
		}
		count++
	}
	return count, nil
}

// The panel and local tools can use different backend instances in one process.
var androidGrantRequests = struct {
	sync.Mutex
	active map[string]map[context.Context]context.CancelCauseFunc
}{active: make(map[string]map[context.Context]context.CancelCauseFunc)}

func trackAndroidGrant(path string, ctx context.Context, cancel context.CancelCauseFunc) func() {
	requests := &androidGrantRequests
	requests.Lock()
	if requests.active[path] == nil {
		requests.active[path] = make(map[context.Context]context.CancelCauseFunc)
	}
	requests.active[path][ctx] = cancel
	requests.Unlock()
	return func() {
		requests.Lock()
		defer requests.Unlock()
		delete(requests.active[path], ctx)
		if len(requests.active[path]) == 0 {
			delete(requests.active, path)
		}
	}
}

func cancelAndroidGrant(path string) {
	requests := &androidGrantRequests
	requests.Lock()
	defer requests.Unlock()
	for _, cancel := range requests.active[path] {
		cancel(errAndroidLiveGrant)
	}
}

func (a *Android) LiveRelay(ancestors []string) http.Handler {
	return a.liveRelay(ancestors, 15*time.Second)
}

const (
	androidStreamsPerGrant = 2
	androidSoundsPerGrant  = 1
	androidInputsPerDevice = 4
)

type androidLiveSlots struct {
	mu     sync.Mutex
	active map[string]int
	limit  int
}

func (s *androidLiveSlots) try(key string) (release func(), ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active[key] >= s.limit {
		return nil, false
	}
	s.active[key]++
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.active[key]--
		if s.active[key] == 0 {
			delete(s.active, key)
		}
	}, true
}

type androidLiveWriter struct {
	http.ResponseWriter
	controller *http.ResponseController
	timeout    time.Duration
	stop       context.CancelFunc
	writeErr   error
}

func newAndroidLiveWriter(w http.ResponseWriter, timeout time.Duration, stop context.CancelFunc) *androidLiveWriter {
	// The panel's logging wrapper exposes Flush without the underlying error.
	// Keep it for writes and use the underlying controller for I/O errors.
	base := w
	for {
		if _, ok := base.(interface{ FlushError() error }); ok {
			break
		}
		outer, ok := base.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			break
		}
		base = outer.Unwrap()
	}
	return &androidLiveWriter{ResponseWriter: w, controller: http.NewResponseController(base), timeout: timeout, stop: stop}
}

func (w *androidLiveWriter) startWrite() error {
	if w.writeErr != nil {
		return w.writeErr
	}
	err := w.controller.SetWriteDeadline(time.Now().Add(w.timeout))
	if errors.Is(err, http.ErrNotSupported) {
		return nil
	}
	if err != nil {
		w.finishWrite(err)
	}
	return err
}

func (w *androidLiveWriter) finishWrite(err error) {
	if err != nil {
		w.writeErr = err
		w.stop()
		return
	}
	// A stream can be idle while the device screen is unchanged.
	_ = w.controller.SetWriteDeadline(time.Time{})
}

func (w *androidLiveWriter) WriteHeader(status int) {
	if w.startWrite() == nil {
		w.ResponseWriter.WriteHeader(status)
		w.finishWrite(nil)
	}
}

func (w *androidLiveWriter) Write(p []byte) (int, error) {
	if err := w.startWrite(); err != nil {
		return 0, err
	}
	n, err := w.ResponseWriter.Write(p)
	w.finishWrite(err)
	return n, err
}

func (w *androidLiveWriter) flush() error {
	if err := w.startWrite(); err != nil {
		return err
	}
	err := w.controller.Flush()
	w.finishWrite(err)
	return err
}

func (a *Android) liveRelay(ancestors []string, writeTimeout time.Duration) http.Handler {
	return a.liveRelayWithScrcpy(ancestors, writeTimeout, a.startScrcpy)
}

var androidViewerID = regexp.MustCompile(`^[0-9a-f]{32}$`)

func androidPointerOwner(r *http.Request) string {
	query := r.URL.Query()
	viewer := query.Get("v")
	if !androidViewerID.MatchString(viewer) {
		return ""
	}
	return query.Get("t") + "/" + viewer
}

func (a *Android) liveRelayWithScrcpy(ancestors []string, writeTimeout time.Duration, start scrcpyStart) http.Handler {
	mux := http.NewServeMux()
	slots := make(chan struct{}, 2*a.cfg.MaxInstances)
	asset := func(name, contentType string) http.HandlerFunc {
		b, err := androidViewer.ReadFile("android_viewer/" + name)
		if err != nil {
			panic(err)
		}
		if name == "index.html" {
			ms := config.Dur(a.cfg.Scrcpy.StartTimeout).Milliseconds()
			b = bytes.ReplaceAll(b, []byte("SCRCPY_START_TIMEOUT_MS"), strconv.AppendInt(nil, ms, 10))
		}
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", contentType)
			_, _ = w.Write(b)
		}
	}
	page := asset("index.html", "text/html; charset=utf-8")
	mux.HandleFunc("GET "+androidRelayPath+"{$}", a.withLiveGrant(false, func(w http.ResponseWriter, r *http.Request, d Device, g androidLiveGrant) {
		if g.Control {
			w.Header().Set("X-Graftdeck-Control", "1")
		}
		page(w, r)
	}))
	mux.HandleFunc("GET "+androidRelayPath+"viewer.js", asset("viewer.js", "text/javascript; charset=utf-8"))
	mux.HandleFunc("GET "+androidRelayPath+"viewer.css", asset("viewer.css", "text/css; charset=utf-8"))
	mux.HandleFunc("GET "+androidRelayPath+"screen", a.withLiveGrant(false, func(w http.ResponseWriter, r *http.Request, d Device, g androidLiveGrant) {
		ctx, stop := context.WithCancel(r.Context())
		defer stop()
		writer := newAndroidLiveWriter(w, writeTimeout, stop)
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			http.Error(writer, "screens are busy", http.StatusTooManyRequests)
			return
		}
		var frame bytes.Buffer
		if err := a.Screenshot(ctx, d, &frame); err != nil {
			http.Error(writer, "Android screen unavailable", http.StatusBadGateway)
			return
		}
		if g.Control {
			w.Header().Set("X-Graftdeck-Control", "1")
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("X-Graftdeck-Transport", "screenshots")
		w.Header().Set("Content-Length", strconv.Itoa(frame.Len()))
		if _, err := frame.WriteTo(writer); err == nil {
			_ = writer.flush()
		}
	}))
	streams := make(chan struct{}, 2*a.cfg.MaxInstances)
	perGrant := androidLiveSlots{active: make(map[string]int), limit: androidStreamsPerGrant}
	perDevice := androidLiveSlots{active: make(map[string]int), limit: a.cfg.LiveStreamsPerDevice}
	mux.HandleFunc("GET "+androidRelayPath+"stream", a.withLiveGrantFor(false, 0, func(w http.ResponseWriter, r *http.Request, d Device, g androidLiveGrant) {
		ctx, stop := context.WithCancel(r.Context())
		defer stop()
		writer := newAndroidLiveWriter(w, writeTimeout, stop)
		release, ok := perGrant.try(r.URL.Query().Get("t"))
		if !ok {
			http.Error(writer, "screens are busy", http.StatusTooManyRequests)
			return
		}
		defer release()
		releaseDevice, ok := perDevice.try(d.ID)
		if !ok {
			http.Error(writer, "screens are busy", http.StatusTooManyRequests)
			return
		}
		defer releaseDevice()
		select {
		case streams <- struct{}{}:
			defer func() { <-streams }()
		default:
			http.Error(writer, "screens are busy", http.StatusTooManyRequests)
			return
		}
		path := filepath.Join(a.linksDir(d.ID), r.URL.Query().Get("t"))
		a.relayAndroidStream(ctx, writer, r, d, path, g, start)
	}))
	// The device's sound for a viewer that turned Sound on. Watching is enough: a watch link hears the device too. It
	// rides on the screen's scrcpy session, one sound stream per link.
	sounds := androidLiveSlots{active: make(map[string]int), limit: androidSoundsPerGrant}
	mux.HandleFunc("GET "+androidRelayPath+"audio", a.withLiveGrantFor(false, 0, func(w http.ResponseWriter, r *http.Request, d Device, _ androidLiveGrant) {
		ctx, stop := context.WithCancel(r.Context())
		defer stop()
		writer := newAndroidLiveWriter(w, writeTimeout, stop)
		release, ok := sounds.try(r.URL.Query().Get("t"))
		if !ok {
			http.Error(writer, "sound already plays for this link", http.StatusTooManyRequests)
			return
		}
		defer release()
		path := filepath.Join(a.linksDir(d.ID), r.URL.Query().Get("t"))
		a.relayAndroidAudio(ctx, writer, r, d, path, start)
	}))
	inputs := androidLiveSlots{active: make(map[string]int), limit: androidInputsPerDevice}
	mux.HandleFunc("POST "+androidRelayPath+"input", a.withLiveGrantFor(true, androidLiveAnswer+config.Dur(a.cfg.Scrcpy.StartTimeout), func(w http.ResponseWriter, r *http.Request, d Device, _ androidLiveGrant) {
		rc := http.NewResponseController(w)
		deadline, _ := r.Context().Deadline()
		if err := rc.SetReadDeadline(minTime(deadline, time.Now().Add(androidLiveAnswer))); err != nil && !errors.Is(err, http.ErrNotSupported) {
			http.Error(w, "Android input unavailable", http.StatusInternalServerError)
			return
		}
		typ, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if typ != "application/json" {
			http.Error(w, "expected JSON input", http.StatusUnsupportedMediaType)
			return
		}
		release, ok := inputs.try(d.ID)
		if !ok {
			if r.ProtoMajor == 1 {
				// Send the rejection without waiting for the unread body.
				w.Header().Set("Connection", "close")
			}
			http.Error(w, "Android input is busy", http.StatusTooManyRequests)
			return
		}
		defer release()
		b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, scrcpyInputJSONBytes))
		if err == nil {
			_ = rc.SetReadDeadline(time.Time{})
		}
		var event androidInput
		if err != nil || json.Unmarshal(b, &event) != nil || (event.Type != "paste" && len(b) > 4096) {
			http.Error(w, "invalid Android input event", http.StatusBadRequest)
			return
		}
		path := filepath.Join(a.linksDir(d.ID), r.URL.Query().Get("t"))
		if _, ok := checkAndroidLiveGrant(w, r, path, true); !ok {
			return
		}
		check := func() bool {
			g, err := readAndroidGrant(path)
			return err == nil && g.Control && time.Now().Before(g.Expires)
		}
		ctx := r.Context()
		if err := a.dispatchAndroidInput(ctx, d, event, androidPointerOwner(r), check, start); err != nil {
			switch {
			case errors.Is(err, errAndroidInputGrant), errors.Is(context.Cause(ctx), errAndroidLiveGrant):
				if _, ok := checkAndroidLiveGrant(w, r, path, true); ok {
					http.NotFound(w, r)
				}
			default:
				http.Error(w, err.Error(), http.StatusBadRequest)
			}
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src blob:; connect-src 'self'; form-action 'none'; base-uri 'none'")
		relay.Reframe(h, append([]string{"'self'"}, ancestors...))
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	})
}

func checkAndroidLiveGrant(w http.ResponseWriter, r *http.Request, path string, control bool) (androidLiveGrant, bool) {
	g, err := readAndroidGrant(path)
	if err != nil || !time.Now().Before(g.Expires) {
		http.NotFound(w, r)
		return g, false
	}
	if control && !g.Control {
		http.Error(w, "watch-only link", http.StatusForbidden)
		return g, false
	}
	return g, true
}

var errAndroidLiveGrant = errors.New("Android live grant revoked")

func (a *Android) withLiveGrantFor(control bool, limit time.Duration, next func(http.ResponseWriter, *http.Request, Device, androidLiveGrant)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		d := Device{ID: q.Get("d")}
		token := q.Get("t")
		if !a.owns(d.ID) || !androidLiveToken.MatchString(token) {
			http.NotFound(w, r)
			return
		}
		path := filepath.Join(a.linksDir(d.ID), token)
		g, ok := checkAndroidLiveGrant(w, r, path, control)
		if !ok {
			return
		}
		deadline := g.Expires
		if limit > 0 {
			deadline = minTime(deadline, time.Now().Add(limit))
		}
		bounded, stop := context.WithDeadline(r.Context(), deadline)
		defer stop()
		ctx, cancel := context.WithCancelCause(bounded)
		defer cancel(nil)
		untrack := trackAndroidGrant(path, ctx, cancel)
		defer untrack()
		// Revocation may have removed the grant between the initial read and registration.
		if _, ok := checkAndroidLiveGrant(w, r, path, control); !ok {
			return
		}
		if limit == 0 || control {
			// Also detect grant files removed by another process.
			go func() {
				tick := time.NewTicker(config.Dur(a.cfg.LiveGrantRecheck))
				defer tick.Stop()
				for {
					select {
					case <-ctx.Done():
						return
					case <-tick.C:
						g, err := readAndroidGrant(path)
						if err != nil || !time.Now().Before(g.Expires) || (control && !g.Control) {
							cancel(errAndroidLiveGrant)
							return
						}
					}
				}
			}()
		}
		next(w, r.WithContext(WithLeaseSession(ctx, g.leaseSession())), d, g)
	}
}

// androidLiveAnswer bounds one live-screen answer (a frame, an input); the stream has its own, longer bound.
const androidLiveAnswer = 10 * time.Second

func (a *Android) withLiveGrant(control bool, next func(http.ResponseWriter, *http.Request, Device, androidLiveGrant)) http.HandlerFunc {
	return a.withLiveGrantFor(control, androidLiveAnswer, next)
}

var _ SessionLiveRelay = (*Android)(nil)
