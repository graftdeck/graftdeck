package identity

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/identity/oidctest"
)

// claims are a verified token's for repo: a new token on every call (its own assertion digest), valid 6 minutes.
func claims(repo string) CIClaims {
	owner, _, _ := strings.Cut(repo, "/")
	return CIClaims{Repository: repo, RepositoryOwner: owner, RepositoryID: oidctest.ID(repo), RepositoryOwnerID: oidctest.ID(owner),
		Ref: "refs/heads/main", RunID: "7", JobWorkflowRef: repo + "/.github/workflows/ci.yml@refs/heads/main",
		Assertion: randHex(32), ValidUntil: time.Now().Add(6 * time.Minute)}
}

func trust(t *testing.T, s *Store, org, repo, ref, env, workflow string, role Role, ttl time.Duration) TrustRule {
	t.Helper()
	r, err := NewTrustRule(org, repo, "", "", ref, env, workflow, role, ttl)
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
		if _, err := NewTrustRule("o", bad.repo, "", "", bad.ref, bad.env, bad.workflow, Developer, 0); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	for _, role := range []Role{Owner, Admin, "root"} {
		if _, err := NewTrustRule("o", "octo-org/app", "", "", "", "", "", role, 0); err == nil {
			t.Errorf("a rule gave the %s role", role)
		}
	}
	for _, ttl := range []time.Duration{time.Minute, 25 * time.Hour} {
		if _, err := NewTrustRule("o", "octo-org/app", "", "", "", "", "", Developer, ttl); err == nil {
			t.Errorf("max ttl %s accepted", ttl)
		}
	}
	r, err := NewTrustRule("o", " octo-org/app ", "", "", "refs/heads/release/*", "", "", "", 0)
	if err != nil || r.Role != Developer || r.MaxTTL != int(DefaultTrustTTL.Seconds()) || r.Repository != "octo-org/app" ||
		r.RepositoryID != "" {
		t.Fatalf("defaults: %+v %v", r, err)
	}
	// GitHub's ids pin a rule from the start: both, as positive whole numbers
	for _, ids := range [][2]string{{"74", ""}, {"", "65"}, {"0", "65"}, {"74", "6a"}, {"-74", "65"}, {"7.4e1", "65"}, {"074", "65"},
		{"123456789012345678901", "65"}} {
		if _, err := NewTrustRule("o", "octo-org/app", ids[0], ids[1], "", "", "", Developer, 0); err == nil {
			t.Errorf("ids %q accepted", ids)
		}
	}
	if r, err := NewTrustRule("o", "octo-org/app", " 74 ", "65", "", "", "", Developer, 0); err != nil || r.RepositoryID != "74" || r.RepositoryOwnerID != "65" {
		t.Fatalf("ids: %+v %v", r, err)
	}
}

func TestExchangeCIMatchesTheRule(t *testing.T) {
	s := newStore(t)
	_, o := setup(t, s)
	rule := trust(t, s, o.ID, "Octo-Org/App", "refs/heads/main", "", "", Developer, 30*time.Minute)
	g, err := s.ExchangeCI(claims("octo-org/app"), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	raw, tok, got := g.Raw, g.Token, g.Rule
	if got.ID != rule.ID || tok.Kind != Agent || tok.Role != Developer || tok.Org != o.ID || tok.Trust != rule.ID ||
		tok.Audience != "" || tok.Client != "" || !strings.HasPrefix(raw, "gdk_") || tok.Label != "GitHub octo-org/app run 7" {
		t.Fatalf("token %+v rule %+v", tok, got)
	}
	// the lifetime is capped at the rule's maximum
	if d := tok.Expires.Sub(tok.Created); d != 30*time.Minute {
		t.Fatalf("lifetime %s, want the rule's 30m", d)
	}
	if _, err := s.ExchangeCI(claims("octo-org/app"), "", 10*time.Minute); err != nil {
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
	if _, err := s.ExchangeCI(ok, "", 0); err != nil {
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
		c.Assertion = randHex(32) // another token: ok's was used
		change(&c)
		if _, err := s.ExchangeCI(c, "", 0); !errors.Is(err, ErrNoTrust) {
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
	if _, err := s.ExchangeCI(claims("octo-org/app"), "", 0); !errors.Is(err, ErrTrustAmbiguous) {
		t.Fatalf("two organizations: %v", err)
	}
	g, err := s.ExchangeCI(claims("octo-org/app"), o2.ID, 0)
	if tok := g.Token; err != nil || tok.Org != o2.ID || tok.Role != Developer {
		t.Fatalf("named organization: %+v %v", g.Token, err)
	}
	if _, err := s.ExchangeCI(claims("octo-org/app"), "o_nope", 0); !errors.Is(err, ErrNoTrust) {
		t.Fatalf("unknown organization: %v", err)
	}
	// within one organization the most specific rule wins, whatever its role
	trust(t, s, o1.ID, "octo-org/app", "refs/heads/main", "", "", Viewer, 0)
	g, err = s.ExchangeCI(claims("octo-org/app"), o1.ID, 0)
	if err != nil || g.Token.Role != Viewer || g.Rule.Ref != "refs/heads/main" {
		t.Fatalf("specific rule: %+v %+v %v", g.Token, g.Rule, err)
	}
	// deleting an organization deletes its rules
	if err := s.DeleteOrg(o2.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ExchangeCI(claims("octo-org/app"), o2.ID, 0); !errors.Is(err, ErrNoTrust) {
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
	g, err := s.ExchangeCI(claims("octo-org/app"), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	raw := g.Raw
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

// GitHub reuses names, not ids: once a token pinned the organization's rules for a repository, a repository that later
// takes the name (after a rename, transfer or deletion) is refused by all of them, also by a rule no run had used.
// Ids given when the rule is made pin it before any run.
func TestExchangeCIPinsTheRepository(t *testing.T) {
	s := newStore(t)
	u, o := setup(t, s)
	o2, err := s.CreateOrg("Second", u.ID)
	if err != nil {
		t.Fatal(err)
	}
	onMain := trust(t, s, o.ID, "octo-org/app", "refs/heads/main", "", "", Developer, 0)
	ship := trust(t, s, o.ID, "Octo-Org/App", "", "production", "", Developer, 0)
	trust(t, s, o2.ID, "octo-org/app", "", "", "", Developer, 0)
	g, err := s.ExchangeCI(claims("octo-org/app"), o.ID, 0)
	if err != nil || g.Rule.ID != onMain.ID {
		t.Fatalf("first run: %+v %v", g.Rule, err)
	}
	want := []string{onMain.ID, ship.ID}
	slices.Sort(g.Pinned)
	slices.Sort(want)
	if !slices.Equal(g.Pinned, want) {
		t.Fatalf("pinned %v, want both rules of the organization for the repository %v", g.Pinned, want)
	}
	for _, r := range s.TrustRules(o.ID) {
		if r.RepositoryID != oidctest.ID("octo-org/app") || r.RepositoryOwnerID != oidctest.ID("octo-org") {
			t.Fatalf("rule %s not pinned to the token's ids: %+v", r.ID, r)
		}
	}
	if r := s.TrustRules(o2.ID); r[0].RepositoryID != "" {
		t.Fatalf("another organization's rule was pinned: %+v", r[0])
	}
	if g, err := s.ExchangeCI(claims("octo-org/app"), o.ID, 0); err != nil || len(g.Pinned) != 0 {
		t.Fatalf("the same repository again: pinned %v, %v", g.Pinned, err)
	}
	deploy := claims("octo-org/app")
	deploy.Environment = "production"
	for name, c := range map[string]CIClaims{"main": claims("octo-org/app"), "production (never used)": deploy} {
		c.RepositoryID = "999999" // another repository under the old name
		if _, err := s.ExchangeCI(c, o.ID, 0); !errors.Is(err, ErrNoTrust) {
			t.Errorf("%s: a new repository with the name signed in: %v", name, err)
		}
		c = claims("octo-org/app")
		c.RepositoryOwnerID = "999999" // another account under the old owner name
		if _, err := s.ExchangeCI(c, o.ID, 0); !errors.Is(err, ErrNoTrust) {
			t.Errorf("%s: a new owner with the name signed in: %v", name, err)
		}
	}
	// a rule made later without ids takes the pinned ones, so the new repository cannot pin it either
	release := trust(t, s, o.ID, "octo-org/app", "refs/heads/release/*", "", "", Developer, 0)
	if release.RepositoryID != oidctest.ID("octo-org/app") || release.RepositoryOwnerID != oidctest.ID("octo-org") {
		t.Fatalf("a rule added after the first run is not pinned: %+v", release)
	}
	onRelease := claims("octo-org/app")
	onRelease.Ref, onRelease.RepositoryID = "refs/heads/release/2", "999999"
	if _, err := s.ExchangeCI(onRelease, o.ID, 0); !errors.Is(err, ErrNoTrust) {
		t.Fatalf("a new repository with the name signed in through a rule added later: %v", err)
	}
	r, err := NewTrustRule(o.ID, "octo-org/lib", "74", "65", "", "", "", Viewer, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddTrustRule(r, "user:test"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ExchangeCI(claims("octo-org/lib"), o.ID, 0); !errors.Is(err, ErrNoTrust) {
		t.Fatalf("a rule made with ids accepted other ids on its first run: %v", err)
	}
	lib := claims("octo-org/lib")
	lib.RepositoryID, lib.RepositoryOwnerID = "74", "65"
	if g, err := s.ExchangeCI(lib, o.ID, 0); err != nil || g.Token.Role != Viewer || len(g.Pinned) != 0 {
		t.Fatalf("the ids the rule was made with: %+v %v", g, err)
	}
	// rules an admin pinned to two repositories under one name: a rule without ids cannot pick one
	if r, err = NewTrustRule(o.ID, "octo-org/lib", "75", "65", "refs/heads/main", "", "", Viewer, 0); err == nil {
		_, err = s.AddTrustRule(r, "user:test")
	}
	if err != nil {
		t.Fatal(err)
	}
	if r, err = NewTrustRule(o.ID, "octo-org/lib", "", "", "refs/tags/*", "", "", Viewer, 0); err == nil {
		_, err = s.AddTrustRule(r, "user:test")
	}
	if err == nil || !strings.Contains(err.Error(), "different repositories") {
		t.Fatalf("a rule without ids under a name pinned two ways: %v", err)
	}
}

func TestExplicitCIPinBindsOlderRules(t *testing.T) {
	s := newStore(t)
	u, o := setup(t, s)
	other, err := s.CreateOrg("Second", u.ID)
	if err != nil {
		t.Fatal(err)
	}
	const repo = "octo-org/app"
	older := trust(t, s, o.ID, "Octo-Org/App", "refs/heads/main", "", "", Developer, 0)
	trust(t, s, other.ID, repo, "", "", "", Viewer, 0)
	legitimate := claims(repo)
	pinned, err := NewTrustRule(o.ID, repo, legitimate.RepositoryID, legitimate.RepositoryOwnerID, "", "production", "", Viewer, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddTrustRule(pinned, "user:test"); err != nil {
		t.Fatal(err)
	}
	for _, r := range s.TrustRules(o.ID) {
		if r.RepositoryID != pinned.RepositoryID || r.RepositoryOwnerID != pinned.RepositoryOwnerID {
			t.Errorf("rule %s still accepts claims by name alone: %+v", r.ID, r)
		}
	}
	if r := s.TrustRules(other.ID)[0]; r.RepositoryID != "" {
		t.Fatalf("another organization's rule was pinned: %+v", r)
	}
	if g, err := s.ExchangeCI(legitimate, o.ID, 0); err != nil || g.Rule.ID != older.ID {
		t.Fatalf("the original repository's older rule: %s, %v", g.Rule.ID, err)
	}
}

func TestCIExchangeProtectsOlderStoresWithMixedPins(t *testing.T) {
	s := newStore(t)
	_, o := setup(t, s)
	const repo = "octo-org/app"
	pending := trust(t, s, o.ID, repo, "refs/heads/main", "", "", Developer, 0)
	legitimate := claims(repo)
	pinned, err := NewTrustRule(o.ID, repo, legitimate.RepositoryID, legitimate.RepositoryOwnerID, "", "production", "", Viewer, 0)
	if err != nil {
		t.Fatal(err)
	}
	// Model the mixed state on disk from before AddTrustRule backfilled older rules.
	if err := s.write(func(d *Data) error {
		pinned.ID = "ci_explicit"
		d.Trusts = append(d.Trusts, pinned)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	foreign := claims(repo)
	foreign.RepositoryID = "999999"
	if _, err := s.ExchangeCI(foreign, o.ID, 0); !errors.Is(err, ErrNoTrust) {
		t.Fatalf("an older name-only rule accepted unpinned IDs: %v", err)
	}
	if g, err := s.ExchangeCI(legitimate, o.ID, 0); err != nil || g.Rule.ID != pending.ID || !slices.Equal(g.Pinned, []string{pending.ID}) {
		t.Fatalf("the older rule did not inherit the existing pin: %+v, %v", g.Rule, err)
	}
}

func TestCIExchangeRejectsExpiryInsideWrite(t *testing.T) {
	s := newStore(t)
	_, o := setup(t, s)
	const repo = "octo-org/app"
	trust(t, s, o.ID, repo, "", "", "", Developer, 0)
	used, unused := claims(repo), claims(repo)
	unused.ValidUntil = used.ValidUntil
	if _, err := s.ExchangeCI(used, o.ID, 0); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		c    CIClaims
		when time.Time
	}{
		{"at the deadline", unused, unused.ValidUntil},
		{"after a replay record would be pruned", used, used.ValidUntil.Add(time.Nanosecond)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Model the clock crossing the verifier's deadline while the write lock is acquired.
			s.Now = func() time.Time {
				if s.mu.TryLock() {
					s.mu.Unlock()
					return tc.c.ValidUntil.Add(-time.Nanosecond)
				}
				return tc.when
			}
			if g, err := s.ExchangeCI(tc.c, o.ID, 0); !errors.Is(err, ErrOIDC) || !strings.Contains(err.Error(), "expired") || g.Raw != "" {
				t.Fatalf("an expired assertion was not refused: %v", err)
			}
		})
	}
	if n := len(s.Tokens(o.ID, Agent, "")); n != 1 {
		t.Fatalf("expired exchanges left %d tokens, want 1", n)
	}
}

// A GitHub token gives one agent token: a copy presented again (from a log, a proxy) gives nothing, whichever
// organization it names. The record of a token goes once Verify would refuse the token anyway.
func TestExchangeCIUsesATokenOnce(t *testing.T) {
	s := newStore(t)
	_, o := setup(t, s)
	now := time.Now()
	s.Now = func() time.Time { return now }
	trust(t, s, o.ID, "octo-org/app", "refs/heads/main", "", "", Developer, 0)
	c := claims("octo-org/app")
	// a refused exchange does not use the token up
	if _, err := s.ExchangeCI(c, "o_nope", 0); !errors.Is(err, ErrNoTrust) {
		t.Fatalf("unknown organization: %v", err)
	}
	if _, err := s.ExchangeCI(c, "", 0); err != nil {
		t.Fatal(err)
	}
	for _, org := range []string{"", o.ID} {
		if g, err := s.ExchangeCI(c, org, 0); !errors.Is(err, ErrCIReplayed) || !errors.Is(err, ErrOIDC) || g.Raw != "" {
			t.Fatalf("the same token again (org %q): %v", org, err)
		}
	}
	if n := len(s.Tokens(o.ID, Agent, "")); n != 1 {
		t.Fatalf("%d agent tokens from one GitHub token", n)
	}
	if _, err := s.ExchangeCI(claims("octo-org/app"), "", 0); err != nil {
		t.Fatalf("a new GitHub token: %v", err)
	}
	// a token without the digest Verify sets cannot be told from its copies
	unverified := claims("octo-org/app")
	unverified.Assertion = ""
	if _, err := s.ExchangeCI(unverified, "", 0); !errors.Is(err, ErrOIDC) {
		t.Fatalf("no assertion digest: %v", err)
	}
	now = c.ValidUntil.Add(time.Second)
	fresh := claims("octo-org/app")
	fresh.ValidUntil = now.Add(6 * time.Minute)
	if _, err := s.ExchangeCI(fresh, "", 0); err != nil {
		t.Fatal(err)
	}
	_ = s.read(func(d *Data) error {
		if len(d.CIUsed) != 1 || d.CIUsed[0].Assertion == c.Assertion {
			t.Fatalf("records of tokens Verify no longer accepts were kept: %+v", d.CIUsed)
		}
		return nil
	})
}

// A workflow that mints in a loop meets a bound per rule and per organization; another organization is not held up,
// and the window frees up after an hour.
func TestExchangeCIIssuanceIsBounded(t *testing.T) {
	perRule, perOrg := maxCIPerRule, maxCIPerOrg
	maxCIPerRule, maxCIPerOrg = 3, 5
	t.Cleanup(func() { maxCIPerRule, maxCIPerOrg = perRule, perOrg })
	s := newStore(t)
	u, o := setup(t, s)
	o2, err := s.CreateOrg("Second", u.ID)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	now := start
	s.Now = func() time.Time { return now }
	trust(t, s, o.ID, "octo-org/app", "", "", "", Developer, 0)
	trust(t, s, o.ID, "octo-org/lib", "", "", "", Developer, 0)
	trust(t, s, o2.ID, "octo-org/tool", "", "", "", Developer, 0)
	mint := func(repo string) error {
		c := claims(repo)
		c.ValidUntil = now.Add(6 * time.Minute)
		_, err := s.ExchangeCI(c, "", 0)
		return err
	}
	for i := range 3 {
		now = start.Add(time.Duration(i) * time.Minute)
		if err := mint("octo-org/app"); err != nil {
			t.Fatal(err)
		}
	}
	var busy *CIBusyError
	if err := mint("octo-org/app"); !errors.As(err, &busy) || busy.Wait != 58*time.Minute || !strings.Contains(err.Error(), "rule") {
		t.Fatalf("a fourth token of the rule within the hour: %v, want a wait of 58m (the first leaves the window)", err)
	}
	for range 2 {
		if err := mint("octo-org/lib"); err != nil {
			t.Fatalf("the organization's other rule: %v", err)
		}
	}
	if err := mint("octo-org/lib"); !errors.As(err, &busy) || !strings.Contains(err.Error(), "organization") {
		t.Fatalf("a sixth token of the organization within the hour: %v", err)
	}
	if err := mint("octo-org/tool"); err != nil {
		t.Fatalf("another organization was held up: %v", err)
	}
	if n := len(s.Tokens(o.ID, Agent, "")); n != 5 {
		t.Fatalf("%d tokens of the organization, want 5", n)
	}
	now = start.Add(time.Hour)
	if err := mint("octo-org/app"); err != nil {
		t.Fatalf("an hour after the first token: %v", err)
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
		if _, err := s.ExchangeCI(claims("octo-org/app"), "", 0); err != nil {
			t.Fatal(err)
		}
	}
	manual, _, _ := s.CreateToken(Agent, o.ID, "", "manual", Developer, time.Hour)
	now = now.Add(26 * time.Hour)
	fresh := claims("octo-org/app")
	fresh.ValidUntil = now.Add(6 * time.Minute)
	if _, err := s.ExchangeCI(fresh, "", 0); err != nil {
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
