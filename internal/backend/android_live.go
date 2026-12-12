package backend

import (
	"bytes"
	"context"
	"crypto/rand"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"graftdeck/internal/relay"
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
	b, err := json.Marshal(androidLiveGrant{Label: label, Expires: expires, Control: control})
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
			continue
		}
		count++
	}
	return count, nil
}

func (a *Android) LiveRelay(ancestors []string) http.Handler {
	mux := http.NewServeMux()
	slots := make(chan struct{}, 2*a.cfg.MaxInstances)
	asset := func(name, contentType string) http.HandlerFunc {
		b, err := androidViewer.ReadFile("android_viewer/" + name)
		if err != nil {
			panic(err)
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
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			http.Error(w, "screens are busy", http.StatusTooManyRequests)
			return
		}
		var frame bytes.Buffer
		if err := a.Screenshot(r.Context(), d, &frame); err != nil {
			http.Error(w, "Android screen unavailable", http.StatusBadGateway)
			return
		}
		if g.Control {
			w.Header().Set("X-Graftdeck-Control", "1")
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = frame.WriteTo(w)
	}))
	streams := make(chan struct{}, 2*a.cfg.MaxInstances)
	mux.HandleFunc("GET "+androidRelayPath+"stream", a.withLiveGrantFor(false, (androidStreamSeconds+30)*time.Second, func(w http.ResponseWriter, r *http.Request, d Device, g androidLiveGrant) {
		select {
		case streams <- struct{}{}:
			defer func() { <-streams }()
		default:
			http.Error(w, "screens are busy", http.StatusTooManyRequests)
			return
		}
		sizeCtx, done := context.WithTimeout(r.Context(), androidLiveAnswer)
		width, height, err := a.screenSize(sizeCtx, d)
		done()
		if err != nil {
			http.Error(w, "Android screen unavailable", http.StatusBadGateway)
			return
		}
		h := w.Header()
		h.Set("Content-Type", "application/octet-stream")
		h.Set("X-Graftdeck-Screen", fmt.Sprintf("%dx%d", width, height))
		if g.Control {
			h.Set("X-Graftdeck-Control", "1")
		}
		rc := http.NewResponseController(w)
		w.WriteHeader(http.StatusOK)
		_ = rc.Flush()
		// after the header an error can only end the stream; the viewer opens the next one
		_ = a.screenStream(r.Context(), d, w, func() { _ = rc.Flush() })
	}))
	mux.HandleFunc("POST "+androidRelayPath+"input", a.withLiveGrant(true, func(w http.ResponseWriter, r *http.Request, d Device, _ androidLiveGrant) {
		typ, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if typ != "application/json" {
			http.Error(w, "expected JSON input", http.StatusUnsupportedMediaType)
			return
		}
		b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
		var event androidInput
		if err != nil || json.Unmarshal(b, &event) != nil {
			http.Error(w, "invalid Android input event", http.StatusBadRequest)
			return
		}
		if err := a.input(r.Context(), d, event); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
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

func (a *Android) withLiveGrantFor(control bool, limit time.Duration, next func(http.ResponseWriter, *http.Request, Device, androidLiveGrant)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		d := Device{ID: q.Get("d")}
		token := q.Get("t")
		if !a.owns(d.ID) || !androidLiveToken.MatchString(token) {
			http.NotFound(w, r)
			return
		}
		g, err := readAndroidGrant(filepath.Join(a.linksDir(d.ID), token))
		if err != nil || !time.Now().Before(g.Expires) {
			http.NotFound(w, r)
			return
		}
		if control && !g.Control {
			http.Error(w, "watch-only link", http.StatusForbidden)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), limit)
		defer cancel()
		if limit > androidLiveAnswer {
			// a long answer (the live stream) ends soon after its link is revoked or runs out
			go func() {
				tick := time.NewTicker(2 * time.Second)
				defer tick.Stop()
				for {
					select {
					case <-ctx.Done():
						return
					case <-tick.C:
						g, err := readAndroidGrant(filepath.Join(a.linksDir(d.ID), token))
						if err != nil || !time.Now().Before(g.Expires) || (control && !g.Control) {
							cancel()
							return
						}
					}
				}
			}()
		}
		next(w, r.WithContext(ctx), d, g)
	}
}

// androidLiveAnswer bounds one live-screen answer (a frame, an input); the stream has its own, longer bound.
const androidLiveAnswer = 10 * time.Second

func (a *Android) withLiveGrant(control bool, next func(http.ResponseWriter, *http.Request, Device, androidLiveGrant)) http.HandlerFunc {
	return a.withLiveGrantFor(control, androidLiveAnswer, next)
}

var _ SessionLiveRelay = (*Android)(nil)
