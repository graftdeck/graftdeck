package panel

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	"graftdeck/internal/backend"
	"graftdeck/internal/identity"
	"graftdeck/internal/session"
	"graftdeck/internal/store"
)

// What the Engines page and the simulator screen read beyond the older routes (docs/UI.md): an engine's
// pre-translation with a stuck run named as such, one overview per engine, a device's thumbnail, and the notes on a
// session's steps that only the engine can give. An engine without a capability answers "supported": false (or 404
// for a picture): the page shows only what is there.

// defaultPretranslationStall is used when PretranslationStall is not set (panel.pretranslation_stall).
const defaultPretranslationStall = 5 * time.Minute

// pretransView is an engine's pre-translation as the panel shows it.
type pretransView struct {
	Supported bool `json:"supported"`
	backend.Pretranslation
	Stalled      bool   `json:"stalled"`                  // running, and no progress for longer than panel.pretranslation_stall
	StalledForMS int64  `json:"stalled_for_ms,omitempty"` // how long the run's numbers have stood still
	Error        string `json:"error,omitempty"`          // the engine did not answer
}

// pretransTracker remembers, per engine, the last answer (a page polling every few seconds does not ask the engine
// each time) and since when a running pre-translation's numbers have not moved.
type pretransTracker struct {
	mu sync.Mutex
	m  map[string]*pretransSeen
}

type pretransSeen struct {
	view     pretransView
	at       time.Time // when the engine was last asked
	mark     string    // the run's progress mark
	since    time.Time // when that mark was first seen
	reported bool      // the stall was logged
}

const pretransFresh = 2 * time.Second

// pretranslationOf reads an engine's pre-translation (at most every pretransFresh) and judges whether it is stuck.
func (s *Server) pretranslationOf(ctx context.Context, name string, pt backend.Pretranslator) pretransView {
	s.pretrans.mu.Lock()
	if s.pretrans.m == nil {
		s.pretrans.m = map[string]*pretransSeen{}
	}
	e := s.pretrans.m[name]
	if e == nil {
		e = &pretransSeen{}
		s.pretrans.m[name] = e
	}
	if time.Since(e.at) < pretransFresh {
		v := e.view
		s.pretrans.mu.Unlock()
		return v
	}
	s.pretrans.mu.Unlock()
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	p, err := pt.Pretranslation(cctx)
	cancel()
	now := time.Now()
	s.pretrans.mu.Lock()
	defer s.pretrans.mu.Unlock()
	e.at = now
	if err != nil {
		e.view = pretransView{Supported: true, Pretranslation: backend.Pretranslation{State: "idle", Actions: []string{}}, Error: err.Error()}
		return e.view
	}
	if p.Actions == nil {
		p.Actions = []string{}
	}
	v := pretransView{Supported: true, Pretranslation: p}
	if p.State != "running" {
		e.mark, e.since, e.reported = "", time.Time{}, false
	} else {
		if p.Mark != e.mark || e.since.IsZero() {
			e.mark, e.since, e.reported = p.Mark, now, false
		}
		limit := s.PretranslationStall
		if limit <= 0 {
			limit = defaultPretranslationStall
		}
		if still := now.Sub(e.since); still >= limit {
			v.Stalled, v.StalledForMS = true, still.Milliseconds()
			if !e.reported { // once per stall, so the log shows when it began
				e.reported = true
				s.log.Warn("pre-translation makes no progress", "event", "pretranslation.stalled", "backend", name,
					"chunks_done", p.ChunksDone, "chunks_total", p.ChunksTotal, "still_ms", still.Milliseconds())
			}
		}
	}
	e.view = v
	return v
}

// watchPretranslation samples every engine's pre-translation (housekeeping calls it), so a run that got stuck while
// nobody looked is known as stuck, and logged, when someone does.
func (s *Server) watchPretranslation(ctx context.Context) {
	for _, n := range s.Manager.Names() {
		if b, err := s.Manager.Backend(n); err == nil {
			if pt, ok := b.(backend.Pretranslator); ok {
				s.pretranslationOf(ctx, n, pt)
			}
		}
	}
}

func (s *Server) pretranslation(w http.ResponseWriter, r *http.Request) {
	n := r.PathValue("name")
	b, err := s.Manager.Backend(n)
	if err != nil {
		fail(w, err)
		return
	}
	pt, ok := b.(backend.Pretranslator)
	if !ok {
		writeJSON(w, map[string]any{"supported": false})
		return
	}
	writeJSON(w, s.pretranslationOf(r.Context(), n, pt))
}

// pretranslationAction does one of the actions the engine's last answer listed (x86sim: start, stop).
func (s *Server) pretranslationAction(w http.ResponseWriter, r *http.Request) {
	n, action := r.PathValue("name"), r.PathValue("action")
	b, err := s.Manager.Backend(n)
	if err != nil {
		fail(w, err)
		return
	}
	pt, ok := b.(backend.Pretranslator)
	if !ok {
		fail(w, backend.ErrUnsupported{Backend: n, Op: "steer a pre-translation", Why: "this engine has none"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	if err := pt.PretranslationAction(ctx, action); err != nil {
		badRequest(w, err.Error())
		return
	}
	s.audit(r, principalOf(r), "", "pretranslation."+action, n, nil)
	s.pretrans.mu.Lock()
	if e := s.pretrans.m[n]; e != nil {
		e.at = time.Time{} // the next read asks the engine again
	}
	s.pretrans.mu.Unlock()
	writeJSON(w, s.pretranslationOf(r.Context(), n, pt))
}

const (
	defaultPoolStatusTimeout = 3 * time.Second
	defaultPoolStatusTTL     = 5 * time.Second
)

type poolCache struct {
	entries sync.Map
}

type poolEntry struct {
	mu     sync.Mutex
	at     time.Time
	status backend.PoolStatus
	failed bool
}

func (s *Server) addPool(out map[string]any, r *http.Request, name string, b backend.Backend) {
	p, ok := b.(backend.Pooler)
	if !ok {
		return
	}
	entry, _ := s.pools.entries.LoadOrStore(name, &poolEntry{})
	e := entry.(*poolEntry)
	e.mu.Lock()
	defer e.mu.Unlock()
	ttl := s.PoolStatusTTL
	if ttl <= 0 {
		ttl = defaultPoolStatusTTL
	}
	if time.Since(e.at) >= ttl {
		// One caller refreshes this engine for every page, even if its own browser disconnects.
		timeout := s.PoolStatusTimeout
		if timeout <= 0 {
			timeout = defaultPoolStatusTimeout
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), timeout)
		status, err := p.PoolStatus(ctx)
		timedOut := ctx.Err() == context.DeadlineExceeded
		cancel()
		if (err != nil || timedOut) && !e.failed {
			s.log.Warn("could not read ready devices", "event", "pool.status", "engine", name, "timeout", timedOut)
		}
		e.status, e.failed, e.at = status, err != nil || timedOut, time.Now()
	}
	if e.failed {
		return
	}
	if e.status.Size > 0 {
		out["pool"] = e.status
	} else if e.status.Size == 0 && principalOf(r).InstanceAdmin {
		out["pool_off"] = true
	}
}

// engineOverview is one engine on one screen: is it healthy, what its setup lacks (with the fix), its host, its
// devices with the session that owns each, how much room it has, and its pre-translation. Slow answers come from
// the same cache the older routes fill; "checking" says a first answer is still on its way.
func (s *Server) engineOverview(w http.ResponseWriter, r *http.Request) {
	n := r.PathValue("name")
	b, err := s.Manager.Backend(n)
	if err != nil {
		fail(w, err)
		return
	}
	if !principalOf(r).Can(identity.PermInstance) {
		// Viewers can see aggregate pool counts without seeing device IDs or sessions from other organizations.
		out := map[string]any{"name": n}
		s.addPool(out, r, n, b)
		writeJSON(w, out)
		return
	}
	health := s.backendHealth(n, b)
	out := map[string]any{"name": n, "default": n == s.Manager.Default, "caps": caps(b),
		"health": map[string]any{"ok": health.Err == "" && !health.At.IsZero(), "error": health.Err, "checked": health.At, "checking": health.Checking, "facts": health.Val}}
	s.addPool(out, r, n, b)
	if image, ok := b.(backend.ImageFetcher); ok {
		out["image_build"] = image.ImageBuild()
	}
	if n == "x86sim" {
		if _, port, err := net.SplitHostPort(s.X86SimListen); err == nil {
			local := net.JoinHostPort("127.0.0.1", port)
			out["setup_url"], out["setup_forward"] = "http://"+local+"/", "ssh -L "+port+":"+local+" <engine-host>"
		}
	}
	if _, ok := b.(backend.Toolchain); ok {
		tc := s.backendToolchain(n, b)
		t := map[string]any{"error": tc.Err, "checked": tc.At, "checking": tc.Checking}
		if v, ok := tc.Val.(backend.ToolchainInfo); ok {
			problems := []backend.Check{}
			for _, c := range v.Checks {
				if c.Status != "ok" {
					problems = append(problems, c)
				}
			}
			t["xcode"], t["version"], t["runtimes"], t["checks"], t["problems"] = v.Xcode, v.Version, v.Runtimes, v.Checks, problems
			out["host"] = v.Host
		}
		out["toolchain"] = t
	}
	owner := map[string]*store.Session{}
	if live, err := s.Manager.Store.List(true); err == nil {
		for _, x := range live {
			if x.Backend == n {
				owner[x.Endpoints["device"]] = x
			}
		}
	}
	withSession := func(id string, m map[string]any) map[string]any {
		if x := owner[id]; x != nil {
			m["session"] = map[string]any{"id": x.ID, "state": x.State, "actor": x.Actor}
		}
		return m
	}
	devs := map[string]any{"list": []any{}}
	switch l := b.(type) {
	case backend.DeviceDetailer:
		v := slow.get("device-details/"+n, 4*time.Second, func(ctx context.Context) (any, error) { return l.DeviceDetails(ctx) })
		devs["error"], devs["checked"], devs["checking"] = v.Err, v.At, v.Checking
		if ds, ok := v.Val.([]backend.DeviceDetail); ok {
			list := []any{}
			for _, d := range ds {
				list = append(list, withSession(d.ID, map[string]any{"device": d}))
			}
			devs["list"] = list
		}
	case backend.DeviceLister:
		v := slow.get("devices/"+n, 4*time.Second, func(ctx context.Context) (any, error) { return l.Devices(ctx) })
		devs["error"], devs["checked"], devs["checking"] = v.Err, v.At, v.Checking
		if ds, ok := v.Val.([]backend.DeviceState); ok {
			list := []any{}
			for _, d := range ds {
				list = append(list, withSession(d.ID, map[string]any{"device": d}))
			}
			devs["list"] = list
		}
	default:
		devs["error"] = "this engine cannot list its devices"
	}
	out["devices"] = devs
	if cr, ok := b.(backend.CapacityReporter); ok {
		v := slow.get("capacity/"+n, 5*time.Second, func(ctx context.Context) (any, error) { return cr.Capacity(ctx) })
		c := map[string]any{"error": v.Err, "checked": v.At, "checking": v.Checking}
		if cv, ok := v.Val.(backend.Capacity); ok {
			c["value"] = cv
		}
		out["capacity"] = c
	}
	if pt, ok := b.(backend.Pretranslator); ok {
		out["pretranslation"] = s.pretranslationOf(r.Context(), n, pt)
	} else {
		out["pretranslation"] = map[string]any{"supported": false}
	}
	writeJSON(w, out)
}

// thumbFresh is how long a device's thumbnail is served from memory; thumbKeep is how long one nobody asks for stays.
const (
	thumbFresh = 3 * time.Second
	thumbKeep  = time.Minute
)

// thumbCache holds the last picture per device for a few seconds: a list of cards polled by several people asks the
// engine once, and a device's first picture is fetched once however many ask at the same moment.
type thumbCache struct {
	mu sync.Mutex
	m  map[string]*thumbEntry
}

type thumbEntry struct {
	img  []byte
	at   time.Time
	wait chan struct{} // closed when the fetch in progress ends
}

func (c *thumbCache) get(key string, fetch func() []byte) []byte {
	c.mu.Lock()
	if c.m == nil {
		c.m = map[string]*thumbEntry{}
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
	img := s.thumbs.get(x.Backend+"/"+dev, func() []byte {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 20*time.Second)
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
	w.Header().Set("Cache-Control", "private, max-age=3")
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
			if pt, ok := b.(backend.Pretranslator); ok {
				if p := s.pretranslationOf(ctx, x.Backend, pt); p.Error == "" && p.State == "running" {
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
