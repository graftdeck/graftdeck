package panel

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/identity"
)

// CI sign-in without a stored token: an organization admin trusts a GitHub repository (optionally one ref,
// environment or workflow); a GitHub Actions job of that repository presents its OIDC ID token at /oauth/ci/github
// and gets a short-lived agent token of the organization with the rule's role. The route is under /oauth/ because the
// caller is a CI job with no cookie and no Origin (guard lets public /oauth/ routes through without them).

// githubOIDC verifies tokens when Server.CIVerifier is not set: one per process, so its key cache is shared.
var githubOIDC = &identity.OIDCVerifier{}

func (s *Server) ciRoutes(h func(string, identity.Perm, http.HandlerFunc)) {
	h("POST /oauth/ci/github", identity.PermPublic, s.ciExchange)
	h("GET /api/org/ci-trusts", identity.PermTokens, s.ciTrusts)
	h("POST /api/org/ci-trusts", identity.PermTokens, s.ciTrustCreate)
	h("DELETE /api/org/ci-trusts/{rid}", identity.PermTokens, s.ciTrustDelete)
}

// ciAudience is the aud a GitHub token must carry to be accepted here: agents.ci_audience, else the panel's public
// address. It is specific to this installation, so a token a workflow requested for another Graftdeck (or any other
// service) cannot be replayed here.
func (s *Server) ciAudience() string {
	if s.CIAudience != "" {
		return s.CIAudience
	}
	return strings.TrimRight(s.PublicURL, "/")
}

func (s *Server) ciVerifier() *identity.OIDCVerifier {
	if s.CIVerifier != nil {
		return s.CIVerifier
	}
	return githubOIDC
}

func (s *Server) ciExchange(w http.ResponseWriter, r *http.Request) {
	ip := s.clientIP(r)
	key := "ci:" + ip
	if d := s.limits.wait(key); d > 0 {
		tooMany(w, d)
		return
	}
	var req struct {
		Token string `json:"token"`
		Org   string `json:"org"`
		TTL   int    `json:"ttl_seconds"`
	}
	if err := decode(r, &req); err != nil {
		badRequest(w, "body: "+err.Error())
		return
	}
	if req.TTL < 0 || req.TTL > int(identity.MaxTrustTTL.Seconds()) {
		badRequest(w, fmt.Sprintf("ttl_seconds is 0 (the rule's maximum) to %d", int(identity.MaxTrustTTL.Seconds())))
		return
	}
	if req.Token == "" {
		badRequest(w, "token: the GitHub Actions OIDC ID token")
		return
	}
	aud := s.ciAudience()
	if aud == "" {
		writeError(w, http.StatusServiceUnavailable, "this Graftdeck has no OIDC audience: set panel.public_url or agents.ci_audience")
		return
	}
	claims, err := s.ciVerifier().Verify(r.Context(), req.Token, aud)
	if err != nil {
		if errors.Is(err, identity.ErrOIDC) {
			s.limits.failed(key)
			s.log.Info("CI token refused", "event", "ci.exchange_refused", "ip", ip, "err", err.Error())
			writeError(w, http.StatusUnauthorized, err.Error())
			return
		}
		s.log.Warn("CI token not checked", "event", "ci.exchange_failed", "err", err.Error())
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	g, err := s.Identity.ExchangeCI(claims, req.Org, time.Duration(req.TTL)*time.Second)
	if err != nil {
		code := http.StatusForbidden
		var busy *identity.CIBusyError
		switch {
		case errors.Is(err, identity.ErrNoTrust):
			s.limits.failed(key)
			// the token is GitHub's and valid: its claims are what a missing or wrong rule needs (nothing about rules)
			err = fmt.Errorf("%w (repository %s, repository_id %s, repository_owner_id %s, ref %s, environment %q, workflow %s)", err,
				claims.Repository, claims.RepositoryID, claims.RepositoryOwnerID, claims.Ref, claims.Environment, claims.JobWorkflowRef)
		case errors.Is(err, identity.ErrOIDC): // already exchanged: a replay counts as a failed try
			s.limits.failed(key)
			code = http.StatusUnauthorized
		case errors.Is(err, identity.ErrTrustAmbiguous):
			code = http.StatusConflict
		case errors.As(err, &busy):
			code = http.StatusTooManyRequests
			w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(busy.Wait.Seconds()))))
		default:
			fail(w, err)
			return
		}
		s.log.Info("CI token refused", "event", "ci.exchange_refused", "ip", ip, "repository", claims.Repository,
			"repository_id", claims.RepositoryID, "ref", claims.Ref, "err", err.Error())
		writeError(w, code, err.Error())
		return
	}
	s.limits.ok(key)
	t, rule := g.Token, g.Rule
	p := s.Identity.ForToken(t, nil)
	for _, id := range g.Pinned {
		s.audit(r, p, t.Org, "ci_trust.pin", claims.Repository, map[string]string{"id": id,
			"repository_id": claims.RepositoryID, "repository_owner_id": claims.RepositoryOwnerID})
	}
	s.audit(r, p, t.Org, "ci.token", claims.Repository, map[string]string{"id": t.ID, "rule": rule.ID, "role": string(t.Role),
		"repository_id": claims.RepositoryID, "ref": claims.Ref, "environment": claims.Environment, "workflow": claims.JobWorkflowRef,
		"event": claims.EventName, "run_id": claims.RunID, "sha": claims.SHA, "expires": t.Expires.UTC().Format(time.RFC3339)})
	s.log.Info("CI token issued", "event", "ci.exchange", "org", t.Org, "token", t.ID, "rule", rule.ID, "repository", claims.Repository, "ref", claims.Ref)
	writeJSON(w, map[string]any{"token": g.Raw, "expires": t.Expires, "ttl_seconds": int(t.Expires.Sub(t.Created).Seconds()),
		"org": t.Org, "role": t.Role, "rule": rule.ID, "label": t.Label})
}

func (s *Server) ciTrusts(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r)
	writeJSON(w, map[string]any{"rules": s.Identity.TrustRules(p.Org), "issuer": identity.GitHubIssuer, "audience": s.ciAudience(),
		"exchange": strings.TrimRight(s.base(r), "/") + "/oauth/ci/github"})
}

func (s *Server) ciTrustCreate(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r)
	// A token (even an admin one this exchange gave) cannot trust more repositories: that would let one CI job widen
	// its own access for good. People and this machine's setup key make rules.
	if p.Token != nil {
		writeError(w, http.StatusForbidden, "trust rules are made by a person signed in to the panel")
		return
	}
	var req struct {
		Repository string `json:"repository"`
		// GitHub's ids, as numbers or strings (the API's .id and .owner.id): they pin the rule from the start
		RepositoryID      json.Number `json:"repository_id"`
		RepositoryOwnerID json.Number `json:"repository_owner_id"`
		Ref               string      `json:"ref"`
		Environment       string      `json:"environment"`
		Workflow          string      `json:"workflow"`
		Role              string      `json:"role"`
		MaxTTL            int         `json:"max_ttl_seconds"`
	}
	if err := decode(r, &req); err != nil {
		badRequest(w, "body: "+err.Error())
		return
	}
	if req.MaxTTL < 0 {
		badRequest(w, "max_ttl_seconds must be positive")
		return
	}
	// A rule's role is at most developer (NewTrustRule) and only admins reach this route: never above the creator's.
	rule, err := identity.NewTrustRule(p.Org, req.Repository, req.RepositoryID.String(), req.RepositoryOwnerID.String(), req.Ref,
		req.Environment, req.Workflow, identity.Role(req.Role), time.Duration(req.MaxTTL)*time.Second)
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	rule, err = s.Identity.AddTrustRule(rule, p.Subject())
	if err != nil {
		if errors.Is(err, identity.ErrExists) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		badRequest(w, err.Error())
		return
	}
	s.audit(r, p, p.Org, "ci_trust.create", rule.Repository, map[string]string{"id": rule.ID, "role": string(rule.Role),
		"repository_id": rule.RepositoryID, "repository_owner_id": rule.RepositoryOwnerID, "ref": rule.Ref,
		"environment": rule.Environment, "workflow": rule.Workflow, "max_ttl_seconds": strconv.Itoa(rule.MaxTTL)})
	writeJSON(w, map[string]any{"rule": rule, "audience": s.ciAudience()})
}

func (s *Server) ciTrustDelete(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r)
	rule, revoked, err := s.Identity.DeleteTrustRule(p.Org, r.PathValue("rid"))
	if err != nil {
		if errors.Is(err, identity.ErrNotFound) {
			writeError(w, http.StatusNotFound, "no such trust rule")
			return
		}
		fail(w, err)
		return
	}
	s.audit(r, p, p.Org, "ci_trust.delete", rule.Repository, map[string]string{"id": rule.ID, "revoked_tokens": strconv.Itoa(revoked)})
	writeJSON(w, map[string]any{"ok": true, "revoked_tokens": revoked})
}
