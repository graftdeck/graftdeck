package panel

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/graftdeck/graftdeck/internal/audit"
	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/identity"
)

// Who may call what. Every API route is registered through s.handle with the permission it needs; a route that acts
// on one session also says whether it only looks at it or drives it. Nothing is reachable without a declared
// permission (TestEveryRouteDeclaresAPermission walks them).

const sessionCookie = "graftdeck_session"

// cookieName is the sign-in cookie's name: with the port when the panel's address has one, so two panels on one
// machine (127.0.0.1:7390 and :7490) do not sign each other out (browsers share cookies across ports of a host).
func (s *Server) cookieName() string { return s.cookieFor(nil) }

func (s *Server) cookieFor(r *http.Request) string {
	name := sessionCookie
	u, err := url.Parse(s.PublicURL)
	if err == nil && u.Port() != "" {
		name += "_" + u.Port()
	}
	if r != nil && r.TLS != nil || err == nil && u.Scheme == "https" {
		name = "__Host-" + name
	}
	return name
}

type routeInfo struct {
	Pattern string
	Perm    identity.Perm
	Session int // 0: no session; 1: looks at {id}; 2: drives {id}
}

type principalKey struct{}

// principalOf is who the request was let in as (set by guard).
func principalOf(r *http.Request) identity.Principal {
	p, _ := r.Context().Value(principalKey{}).(identity.Principal)
	return p
}

// maxEmail is the longest address there is (RFC 5321); maxPassword bounds the work a sign-in costs.
const (
	maxEmail    = 254
	maxPassword = 1024
)

// onThisMachine: the request was made on the machine itself, not passed on by a proxy that runs there (a proxy adds
// a forwarding header, and then the caller is whoever it forwarded for).
func onThisMachine(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback() && r.Header.Get("X-Forwarded-For") == "" && r.Header.Get("Forwarded") == "" && r.Header.Get("X-Real-Ip") == ""
}

// resolve finds who a request comes from: a bearer token (the setup key, a personal or agent token) or the browser's
// sign-in cookie. bearer says the request carried its own credential (no cookie, so no cross-site risk).
func (s *Server) resolve(r *http.Request) (p identity.Principal, bearer bool, err error) {
	if len(r.CookiesNamed(s.cookieFor(r))) > 1 {
		return identity.Principal{}, false, errors.New("ambiguous session cookie")
	}
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		raw := strings.TrimSpace(strings.TrimPrefix(h, "Bearer "))
		if s.SetupKey != "" && subtle.ConstantTimeCompare([]byte(raw), []byte(s.SetupKey)) == 1 {
			// The setup key is this machine's own key (the command line and scripts on it use it). It never expires,
			// so it is not accepted from anywhere else: a panel opened to a network must not have one file's
			// content as a standing admin password.
			if !onThisMachine(r) {
				return identity.Principal{}, true, errors.New("token: the setup key works only from the machine Graftdeck runs on; sign in, or make a token under Agents")
			}
			return identity.Local(s.Identity.FirstOrg(), "setup-key"), true, nil
		}
		t, u, err := s.Identity.CheckToken(raw)
		if err != nil {
			return identity.Principal{}, true, fmt.Errorf("token: %w", err)
		}
		// a token from the MCP sign-in is for the MCP endpoint (and the uploads an agent sends), nothing else
		if t.Audience == "mcp" && r.URL.Path != "/mcp" && !strings.HasPrefix(r.URL.Path, "/api/uploads") {
			return identity.Principal{}, true, errors.New("token: this token is for the MCP endpoint only")
		}
		return s.Identity.ForToken(t, u), true, nil
	}
	if c, err := r.Cookie(s.cookieFor(r)); err == nil && c.Value != "" {
		w, u, err := s.Identity.Session(c.Value)
		if err != nil {
			return identity.Principal{}, false, err
		}
		org := w.Org
		if org == "" { // removed from the organization it was in: the first one they still belong to
			if ms := s.Identity.OrgsOf(u.ID); len(ms) > 0 {
				org = ms[0].ID
				_ = s.Identity.SwitchOrg(c.Value, org)
			}
		}
		p = s.Identity.ForUser(u, org)
		p.Expires = w.Expires
		return p, false, nil
	}
	return identity.Principal{}, false, nil
}

// handle registers an API route with the permission it needs.
func (s *Server) handle(mux *http.ServeMux, pattern string, perm identity.Perm, h http.HandlerFunc) {
	s.routes = append(s.routes, routeInfo{Pattern: pattern, Perm: perm})
	mux.HandleFunc(pattern, s.guard(perm, 0, h))
}

// handleSession registers a route on one session ({id}): control=false needs the right to see it, true to drive it.
func (s *Server) handleSession(mux *http.ServeMux, pattern string, control bool, h http.HandlerFunc) {
	mode, perm := 1, identity.PermView
	if control {
		mode, perm = 2, identity.PermUse
	}
	s.routes = append(s.routes, routeInfo{Pattern: pattern, Perm: perm, Session: mode})
	mux.HandleFunc(pattern, s.guard(perm, mode, h))
}

func (s *Server) guard(perm identity.Perm, mode int, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, bearer, err := s.resolve(r)
		if perm != identity.PermPublic {
			if p.Kind == "" {
				msg := "sign in first"
				if err != nil && bearer {
					msg = err.Error()
				}
				if bearer {
					w.Header().Set("WWW-Authenticate", `Bearer realm="graftdeck"`)
				}
				writeError(w, http.StatusUnauthorized, msg)
				return
			}
		}
		// the OAuth endpoints are called by MCP clients themselves (no cookie, no Origin): no cross-site risk there
		oauthEndpoint := perm == identity.PermPublic && strings.HasPrefix(r.URL.Path, "/oauth/")
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !bearer && !oauthEndpoint && !s.sameOrigin(r) {
			writeError(w, http.StatusForbidden, "actions are accepted only from the panel's own page ("+s.PublicURL+")")
			return
		}
		if !p.Can(perm) {
			writeError(w, http.StatusForbidden, "your role ("+roleText(p)+") may not do this")
			return
		}
		if mode > 0 {
			x, err := s.Manager.Store.Get(r.PathValue("id"))
			if err != nil || !p.CanSession(s.sessionOrg(x.Org), x.Owner, false) {
				writeError(w, http.StatusNotFound, "no session "+r.PathValue("id"))
				return
			}
			if mode == 2 && !p.CanSession(s.sessionOrg(x.Org), x.Owner, true) {
				writeError(w, http.StatusForbidden, "this session is "+x.Actor.Name+"'s: you may watch it, only its owner or an admin may drive it")
				return
			}
		}
		next(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, p)))
	}
}

func roleText(p identity.Principal) string {
	if p.Role == "" {
		return "no role here"
	}
	return string(p.Role)
}

// sessionOrg: sessions from before organizations existed belong to the first organization.
func (s *Server) sessionOrg(org string) string {
	if org == "" {
		return s.Identity.LegacyOrg()
	}
	return org
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSONStatus(w, code, map[string]string{"error": msg})
}

// ---------- sign-in throttling ----------

// throttle slows down guessing: after 5 failures for one address or one e-mail within 15 minutes, each further try
// waits 1, 2, 4 ... up to 15 minutes.
type throttle struct {
	mu sync.Mutex
	m  map[string]*tries
}

type tries struct {
	n     int
	last  time.Time
	until time.Time
}

func (t *throttle) wait(keys ...string) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.remaining(keys...)
}

func (t *throttle) attempt(keys ...string) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	if w := t.remaining(keys...); w > 0 {
		return w
	}
	t.count(keys...)
	return 0
}

func (t *throttle) remaining(keys ...string) time.Duration {
	var w time.Duration
	now := time.Now()
	for _, k := range keys {
		if x := t.m[k]; x != nil && x.until.After(now) && x.until.Sub(now) > w {
			w = x.until.Sub(now)
		}
	}
	return w
}

func (t *throttle) failed(keys ...string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.count(keys...)
}

func (t *throttle) count(keys ...string) {
	if t.m == nil {
		t.m = map[string]*tries{}
	}
	now := time.Now()
	for k, x := range t.m { // forget old entries
		if now.Sub(x.last) > time.Hour {
			delete(t.m, k)
		}
	}
	for _, k := range keys {
		x := t.m[k]
		if x == nil || now.Sub(x.last) > 15*time.Minute {
			x = &tries{}
			t.m[k] = x
		}
		x.n++
		x.last = now
		if x.n >= 5 {
			d := time.Duration(math.Min(15, math.Pow(2, float64(x.n-5)))) * time.Minute
			x.until = now.Add(d)
		}
	}
}

func (t *throttle) ok(keys ...string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, k := range keys {
		delete(t.m, k)
	}
}

// clientIP is the address a request came from: behind a trusted reverse proxy (panel.trusted_proxies), the right-most
// address in X-Forwarded-For that is not a trusted proxy; otherwise the connection's address. Sign-in throttling
// keys on it, so behind a proxy without this setting every visitor would share one address.
func (s *Server) clientIP(r *http.Request) string {
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		h = r.RemoteAddr
	}
	if !s.trusted(h) {
		return h
	}
	parts := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
	for i := len(parts) - 1; i >= 0; i-- {
		ip := strings.TrimSpace(parts[i])
		if ip != "" && !s.trusted(ip) {
			return ip
		}
	}
	return h
}

func (s *Server) trusted(ip string) bool {
	a := net.ParseIP(ip)
	if a == nil {
		return false
	}
	for _, n := range s.TrustedProxies {
		if n.Contains(a) {
			return true
		}
	}
	return false
}

func (s *Server) setSessionCookie(w http.ResponseWriter, r *http.Request, raw string) {
	http.SetCookie(w, &http.Cookie{Name: s.cookieFor(r), Value: raw, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: r.TLS != nil || strings.HasPrefix(s.PublicURL, "https://"), MaxAge: int(identity.SessionTTL.Seconds())})
}

func (s *Server) clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	name := s.cookieFor(r)
	secure := strings.HasPrefix(name, "__Host-")
	clear := func(path string) {
		http.SetCookie(w, &http.Cookie{Name: name, Path: path, Secure: secure, HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: -1})
	}
	clear("/")
	// A Cookie header omits the paths. Clear every prefix that could have matched.
	if !secure && len(r.CookiesNamed(name)) > 1 {
		p := r.URL.EscapedPath()
		for i := 1; i < len(p); i++ {
			if p[i] == '/' {
				clear(p[:i])
				if i+1 < len(p) {
					clear(p[:i+1])
				}
			}
		}
		if len(p) > 1 {
			clear(p)
		}
	}
}

func (s *Server) audit(r *http.Request, p identity.Principal, org, action, target string, detail map[string]string) {
	who, name := p.Subject(), p.Name()
	if p.Kind == "" {
		who, name = "anonymous", "anonymous"
	}
	if err := s.Audit.Add(audit.Entry{Org: org, Actor: who, Name: name, Action: action, Target: target, Detail: detail, IP: s.clientIP(r)}); err != nil {
		s.log.Warn("audit entry not written", "event", "audit.write", "action", action, "err", err.Error())
	}
}

// ---------- public: setup, sign-in, invitations, password reset ----------

func (s *Server) authState(w http.ResponseWriter, r *http.Request) {
	p, _, _ := s.resolve(r)
	out := map[string]any{"cookie_conflict": len(r.CookiesNamed(s.cookieFor(r))) > 1, "name": s.Name, "version": s.Version, "setup_needed": s.Identity.NeedsSetup(), "signed_in": p.Kind == "user"}
	writeJSON(w, out)
}

func (s *Server) setup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code     string `json:"code"`
		Email    string `json:"email"`
		Name     string `json:"name"`
		Password string `json:"password"`
		Org      string `json:"org"`
	}
	if err := decode(r, &req); err != nil {
		badRequest(w, "body: "+err.Error())
		return
	}
	ip := s.clientIP(r)
	if d := s.limits.wait("ip:" + ip); d > 0 {
		tooMany(w, d)
		return
	}
	if !s.Identity.NeedsSetup() {
		writeError(w, http.StatusConflict, identity.ErrSetupDone.Error())
		return
	}
	if s.SetupKey == "" || subtle.ConstantTimeCompare([]byte(strings.TrimSpace(req.Code)), []byte(s.SetupKey)) != 1 {
		s.limits.failed("ip:" + ip)
		writeError(w, http.StatusForbidden, "wrong setup code: it is in "+s.SetupKeyFile+" on the machine Graftdeck runs on")
		return
	}
	u, o, err := s.Identity.Setup(req.Email, req.Name, req.Password, req.Org)
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	s.MigrateLegacyTokens(o.ID)
	raw, err := s.Identity.StartVerifiedSession(u, o.ID, ip, r.UserAgent())
	if err != nil {
		fail(w, err)
		return
	}
	s.setSessionCookie(w, r, raw)
	p := s.Identity.ForUser(u, o.ID)
	s.audit(r, p, o.ID, "setup", u.Email, map[string]string{"org": o.Name})
	s.log.Info("first account created", "event", "auth.setup", "user", u.ID, "org", o.ID)
	writeJSON(w, map[string]any{"ok": true})
}

func tooMany(w http.ResponseWriter, d time.Duration) {
	w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(d.Seconds()))))
	writeError(w, http.StatusTooManyRequests, fmt.Sprintf("too many tries: wait %s", d.Round(time.Second)))
}

// checkPassword writes the retry response itself for capacity and throttle refusals.
func (s *Server) checkPassword(w http.ResponseWriter, email, password string, keys ...string) (identity.User, error) {
	var wait time.Duration
	u, err := s.Identity.AuthenticateAfter(email, password, func() error {
		wait = s.limits.attempt(keys...)
		if wait > 0 {
			return identity.ErrBusy
		}
		return nil
	})
	if wait > 0 {
		tooMany(w, wait)
	} else if errors.Is(err, identity.ErrBusy) {
		w.Header().Set("Retry-After", "1")
		writeError(w, http.StatusServiceUnavailable, err.Error())
	}
	return u, err
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := decode(r, &req); err != nil {
		badRequest(w, "body: "+err.Error())
		return
	}
	ip, email := s.clientIP(r), strings.ToLower(strings.TrimSpace(req.Email))
	if len(email) > maxEmail || len(req.Password) > maxPassword {
		writeError(w, http.StatusBadRequest, "e-mail or password too long")
		return
	}
	keys := []string{"ip:" + ip, "email:" + email}
	u, err := s.checkPassword(w, email, req.Password, keys...)
	if errors.Is(err, identity.ErrBusy) {
		return
	}
	if err != nil {
		s.audit(r, identity.Principal{}, "", "login.failed", email, nil)
		s.log.Info("sign-in refused", "event", "auth.login_failed", "ip", ip)
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}
	s.limits.ok(keys...)
	org := ""
	if ms := s.Identity.OrgsOf(u.ID); len(ms) > 0 {
		org = ms[0].ID
	}
	raw, err := s.Identity.StartVerifiedSession(u, org, ip, r.UserAgent())
	if err != nil {
		fail(w, err)
		return
	}
	s.setSessionCookie(w, r, raw)
	s.audit(r, s.Identity.ForUser(u, org), org, "login", u.Email, nil)
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if cookies := r.CookiesNamed(s.cookieFor(r)); len(cookies) == 1 {
		_ = s.Identity.EndSession(cookies[0].Value)
	}
	s.clearSessionCookie(w, r)
	writeJSON(w, map[string]any{"ok": true})
}

// Invitation and reset secrets travel in the body, never in a URL path (the access log records paths).

func (s *Server) inviteLookup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Secret string `json:"secret"`
	}
	_ = decode(r, &req)
	info, err := s.Identity.LookupInvite(req.Secret)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	p, _, _ := s.resolve(r)
	out := map[string]any{"invite": info, "signed_in": p.Kind == "user"}
	if p.User != nil {
		out["you"] = p.User.Email
	}
	writeJSON(w, out)
}

// inviteAccept: a signed-in user joins; anyone else creates an account (a known e-mail must sign in first).
func (s *Server) inviteAccept(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Secret   string `json:"secret"`
		Email    string `json:"email"`
		Name     string `json:"name"`
		Password string `json:"password"`
	}
	if err := decode(r, &req); err != nil {
		badRequest(w, "body: "+err.Error())
		return
	}
	ip := s.clientIP(r)
	if d := s.limits.wait("ip:" + ip); d > 0 {
		tooMany(w, d)
		return
	}
	info, err := s.Identity.LookupInvite(req.Secret)
	if err != nil {
		s.limits.failed("ip:" + ip)
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	p, _, _ := s.resolve(r)
	var u identity.User
	created := false
	if p.Kind == "user" && p.User != nil {
		u = *p.User
	} else {
		email := req.Email
		if info.Email != "" {
			email = info.Email
		}
		if _, err := s.Identity.UserByEmail(email); err == nil {
			writeError(w, http.StatusConflict, "an account with this e-mail exists: sign in first, then open the invitation again")
			return
		}
		if u, err = s.Identity.CreateUser(email, req.Name, req.Password); err != nil {
			badRequest(w, err.Error())
			return
		}
		created = true
	}
	o, role, err := s.Identity.AcceptInvite(req.Secret, u.ID)
	if err != nil {
		if created {
			_ = s.Identity.DeleteUser(u.ID)
		}
		badRequest(w, err.Error())
		return
	}
	if c, err := r.Cookie(s.cookieFor(r)); err == nil && p.Kind == "user" {
		_ = s.Identity.SwitchOrg(c.Value, o.ID)
	} else {
		raw, err := s.Identity.StartVerifiedSession(u, o.ID, ip, r.UserAgent())
		if err != nil {
			fail(w, err)
			return
		}
		s.setSessionCookie(w, r, raw)
	}
	s.audit(r, s.Identity.ForUser(u, o.ID), o.ID, "invite.accept", u.Email, map[string]string{"role": string(role), "new_account": strconv.FormatBool(created)})
	writeJSON(w, map[string]any{"ok": true, "org": o.Name, "role": role})
}

func (s *Server) resetLookup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Secret string `json:"secret"`
	}
	_ = decode(r, &req)
	u, err := s.Identity.ResetUser(req.Secret)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, map[string]any{"email": u.Email})
}

func (s *Server) resetUse(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Secret   string `json:"secret"`
		Password string `json:"password"`
	}
	if err := decode(r, &req); err != nil {
		badRequest(w, "body: "+err.Error())
		return
	}
	ip := s.clientIP(r)
	if d := s.limits.wait("ip:" + ip); d > 0 {
		tooMany(w, d)
		return
	}
	u, err := s.Identity.UseReset(req.Secret, req.Password)
	if err != nil {
		if errors.Is(err, identity.ErrNotFound) || errors.Is(err, identity.ErrExpired) {
			s.limits.failed("ip:" + ip)
		}
		badRequest(w, err.Error())
		return
	}
	s.audit(r, s.Identity.ForUser(u, ""), "", "password.reset", u.Email, nil)
	writeJSON(w, map[string]any{"ok": true, "email": u.Email})
}

// MigrateLegacyTokens moves agent tokens made before accounts existed (agent-tokens.json) into org; the raw tokens
// keep working. Scopes map to roles: agent → developer, team and admin → admin.
func (s *Server) MigrateLegacyTokens(org string) {
	if s.LegacyTokensFile == "" || org == "" {
		return
	}
	b, err := os.ReadFile(s.LegacyTokensFile)
	if err != nil {
		return
	}
	var old []struct {
		ID      string     `json:"id"`
		Label   string     `json:"label"`
		Scope   string     `json:"scope"`
		Hash    string     `json:"hash"`
		Created time.Time  `json:"created"`
		Expires *time.Time `json:"expires"`
		Revoked *time.Time `json:"revoked"`
	}
	if err := json.Unmarshal(b, &old); err != nil {
		s.log.Warn("agent-tokens.json not readable; not migrated", "event", "tokens.migrate", "err", err.Error())
		return
	}
	n := 0
	for _, t := range old {
		if t.Revoked != nil || t.Hash == "" {
			continue
		}
		role := identity.Developer
		if t.Scope == "team" || t.Scope == "admin" {
			role = identity.Admin
		}
		if err := s.Identity.ImportToken(identity.Token{Kind: identity.Agent, Org: org, Label: t.Label, Role: role, Hash: t.Hash,
			Created: t.Created, Expires: t.Expires}); err == nil {
			n++
		}
	}
	if err := os.Rename(s.LegacyTokensFile, s.LegacyTokensFile+".migrated"); err != nil {
		s.log.Warn("agent-tokens.json not renamed after migration", "event", "tokens.migrate", "err", err.Error())
	}
	s.log.Info("agent tokens moved into the organization", "event", "tokens.migrate", "count", n, "org", org)
}

// Recheck the original credential even when no events are arriving.
func (s *Server) streamContext(r *http.Request) (context.Context, context.CancelFunc) {
	p := principalOf(r)
	var ctx context.Context
	var cancel context.CancelFunc
	if !p.Expires.IsZero() {
		ctx, cancel = context.WithDeadline(r.Context(), p.Expires)
	} else {
		ctx, cancel = context.WithCancel(r.Context())
	}
	interval := s.StreamRecheck
	if interval <= 0 {
		interval = config.Dur(config.DefaultStreamRecheck)
	}
	// The handler may return as a tick fires. Recheck only a private request.
	r = r.Clone(ctx)
	go func() {
		defer cancel()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				now, _, err := s.resolve(r)
				if err != nil || now.Subject() != p.Subject() {
					return
				}
				x, err := s.Manager.Store.Get(r.PathValue("id"))
				if err != nil || !now.CanSession(s.sessionOrg(x.Org), x.Owner, false) {
					return
				}
			}
		}
	}()
	return ctx, cancel
}
