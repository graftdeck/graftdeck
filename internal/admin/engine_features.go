package admin

import (
	"context"
	"net"
	"sync"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/store"
)

// defaultPretranslationStall is used when PretranslationStall is not set (panel.pretranslation_stall).
const defaultPretranslationStall = 5 * time.Minute

// PretranslationView is an engine's pre-translation as the panel shows it.
type PretranslationView struct {
	Supported bool `json:"supported"`
	backend.Pretranslation
	Stalled      bool   `json:"stalled"`                  // running, and no progress for longer than panel.pretranslation_stall
	StalledForMS int64  `json:"stalled_for_ms,omitempty"` // how long the run's numbers have stood still
	Error        string `json:"error,omitempty"`          // the engine did not answer
}

// PretranslationTracker remembers how long each engine's pre-translation has stood still.
type PretranslationTracker struct {
	mu sync.Mutex
	m  map[string]*pretransSeen
}

type pretransSeen struct {
	view     PretranslationView
	at       time.Time // when the last sample was taken
	mark     string    // the run's progress mark
	since    time.Time // when that mark was first seen
	reported bool      // the stall was logged
}

// pretranslationOf uses the same samples as session details to judge whether a run is stuck.
func (s *Service) PretranslationOf(ctx context.Context, name string) PretranslationView {
	p, now, err := s.Manager.Pretranslation(ctx, name)
	s.Pretrans.mu.Lock()
	defer s.Pretrans.mu.Unlock()
	if s.Pretrans.m == nil {
		s.Pretrans.m = map[string]*pretransSeen{}
	}
	e := s.Pretrans.m[name]
	if e == nil {
		e = &pretransSeen{}
		s.Pretrans.m[name] = e
	}
	if !now.After(e.at) {
		return e.view
	}
	e.at = now
	if err != nil {
		e.view = PretranslationView{Supported: true, Pretranslation: backend.Pretranslation{State: "idle", Actions: []string{}}, Error: err.Error()}
		return e.view
	}
	if p.Actions == nil {
		p.Actions = []string{}
	}
	v := PretranslationView{Supported: true, Pretranslation: p}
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
				s.logger().Warn("pre-translation makes no progress", "event", "pretranslation.stalled", "backend", name,
					"chunks_done", p.ChunksDone, "chunks_total", p.ChunksTotal, "still_ms", still.Milliseconds())
			}
		}
	}
	e.view = v
	return v
}

func (s *Service) Pretranslation(r Request) Result {
	n := r.PathValue("name")
	b, err := s.Manager.Backend(n)
	if err != nil {
		return Failure(err)
	}
	_, ok := b.(backend.Pretranslator)
	if !ok {
		return success(map[string]any{"supported": false})
	}
	return success(s.PretranslationOf(r.Context, n))
}

// pretranslationAction does one of the actions the engine's last answer listed (x86sim: start, stop).
func (s *Service) PretranslationAction(r Request) Result {
	n, action := r.PathValue("name"), r.PathValue("action")
	b, err := s.Manager.Backend(n)
	if err != nil {
		return Failure(err)
	}
	pt, ok := b.(backend.Pretranslator)
	if !ok {
		return Failure(backend.ErrUnsupported{Backend: n, Op: "steer a pre-translation", Why: "this engine has none"})
	}
	ctx, cancel := context.WithTimeout(r.Context, time.Minute)
	defer cancel()
	if err := pt.PretranslationAction(ctx, action); err != nil {
		return badRequest(err.Error())
	}
	s.audit(r, "", "pretranslation."+action, n, nil)
	s.Manager.InvalidatePretranslation(n)
	return success(s.PretranslationOf(r.Context, n))
}

const (
	defaultPoolStatusTimeout = 3 * time.Second
	defaultPoolStatusTTL     = 5 * time.Second
)

type PoolCache struct {
	entries sync.Map
}

type poolEntry struct {
	mu     sync.Mutex
	at     time.Time
	status backend.PoolStatus
	failed bool
}

func (s *Service) PoolTimeout() time.Duration {
	if s.PoolStatusTimeout > 0 {
		return s.PoolStatusTimeout
	}
	return defaultPoolStatusTimeout
}

func (s *Service) AddPool(out map[string]any, r Request, name string, b backend.Backend) {
	p, ok := b.(backend.Pooler)
	if !ok {
		return
	}
	entry, _ := s.Pools.entries.LoadOrStore(name, &poolEntry{})
	e := entry.(*poolEntry)
	e.mu.Lock()
	defer e.mu.Unlock()
	ttl := s.PoolStatusTTL
	if ttl <= 0 {
		ttl = defaultPoolStatusTTL
	}
	if time.Since(e.at) >= ttl {
		// One caller refreshes this engine for every page, even if its own browser disconnects.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context), s.PoolTimeout())
		status, err := p.PoolStatus(ctx)
		timedOut := ctx.Err() == context.DeadlineExceeded
		cancel()
		if (err != nil || timedOut) && !e.failed {
			s.logger().Warn("could not read ready devices", "event", "pool.status", "engine", name, "timeout", timedOut)
		}
		e.status, e.failed, e.at = status, err != nil || timedOut, time.Now()
	}
	if e.failed {
		return
	}
	if e.status.Size > 0 {
		out["pool"] = e.status
	} else if e.status.Size == 0 && r.Principal.InstanceAdmin {
		out["pool_off"] = true
	}
}

// engineOverview is one engine on one screen: is it healthy, what its setup lacks (with the fix), its host, its
// devices with the session that owns each, how much room it has, and its pre-translation. Slow answers come from
// the same cache the older routes fill; "checking" says a first answer is still on its way.
func (s *Service) EngineOverview(r Request) Result {
	return s.engineOverview(r, r.PathValue("name"))
}

func (s *Service) engineOverview(r Request, n string) Result {
	b, err := s.Manager.Backend(n)
	if err != nil {
		return Failure(err)
	}
	if !r.Principal.Can(identity.PermInstance) {
		// Viewers can see aggregate pool counts without seeing device IDs or sessions from other organizations.
		out := map[string]any{"name": n}
		s.AddPool(out, r, n, b)
		return success(out)
	}
	health := s.BackendHealth(n, b)
	out := map[string]any{"name": n, "default": n == s.Manager.Default, "caps": Caps(b),
		"health": map[string]any{"ok": health.Err == "" && !health.At.IsZero(), "error": health.Err, "checked": health.At, "checking": health.Checking, "facts": health.Val}}
	s.AddPool(out, r, n, b)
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
		tc := s.BackendToolchain(n, b)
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
		v := s.Cache.Get("device-details/"+n, 4*time.Second, func(ctx context.Context) (any, error) { return l.DeviceDetails(ctx) })
		devs["error"], devs["checked"], devs["checking"] = v.Err, v.At, v.Checking
		if ds, ok := v.Val.([]backend.DeviceDetail); ok {
			list := []any{}
			for _, d := range ds {
				list = append(list, withSession(d.ID, map[string]any{"device": d}))
			}
			devs["list"] = list
		}
	case backend.DeviceLister:
		v := s.Cache.Get("devices/"+n, 4*time.Second, func(ctx context.Context) (any, error) { return l.Devices(ctx) })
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
		v := s.Cache.Get("capacity/"+n, 5*time.Second, func(ctx context.Context) (any, error) { return cr.Capacity(ctx) })
		c := map[string]any{"error": v.Err, "checked": v.At, "checking": v.Checking}
		if cv, ok := v.Val.(backend.Capacity); ok {
			c["value"] = cv
		}
		out["capacity"] = c
	}
	if _, ok := b.(backend.Pretranslator); ok {
		out["pretranslation"] = s.PretranslationOf(r.Context, n)
	} else {
		out["pretranslation"] = map[string]any{"supported": false}
	}
	return success(out)
}
