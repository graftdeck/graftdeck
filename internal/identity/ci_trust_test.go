package identity

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func claims(repo string) CIClaims {
	owner, _, _ := strings.Cut(repo, "/")
	return CIClaims{Repository: repo, RepositoryOwner: owner, Ref: "refs/heads/main", RunID: "7",
		JobWorkflowRef: repo + "/.github/workflows/ci.yml@refs/heads/main"}
}

func trust(t *testing.T, s *Store, org, repo, ref, env, workflow string, role Role, ttl time.Duration) TrustRule {
	t.Helper()
	r, err := NewTrustRule(org, repo, ref, env, workflow, role, ttl)
	if err != nil {
		t.Fatal(err)
	}
	r, err = s.AddTrustRule(r, "user:test")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestTrustRuleInput(t *testing.T) {
	for _, bad := range []struct{ repo, ref, env, workflow string }{
		{"", "", "", ""}, {"octo-org", "", "", ""}, {"octo-org/app/x", "", "", ""}, {"octo org/app", "", "", ""},
		{"octo-org/app", "*", "", ""}, {"octo-org/app", "refs/*/main", "", ""}, {"octo-org/app", "", "prod*", ""},
		{"octo-org/app", "refs/heads/main\nx", "", ""}, {"octo-org/app", "", "", "*"},
	} {
		if _, err := NewTrustRule("o", bad.repo, bad.ref, bad.env, bad.workflow, Developer, 0); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	for _, role := range []Role{Owner, Admin, "root"} {
		if _, err := NewTrustRule("o", "octo-org/app", "", "", "", role, 0); err == nil {
			t.Errorf("a rule gave the %s role", role)
		}
	}
	for _, ttl := range []time.Duration{time.Minute, 25 * time.Hour} {
		if _, err := NewTrustRule("o", "octo-org/app", "", "", "", Developer, ttl); err == nil {
			t.Errorf("max ttl %s accepted", ttl)
		}
	}
	r, err := NewTrustRule("o", " octo-org/app ", "refs/heads/release/*", "", "", "", 0)
	if err != nil || r.Role != Developer || r.MaxTTL != int(DefaultTrustTTL.Seconds()) || r.Repository != "octo-org/app" {
		t.Fatalf("defaults: %+v %v", r, err)
	}
}

func TestExchangeCIMatchesTheRule(t *testing.T) {
	s := newStore(t)
	_, o := setup(t, s)
	rule := trust(t, s, o.ID, "Octo-Org/App", "refs/heads/main", "", "", Developer, 30*time.Minute)
	raw, tok, got, err := s.ExchangeCI(claims("octo-org/app"), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != rule.ID || tok.Kind != Agent || tok.Role != Developer || tok.Org != o.ID || tok.Trust != rule.ID ||
		tok.Audience != "" || tok.Client != "" || !strings.HasPrefix(raw, "gdk_") || tok.Label != "GitHub octo-org/app run 7" {
		t.Fatalf("token %+v rule %+v", tok, got)
	}
	// the lifetime is capped at the rule's maximum
	if d := tok.Expires.Sub(tok.Created); d != 30*time.Minute {
		t.Fatalf("lifetime %s, want the rule's 30m", d)
	}
	if _, _, _, err := s.ExchangeCI(claims("octo-org/app"), "", 10*time.Minute); err != nil {
		t.Fatal(err)
	}
	ts := s.Tokens(o.ID, Agent, "")
	if d := ts[0].Expires.Sub(ts[0].Created); d != 10*time.Minute {
		t.Fatalf("asked for 10m, got %s", d)
	}
	// the token works as an agent token of the organization
	ct, _, err := s.CheckToken(raw)
	if err != nil || ct.ID != tok.ID {
		t.Fatalf("check: %+v %v", ct, err)
	}
	if p := s.ForToken(ct, nil); p.Role != Developer || p.Org != o.ID || p.InstanceAdmin || p.Via != "token" {
		t.Fatalf("principal %+v", p)
	}
	if r := s.TrustRules(o.ID); len(r) != 1 || r[0].LastUsed == nil {
		t.Fatalf("last use not recorded: %+v", r)
	}
}

func TestExchangeCIRefusesWhatNoRuleNames(t *testing.T) {
	s := newStore(t)
	_, o := setup(t, s)
	trust(t, s, o.ID, "octo-org/app", "refs/heads/release/*", "production", "octo-org/app/.github/workflows/ship.yml@*", Developer, 0)
	ok := claims("octo-org/app")
	ok.Ref, ok.Environment, ok.JobWorkflowRef = "refs/heads/release/1.2", "Production", "octo-org/app/.github/workflows/ship.yml@refs/heads/release/1.2"
	if _, _, _, err := s.ExchangeCI(ok, "", 0); err != nil {
		t.Fatalf("matching claims refused: %v", err)
	}
	for name, change := range map[string]func(c *CIClaims){
		"another repository":    func(c *CIClaims) { c.Repository = "octo-org/other" },
		"another owner":         func(c *CIClaims) { c.RepositoryOwner = "evil" },
		"another ref":           func(c *CIClaims) { c.Ref = "refs/heads/main" },
		"a ref that only looks": func(c *CIClaims) { c.Ref = "refs/heads/release" },
		"no environment":        func(c *CIClaims) { c.Environment = "" },
		"another environment":   func(c *CIClaims) { c.Environment = "staging" },
		"another workflow":      func(c *CIClaims) { c.JobWorkflowRef = "octo-org/app/.github/workflows/ci.yml@refs/heads/release/1.2" },
		"a fork's repository":   func(c *CIClaims) { c.Repository, c.RepositoryOwner = "evil/app", "evil" },
	} {
		c := ok
		change(&c)
		if _, _, _, err := s.ExchangeCI(c, "", 0); !errors.Is(err, ErrNoTrust) {
			t.Errorf("%s: %v, want ErrNoTrust", name, err)
		}
	}
}

func TestExchangeCIPicksOneOrganization(t *testing.T) {
	s := newStore(t)
	u, o1 := setup(t, s)
	o2, err := s.CreateOrg("Second", u.ID)
	if err != nil {
		t.Fatal(err)
	}
	trust(t, s, o1.ID, "octo-org/app", "", "", "", Developer, 0)
	trust(t, s, o2.ID, "octo-org/app", "", "", "", Developer, 0)
	if _, _, _, err := s.ExchangeCI(claims("octo-org/app"), "", 0); !errors.Is(err, ErrTrustAmbiguous) {
		t.Fatalf("two organizations: %v", err)
	}
	_, tok, _, err := s.ExchangeCI(claims("octo-org/app"), o2.ID, 0)
	if err != nil || tok.Org != o2.ID || tok.Role != Developer {
		t.Fatalf("named organization: %+v %v", tok, err)
	}
	if _, _, _, err := s.ExchangeCI(claims("octo-org/app"), "o_nope", 0); !errors.Is(err, ErrNoTrust) {
		t.Fatalf("unknown organization: %v", err)
	}
	// within one organization the most specific rule wins, whatever its role
	trust(t, s, o1.ID, "octo-org/app", "refs/heads/main", "", "", Viewer, 0)
	_, tok, rule, err := s.ExchangeCI(claims("octo-org/app"), o1.ID, 0)
	if err != nil || tok.Role != Viewer || rule.Ref != "refs/heads/main" {
		t.Fatalf("specific rule: %+v %+v %v", tok, rule, err)
	}
	// deleting an organization deletes its rules
	if err := s.DeleteOrg(o2.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.ExchangeCI(claims("octo-org/app"), o2.ID, 0); !errors.Is(err, ErrNoTrust) {
		t.Fatalf("rule of a deleted organization: %v", err)
	}
	if n := len(s.TrustRules(o2.ID)); n != 0 {
		t.Fatalf("%d rules left of a deleted organization", n)
	}
}

func TestDeleteTrustRuleRevokesItsTokens(t *testing.T) {
	s := newStore(t)
	_, o := setup(t, s)
	rule := trust(t, s, o.ID, "octo-org/app", "", "", "", Developer, 0)
	raw, _, _, err := s.ExchangeCI(claims("octo-org/app"), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	other, _, _ := s.CreateToken(Agent, o.ID, "", "kept", Developer, time.Hour)
	if _, _, err := s.DeleteTrustRule("o_other", rule.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another organization deleted the rule: %v", err)
	}
	_, n, err := s.DeleteTrustRule(o.ID, rule.ID)
	if err != nil || n != 1 {
		t.Fatalf("delete: %d %v", n, err)
	}
	if _, _, err := s.CheckToken(raw); err == nil {
		t.Fatal("a token of a deleted rule still works")
	}
	if _, _, err := s.CheckToken(other); err != nil {
		t.Fatalf("an unrelated token was revoked: %v", err)
	}
}

// Every CI run makes a token: expired ones are dropped a day after they expire, so identity.json stays small.
func TestExchangeCIDropsOldCITokens(t *testing.T) {
	s := newStore(t)
	_, o := setup(t, s)
	now := time.Now()
	s.Now = func() time.Time { return now }
	trust(t, s, o.ID, "octo-org/app", "", "", "", Developer, 5*time.Minute)
	for range 3 {
		if _, _, _, err := s.ExchangeCI(claims("octo-org/app"), "", 0); err != nil {
			t.Fatal(err)
		}
	}
	manual, _, _ := s.CreateToken(Agent, o.ID, "", "manual", Developer, time.Hour)
	now = now.Add(26 * time.Hour)
	if _, _, _, err := s.ExchangeCI(claims("octo-org/app"), "", 0); err != nil {
		t.Fatal(err)
	}
	n := 0
	_ = s.read(func(d *Data) error {
		for _, x := range d.Tokens {
			if x.Trust != "" {
				n++
			}
		}
		return nil
	})
	if n != 1 {
		t.Fatalf("%d CI tokens kept, want only the new one", n)
	}
	if _, err := s.Token(mustTokenID(t, s, manual)); err != nil {
		t.Fatalf("an expired token made by a person was dropped: %v", err)
	}
}

func mustTokenID(t *testing.T, s *Store, raw string) string {
	t.Helper()
	id := ""
	_ = s.read(func(d *Data) error {
		for _, x := range d.Tokens {
			if x.Hash == Hash(raw) {
				id = x.ID
			}
		}
		return nil
	})
	if id == "" {
		t.Fatal("token not found")
	}
	return id
}
