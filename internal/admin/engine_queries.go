package admin

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/xcodes"
)

// Cache keeps the last answer of a slow backend query (health, toolchain) and refreshes it in the background, so a
// page load never waits on a remote check.
type Cache struct {
	Timeout func() time.Duration
	mu      sync.Mutex
	vals    map[string]*Cached
}

type Cached struct {
	Val      any       `json:"value"`
	Err      string    `json:"error,omitempty"`
	At       time.Time `json:"checked"`
	Checking bool      `json:"checking"`
}

func (c *Cache) Get(key string, ttl time.Duration, fn func(ctx context.Context) (any, error)) Cached {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.vals == nil {
		c.vals = map[string]*Cached{}
	}
	v := c.vals[key]
	if v == nil {
		v = &Cached{}
		c.vals[key] = v
	}
	if time.Since(v.At) > ttl && !v.Checking {
		v.Checking = true
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), c.timeout())
			defer cancel()
			val, err := fn(ctx)
			c.mu.Lock()
			defer c.mu.Unlock()
			v.Val, v.At, v.Checking, v.Err = val, time.Now().UTC(), false, ""
			if err != nil {
				v.Err = err.Error()
			}
		}()
	}
	return *v
}

// Lookup reads the last answer without starting a query.
func (c *Cache) Lookup(key string) (Cached, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if result := c.vals[key]; result != nil {
		return *result, true
	}
	return Cached{}, false
}

func (c *Cache) timeout() time.Duration {
	if c.Timeout != nil {
		return c.Timeout()
	}
	return DefaultEngineTimeout
}

func (c *Cache) Forget(prefix string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, v := range c.vals {
		if strings.HasPrefix(k, prefix) && !v.Checking {
			delete(c.vals, k)
		}
	}
}

// invalidate discards a result even if its probe is in flight. The old probe may finish but cannot publish to this key.
func (c *Cache) invalidate(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.vals, key)
}

func (s *Service) BackendHealth(name string, b backend.Backend) Cached {
	every := s.HealthEvery
	if every <= 0 {
		every = defaultHealthEvery
	}
	return s.Cache.Get("health/"+name, every, func(ctx context.Context) (any, error) { return b.Health(ctx) })
}

func (s *Service) BackendToolchain(name string, b backend.Backend) Cached {
	tc, ok := b.(backend.Toolchain)
	if !ok {
		return Cached{Err: "not available on this backend"}
	}
	return s.Cache.Get("toolchain/"+name, 2*time.Minute, func(ctx context.Context) (any, error) { return tc.Toolchain(ctx) })
}

func (s *Service) Xcodes(r Request) Result {
	xs, err := xcodes.Scan(s.XcodesDir, s.CacheDir)
	resp := map[string]any{"folder": s.XcodesDir, "xips": xs, "backends": []any{}}
	if err != nil {
		resp["error"] = err.Error()
	}
	if xs == nil {
		resp["xips"] = []any{}
	}
	var bs []any
	for _, n := range s.Manager.Names() {
		b, _ := s.Manager.Backend(n)
		_, inst := b.(backend.XcodeInstaller)
		_, acct := b.(backend.AppleAccount)
		_, rts := b.(backend.RuntimeManager)
		bs = append(bs, map[string]any{"backend": n, "toolchain": s.BackendToolchain(n, b),
			"can": map[string]bool{"install_xcode": inst, "apple_account": acct, "runtimes": rts}})
	}
	resp["backends"] = bs
	resp["max_xip_mb"] = s.MaxXipBytes >> 20
	return success(resp)
}

func (s *Service) Backends(r Request) Result {
	c := s.activeConfig()
	var out []any
	for _, n := range s.Manager.Names() {
		b, _ := s.Manager.Backend(n)
		e := map[string]any{"name": n, "label": KindForBackend(n, c).Label, "default": n == s.Manager.Default, "caps": Caps(b), "health": s.BackendHealth(n, b),
			"toolchain": s.BackendToolchain(n, b)}
		s.AddPool(e, r, n, b)
		if r.Query.Get("overview") == "1" {
			e["overview"] = s.engineOverview(r, n).Value
		}
		if lv, ok := b.(backend.LiveViewer); ok && lv.DeviceUI() != "" {
			if _, local := b.(backend.SessionLiveRelay); !local {
				e["device_ui"] = lv.DeviceUI()
			}
		}
		out = append(out, e)
	}
	if r.Query.Get("refresh") == "1" {
		s.Cache.Forget("health/")
		s.Cache.Forget("toolchain/")
	}
	return success(out)
}

// Caps reports the operations an engine supports.
func Caps(b backend.Backend) map[string]bool {
	_, apps := b.(backend.AppManager)
	_, devs := b.(backend.DeviceLister)
	lv, live := b.(backend.LiveViewer)
	_, audit := b.(backend.Auditor)
	_, applog := b.(backend.AppLogger)
	_, front := b.(backend.ForegroundApper)
	_, rec := b.(backend.Recorder)
	_, models := b.(backend.Catalog)
	_, ctl := b.(backend.DeviceControl)
	_, tc := b.(backend.Toolchain)
	_, hosted := b.(backend.HostedOS)
	_, tests := b.(backend.TestRunner)
	_, saved := b.(backend.StateSaver)
	return map[string]bool{"hosted": hosted, "apps": apps, "devices": devs, "live": live && lv.DeviceUI() != "", "audit": audit, "applog": applog,
		"foreground": applog && front, "record": rec, "tests": tests, "models": models, "device_control": ctl, "toolchain": tc, "saved_states": saved}
}
