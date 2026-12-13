package panel

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/identity/oidctest"
)

// ciEnv is a panel whose GitHub is oidctest.
func ciEnv(t *testing.T) (*env, *oidctest.Server) {
	t.Helper()
	e := newEnv(t)
	gh := oidctest.New(t)
	e.s.CIVerifier = &identity.OIDCVerifier{JWKSURL: gh.URL, Client: gh.Client()}
	return e, gh
}

// bare sends a request as a CI job does: no cookie, no Origin, an optional bearer token.
func bare(t *testing.T, e *env, method, path, bearer string, body any) (int, map[string]any) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	}
	req, _ := http.NewRequest(method, e.srv.URL+path, rd)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestGitHubActionsSignInWithoutAStoredToken(t *testing.T) {
	e, gh := ciEnv(t)
	code, b := e.do(t, "POST", "/api/org/ci-trusts", map[string]any{"repository": "octo-org/app", "role": "developer", "max_ttl_seconds": 1800})
	if code != 200 {
		t.Fatalf("rule: %d %s", code, b)
	}
	var made struct {
		Rule     identity.TrustRule
		Audience string
	}
	json.Unmarshal(b, &made)
	if made.Audience != e.srv.URL || made.Rule.MaxTTL != 1800 {
		t.Fatalf("rule answer %s", b)
	}
	// the exchange: a CI job (no cookie, no Origin) presents GitHub's token
	jwt := gh.Sign(oidctest.Claims(e.srv.URL, "octo-org/app", time.Now()))
	code, out := bare(t, e, "POST", "/oauth/ci/github", "", map[string]any{"token": jwt, "ttl_seconds": 7200})
	if code != 200 {
		t.Fatalf("exchange: %d %v", code, out)
	}
	tok, _ := out["token"].(string)
	if !strings.HasPrefix(tok, "gdk_") || out["role"] != "developer" || out["org"] != e.org {
		t.Fatalf("exchange answer %v", out)
	}
	// asked for 2 h, the rule allows 30 min (exactly: the action compares it with what it asked for)
	if ttl, _ := out["ttl_seconds"].(float64); ttl != 1800 {
		t.Fatalf("lifetime %v s, want at most the rule's 1800", out["ttl_seconds"])
	}
	// the token acts as a developer agent of the organization
	if code, _ := bare(t, e, "GET", "/api/sessions", tok, nil); code != 200 {
		t.Fatalf("token on the API: %d", code)
	}
	if code, _ := bare(t, e, "POST", "/api/org/invites", tok, map[string]any{"role": "viewer"}); code != 403 {
		t.Fatalf("a developer CI token invited a member: %d", code)
	}
	// nor does it make a longer-lived token for itself
	for _, kind := range []string{"agent", "personal"} {
		if code, out := bare(t, e, "POST", "/api/tokens", tok, map[string]any{"kind": kind, "label": "keep", "ttl_days": 365}); code != 403 {
			t.Fatalf("a CI token made a %s token: %d %v", kind, code, out)
		}
	}
	// the audit names the repository and the run
	entries, _ := e.s.Audit.Query(e.org, 50)
	var created, issued bool
	for _, x := range entries {
		created = created || x.Action == "ci_trust.create" && x.Target == "octo-org/app"
		issued = issued || x.Action == "ci.token" && x.Target == "octo-org/app" && x.Detail["run_id"] == "42" && x.Detail["rule"] == made.Rule.ID &&
			strings.HasPrefix(x.Actor, "token:")
	}
	if !created || !issued {
		t.Fatalf("audit %+v", entries)
	}
	for _, x := range entries {
		if strings.Contains(x.Target+x.Name+strings.Join(mapValues(x.Detail), " "), tok) {
			t.Fatal("the audit holds the token")
		}
	}
	// deleting the rule revokes what it gave
	code, b = e.do(t, "DELETE", "/api/org/ci-trusts/"+made.Rule.ID, nil)
	if code != 200 || !strings.Contains(string(b), `"revoked_tokens":1`) {
		t.Fatalf("delete: %d %s", code, b)
	}
	if code, _ := bare(t, e, "GET", "/api/sessions", tok, nil); code != 401 {
		t.Fatalf("token of a deleted rule: %d", code)
	}
}

func mapValues(m map[string]string) []string {
	var out []string
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

func TestGitHubActionsSignInRefusals(t *testing.T) {
	e, gh := ciEnv(t)
	if code, b := e.do(t, "POST", "/api/org/ci-trusts", map[string]any{"repository": "octo-org/app", "ref": "refs/heads/main"}); code != 200 {
		t.Fatalf("rule: %d %s", code, b)
	}
	now := time.Now()
	claims := func(change func(map[string]any)) map[string]any {
		c := oidctest.Claims(e.srv.URL, "octo-org/app", now)
		change(c)
		return c
	}
	cases := map[string]struct {
		token string
		code  int
	}{
		"another audience":      {gh.Sign(claims(func(c map[string]any) { c["aud"] = "https://github.com/octo-org" })), 401},
		"another issuer":        {gh.Sign(claims(func(c map[string]any) { c["iss"] = "https://evil.example" })), 401},
		"expired":               {gh.Sign(claims(func(c map[string]any) { c["exp"] = now.Add(-time.Hour).Unix() })), 401},
		"alg none":              {oidctest.Unsigned(claims(func(map[string]any) {})), 401},
		"unknown key":           {oidctest.SignWith(map[string]any{"alg": "RS256", "kid": "k7"}, claims(func(map[string]any) {}), false), 401},
		"another repository":    {gh.Sign(claims(func(c map[string]any) { c["repository"], c["repository_owner"] = "evil/app", "evil" })), 403},
		"a ref the rule leaves": {gh.Sign(claims(func(c map[string]any) { c["ref"] = "refs/heads/feature" })), 403},
	}
	for name, tc := range cases {
		e.s.limits = throttle{} // each case on its own; the throttle is tested below
		code, out := bare(t, e, "POST", "/oauth/ci/github", "", map[string]any{"token": tc.token})
		if code != tc.code || out["token"] != nil {
			t.Errorf("%s: %d %v, want %d", name, code, out, tc.code)
		}
	}
	// a refusal for a rule names the token's claims, so the admin can fix the rule
	_, out := bare(t, e, "POST", "/oauth/ci/github", "", map[string]any{"token": cases["a ref the rule leaves"].token})
	if msg, _ := out["error"].(string); !strings.Contains(msg, "refs/heads/feature") || !strings.Contains(msg, "octo-org/app") {
		t.Fatalf("refusal %v", out)
	}
	// refusals are throttled per address (5 failures, then a wait)
	e.s.limits = throttle{}
	for range 5 {
		bare(t, e, "POST", "/oauth/ci/github", "", map[string]any{"token": cases["expired"].token})
	}
	code, _ := bare(t, e, "POST", "/oauth/ci/github", "", map[string]any{"token": gh.Sign(claims(func(map[string]any) {}))})
	if code != 429 {
		t.Fatalf("after 5 refusals: %d, want 429", code)
	}
}

func TestTrustRulesAreAdminsAndPeople(t *testing.T) {
	e, _ := ciEnv(t)
	dev := e.member(t, "dev@example.com", identity.Developer)
	admin := e.member(t, "admin@example.com", identity.Admin)
	if code, _, _ := e.send(t, dev, "POST", "/api/org/ci-trusts", map[string]any{"repository": "octo-org/app"}); code != 403 {
		t.Fatalf("a developer made a rule: %d", code)
	}
	if code, _, _ := e.send(t, dev, "GET", "/api/org/ci-trusts", nil); code != 403 {
		t.Fatalf("a developer listed the rules: %d", code)
	}
	for _, role := range []string{"owner", "admin"} {
		if code, b, _ := e.send(t, admin, "POST", "/api/org/ci-trusts", map[string]any{"repository": "octo-org/app", "role": role}); code != 400 {
			t.Fatalf("an %s rule: %d %s", role, code, b)
		}
	}
	code, b, _ := e.send(t, admin, "POST", "/api/org/ci-trusts", map[string]any{"repository": "octo-org/app", "role": "developer"})
	if code != 200 {
		t.Fatalf("admin rule: %d %s", code, b)
	}
	if code, b, _ := e.send(t, admin, "POST", "/api/org/ci-trusts", map[string]any{"repository": "octo-org/app", "role": "developer"}); code != 409 {
		t.Fatalf("the same rule twice: %d %s", code, b)
	}
	// an admin agent token (made by a person) lists the rules but cannot trust more repositories
	_, tb := e.do(t, "POST", "/api/tokens", map[string]any{"kind": "agent", "label": "ops", "role": "admin", "ttl_days": 1})
	var made struct{ Token string }
	json.Unmarshal(tb, &made)
	if code, out := bare(t, e, "POST", "/api/org/ci-trusts", made.Token, map[string]any{"repository": "evil/app"}); code != 403 {
		t.Fatalf("a token made a rule: %d %v", code, out)
	}
	if code, out := bare(t, e, "GET", "/api/org/ci-trusts", made.Token, nil); code != 200 || out["audience"] != e.srv.URL || out["issuer"] != identity.GitHubIssuer {
		t.Fatalf("list as an admin token: %d %v", code, out)
	}
	// another organization's admin does not see or delete the rule
	var rule struct{ Rule identity.TrustRule }
	json.Unmarshal(b, &rule)
	u, _ := e.s.Identity.UserByEmail("admin@example.com")
	other, err := e.s.Identity.CreateOrg("Other", u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if code, _, _ := e.send(t, admin, "POST", "/api/me/org", map[string]any{"org": other.ID}); code != 200 {
		t.Fatalf("switch: %d", code)
	}
	if code, _, _ := e.send(t, admin, "DELETE", "/api/org/ci-trusts/"+rule.Rule.ID, nil); code != 404 {
		t.Fatalf("another organization deleted the rule: %d", code)
	}
	_, lb, _ := e.send(t, admin, "GET", "/api/org/ci-trusts", nil)
	if strings.Contains(string(lb), rule.Rule.ID) {
		t.Fatalf("another organization lists the rule: %s", lb)
	}
}
