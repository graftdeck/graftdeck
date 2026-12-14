package identity

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

// TrustRule lets GitHub Actions runs of one repository sign in to an organization without a stored token: a verified
// GitHub OIDC token whose claims match the rule is exchanged for a short-lived agent token with the rule's role.
// Repository is required; Ref, Environment and Workflow narrow it further when set (Ref and Workflow may end in * to
// match a prefix, as in refs/heads/release/*).
//
// RepositoryID and RepositoryOwnerID pin the rule to GitHub's numeric ids. Names are reused: after a rename, transfer
// or deletion another repository can take owner/name, and its jobs would carry the same repository claim. The ids are
// never given to another repository or owner, so a pinned rule accepts only the repository it was made for. An admin
// can give them when making the rule, which also pins older rules without ids for the same name (AddTrustRule).
// A rule made without ids inherits an existing unambiguous pin. With no pins yet, the first accepted token pins
// every rule of the organization for that name (ExchangeCI, audited as ci_trust.pin).
type TrustRule struct {
	ID                string     `json:"id"`
	Org               string     `json:"org"`
	Repository        string     `json:"repository"`                    // owner/name
	RepositoryID      string     `json:"repository_id,omitempty"`       // GitHub's repository_id claim
	RepositoryOwnerID string     `json:"repository_owner_id,omitempty"` // GitHub's repository_owner_id claim
	Ref               string     `json:"ref,omitempty"`                 // refs/heads/main, refs/tags/v*, refs/pull/*
	Environment       string     `json:"environment,omitempty"`         // the job's deployment environment
	Workflow          string     `json:"workflow,omitempty"`            // job_workflow_ref: owner/repo/.github/workflows/ci.yml@refs/heads/main
	Role              Role       `json:"role"`
	MaxTTL            int        `json:"max_ttl_seconds"`
	By                string     `json:"by"`
	Created           time.Time  `json:"created"`
	LastUsed          *time.Time `json:"last_used,omitempty"`
}

// Limits of trust rules and the tokens they give.
const (
	MaxTrustRules   = 100              // per organization
	MinTrustTTL     = 5 * time.Minute  // shortest max_ttl_seconds a rule may set
	MaxTrustTTL     = 24 * time.Hour   // longest
	DefaultTrustTTL = 3 * time.Hour    // covers the GitHub Action's default deadline (7200 s) and its cleanup
	mintedKeep      = 24 * time.Hour   // expired CI tokens are dropped this long after they expire
	trustLabelMax   = 60               // a token's label (cleanName)
	maxTrustValue   = maxClaimBytes    // longest value a rule compares
	trustMarker     = "*"              // a trailing * matches a prefix
	trustNotFound   = "no trust rule " // error text prefix
	ciWindow        = time.Hour        // ExchangeCI counts the tokens it gave over this long
)

// How many tokens ExchangeCI gives within ciWindow: per rule, one full matrix of a workflow run (GitHub Actions runs
// at most 256 jobs per matrix: workflow syntax, jobs.<job_id>.strategy.matrix), and per organization four of them.
// The action exchanges once per job and each GitHub token is exchanged once, so a CI meets these only with more jobs
// an hour under one rule (five pushes of a 60-job matrix) or a workflow that mints in a loop. They bound how many CI
// tokens identity.json holds (each is kept until a day after it expires). The bound is per organization, not per
// Graftdeck, so one organization's workflows cannot use up another's; only instance admins make organizations.
// Variables so tests can lower them.
var (
	maxCIPerRule = 256
	maxCIPerOrg  = 1024
)

var (
	// GitHub owner and repository names (letters, digits, -, _ and .).
	repoName = regexp.MustCompile(`^[A-Za-z0-9-]{1,39}/[A-Za-z0-9._-]{1,100}$`)
	// GitHub's numeric ids (repository_id, repository_owner_id): positive, at most 20 digits (uint64).
	githubID = regexp.MustCompile(`^[1-9][0-9]{0,19}$`)
	// ErrNoTrust: no rule accepts the presented token.
	ErrNoTrust = errors.New("no trust rule of this Graftdeck accepts this workflow")
	// ErrTrustAmbiguous: rules of several organizations accept it and the request named none.
	ErrTrustAmbiguous = errors.New("trust rules of several organizations accept this workflow: name the organization (org)")
	// ErrCIReplayed: the token was exchanged before. Each GitHub ID token gives one agent token, so a token copied
	// from a job (a log, a proxy) gives nothing once the job used it.
	ErrCIReplayed = fmt.Errorf("%w: this ID token was already exchanged (ask GitHub for a new one)", ErrOIDC)
)

// CIBusyError refuses an exchange beyond maxCIPerRule or maxCIPerOrg; Wait is when the window has room again.
type CIBusyError struct {
	Wait time.Duration
	msg  string
}

func (e *CIBusyError) Error() string { return e.msg }

// CIUse is a GitHub ID token that was exchanged, kept while Verify would still accept it so it is not exchanged again.
type CIUse struct {
	Assertion string    `json:"assertion"` // CIClaims.Assertion
	Until     time.Time `json:"until"`     // CIClaims.ValidUntil
}

// CIGrant is what an exchange gives: the raw agent token (shown once), its record, the rule that gave it and the
// rules the exchange pinned to the repository's ids.
type CIGrant struct {
	Raw    string
	Token  Token
	Rule   TrustRule
	Pinned []string // rule IDs
}

// NewTrustRule checks a rule an admin asks for and fills its defaults. repositoryID and repositoryOwnerID are
// optional, together: without them the rule is pinned by the first token it accepts.
func NewTrustRule(org, repository, repositoryID, repositoryOwnerID, ref, environment, workflow string, role Role, maxTTL time.Duration) (TrustRule, error) {
	r := TrustRule{Org: org, Repository: strings.TrimSpace(repository), RepositoryID: strings.TrimSpace(repositoryID),
		RepositoryOwnerID: strings.TrimSpace(repositoryOwnerID), Ref: strings.TrimSpace(ref),
		Environment: strings.TrimSpace(environment), Workflow: strings.TrimSpace(workflow), Role: role}
	if !repoName.MatchString(r.Repository) {
		return r, errors.New("repository is owner/name, as on GitHub")
	}
	if (r.RepositoryID == "") != (r.RepositoryOwnerID == "") {
		return r, errors.New("repository_id and repository_owner_id go together (gh api repos/OWNER/NAME --jq '.id, .owner.id')")
	}
	if r.RepositoryID != "" && (!githubID.MatchString(r.RepositoryID) || !githubID.MatchString(r.RepositoryOwnerID)) {
		return r, errors.New("repository_id and repository_owner_id are GitHub's numeric ids")
	}
	if r.Role == "" {
		r.Role = Developer
	}
	// At most developer: an admin token could make long-lived agent tokens and invitations, outliving the short CI
	// token and the rule's deletion.
	if r.Role != Viewer && r.Role != Developer {
		return r, fmt.Errorf("role is viewer or developer, not %q (a CI token never manages the organization)", role)
	}
	for name, v := range map[string]string{"ref": r.Ref, "environment": r.Environment, "workflow": r.Workflow} {
		if len(v) > maxTrustValue || strings.ContainsAny(v, "\x00\r\n") {
			return r, fmt.Errorf("%s: at most %d characters on one line", name, maxTrustValue)
		}
		if name == "environment" && strings.Contains(v, trustMarker) {
			return r, errors.New("environment is an exact name")
		}
		if i := strings.Index(v, trustMarker); i >= 0 && i != len(v)-1 {
			return r, fmt.Errorf("%s: * only at the end", name)
		}
	}
	if r.Ref == trustMarker || r.Workflow == trustMarker {
		return r, errors.New("a lone * matches everything: leave the field empty instead")
	}
	if maxTTL == 0 {
		maxTTL = DefaultTrustTTL
	}
	if maxTTL < MinTrustTTL || maxTTL > MaxTrustTTL {
		return r, fmt.Errorf("max_ttl_seconds is %d to %d", int(MinTrustTTL.Seconds()), int(MaxTrustTTL.Seconds()))
	}
	r.MaxTTL = int(maxTTL.Seconds())
	return r, nil
}

// matches says whether a verified token's claims satisfy the rule. Owner and repository names are compared without
// case (GitHub treats them so); refs and workflow paths exactly; environment names without case (GitHub's are not
// case sensitive). A pinned rule also needs the repository's and owner's ids: the name alone may now be another's.
func (r TrustRule) matches(c CIClaims) bool {
	owner, _, _ := strings.Cut(r.Repository, "/")
	if !strings.EqualFold(c.Repository, r.Repository) || !strings.EqualFold(c.RepositoryOwner, owner) {
		return false
	}
	if r.RepositoryID != "" && (c.RepositoryID != r.RepositoryID || c.RepositoryOwnerID != r.RepositoryOwnerID) {
		return false
	}
	if r.Ref != "" && !matchValue(r.Ref, c.Ref) {
		return false
	}
	if r.Environment != "" && !strings.EqualFold(r.Environment, c.Environment) {
		return false
	}
	return r.Workflow == "" || matchValue(r.Workflow, c.JobWorkflowRef)
}

type repositoryPin struct{ repo, owner string }

func (r TrustRule) pin() repositoryPin { return repositoryPin{r.RepositoryID, r.RepositoryOwnerID} }

func matchValue(rule, value string) bool {
	if p, ok := strings.CutSuffix(rule, trustMarker); ok {
		return value != "" && strings.HasPrefix(value, p)
	}
	return rule == value
}

// specificity orders matching rules: the rule that names more is the one meant.
func (r TrustRule) specificity() int {
	n := 0
	for _, v := range []string{r.Ref, r.Environment, r.Workflow} {
		if v != "" {
			n += 2
			if strings.HasSuffix(v, trustMarker) {
				n--
			}
		}
	}
	return n
}

// AddTrustRule stores a rule made by NewTrustRule and binds any name-only siblings to the chosen pin in the same write.
func (s *Store) AddTrustRule(r TrustRule, by string) (TrustRule, error) {
	err := s.write(func(d *Data) error {
		found := false
		for _, o := range d.Orgs {
			found = found || o.ID == r.Org
		}
		if !found {
			return fmt.Errorf("organization %w", ErrNotFound)
		}
		n := 0
		pin := r.pin()
		var unpinned []int
		for i, x := range d.Trusts {
			if x.Org != r.Org {
				continue
			}
			n++
			if !strings.EqualFold(x.Repository, r.Repository) {
				continue
			}
			if x.Ref == r.Ref && strings.EqualFold(x.Environment, r.Environment) && x.Workflow == r.Workflow {
				return fmt.Errorf("a rule for the same repository, ref, environment and workflow %w (%s)", ErrExists, x.ID)
			}
			if x.RepositoryID == "" {
				unpinned = append(unpinned, i)
			} else if r.RepositoryID == "" {
				if pin.repo != "" && pin != x.pin() {
					return fmt.Errorf("the organization's rules for %s are pinned to different repositories: give repository_id and repository_owner_id", r.Repository)
				}
				pin = x.pin()
			}
		}
		if n >= MaxTrustRules {
			return fmt.Errorf("an organization has at most %d trust rules", MaxTrustRules)
		}
		r.RepositoryID, r.RepositoryOwnerID = pin.repo, pin.owner
		if pin.repo != "" {
			for _, i := range unpinned {
				d.Trusts[i].RepositoryID, d.Trusts[i].RepositoryOwnerID = pin.repo, pin.owner
			}
		}
		r.ID, r.By, r.Created, r.LastUsed = newID("ci"), by, s.Now(), nil
		d.Trusts = append(d.Trusts, r)
		return nil
	})
	return r, err
}

// TrustRules lists an organization's rules, newest first.
func (s *Store) TrustRules(org string) []TrustRule {
	out := []TrustRule{}
	_ = s.read(func(d *Data) error {
		for _, r := range d.Trusts {
			if r.Org == org {
				out = append(out, r)
			}
		}
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
	return out
}

// DeleteTrustRule removes a rule of org and revokes the live tokens it gave; it returns how many were revoked.
func (s *Store) DeleteTrustRule(org, id string) (TrustRule, int, error) {
	var gone TrustRule
	revoked := 0
	err := s.write(func(d *Data) error {
		idx := -1
		for i, r := range d.Trusts {
			if r.ID == id && r.Org == org {
				idx = i
			}
		}
		if idx < 0 {
			return fmt.Errorf("%s%s: %w", trustNotFound, id, ErrNotFound)
		}
		gone = d.Trusts[idx]
		d.Trusts = append(d.Trusts[:idx], d.Trusts[idx+1:]...)
		now := s.Now()
		for i := range d.Tokens {
			if t := &d.Tokens[i]; t.Trust == id && t.Revoked == nil {
				t.Revoked = &now
				revoked++
			}
		}
		return nil
	})
	return gone, revoked, err
}

// ExchangeCI gives a verified GitHub token's workflow an agent token: the most specific rule that accepts the claims
// (in org, when set; without org, rules of only one organization may match) with ttl capped at the rule's maximum
// (0: the maximum). The raw token is shown once. Each GitHub token is exchanged once (ErrCIReplayed), and a rule and
// an organization give at most maxCIPerRule and maxCIPerOrg tokens per ciWindow (*CIBusyError). The organization's
// rules for the repository that have no ids yet are pinned to the token's. Expired CI tokens are dropped in the same
// write, so a busy CI does not grow identity.json without end.
func (s *Store) ExchangeCI(c CIClaims, org string, ttl time.Duration) (CIGrant, error) {
	var g CIGrant
	if ttl < 0 {
		return g, errors.New("ttl must be positive")
	}
	// Verify sets these; without them a token could be exchanged twice or pin a rule to nothing
	if c.Assertion == "" || c.ValidUntil.IsZero() || c.RepositoryID == "" || c.RepositoryOwnerID == "" {
		return g, refuse("not a verified token (no assertion digest, validity or repository ids)")
	}
	raw := Secret("gdk")
	err := s.write(func(d *Data) error {
		now := s.Now()
		if !now.Before(c.ValidUntil) {
			return refuse("the ID token expired before it could be exchanged")
		}
		// the record of a token Verify no longer accepts is dropped: the list holds a few minutes of exchanges
		d.CIUsed = slices.DeleteFunc(d.CIUsed, func(u CIUse) bool { return now.After(u.Until) })
		for _, u := range d.CIUsed {
			if u.Assertion == c.Assertion {
				return ErrCIReplayed
			}
		}
		// Older stores can have both pinned and name-only rules. A name-only rule may inherit a single existing
		// pin, but an assertion cannot choose between conflicting pins.
		pins := map[string]repositoryPin{}
		for _, r := range d.Trusts {
			if r.RepositoryID != "" && strings.EqualFold(r.Repository, c.Repository) {
				if prior, ok := pins[r.Org]; ok && prior != r.pin() {
					pins[r.Org] = repositoryPin{} // conflicting pins
				} else {
					pins[r.Org] = r.pin()
				}
			}
		}
		asserted := repositoryPin{c.RepositoryID, c.RepositoryOwnerID}
		var match []int
		orgs := map[string]bool{}
		for i, r := range d.Trusts {
			if pin, ok := pins[r.Org]; r.RepositoryID == "" && ok && pin != asserted {
				continue
			}
			if (org == "" || r.Org == org) && r.matches(c) {
				match = append(match, i)
				orgs[r.Org] = true
			}
		}
		if len(match) == 0 {
			return ErrNoTrust
		}
		if len(orgs) > 1 {
			return ErrTrustAmbiguous
		}
		// most specific first; then the lower role (least privilege), then the older rule
		sort.SliceStable(match, func(a, b int) bool {
			x, y := d.Trusts[match[a]], d.Trusts[match[b]]
			if x.specificity() != y.specificity() {
				return x.specificity() > y.specificity()
			}
			if x.Role != y.Role {
				return !x.Role.AtLeast(y.Role)
			}
			return x.Created.Before(y.Created)
		})
		r := &d.Trusts[match[0]]
		found := false
		for _, o := range d.Orgs {
			found = found || o.ID == r.Org
		}
		if !found {
			return ErrNoTrust
		}
		life := time.Duration(r.MaxTTL) * time.Second
		if ttl > 0 && ttl < life {
			life = ttl
		}
		kept := d.Tokens[:0]
		for _, x := range d.Tokens {
			if x.Trust != "" && x.Expires != nil && now.Sub(*x.Expires) > mintedKeep {
				continue
			}
			kept = append(kept, x)
		}
		d.Tokens = kept
		if err := ciRoom(d.Tokens, *r, now); err != nil {
			return err
		}
		// Pin every rule of the organization for this name, not only r: a rule no run has used yet (another ref or
		// environment) must not be pinned later by a repository that took the name in between.
		if pin, exists := pins[r.Org]; !exists || pin == asserted {
			for i := range d.Trusts {
				if x := &d.Trusts[i]; x.Org == r.Org && x.RepositoryID == "" && strings.EqualFold(x.Repository, r.Repository) {
					x.RepositoryID, x.RepositoryOwnerID = c.RepositoryID, c.RepositoryOwnerID
					g.Pinned = append(g.Pinned, x.ID)
				}
			}
		}
		label := "GitHub " + c.Repository
		if c.RunID != "" {
			label += " run " + c.RunID
		}
		e := now.Add(life)
		g.Token = Token{ID: newID("t"), Kind: Agent, Org: r.Org, Label: cleanName(label, trustLabelMax), Role: r.Role, Hash: Hash(raw),
			Created: now, Expires: &e, Trust: r.ID}
		d.Tokens = append(d.Tokens, g.Token)
		d.CIUsed = append(d.CIUsed, CIUse{Assertion: c.Assertion, Until: c.ValidUntil})
		r.LastUsed = &now
		g.Rule = *r
		return nil
	})
	if err != nil {
		return CIGrant{}, err
	}
	g.Raw = raw
	return g, nil
}

// ciRoom refuses another token when the rule or its organization gave the most a ciWindow allows (revoked tokens
// count: they were given). d.Tokens holds every CI token of the window: they are dropped only a day after expiring.
func ciRoom(tokens []Token, r TrustRule, now time.Time) error {
	var byRule, byOrg []time.Time
	for _, x := range tokens {
		if x.Trust != "" && x.Org == r.Org && now.Sub(x.Created) < ciWindow {
			byOrg = append(byOrg, x.Created)
			if x.Trust == r.ID {
				byRule = append(byRule, x.Created)
			}
		}
	}
	for _, b := range []struct {
		made []time.Time
		max  int
		what string
	}{{byRule, maxCIPerRule, "the trust rule for this workflow"}, {byOrg, maxCIPerOrg, "the organization"}} {
		if len(b.made) < b.max {
			continue
		}
		slices.SortFunc(b.made, time.Time.Compare)
		wait := b.made[len(b.made)-b.max].Add(ciWindow).Sub(now)
		return &CIBusyError{Wait: wait, msg: fmt.Sprintf("%s gave %d CI tokens in the last %s: the next one in %s",
			b.what, len(b.made), ciWindow, wait.Round(time.Second))}
	}
	return nil
}
