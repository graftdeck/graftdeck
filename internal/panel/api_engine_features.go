package panel

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/graftdeck/graftdeck/internal/admin"
	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/session"
	"github.com/graftdeck/graftdeck/internal/store"
)

// What the Engines page and the simulator screen read beyond the older routes (docs/UI.md): an engine's
// pre-translation with a stuck run named as such, one overview per engine, a device's thumbnail, and the notes on a
// session's steps that only the engine can give. An engine without a capability answers "supported": false (or 404
// for a picture): the page shows only what is there.

type pretransView = admin.PretranslationView

func (s *Server) pretranslationOf(ctx context.Context, name string) pretransView {
	return s.adminService().PretranslationOf(ctx, name)
}

// watchPretranslation samples every engine's pre-translation (housekeeping calls it), so a run that got stuck while
// nobody looked is known as stuck, and logged, when someone does.
func (s *Server) watchPretranslation(ctx context.Context) {
	for _, n := range s.Manager.Names() {
		if b, err := s.Manager.Backend(n); err == nil {
			if _, ok := b.(backend.Pretranslator); ok {
				s.pretranslationOf(ctx, n)
			}
		}
	}
}

func (s *Server) poolTimeout() time.Duration {
	return s.adminService().PoolTimeout()
}

func (s *Server) addPool(out map[string]any, r *http.Request, name string, b backend.Backend) {
	s.adminService().AddPool(out, admin.Request{Context: r.Context(), Principal: principalOf(r)}, name, b)
}

// thumbFresh is how long a device's thumbnail is served from memory; thumbKeep is how long one nobody asks for stays.
const (
	thumbFresh = 3 * time.Second
	thumbKeep  = time.Minute
)

// thumbCache shares a fetch among viewers of the same session, even when the engine reuses device names.
type thumbCache struct {
	mu sync.Mutex
	m  map[thumbKey]*thumbEntry
}

type thumbKey struct{ session, device string }

type thumbEntry struct {
	img  []byte
	at   time.Time
	wait chan struct{} // closed when the fetch in progress ends
}

func (c *thumbCache) get(key thumbKey, fetch func() []byte) []byte {
	c.mu.Lock()
	if c.m == nil {
		c.m = map[thumbKey]*thumbEntry{}
	}
	for k, e := range c.m {
		if e.wait == nil && time.Since(e.at) > thumbKeep {
			delete(c.m, k)
		}
	}
	e := c.m[key]
	if e == nil {
		e = &thumbEntry{}
		c.m[key] = e
	}
	if e.wait != nil { // someone fetches it right now: take their answer
		ch := e.wait
		c.mu.Unlock()
		<-ch
		c.mu.Lock()
		img := e.img
		c.mu.Unlock()
		return img
	}
	if !e.at.IsZero() && time.Since(e.at) < thumbFresh {
		img := e.img
		c.mu.Unlock()
		return img
	}
	ch := make(chan struct{})
	e.wait = ch
	c.mu.Unlock()
	img := fetch()
	c.mu.Lock()
	e.img, e.at, e.wait = img, time.Now(), nil
	c.mu.Unlock()
	close(ch)
	return img
}

// thumb is a small picture of a session's device for lists: image/jpeg, or 404 when the engine has none (or the
// device is off).
func (s *Server) thumb(w http.ResponseWriter, r *http.Request) {
	x, err := s.Manager.Store.Get(r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	b, err := s.Manager.Backend(x.Backend)
	if err != nil {
		fail(w, err)
		return
	}
	th, ok := b.(backend.Thumbnailer)
	dev := x.Endpoints["device"]
	if !ok || dev == "" || x.State != store.Ready {
		http.Error(w, "no picture", http.StatusNotFound)
		return
	}
	img := s.thumbs.get(thumbKey{session: x.ID, device: dev}, func() []byte {
		ctx := backend.WithLeaseSession(context.WithoutCancel(r.Context()), x.ID)
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		img, ok, err := th.Thumbnail(ctx, backend.Device{ID: dev})
		if err != nil {
			s.log.Debug("thumbnail failed", "event", "thumb", "backend", x.Backend, "device", dev, "err", err.Error())
		}
		if err != nil || !ok {
			return nil
		}
		return img
	})
	if len(img) == 0 {
		http.Error(w, "no picture", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(img)
}

// sessionProgress is the session's steps with the notes only its engine can give: a device start that is held back,
// an install that waits for the engine's pre-translation, a build for a real iPhone being converted.
func (s *Server) sessionProgress(ctx context.Context, x *store.Session) []session.Step {
	steps, err := s.Manager.Progress(x.ID)
	if err != nil {
		return []session.Step{}
	}
	b, berr := s.Manager.Backend(x.Backend)
	if berr != nil {
		return steps
	}
	for i := range steps {
		st := &steps[i]
		if st.State != session.StepNow || st.Note != "" {
			continue
		}
		switch st.ID {
		case session.StepDevice:
			if dd, ok := b.(backend.DeviceDetailer); ok {
				v := slow.get("device-details/"+x.Backend, 4*time.Second, func(ctx context.Context) (any, error) { return dd.DeviceDetails(ctx) })
				if ds, ok := v.Val.([]backend.DeviceDetail); ok {
					for _, d := range ds {
						if d.ID == x.Endpoints["device"] && d.Waiting != "" {
							st.Note = "Waiting for room on the engine: " + d.Waiting
						}
					}
				}
			}
		case session.StepInstall:
			if _, ok := b.(backend.Pretranslator); ok {
				if p := s.pretranslationOf(ctx, x.Backend); p.Error == "" && p.State == "running" {
					st.Note = fmt.Sprintf("%s is pre-translating and the install waits for it.", x.Backend)
					if p.ChunksTotal > 0 { // a run that has just begun has no parts to count yet
						st.Note = fmt.Sprintf("%s is pre-translating (%d of %d parts) and the install waits for it.", x.Backend, p.ChunksDone, p.ChunksTotal)
					}
					if p.Stalled {
						st.Note = fmt.Sprintf("%s is pre-translating and has made no progress for %d minutes; the install waits for it. An admin can stop it under Engines.",
							x.Backend, p.StalledForMS/60000)
					}
				}
			}
			if st.Note == "" {
				if p, _ := x.Stats[session.StatAppPlatform].(string); p == "device" {
					st.Note = "This is a build for a real iPhone: the engine converts it for the simulator while installing."
				}
			}
		}
	}
	return steps
}
