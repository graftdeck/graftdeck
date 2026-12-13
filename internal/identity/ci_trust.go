package identity

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

// TrustRule lets GitHub Actions runs of one repository sign in to an organization without a stored token: a verified
// GitHub OIDC token whose claims match the rule is exchanged for a short-lived agent token with the rule's role.
// Repository is required; Ref, Environment and Workflow narrow it further when set (Ref and Workflow may end in * to
// match a prefix, as in refs/heads/release/*).
type TrustRule struct {
	ID          string     `json:"id"`
	Org         string     `json:"org"`
	Repository  string     `json:"repository"`            // owner/name
	Ref         string     `json:"ref,omitempty"`         // refs/heads/main, refs/tags/v*, refs/pull/*
	Environment string     `json:"environment,omitempty"` // the job's deployment environment
	Workflow    string     `json:"workflow,omitempty"`    // job_workflow_ref: owner/repo/.github/workflows/ci.yml@refs/heads/main
	Role        Role       `json:"role"`
	MaxTTL      int        `json:"max_ttl_seconds"`
	By          string     `json:"by"`
	Created     time.Time  `json:"created"`
	LastUsed    *time.Time `json:"last_used,omitempty"`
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
)

var (
	// GitHub owner and repository names (letters, digits, -, _ and .).
	repoName = regexp.MustCompile(`^[A-Za-z0-9-]{1,39}/[A-Za-z0-9._-]{1,100}$`)
	// ErrNoTrust: no rule accepts the presented token.
	ErrNoTrust = errors.New("no trust rule of this Graftdeck accepts this workflow")
	// ErrTrustAmbiguous: rules of several organizations accept it and the request named none.
	ErrTrustAmbiguous = errors.New("trust rules of several organizations accept this workflow: name the organization (org)")
)

// NewTrustRule checks a rule an admin asks for and fills its defaults.
func NewTrustRule(org, repository, ref, environment, workflow string, role Role, maxTTL time.Duration) (TrustRule, error) {
	r := TrustRule{Org: org, Repository: strings.TrimSpace(repository), Ref: strings.TrimSpace(ref),
		Environment: strings.TrimSpace(environment), Workflow: strings.TrimSpace(workflow), Role: role}
	if !repoName.MatchString(r.Repository) {
		return r, errors.New("repository is owner/name, as on GitHub")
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
// case sensitive).
func (r TrustRule) matches(c CIClaims) bool {
	owner, _, _ := strings.Cut(r.Repository, "/")
	if !strings.EqualFold(c.Repository, r.Repository) || !strings.EqualFold(c.RepositoryOwner, owner) {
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

// AddTrustRule stores a rule made by NewTrustRule; by is who made it (audit subject).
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
		for _, x := range d.Trusts {
			if x.Org != r.Org {
				continue
			}
			n++
			if strings.EqualFold(x.Repository, r.Repository) && x.Ref == r.Ref && strings.EqualFold(x.Environment, r.Environment) && x.Workflow == r.Workflow {
				return fmt.Errorf("a rule for the same repository, ref, environment and workflow %w (%s)", ErrExists, x.ID)
			}
		}
		if n >= MaxTrustRules {
			return fmt.Errorf("an organization has at most %d trust rules", MaxTrustRules)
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
// (0: the maximum). The raw token is shown once. Expired CI tokens are dropped in the same write, so a busy CI does
// not grow identity.json without end.
func (s *Store) ExchangeCI(c CIClaims, org string, ttl time.Duration) (string, Token, TrustRule, error) {
	var t Token
	var rule TrustRule
	if ttl < 0 {
		return "", t, rule, errors.New("ttl must be positive")
	}
	raw := Secret("gdk")
	err := s.write(func(d *Data) error {
		var match []int
		orgs := map[string]bool{}
		for i, r := range d.Trusts {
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
		now := s.Now()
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
		label := "GitHub " + c.Repository
		if c.RunID != "" {
			label += " run " + c.RunID
		}
		e := now.Add(life)
		t = Token{ID: newID("t"), Kind: Agent, Org: r.Org, Label: cleanName(label, trustLabelMax), Role: r.Role, Hash: Hash(raw),
			Created: now, Expires: &e, Trust: r.ID}
		d.Tokens = append(d.Tokens, t)
		r.LastUsed = &now
		rule = *r
		return nil
	})
	if err != nil {
		return "", Token{}, TrustRule{}, err
	}
	return raw, t, rule, nil
}
