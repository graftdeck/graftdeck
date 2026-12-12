package panel

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/graftdeck/graftdeck/internal/identity"
)

// MCP sign-in through the browser (MCP authorization, protocol revision 2026-07-28): Graftdeck is both the protected
// resource (/mcp) and its own OAuth 2.1 authorization server.
//
//	/.well-known/oauth-protected-resource[/mcp]   RFC 9728: the resource and its authorization server
//	/.well-known/oauth-authorization-server       RFC 8414: endpoints, PKCE S256, CIMD and DCR support
//	/oauth/register                               RFC 7591 dynamic registration (deprecated in MCP, kept for clients that use it)
//	/oauth/authorize                              checks the request, then the panel's consent page (#/authorize)
//	/oauth/token                                  authorization_code (PKCE S256, resource) and refresh_token (rotating)
//
// Clients may also name themselves by a Client ID Metadata Document (an https client_id), fetched with SSRF guards.
// Access tokens are valid only at /mcp (and the upload endpoints an agent uses), never for the rest of the API.

const (
	oauthScope = "mcp"
	codeTTL    = 2 * time.Minute
)

type authCode struct {
	ClientID, ClientName, Redirect, Challenge, Resource string
	User, Org                                           string
	Role                                                identity.Role
	ApprovedUntil                                       time.Time
	Expires                                             time.Time
}

type oauthState struct {
	mu    sync.Mutex
	codes map[string]authCode
	cimd  map[string]cimdDoc
}

type cimdDoc struct {
	name      string
	redirects []string
	fetched   time.Time
}

func (s *Server) resourceMetadata(w http.ResponseWriter, r *http.Request) {
	b := s.base(r)
	writeJSON(w, map[string]any{"resource": b + "/mcp", "authorization_servers": []string{b}, "scopes_supported": []string{oauthScope},
		"bearer_methods_supported": []string{"header"}, "resource_name": s.Name})
}

func (s *Server) authServerMetadata(w http.ResponseWriter, r *http.Request) {
	b := s.base(r)
	writeJSON(w, map[string]any{"issuer": b, "authorization_endpoint": b + "/oauth/authorize", "token_endpoint": b + "/oauth/token",
		"registration_endpoint": b + "/oauth/register", "response_types_supported": []string{"code"},
		"grant_types_supported": []string{"authorization_code", "refresh_token"}, "code_challenge_methods_supported": []string{"S256"},
		"token_endpoint_auth_methods_supported": []string{"none"}, "scopes_supported": []string{oauthScope},
		"client_id_metadata_document_supported": true, "authorization_response_iss_parameter_supported": true})
}

// challenge401 answers an /mcp request without a usable token so a client can find where to sign in.
func (s *Server) challenge401(w http.ResponseWriter, r *http.Request, msg string) {
	w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s/.well-known/oauth-protected-resource/mcp", scope="%s"`, s.base(r), oauthScope))
	writeError(w, http.StatusUnauthorized, msg)
}

func oauthError(w http.ResponseWriter, code int, kind, desc string) {
	writeJSONStatus(w, code, map[string]string{"error": kind, "error_description": desc})
}

// register is RFC 7591 for public clients.
func (s *Server) oauthRegister(w http.ResponseWriter, r *http.Request) {
	if d := s.limits.wait("reg:" + s.clientIP(r)); d > 0 {
		tooMany(w, d)
		return
	}
	s.limits.failed("reg:" + s.clientIP(r)) // every registration counts: a client registers once, not dozens of times
	var req struct {
		Name         string   `json:"client_name"`
		RedirectURIs []string `json:"redirect_uris"`
		AuthMethod   string   `json:"token_endpoint_auth_method"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		oauthError(w, 400, "invalid_client_metadata", "body: "+err.Error())
		return
	}
	if req.AuthMethod != "" && req.AuthMethod != "none" {
		oauthError(w, 400, "invalid_client_metadata", "only public clients (token_endpoint_auth_method none, with PKCE)")
		return
	}
	c, err := s.Identity.RegisterClient(req.Name, req.RedirectURIs)
	if err != nil {
		oauthError(w, 400, "invalid_redirect_uri", err.Error())
		return
	}
	writeJSONStatus(w, http.StatusCreated, map[string]any{"client_id": c.ID, "client_id_issued_at": c.Created.Unix(), "client_name": c.Name,
		"redirect_uris": c.RedirectURIs, "token_endpoint_auth_method": "none", "grant_types": []string{"authorization_code", "refresh_token"},
		"response_types": []string{"code"}})
}

// clientInfo finds a client by id: a registered one, or an https Client ID Metadata Document.
func (s *Server) clientInfo(ctx context.Context, id string) (name string, redirects []string, err error) {
	if strings.HasPrefix(id, "https://") {
		return s.fetchCIMD(ctx, id)
	}
	c, err := s.Identity.Client(id)
	if err != nil {
		return "", nil, errors.New("unknown client_id")
	}
	return c.Name, c.RedirectURIs, nil
}

// fetchCIMD reads a client's metadata document: https only, public addresses only (no loopback, private or link-local
// targets), 5 s, 64 KB, no redirects; cached 10 minutes.
// maxCIMD bounds the cache of client metadata documents.
const maxCIMD = 256

// cgnat is 100.64.0.0/10: shared address space, where NetBird and Tailscale give their peers addresses.
var cgnat = &net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}

// nonPublicV6 are IPv6 ranges that are not plain public addresses: NAT64 (64:ff9b::/96 and 64:ff9b:1::/48 reach IPv4
// behind a translator, private ones included), 6to4 (2002::/16) and Teredo (2001::/32) tunnels, discard-only
// (100::/64), documentation (2001:db8::/32) and the old site-local range (fec0::/10).
var nonPublicV6 = func() []*net.IPNet {
	var nets []*net.IPNet
	for _, cidr := range []string{"64:ff9b::/96", "64:ff9b:1::/48", "2002::/16", "2001::/32", "100::/64", "2001:db8::/32", "fec0::/10"} {
		_, n, _ := net.ParseCIDR(cidr)
		nets = append(nets, n)
	}
	return nets
}()

// publicIP: an address on the public internet, the only kind client metadata is fetched from.
func publicIP(ip net.IP) bool {
	if ip == nil || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() ||
		ip.IsMulticast() || ip.IsInterfaceLocalMulticast() {
		return false
	}
	if v4 := ip.To4(); v4 != nil && (cgnat.Contains(v4) || v4[0] == 0 || v4[0] >= 240 || (v4[0] == 198 && v4[1]&0xfe == 18) || (v4[0] == 192 && v4[1] == 0 && v4[2] == 0)) {
		return false // shared, "this network", reserved, benchmarking, IETF protocol assignments
	}
	if ip.To4() == nil {
		for _, n := range nonPublicV6 {
			if n.Contains(ip) {
				return false
			}
		}
	}
	return true
}

func (s *Server) fetchCIMD(ctx context.Context, id string) (string, []string, error) {
	u, err := url.Parse(id)
	if err != nil || u.Scheme != "https" || u.Path == "" || u.Path == "/" || u.Fragment != "" || u.User != nil {
		return "", nil, errors.New("a URL client_id must be https with a path")
	}
	s.oauth.mu.Lock()
	if d, ok := s.oauth.cimd[id]; ok && time.Since(d.fetched) < 10*time.Minute {
		s.oauth.mu.Unlock()
		return d.name, d.redirects, nil
	}
	s.oauth.mu.Unlock()
	dialer := &net.Dialer{Timeout: 5 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		host, _, _ := net.SplitHostPort(address)
		if !publicIP(net.ParseIP(host)) {
			return fmt.Errorf("refusing to fetch client metadata from %s", host)
		}
		return nil
	}}
	hc := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DialContext: dialer.DialContext, TLSHandshakeTimeout: 5 * time.Second, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("redirects are not followed") }}
	if s.CIMDClient != nil {
		hc = s.CIMDClient
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, id, nil)
	req.Header.Set("Accept", "application/json")
	resp, err := hc.Do(req)
	if err != nil { // the cause stays in the log: the page is public, and dial errors describe the network
		s.log.Info("client metadata not fetched", "event", "oauth.cimd", "client", id, "err", err.Error())
		return "", nil, errors.New("client metadata could not be fetched from the client_id URL")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", nil, fmt.Errorf("client metadata: %s", resp.Status)
	}
	var doc struct {
		ClientID     string   `json:"client_id"`
		Name         string   `json:"client_name"`
		RedirectURIs []string `json:"redirect_uris"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&doc); err != nil {
		return "", nil, fmt.Errorf("client metadata: %v", err)
	}
	if doc.ClientID != id || doc.Name == "" || len(doc.RedirectURIs) == 0 {
		return "", nil, errors.New("client metadata: client_id must equal its URL, with client_name and redirect_uris")
	}
	for _, r := range doc.RedirectURIs {
		if err := identity.ValidRedirect(r); err != nil {
			return "", nil, err
		}
	}
	s.oauth.mu.Lock()
	if s.oauth.cimd == nil || len(s.oauth.cimd) >= maxCIMD { // filled from a public page: bounded
		s.oauth.cimd = map[string]cimdDoc{}
	}
	s.oauth.cimd[id] = cimdDoc{name: doc.Name, redirects: doc.RedirectURIs, fetched: time.Now()}
	s.oauth.mu.Unlock()
	return doc.Name, doc.RedirectURIs, nil
}

// authzRequest is a checked authorization request.
type authzRequest struct {
	ClientID, ClientName, Redirect, State, Challenge, Resource string
}

// parseAuthz checks an authorization request. A request whose client or redirect address is wrong never redirects
// (the error is shown here); later errors go back to the client's redirect address.
func (s *Server) parseAuthz(ctx context.Context, r *http.Request, q url.Values) (authzRequest, error) {
	a := authzRequest{ClientID: q.Get("client_id"), Redirect: q.Get("redirect_uri"), State: q.Get("state"), Challenge: q.Get("code_challenge"), Resource: q.Get("resource")}
	if a.ClientID == "" || a.Redirect == "" {
		return a, errors.New("client_id and redirect_uri are required")
	}
	name, redirects, err := s.clientInfo(ctx, a.ClientID)
	if err != nil {
		return a, err
	}
	a.ClientName = name
	ok := false
	for _, x := range redirects {
		ok = ok || x == a.Redirect || loopbackMatch(x, a.Redirect)
	}
	if !ok {
		return a, errors.New("redirect_uri is not one the client registered")
	}
	if q.Get("response_type") != "code" {
		return a, errRedirect{"unsupported_response_type", "response_type must be code"}
	}
	if a.Challenge == "" || q.Get("code_challenge_method") != "S256" {
		return a, errRedirect{"invalid_request", "PKCE with code_challenge_method S256 is required"}
	}
	if a.Resource != "" && !s.ourResource(r, a.Resource) {
		return a, errRedirect{"invalid_target", "resource is not this server's MCP endpoint"}
	}
	return a, nil
}

type errRedirect struct{ kind, desc string }

func (e errRedirect) Error() string { return e.kind + ": " + e.desc }

// loopbackMatch: a native client's loopback redirect may use any port (RFC 8252 section 7.3).
func loopbackMatch(registered, got string) bool {
	a, err1 := url.Parse(registered)
	b, err2 := url.Parse(got)
	if err1 != nil || err2 != nil || a.Scheme != "http" || b.Scheme != "http" || a.User != nil || b.User != nil {
		return false
	}
	lo := func(h string) bool { return h == "127.0.0.1" || h == "localhost" || h == "::1" }
	if !lo(a.Hostname()) || a.Hostname() != b.Hostname() {
		return false
	}
	// Compare the original bytes, including path escaping and any query, after substituting the port.
	return strings.Replace(registered, "://"+a.Host, "://"+b.Host, 1) == got
}

// ourResource accepts this server's MCP endpoint (or its root), scheme and host compared without case.
func (s *Server) ourResource(r *http.Request, res string) bool {
	u, err := url.Parse(res)
	if err != nil || u.Fragment != "" {
		return false
	}
	got := strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host) + strings.TrimRight(u.Path, "/")
	b := s.base(r)
	return got == b+"/mcp" || got == b
}

func redirectWith(redirect string, v url.Values) string {
	sep := "?"
	if strings.Contains(redirect, "?") {
		sep = "&"
	}
	return redirect + sep + v.Encode()
}

// oauthAuthorize checks the request and sends the browser to the panel's consent page with the same query.
func (s *Server) oauthAuthorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	a, err := s.parseAuthz(r.Context(), r, q)
	var er errRedirect
	if errors.As(err, &er) {
		http.Redirect(w, r, redirectWith(a.Redirect, url.Values{"error": {er.kind}, "error_description": {er.desc}, "state": {a.State}, "iss": {s.base(r)}}), http.StatusFound)
		return
	}
	if err != nil {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(w, "This sign-in request cannot be used: %v\n", err)
		return
	}
	http.Redirect(w, r, "/#/authorize?"+q.Encode(), http.StatusFound)
}

// oauthConsentInfo tells the consent page who asks (after the same checks).
func (s *Server) oauthConsentInfo(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Query string `json:"query"`
	}
	_ = decode(r, &req)
	q, _ := url.ParseQuery(req.Query)
	a, err := s.parseAuthz(r.Context(), r, q)
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	ru, _ := url.Parse(a.Redirect)
	p := principalOf(r)
	if p.User == nil || p.Token != nil {
		writeError(w, http.StatusForbidden, "sign in with your account to approve an agent")
		return
	}
	writeJSON(w, map[string]any{"client": a.ClientName, "client_id": a.ClientID, "redirect_host": ru.Host,
		"loopback": ru.Scheme == "http", "orgs": s.Identity.OrgsOf(p.User.ID), "max_days": s.MaxTokenDays})
}

// oauthDecide approves (with an organization, a role and a lifetime) or denies, and returns where the browser goes.
func (s *Server) oauthDecide(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Query   string `json:"query"`
		Approve bool   `json:"approve"`
		Org     string `json:"org"`
		Role    string `json:"role"`
		Days    int    `json:"days"`
	}
	if err := decode(r, &req); err != nil {
		badRequest(w, "body: "+err.Error())
		return
	}
	q, _ := url.ParseQuery(req.Query)
	a, err := s.parseAuthz(r.Context(), r, q)
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	p := principalOf(r)
	iss := s.base(r)
	if p.User == nil || p.Token != nil {
		writeError(w, http.StatusForbidden, "sign in with your account to approve an agent")
		return
	}
	if !req.Approve {
		writeJSON(w, map[string]string{"redirect": redirectWith(a.Redirect, url.Values{"error": {"access_denied"}, "state": {a.State}, "iss": {iss}})})
		return
	}
	mine := s.Identity.RoleIn(req.Org, p.User.ID)
	if mine == "" && !p.User.InstanceAdmin {
		writeError(w, http.StatusForbidden, "you are not in that organization")
		return
	}
	if p.User.InstanceAdmin {
		mine = identity.Owner
	}
	role := identity.Role(req.Role)
	if !role.Valid() || role == identity.Owner {
		role = identity.Developer
	}
	if !mine.AtLeast(role) {
		role = mine
	}
	if role == identity.Owner {
		role = identity.Admin
	}
	days := req.Days
	if days <= 0 || days > s.MaxTokenDays {
		days = s.MaxTokenDays
	}
	code := identity.Secret("gdx")
	s.oauth.mu.Lock()
	if s.oauth.codes == nil {
		s.oauth.codes = map[string]authCode{}
	}
	for k, c := range s.oauth.codes {
		if time.Now().After(c.Expires) {
			delete(s.oauth.codes, k)
		}
	}
	res := a.Resource
	if res == "" {
		res = iss + "/mcp"
	}
	s.oauth.codes[identity.Hash(code)] = authCode{ClientID: a.ClientID, ClientName: a.ClientName, Redirect: a.Redirect, Challenge: a.Challenge,
		Resource: res, User: p.User.ID, Org: req.Org, Role: role, ApprovedUntil: time.Now().Add(time.Duration(days) * 24 * time.Hour), Expires: time.Now().Add(codeTTL)}
	s.oauth.mu.Unlock()
	s.audit(r, p, req.Org, "oauth.approve", a.ClientName, map[string]string{"client_id": a.ClientID, "role": string(role), "days": strconv.Itoa(days)})
	writeJSON(w, map[string]string{"redirect": redirectWith(a.Redirect, url.Values{"code": {code}, "state": {a.State}, "iss": {iss}})})
}

// oauthToken is the token endpoint (form-encoded, public clients).
func (s *Server) oauthToken(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if err := r.ParseForm(); err != nil {
		oauthError(w, 400, "invalid_request", err.Error())
		return
	}
	f := r.PostForm
	client := f.Get("client_id")
	access := s.OAuthAccessTTL
	if access <= 0 {
		access = 8 * time.Hour
	}
	switch f.Get("grant_type") {
	case "authorization_code":
		h := identity.Hash(f.Get("code"))
		s.oauth.mu.Lock()
		c, ok := s.oauth.codes[h]
		delete(s.oauth.codes, h) // one use, whatever happens next
		s.oauth.mu.Unlock()
		if !ok || time.Now().After(c.Expires) {
			oauthError(w, 400, "invalid_grant", "the code is unknown, used or expired")
			return
		}
		if client != c.ClientID || f.Get("redirect_uri") != c.Redirect {
			oauthError(w, 400, "invalid_grant", "client_id or redirect_uri differ from the authorization request")
			return
		}
		sum := sha256.Sum256([]byte(f.Get("code_verifier")))
		if subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(c.Challenge)) != 1 {
			oauthError(w, 400, "invalid_grant", "code_verifier does not match the code_challenge")
			return
		}
		if res := f.Get("resource"); res != "" && !s.ourResource(r, res) {
			oauthError(w, 400, "invalid_target", "resource is not this server's MCP endpoint")
			return
		}
		at, rt, t, err := s.Identity.CreateOAuthTokenUntil(c.Org, c.User, c.ClientID, c.ClientName, "mcp", c.Role, access, c.ApprovedUntil)
		if err != nil {
			oauthError(w, 400, "invalid_grant", err.Error())
			return
		}
		s.log.Info("agent signed in through OAuth", "event", "oauth.token", "client", c.ClientName, "token", t.ID, "org", c.Org)
		writeJSON(w, map[string]any{"access_token": at, "token_type": "Bearer", "expires_in": int(t.Expires.Sub(t.Created).Seconds()), "refresh_token": rt, "scope": oauthScope})
	case "refresh_token":
		refreshTTL := time.Duration(s.MaxTokenDays) * 24 * time.Hour
		at, rt, t, err := s.Identity.RefreshOAuth(f.Get("refresh_token"), client, access, refreshTTL)
		if err != nil {
			oauthError(w, 400, "invalid_grant", err.Error())
			return
		}
		writeJSON(w, map[string]any{"access_token": at, "token_type": "Bearer", "expires_in": int(t.Expires.Sub(t.Created).Seconds()), "refresh_token": rt, "scope": oauthScope})
	default:
		oauthError(w, 400, "unsupported_grant_type", "authorization_code or refresh_token")
	}
}
