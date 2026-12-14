package panel

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/store"
)

const promContentType = "text/plain; version=0.0.4; charset=utf-8"

var promLabelEscaper = strings.NewReplacer(
	`\`, `\\`,
	`"`, `\"`,
	"\n", `\n`,
)

// escapePromLabel escapes a label value according to Prometheus text exposition format 0.0.4.
func escapePromLabel(s string) string { return promLabelEscaper.Replace(s) }

var sessionMetricStates = []store.State{
	store.Preparing,
	store.Ready,
	store.Releasing,
	store.Closing,
	store.Lost,
}

func (s *Server) metricsMode() string {
	if s.Metrics == "" {
		return "off"
	}
	return s.Metrics
}

// metricsAllowed enforces panel.metrics access: off (404), local (loopback only, 403 otherwise),
// or token (bearer token of an installation admin, 401/403).
func (s *Server) metricsAllowed(w http.ResponseWriter, r *http.Request) bool {
	switch s.metricsMode() {
	case "local":
		if !onThisMachine(r) {
			writeError(w, http.StatusForbidden, "metrics are only available from this machine")
			return false
		}
		return true
	case "token":
		if s.Identity == nil {
			w.Header().Set("WWW-Authenticate", `Bearer realm="graftdeck"`)
			writeError(w, http.StatusUnauthorized, "use a bearer token of an installation admin")
			return false
		}
		p, bearer, err := s.resolve(r)
		if !bearer || p.Kind == "" {
			msg := "use a bearer token of an installation admin"
			if err != nil && bearer {
				msg = err.Error()
			}
			w.Header().Set("WWW-Authenticate", `Bearer realm="graftdeck"`)
			writeError(w, http.StatusUnauthorized, msg)
			return false
		}
		if !p.Can(identity.PermInstance) {
			writeError(w, http.StatusForbidden, "your role ("+roleText(p)+") may not do this")
			return false
		}
		return true
	default:
		http.NotFound(w, r)
		return false
	}
}

type poolCounts struct {
	Size    int `json:"size"`
	Ready   int `json:"ready"`
	Filling int `json:"filling"`
	Leased  int `json:"leased"`
}

func extractPoolCounts(v any) (poolCounts, bool) {
	switch p := v.(type) {
	case backend.PoolStatus:
		return poolCounts{Size: p.Size, Ready: p.Ready, Filling: p.Filling, Leased: p.Leased}, true
	case *backend.PoolStatus:
		if p != nil {
			return poolCounts{Size: p.Size, Ready: p.Ready, Filling: p.Filling, Leased: p.Leased}, true
		}
		return poolCounts{}, false
	}
	if v == nil {
		return poolCounts{}, false
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return poolCounts{}, false
	}
	var c poolCounts
	if json.Unmarshal(raw, &c) != nil {
		return poolCounts{}, false
	}
	return c, true
}

// metrics serves GET /metrics in Prometheus text exposition format 0.0.4.
// It exposes only aggregate operational data Graftdeck already tracks and never emits
// organization names, session ids, user names or e-mail addresses as labels.
func (s *Server) metrics(w http.ResponseWriter, r *http.Request) {
	if !s.metricsAllowed(w, r) {
		return
	}

	var buf bytes.Buffer

	// Build info.
	buf.WriteString("# HELP graftdeck_build_info Build information about this Graftdeck server.\n")
	buf.WriteString("# TYPE graftdeck_build_info gauge\n")
	fmt.Fprintf(&buf, "graftdeck_build_info{version=\"%s\"} 1\n", escapePromLabel(s.Version))

	// Uptime.
	var uptime float64
	if !s.startedAt.IsZero() {
		uptime = time.Since(s.startedAt).Seconds()
		if uptime < 0 {
			uptime = 0
		}
	}
	buf.WriteString("# HELP graftdeck_uptime_seconds Seconds since the Graftdeck panel server started.\n")
	buf.WriteString("# TYPE graftdeck_uptime_seconds gauge\n")
	buf.WriteString("graftdeck_uptime_seconds ")
	buf.WriteString(strconv.FormatFloat(uptime, 'f', 3, 64))
	buf.WriteByte('\n')

	var names []string
	if s.Manager != nil {
		names = append(names, s.Manager.Names()...)
		sort.Strings(names)
	}

	// Sessions by state and backend.
	type sessionKey struct {
		backend string
		state   string
	}
	sessionCounts := map[sessionKey]int{}
	for _, n := range names {
		for _, st := range sessionMetricStates {
			sessionCounts[sessionKey{backend: n, state: string(st)}] = 0
		}
	}
	if s.Manager != nil && s.Manager.Store != nil {
		// live sessions only: the store keeps closed ones for history, and reading them all on every scrape grows
		// with it
		if all, err := s.Manager.Store.List(true); err == nil {
			for _, x := range all {
				sessionCounts[sessionKey{backend: x.Backend, state: string(x.State)}]++
			}
		}
	}
	if len(sessionCounts) > 0 {
		keys := make([]sessionKey, 0, len(sessionCounts))
		for k := range sessionCounts {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			if keys[i].backend != keys[j].backend {
				return keys[i].backend < keys[j].backend
			}
			return keys[i].state < keys[j].state
		})
		buf.WriteString("# HELP graftdeck_sessions Number of sessions in the store by state and backend.\n")
		buf.WriteString("# TYPE graftdeck_sessions gauge\n")
		for _, k := range keys {
			fmt.Fprintf(&buf, "graftdeck_sessions{state=\"%s\",backend=\"%s\"} %d\n",
				escapePromLabel(k.state), escapePromLabel(k.backend), sessionCounts[k])
		}
	}

	// Pooled devices and engine health from existing backend helpers.
	type poolSample struct {
		backend string
		counts  poolCounts
	}
	type healthSample struct {
		backend string
		value   int
	}
	var pools []poolSample
	var health []healthSample
	if s.Manager != nil {
		req := r.Clone(context.WithValue(r.Context(), principalKey{}, identity.Local("", "metrics")))
		if req.URL != nil {
			req.URL.RawQuery = ""
		}
		for _, n := range names {
			b, err := s.Manager.Backend(n)
			if err != nil || b == nil {
				continue
			}
			entry := map[string]any{}
			s.addPool(entry, req, n, b)
			if c, ok := extractPoolCounts(entry["pool"]); ok {
				pools = append(pools, poolSample{backend: n, counts: c})
			}
			h := s.backendHealth(n, b)
			if !h.At.IsZero() {
				v := 0
				if h.Err == "" {
					v = 1
				}
				health = append(health, healthSample{backend: n, value: v})
			}
		}
	}
	if len(pools) > 0 {
		buf.WriteString("# HELP graftdeck_pool_devices Number of pooled devices by backend and state.\n")
		buf.WriteString("# TYPE graftdeck_pool_devices gauge\n")
		for _, p := range pools {
			eb := escapePromLabel(p.backend)
			fmt.Fprintf(&buf, "graftdeck_pool_devices{backend=\"%s\",state=\"ready\"} %d\n", eb, p.counts.Ready)
			fmt.Fprintf(&buf, "graftdeck_pool_devices{backend=\"%s\",state=\"booting\"} %d\n", eb, p.counts.Filling)
			fmt.Fprintf(&buf, "graftdeck_pool_devices{backend=\"%s\",state=\"leased\"} %d\n", eb, p.counts.Leased)
		}
	}
	if len(health) > 0 {
		buf.WriteString("# HELP graftdeck_engine_healthy Whether the last health check for each backend succeeded (1) or failed (0).\n")
		buf.WriteString("# TYPE graftdeck_engine_healthy gauge\n")
		for _, h := range health {
			fmt.Fprintf(&buf, "graftdeck_engine_healthy{backend=\"%s\"} %d\n", escapePromLabel(h.backend), h.value)
		}
	}

	// Go runtime memory and goroutines.
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	buf.WriteString("# HELP go_memstats_alloc_bytes Number of bytes allocated in heap and currently in use.\n")
	buf.WriteString("# TYPE go_memstats_alloc_bytes gauge\n")
	buf.WriteString("go_memstats_alloc_bytes ")
	buf.WriteString(strconv.FormatUint(ms.Alloc, 10))
	buf.WriteByte('\n')

	buf.WriteString("# HELP go_goroutines Number of goroutines that currently exist.\n")
	buf.WriteString("# TYPE go_goroutines gauge\n")
	buf.WriteString("go_goroutines ")
	buf.WriteString(strconv.Itoa(runtime.NumGoroutine()))
	buf.WriteByte('\n')

	w.Header().Set("Content-Type", promContentType)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}
