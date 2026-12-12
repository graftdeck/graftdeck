package panel

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/config"
)

type runtimeFetchEngine struct {
	fake
	host   backend.Host
	probes int
}

func (*runtimeFetchEngine) Name() string { return "x86sim" }

func (b *runtimeFetchEngine) Toolchain(context.Context) (backend.ToolchainInfo, error) {
	b.probes++
	return backend.ToolchainInfo{Host: b.host}, nil
}

func TestRuntimeFetchMemoryGuard(t *testing.T) {
	const build = "24C5037i"
	const conflict = "Preparing a runtime needs about 12 GB of free memory on the engine (x86sim unpacks it in parallel); "
	const advice = " GB are free now. Close devices or set the pools to 0 in Settings and restart Graftdeck, then try again.\n"
	const warning = "Warning: could not read free memory on the x86sim engine. Continuing with the runtime download."
	for _, tc := range []struct {
		name, action string
		host         backend.Host
		cachedMB     float64
		cacheAge     time.Duration
		disabled     bool
		wantProbes   int
		wantConflict string
		wantLog      []string
	}{
		{name: "low_cached", action: "fetch", cachedMB: 6 * 1024, cacheAge: time.Second, wantConflict: conflict + "6.0" + advice},
		{name: "enough_after_refresh", action: "fetch", cachedMB: 6 * 1024, cacheAge: time.Minute, host: backend.Host{FreeMB: 12 * 1024}, wantProbes: 1, wantLog: []string{"100%", "done"}},
		{name: "low_after_refresh", action: "fetch", cachedMB: 16 * 1024, cacheAge: time.Minute, host: backend.Host{FreeMB: 6 * 1024}, wantProbes: 1, wantConflict: conflict + "6.0" + advice},
		{name: "zero_available", action: "fetch", host: backend.Host{MemoryMB: 23 * 1024}, wantProbes: 1, wantConflict: conflict + "0.0" + advice},
		{name: "unknown", action: "fetch", wantProbes: 1, wantLog: []string{warning, "100%", "done"}},
		{name: "disabled", action: "fetch", host: backend.Host{FreeMB: 1}, disabled: true, wantLog: []string{"100%", "done"}},
		{name: "check_delete", action: "check-delete", host: backend.Host{FreeMB: 1}, wantLog: []string{"would remove " + build + " (dry true)"}},
		{name: "delete", action: "delete", host: backend.Host{FreeMB: 1}, wantLog: []string{"would remove " + build + " (dry false)"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fixture(t)
			b := &runtimeFetchEngine{host: tc.host}
			f.Manager.Backends[b.Name()] = b
			if tc.disabled {
				c := config.Default()
				c.Backend.X86Sim.RuntimeFetchMinFreeGB = 0
				f.ConfigJSON = func() any { return c }
			}

			const key = "toolchain/x86sim"
			slow.mu.Lock()
			if slow.vals == nil {
				slow.vals = map[string]*cached{}
			}
			previous := slow.vals[key]
			delete(slow.vals, key)
			if tc.cacheAge > 0 {
				slow.vals[key] = &cached{Val: backend.ToolchainInfo{Host: backend.Host{FreeMB: tc.cachedMB}}, At: time.Now().Add(-tc.cacheAge)}
			}
			slow.mu.Unlock()
			t.Cleanup(func() {
				slow.mu.Lock()
				defer slow.mu.Unlock()
				if previous != nil {
					slow.vals[key] = previous
				} else {
					delete(slow.vals, key)
				}
			})

			w := f.call(http.MethodPost, "/api/engines/x86sim/runtimes/"+build+"/"+tc.action, f.cookie, "")
			if b.probes != tc.wantProbes {
				t.Errorf("toolchain probes = %d, want %d", b.probes, tc.wantProbes)
			}
			if tc.wantConflict != "" {
				if w.Code != http.StatusConflict || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") || w.Body.String() != tc.wantConflict {
					t.Errorf("response = %d %q, want 409 %q", w.Code, w.Body.String(), tc.wantConflict)
				}
				if len(f.jobs.snapshot("")) != 0 {
					t.Error("refused fetch started a job")
				}
				return
			}
			var started job
			if err := json.Unmarshal(w.Body.Bytes(), &started); w.Code != http.StatusAccepted || err != nil || started.Kind != "runtime."+tc.action {
				t.Fatalf("job response = %d %s, error = %v", w.Code, w.Body, err)
			}
			w = f.call(http.MethodGet, "/api/jobs/"+started.ID+"?wait=1", f.cookie, "")
			var finished job
			if err := json.Unmarshal(w.Body.Bytes(), &finished); w.Code != http.StatusOK || err != nil || finished.State != "done" || !slices.Equal(finished.Log, tc.wantLog) {
				t.Fatalf("job detail = %d %s, want completed job with log %q (error: %v)", w.Code, w.Body, tc.wantLog, err)
			}
			if tc.action == "fetch" && b.fetched != build {
				t.Errorf("fetched build = %q, want %q", b.fetched, build)
			}
		})
	}
}
