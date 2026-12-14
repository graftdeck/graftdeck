package panel

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/store"
)

// metricsBackend is a fake backend with controllable name, health result and optional pool status.
type metricsBackend struct {
	*fake
	name        string
	healthErr   error
	healthCalls atomic.Int32
}

func (b *metricsBackend) Name() string { return b.name }

func (b *metricsBackend) Health(context.Context) (map[string]string, error) {
	b.healthCalls.Add(1)
	if b.healthErr != nil {
		return nil, b.healthErr
	}
	return map[string]string{"ok": "1"}, nil
}

type metricsPoolBackend struct {
	*metricsBackend
	pool    backend.PoolStatus
	poolErr error
}

func (b *metricsPoolBackend) StartPool(context.Context) {}

func (b *metricsPoolBackend) PoolStatus(context.Context) (backend.PoolStatus, error) {
	return b.pool, b.poolErr
}

// promSample is one parsed metric sample from Prometheus text exposition format 0.0.4.
type promSample struct {
	Name   string
	Labels map[string]string
	Value  float64
}

type promFamily struct {
	Help    string
	Type    string
	Samples []promSample
}

func validPromMetricName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		letter := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_' || c == ':'
		digit := c >= '0' && c <= '9'
		if i == 0 && !letter {
			return false
		}
		if i > 0 && !letter && !digit {
			return false
		}
	}
	return true
}

func validPromLabelName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		letter := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_'
		digit := c >= '0' && c <= '9'
		if i == 0 && !letter {
			return false
		}
		if i > 0 && !letter && !digit {
			return false
		}
	}
	return true
}

// parsePromText parses Prometheus text exposition format 0.0.4 and fails on syntax, escaping,
// duplicate header, or interleaved-family violations.
func parsePromText(body string) (map[string]*promFamily, error) {
	if body == "" {
		return nil, errors.New("empty metrics body")
	}
	if !strings.HasSuffix(body, "\n") {
		return nil, errors.New("metrics body must end with newline")
	}
	families := map[string]*promFamily{}
	closedFamilies := map[string]bool{}
	currentFamily := ""

	lines := strings.Split(strings.TrimSuffix(body, "\n"), "\n")
	for idx, line := range lines {
		lineNo := idx + 1
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "# ") {
			rest := line[2:]
			if strings.HasPrefix(rest, "HELP ") {
				after := rest[5:]
				name, help, ok := strings.Cut(after, " ")
				if !ok || !validPromMetricName(name) {
					return nil, fmt.Errorf("line %d: malformed HELP: %q", lineNo, line)
				}
				if currentFamily != "" && currentFamily != name {
					closedFamilies[currentFamily] = true
				}
				if closedFamilies[name] {
					return nil, fmt.Errorf("line %d: interleaved family %q", lineNo, name)
				}
				fam := families[name]
				if fam == nil {
					fam = &promFamily{}
					families[name] = fam
				}
				if fam.Help != "" {
					return nil, fmt.Errorf("line %d: duplicate HELP for %q", lineNo, name)
				}
				fam.Help = help
				currentFamily = name
				continue
			}
			if strings.HasPrefix(rest, "TYPE ") {
				after := rest[5:]
				name, typ, ok := strings.Cut(after, " ")
				if !ok || !validPromMetricName(name) {
					return nil, fmt.Errorf("line %d: malformed TYPE: %q", lineNo, line)
				}
				switch typ {
				case "counter", "gauge", "histogram", "summary", "untyped":
				default:
					return nil, fmt.Errorf("line %d: unknown TYPE %q", lineNo, typ)
				}
				if currentFamily != "" && currentFamily != name {
					closedFamilies[currentFamily] = true
				}
				if closedFamilies[name] {
					return nil, fmt.Errorf("line %d: interleaved family %q", lineNo, name)
				}
				fam := families[name]
				if fam == nil {
					fam = &promFamily{}
					families[name] = fam
				}
				if fam.Type != "" {
					return nil, fmt.Errorf("line %d: duplicate TYPE for %q", lineNo, name)
				}
				fam.Type = typ
				currentFamily = name
				continue
			}
			continue
		}
		if strings.HasPrefix(line, "#") {
			continue
		}

		// Parse sample: metric_name[{k="v",...}] value
		i := 0
		for i < len(line) && line[i] != '{' && line[i] != ' ' && line[i] != '\t' {
			i++
		}
		name := line[:i]
		if !validPromMetricName(name) {
			return nil, fmt.Errorf("line %d: invalid metric name %q", lineNo, name)
		}
		labels := map[string]string{}
		if i < len(line) && line[i] == '{' {
			i++
			for i < len(line) && line[i] != '}' {
				for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
					i++
				}
				if i < len(line) && line[i] == '}' {
					break
				}
				kStart := i
				for i < len(line) && line[i] != '=' && line[i] != '}' {
					i++
				}
				key := strings.TrimSpace(line[kStart:i])
				if !validPromLabelName(key) || i >= len(line) || line[i] != '=' {
					return nil, fmt.Errorf("line %d: invalid label key %q in %q", lineNo, key, line)
				}
				if _, dup := labels[key]; dup {
					return nil, fmt.Errorf("line %d: duplicate label %q", lineNo, key)
				}
				i++ // skip '='
				if i >= len(line) || line[i] != '"' {
					return nil, fmt.Errorf("line %d: label %q value must start with quote", lineNo, key)
				}
				i++ // skip '"'
				var val strings.Builder
				closed := false
				for i < len(line) {
					ch := line[i]
					if ch == '"' {
						i++
						closed = true
						break
					}
					if ch == '\\' {
						i++
						if i >= len(line) {
							return nil, fmt.Errorf("line %d: trailing backslash in label %q", lineNo, key)
						}
						switch line[i] {
						case '\\':
							val.WriteByte('\\')
						case '"':
							val.WriteByte('"')
						case 'n':
							val.WriteByte('\n')
						default:
							return nil, fmt.Errorf("line %d: invalid escape \\%c in label %q", lineNo, line[i], key)
						}
						i++
						continue
					}
					val.WriteByte(ch)
					i++
				}
				if !closed {
					return nil, fmt.Errorf("line %d: unterminated label %q", lineNo, key)
				}
				labels[key] = val.String()
				for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
					i++
				}
				if i < len(line) && line[i] == ',' {
					i++
					continue
				}
				if i >= len(line) || line[i] != '}' {
					return nil, fmt.Errorf("line %d: expected ',' or '}' in %q", lineNo, line)
				}
			}
			if i >= len(line) || line[i] != '}' {
				return nil, fmt.Errorf("line %d: missing '}' in %q", lineNo, line)
			}
			i++ // skip '}'
		}
		if i >= len(line) || (line[i] != ' ' && line[i] != '\t') {
			return nil, fmt.Errorf("line %d: missing space before value in %q", lineNo, line)
		}
		fields := strings.Fields(line[i:])
		if len(fields) < 1 || len(fields) > 2 {
			return nil, fmt.Errorf("line %d: malformed value in %q", lineNo, line)
		}
		v, err := strconv.ParseFloat(fields[0], 64)
		if err != nil {
			return nil, fmt.Errorf("line %d: invalid float %q: %w", lineNo, fields[0], err)
		}
		if currentFamily != "" && currentFamily != name {
			closedFamilies[currentFamily] = true
		}
		if closedFamilies[name] {
			return nil, fmt.Errorf("line %d: interleaved sample for %q", lineNo, name)
		}
		fam := families[name]
		if fam == nil || fam.Help == "" || fam.Type == "" {
			return nil, fmt.Errorf("line %d: sample %q missing HELP or TYPE header", lineNo, name)
		}
		fam.Samples = append(fam.Samples, promSample{Name: name, Labels: labels, Value: v})
		currentFamily = name
	}
	return families, nil
}

func findPromSample(t *testing.T, fams map[string]*promFamily, name string, want map[string]string) promSample {
	t.Helper()
	fam, ok := fams[name]
	if !ok {
		t.Fatalf("metric family %q not found", name)
	}
	for _, s := range fam.Samples {
		if len(s.Labels) != len(want) {
			continue
		}
		match := true
		for k, v := range want {
			if s.Labels[k] != v {
				match = false
				break
			}
		}
		if match {
			return s
		}
	}
	t.Fatalf("sample %s%v not found in %+v", name, want, fam.Samples)
	return promSample{}
}

func TestMetricsAccessControl(t *testing.T) {
	e := newEnv(t)
	h := e.s.Handler()

	ownerUsers := e.s.Identity.Users()
	if len(ownerUsers) == 0 {
		t.Fatal("expected owner user")
	}
	ownerID := ownerUsers[0].ID

	// Instance admin uncapped personal token (keeps InstanceAdmin).
	adminToken, adminTokRec, err := e.s.Identity.CreateToken(identity.Personal, e.org, ownerID, "prom-admin", "", time.Hour)
	if err != nil {
		t.Fatalf("create admin token: %v", err)
	}
	// Instance admin personal token capped to an org role (loses InstanceAdmin).
	cappedToken, _, err := e.s.Identity.CreateToken(identity.Personal, e.org, ownerID, "prom-capped", identity.Admin, time.Hour)
	if err != nil {
		t.Fatalf("create capped token: %v", err)
	}
	// Organization agent token with admin role (not an installation admin).
	agentToken, _, err := e.s.Identity.CreateToken(identity.Agent, e.org, "", "prom-agent", identity.Admin, time.Hour)
	if err != nil {
		t.Fatalf("create agent token: %v", err)
	}
	// Non-admin user's personal token.
	_ = e.member(t, "dev-metrics@example.com", identity.Developer)
	devUser, err := e.s.Identity.UserByEmail("dev-metrics@example.com")
	if err != nil {
		t.Fatalf("lookup dev user: %v", err)
	}
	devToken, _, err := e.s.Identity.CreateToken(identity.Personal, e.org, devUser.ID, "prom-dev", "", time.Hour)
	if err != nil {
		t.Fatalf("create dev token: %v", err)
	}

	scrape := func(remote, bearer string, cookie *http.Cookie, headers map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		r.RemoteAddr = remote
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	// Default ("" / "off"): always 404, even locally or with an admin token.
	for _, mode := range []string{"", "off"} {
		e.s.Metrics = mode
		for _, w := range []*httptest.ResponseRecorder{
			scrape("127.0.0.1:1234", "", nil, nil),
			scrape("127.0.0.1:1234", token, nil, nil),
			scrape("203.0.113.5:1234", adminToken, nil, nil),
			scrape("127.0.0.1:1234", "", e.owner, nil),
		} {
			if w.Code != http.StatusNotFound {
				t.Fatalf("mode %q: status = %d, want 404 (%s)", mode, w.Code, w.Body.String())
			}
		}
	}

	// "local": loopback without proxy forwarding headers -> 200; remote or forwarded -> 403.
	e.s.Metrics = "local"
	for _, addr := range []string{"127.0.0.1:54321", "[::1]:54321"} {
		w := scrape(addr, "", nil, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("local %s: status = %d, want 200 (%s)", addr, w.Code, w.Body.String())
		}
		if ct := w.Header().Get("Content-Type"); ct != promContentType {
			t.Fatalf("local %s: Content-Type = %q, want %q", addr, ct, promContentType)
		}
		if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("local %s: Cache-Control = %q, want no-store", addr, cc)
		}
	}
	if w := scrape("203.0.113.10:54321", "", nil, nil); w.Code != http.StatusForbidden {
		t.Fatalf("local remote: status = %d, want 403", w.Code)
	}
	for _, hdr := range []string{"X-Forwarded-For", "Forwarded", "X-Real-Ip"} {
		if w := scrape("127.0.0.1:54321", "", nil, map[string]string{hdr: "203.0.113.10"}); w.Code != http.StatusForbidden {
			t.Fatalf("local with %s: status = %d, want 403", hdr, w.Code)
		}
	}

	// "token": requires bearer token of an installation admin.
	e.s.Metrics = "token"
	for _, tc := range []struct {
		name   string
		remote string
		bearer string
		cookie *http.Cookie
		want   int
	}{
		{name: "no credentials", remote: "127.0.0.1:1234", want: http.StatusUnauthorized},
		{name: "browser cookie only", remote: "127.0.0.1:1234", cookie: e.owner, want: http.StatusUnauthorized},
		{name: "bogus bearer", remote: "203.0.113.5:1234", bearer: "gdk_invalid", want: http.StatusUnauthorized},
		{name: "remote setup key", remote: "203.0.113.5:1234", bearer: token, want: http.StatusUnauthorized},
		{name: "agent admin token", remote: "203.0.113.5:1234", bearer: agentToken, want: http.StatusForbidden},
		{name: "developer personal token", remote: "203.0.113.5:1234", bearer: devToken, want: http.StatusForbidden},
		{name: "capped admin personal token", remote: "203.0.113.5:1234", bearer: cappedToken, want: http.StatusForbidden},
		{name: "local setup key", remote: "127.0.0.1:1234", bearer: token, want: http.StatusOK},
		{name: "remote instance admin token", remote: "203.0.113.5:1234", bearer: adminToken, want: http.StatusOK},
	} {
		w := scrape(tc.remote, tc.bearer, tc.cookie, nil)
		if w.Code != tc.want {
			t.Errorf("token/%s: status = %d, want %d (%s)", tc.name, w.Code, tc.want, w.Body.String())
		}
		if tc.want == http.StatusUnauthorized && !strings.Contains(w.Header().Get("WWW-Authenticate"), "Bearer") {
			t.Errorf("token/%s: missing Bearer WWW-Authenticate header", tc.name)
		}
	}

	// Revoked admin token is rejected.
	if err := e.s.Identity.RevokeToken(adminTokRec.ID); err != nil {
		t.Fatalf("revoke admin token: %v", err)
	}
	if w := scrape("203.0.113.5:1234", adminToken, nil, nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("revoked admin token: status = %d, want 401", w.Code)
	}
}

func TestMetricsValuesAndFormat(t *testing.T) {
	e := newEnv(t)
	okName := "metrics-ok-sim"
	badName := "metrics-bad-sim"
	t.Cleanup(func() {
		slow.forget("health/" + okName)
		slow.forget("health/" + badName)
	})
	slow.forget("health/" + okName)
	slow.forget("health/" + badName)

	okBackend := &metricsPoolBackend{
		metricsBackend: &metricsBackend{fake: &fake{}, name: okName},
		pool: backend.PoolStatus{
			Size:    3,
			Ready:   2,
			Filling: 1,
			Leased:  1,
			Model:   "iPhone 17 Pro",
			Runtime: "27.2",
		},
	}
	badBackend := &metricsBackend{
		fake:      &fake{},
		name:      badName,
		healthErr: errors.New("engine unreachable"),
	}
	e.m.Backends = map[string]backend.Backend{
		okName:  okBackend,
		badName: badBackend,
	}
	e.m.Default = okName
	e.s.Version = "0.9.0-test"
	e.s.Metrics = "local"
	e.s.startedAt = time.Now().Add(-42 * time.Second)
	h := e.s.Handler()

	// Seed sessions with sensitive user/org metadata that must never appear in metrics.
	now := time.Now().UTC()
	var sessionIDs []string
	addSess := func(backendName string, state store.State) {
		t.Helper()
		id := store.NewID()
		sessionIDs = append(sessionIDs, id)
		err := e.m.Store.Create(&store.Session{
			ID:         id,
			Backend:    backendName,
			State:      state,
			Org:        e.org,
			Owner:      "user:u_secret_owner",
			Actor:      store.Actor{Kind: "human", Name: "Alice Private", Org: e.org, Owner: "user:u_secret_owner"},
			Created:    now,
			LastActive: now,
		})
		if err != nil {
			t.Fatalf("create session: %v", err)
		}
	}
	addSess(okName, store.Ready)
	addSess(okName, store.Ready)
	addSess(okName, store.Preparing)
	addSess(okName, store.Closed)
	addSess(badName, store.Failed)

	// Poll briefly so the asynchronous background health checks complete.
	var body string
	var fams map[string]*promFamily
	deadline := time.Now().Add(3 * time.Second)
	for {
		r := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		r.RemoteAddr = "127.0.0.1:44444"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("GET /metrics: %d %s", w.Code, w.Body.String())
		}
		body = w.Body.String()
		var err error
		fams, err = parsePromText(body)
		if err != nil {
			t.Fatalf("parsePromText failed: %v\n%s", err, body)
		}
		if fam := fams["graftdeck_engine_healthy"]; fam != nil && len(fam.Samples) == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for engine health metrics:\n%s", body)
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Build info.
	if s := findPromSample(t, fams, "graftdeck_build_info", map[string]string{"version": "0.9.0-test"}); s.Value != 1 {
		t.Fatalf("graftdeck_build_info = %v, want 1", s.Value)
	}

	// Sessions by state and backend.
	for _, tc := range []struct {
		state, backend string
		want           float64
	}{
		{"ready", okName, 2},
		{"preparing", okName, 1},
		{"lost", okName, 0},
		{"ready", badName, 0},
	} {
		got := findPromSample(t, fams, "graftdeck_sessions", map[string]string{"state": tc.state, "backend": tc.backend}).Value
		if got != tc.want {
			t.Errorf("graftdeck_sessions{state=%q,backend=%q} = %v, want %v", tc.state, tc.backend, got, tc.want)
		}
	}

	// Closed and failed sessions are history, not counted (the store keeps them; reading all on every scrape grows).
	for _, st := range []string{"closed", "failed"} {
		if f := fams["graftdeck_sessions"]; f != nil {
			for _, smp := range f.Samples {
				if smp.Labels["state"] == st {
					t.Errorf("a %s session is counted: %+v", st, smp)
				}
			}
		}
	}

	// Pool devices (only okBackend implements backend.Pooler).
	for state, want := range map[string]float64{"ready": 2, "booting": 1, "leased": 1} {
		got := findPromSample(t, fams, "graftdeck_pool_devices", map[string]string{"backend": okName, "state": state}).Value
		if got != want {
			t.Errorf("graftdeck_pool_devices{backend=%q,state=%q} = %v, want %v", okName, state, got, want)
		}
	}
	for _, s := range fams["graftdeck_pool_devices"].Samples {
		if s.Labels["backend"] == badName {
			t.Errorf("unexpected pool metric for non-pooling backend %q: %+v", badName, s)
		}
	}

	// Engine health from the last health check.
	if got := findPromSample(t, fams, "graftdeck_engine_healthy", map[string]string{"backend": okName}).Value; got != 1 {
		t.Errorf("graftdeck_engine_healthy{%s} = %v, want 1", okName, got)
	}
	if got := findPromSample(t, fams, "graftdeck_engine_healthy", map[string]string{"backend": badName}).Value; got != 0 {
		t.Errorf("graftdeck_engine_healthy{%s} = %v, want 0", badName, got)
	}

	// Uptime and Go runtime metrics.
	if got := findPromSample(t, fams, "graftdeck_uptime_seconds", map[string]string{}).Value; got < 40 {
		t.Errorf("graftdeck_uptime_seconds = %v, want >= 40", got)
	}
	if got := findPromSample(t, fams, "go_memstats_alloc_bytes", map[string]string{}).Value; got <= 0 {
		t.Errorf("go_memstats_alloc_bytes = %v, want > 0", got)
	}
	if got := findPromSample(t, fams, "go_goroutines", map[string]string{}).Value; got < 1 {
		t.Errorf("go_goroutines = %v, want >= 1", got)
	}

	// Privacy: never leak organization names/ids, session ids, user names or e-mail addresses.
	forbidden := append([]string{e.org, "Team", "Alice Private", "owner@example.com", "u_secret_owner"}, sessionIDs...)
	for _, secret := range forbidden {
		if strings.Contains(body, secret) {
			t.Errorf("metrics output leaked sensitive value %q", secret)
		}
	}
}

func TestMetricsLabelEscaping(t *testing.T) {
	// Direct escaping checks per Prometheus 0.0.4: \, ", and \n.
	if got, want := escapePromLabel("a\\b\"c\nd"), `a\\b\"c\nd`; got != want {
		t.Fatalf("escapePromLabel = %q, want %q", got, want)
	}

	e := newEnv(t)
	trickyBackend := "eng\"slash\\line\n2"
	trickyVersion := "1.0\"rc\\1\nbuild"
	t.Cleanup(func() { slow.forget("health/" + trickyBackend) })
	slow.forget("health/" + trickyBackend)

	e.m.Backends = map[string]backend.Backend{
		trickyBackend: &metricsPoolBackend{
			metricsBackend: &metricsBackend{fake: &fake{}, name: trickyBackend},
			pool:           backend.PoolStatus{Size: 1, Ready: 1, Model: "iPhone 17 Pro"},
		},
	}
	e.m.Default = trickyBackend
	e.s.Version = trickyVersion
	e.s.Metrics = "local"
	h := e.s.Handler()

	r := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	r.RemoteAddr = "127.0.0.1:44445"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /metrics: %d %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !strings.Contains(body, `version="1.0\"rc\\1\nbuild"`) {
		t.Fatalf("escaped version label missing from:\n%s", body)
	}
	if !strings.Contains(body, `backend="eng\"slash\\line\n2"`) {
		t.Fatalf("escaped backend label missing from:\n%s", body)
	}
	fams, err := parsePromText(body)
	if err != nil {
		t.Fatalf("parsePromText rejected escaped labels: %v\n%s", err, body)
	}
	if s := findPromSample(t, fams, "graftdeck_build_info", map[string]string{"version": trickyVersion}); s.Value != 1 {
		t.Fatalf("round-tripped build_info = %v, want 1", s.Value)
	}
	if s := findPromSample(t, fams, "graftdeck_pool_devices", map[string]string{"backend": trickyBackend, "state": "ready"}); s.Value != 1 {
		t.Fatalf("round-tripped pool ready = %v, want 1", s.Value)
	}
}
