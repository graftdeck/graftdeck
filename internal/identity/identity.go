// Package identity keeps who may use a Graftdeck installation: users, organizations and their members with a role,
// invitations, signed-in browser sessions, personal and agent tokens, and password reset links.
//
// Everything is one JSON document (<home>/identity.json, mode 0600) written atomically under a file lock, so the
// serving process and a command run on the same machine (`graftdeck users …`) never overwrite each other. Secrets are
// never stored: passwords as PBKDF2-HMAC-SHA256 hashes, every token and link as its SHA-256.
package identity

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/logx"
)

// Role is a member's role in an organization. Higher roles include everything lower ones may do.
type Role string

const (
	Viewer    Role = "viewer"    // watches the organization's sessions, timelines and logs
	Developer Role = "developer" // opens sessions, runs apps, drives its own sessions, makes personal tokens
	Admin     Role = "admin"     // also every session of the organization, members, invitations, agent tokens
	Owner     Role = "owner"     // also renames or deletes the organization and manages owners
)

var Roles = []Role{Viewer, Developer, Admin, Owner}

func (r Role) rank() int {
	for i, x := range Roles {
		if x == r {
			return i
		}
	}
	return -1
}

// Valid is true for a known role.
func (r Role) Valid() bool { return r.rank() >= 0 }

// AtLeast is true when r includes o.
func (r Role) AtLeast(o Role) bool { return r.Valid() && r.rank() >= o.rank() }

type User struct {
	ID            string     `json:"id"`
	Email         string     `json:"email"`
	Name          string     `json:"name"`
	Password      string     `json:"password"` // PBKDF2 hash (see password.go)
	InstanceAdmin bool       `json:"instance_admin,omitempty"`
	Disabled      bool       `json:"disabled,omitempty"`
	Created       time.Time  `json:"created"`
	LastLogin     *time.Time `json:"last_login,omitempty"`
}

// Limits an instance admin sets on an organization (0 = no limit).
type Limits struct {
	LiveSessions int `json:"live_sessions,omitempty"` // sessions holding a device at once
}

type Org struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Created time.Time `json:"created"`
	Limits  Limits    `json:"limits"`
}

type Member struct {
	Org   string    `json:"org"`
	User  string    `json:"user"`
	Role  Role      `json:"role"`
	Added time.Time `json:"added"`
}

// Invite is a link that adds whoever opens it (with an account, or creating one) to an organization with a role.
type Invite struct {
	ID      string     `json:"id"`
	Org     string     `json:"org"`
	Role    Role       `json:"role"`
	Email   string     `json:"email,omitempty"` // only this address may accept, when set
	Note    string     `json:"note,omitempty"`
	Hash    string     `json:"hash"`
	By      string     `json:"by"`
	Created time.Time  `json:"created"`
	Expires time.Time  `json:"expires"`
	Used    *time.Time `json:"used,omitempty"`
	UsedBy  string     `json:"used_by,omitempty"`
	Revoked *time.Time `json:"revoked,omitempty"`
}

// WebSession is a signed-in browser. Its cookie holds the raw value; Hash is its SHA-256.
type WebSession struct {
	Hash     string    `json:"hash"`
	User     string    `json:"user"`
	Org      string    `json:"org"` // the organization the browser is working in
	Created  time.Time `json:"created"`
	Expires  time.Time `json:"expires"`
	LastSeen time.Time `json:"last_seen"`
	IP       string    `json:"ip,omitempty"`
	Agent    string    `json:"agent,omitempty"` // the browser's User-Agent, for the sessions list
}

// TokenKind: a personal token acts as its user (with the user's role, at most Role when set); an agent token is an
// organization's service account with its own role.
type TokenKind string

const (
	Personal TokenKind = "personal"
	Agent    TokenKind = "agent"
)

type Token struct {
	ID       string     `json:"id"`
	Kind     TokenKind  `json:"kind"`
	Org      string     `json:"org"`
	User     string     `json:"user,omitempty"` // personal: the user; agent: who made it
	Label    string     `json:"label"`
	Role     Role       `json:"role"`
	Hash     string     `json:"hash"`
	Created  time.Time  `json:"created"`
	Expires  *time.Time `json:"expires,omitempty"`
	LastUsed *time.Time `json:"last_used,omitempty"`
	Revoked  *time.Time `json:"revoked,omitempty"`
	Client   string     `json:"client,omitempty"` // OAuth client that obtained it, if any
	// OAuth tokens: valid only for Audience (the MCP endpoint), refreshed with a rotating refresh token.
	Audience       string     `json:"audience,omitempty"`
	Grant          string     `json:"grant,omitempty"`
	RefreshHash    string     `json:"refresh_hash,omitempty"`
	RefreshExpires *time.Time `json:"refresh_expires,omitempty"`
	Trust          string     `json:"trust,omitempty"` // the CI trust rule that gave this agent token (ci_trust.go)
}

// Reset is a one-time link that sets a user's password (made by an instance admin or `graftdeck users reset`).
type Reset struct {
	Hash    string     `json:"hash"`
	User    string     `json:"user"`
	Created time.Time  `json:"created"`
	Expires time.Time  `json:"expires"`
	Used    *time.Time `json:"used,omitempty"`
}

// Data is the whole document. Version changes only when a migration is needed.
type Data struct {
	LegacyOrg string       `json:"legacy_org,omitempty"`
	Version   int          `json:"version"`
	Users     []User       `json:"users"`
	Orgs      []Org        `json:"orgs"`
	Members   []Member     `json:"members"`
	Invites   []Invite     `json:"invites"`
	Sessions  []WebSession `json:"sessions"`
	Tokens    []Token      `json:"tokens"`
	Resets    []Reset      `json:"resets"`
	Clients   []Client     `json:"oauth_clients,omitempty"`
	Trusts    []TrustRule  `json:"ci_trusts,omitempty"` // GitHub Actions OIDC trust rules (ci_trust.go)
	CIUsed    []CIUse      `json:"ci_used,omitempty"`   // GitHub ID tokens exchanged, until they expire (ci_trust.go)
}

const dataVersion = 2

var (
	ErrNotFound     = errors.New("not found")
	ErrExists       = errors.New("already exists")
	ErrBusy         = errors.New("too many password checks, try again shortly")
	ErrBadLogin     = errors.New("wrong e-mail or password")
	ErrExpired      = errors.New("expired")
	ErrLastOwner    = errors.New("an organization needs at least one owner")
	ErrSetupDone    = errors.New("setup is already done")
	ErrNoOrgYet     = errors.New("Graftdeck has no organization yet: open the panel and create the first account with the setup code")
	ErrUserDisabled = errors.New("this account is disabled")
)

// Store is the identity document. Every read reloads the file when another process changed it; every change is a
// read-modify-write under the file lock.
type Store struct {
	Path string
	Now  func() time.Time // for tests

	legacyTTL time.Duration
	checks    chan struct{}
	mu        sync.Mutex
	d         Data
	mtime     time.Time
	size      int64
}

func Open(path string) (*Store, error) {
	return OpenWithLimits(path, config.Dur(config.DefaultLegacyTTL), config.DefaultPasswordChecks)
}

func OpenWithLimits(path string, legacyTTL time.Duration, checks int) (*Store, error) {
	if legacyTTL <= 0 || checks <= 0 {
		return nil, errors.New("invalid identity limits")
	}
	s := &Store{Path: path, Now: time.Now, legacyTTL: legacyTTL, checks: make(chan struct{}, checks)}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	if err := s.reload(); err != nil {
		return nil, err
	}
	if s.d.Version < dataVersion || needsExpiry(&s.d) {
		count := 0
		end := s.Now().Add(s.legacyTTL).UTC()
		if err := s.write(func(d *Data) error {
			if d.Version < dataVersion && len(d.Orgs) > 0 {
				first := d.Orgs[0]
				for _, o := range d.Orgs[1:] {
					if o.Created.Before(first.Created) {
						first = o
					}
				}
				d.LegacyOrg = first.ID
			}
			for i := range d.Tokens {
				if expireLegacy(&d.Tokens[i], end) {
					count++
				}
			}
			return nil
		}); err != nil {
			return nil, err
		}
		warnExpiry(count, end)
	}
	return s, nil
}

func warnExpiry(count int, end time.Time) {
	if count > 0 {
		logx.For("identity").Warn("legacy agent tokens now expire, rotate them before this date", "event", "tokens.expiry", "count", count, "expires", end.UTC().Format(time.RFC3339))
	}
}

func needsExpiry(d *Data) bool {
	for _, t := range d.Tokens {
		if t.Kind == Agent && t.Expires == nil {
			return true
		}
	}
	return false
}

func expireLegacy(t *Token, end time.Time) bool {
	if t.Kind == Agent && t.Expires == nil {
		t.Expires = &end
		return true
	}
	return false
}

func (s *Store) reload() error {
	fi, err := os.Stat(s.Path)
	if errors.Is(err, os.ErrNotExist) {
		s.d, s.mtime, s.size = Data{Version: dataVersion}, time.Time{}, 0
		return nil
	}
	if err != nil {
		return err
	}
	if fi.ModTime().Equal(s.mtime) && fi.Size() == s.size {
		return nil
	}
	b, err := os.ReadFile(s.Path)
	if err != nil {
		return err
	}
	var d Data
	if err := json.Unmarshal(b, &d); err != nil {
		return fmt.Errorf("%s: %w", s.Path, err)
	}
	if d.Version > dataVersion {
		return fmt.Errorf("%s was written by a newer Graftdeck (version %d)", s.Path, d.Version)
	}
	s.d, s.mtime, s.size = d, fi.ModTime(), fi.Size()
	return nil
}

func (s *Store) save() error {
	s.d.Version = dataVersion
	b, err := json.MarshalIndent(s.d, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.Path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.Path); err != nil {
		return err
	}
	if fi, err := os.Stat(s.Path); err == nil {
		s.mtime, s.size = fi.ModTime(), fi.Size()
	}
	return nil
}

// read runs fn on a fresh copy of the document.
func (s *Store) read(fn func(d *Data) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reload(); err != nil {
		return err
	}
	return fn(&s.d)
}

// write runs fn under the file lock on the newest document and saves it when fn succeeds.
func (s *Store) write(fn func(d *Data) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, err := lockFile(s.Path + ".lock")
	if err != nil {
		return err
	}
	defer unlock()
	s.mtime = time.Time{} // always read what is on disk now
	if err := s.reload(); err != nil {
		return err
	}
	if err := fn(&s.d); err != nil {
		// fn may have changed the document in place before failing: forget it, the next access reads the file
		s.mtime, s.size = time.Time{}, -1
		return err
	}
	if err := s.save(); err != nil {
		s.mtime, s.size = time.Time{}, -1
		return err
	}
	return nil
}

// ---------- ids and secrets ----------

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand never fails on supported systems
	}
	return hex.EncodeToString(b)
}

func newID(prefix string) string { return prefix + "_" + randHex(6) }

// Secret makes a raw secret with a prefix that says what it is (gdk_ token, gds_ session, gdi_ invite, gdr_ reset).
func Secret(prefix string) string { return prefix + "_" + randHex(24) }

// Hash is how every secret is stored and looked up.
func Hash(raw string) string {
	h := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(h[:])
}

var emailRe = regexp.MustCompile(`^[^@\s]+@[^@\s]+$`)

// NormEmail lower-cases and checks an e-mail address.
func NormEmail(e string) (string, error) {
	e = strings.ToLower(strings.TrimSpace(e))
	if a, err := mail.ParseAddress(e); err != nil || a.Address != e || !emailRe.MatchString(e) {
		return "", fmt.Errorf("%q is not an e-mail address", e)
	}
	return e, nil
}

func cleanName(n string, max int) string {
	n = strings.Join(strings.Fields(n), " ")
	if len([]rune(n)) > max {
		n = string([]rune(n)[:max])
	}
	return n
}

// ---------- setup ----------

// NeedsSetup is true until the first user exists.
func (s *Store) NeedsSetup() bool {
	need := false
	_ = s.read(func(d *Data) error { need = len(d.Users) == 0; return nil })
	return need
}

// Setup makes the first user (an instance admin) and their organization. It fails once any user exists.
func (s *Store) Setup(email, name, password, orgName string) (User, Org, error) {
	var u User
	var o Org
	email, err := NormEmail(email)
	if err != nil {
		return u, o, err
	}
	if err := CheckPassword(password, email); err != nil {
		return u, o, err
	}
	hash, err := HashPassword(password)
	if err != nil {
		return u, o, err
	}
	orgName = cleanName(orgName, 60)
	if orgName == "" {
		orgName = "My team"
	}
	err = s.write(func(d *Data) error {
		if len(d.Users) > 0 {
			return ErrSetupDone
		}
		now := s.Now()
		u = User{ID: newID("u"), Email: email, Name: cleanName(name, 80), Password: hash, InstanceAdmin: true, Created: now}
		o = Org{ID: newID("o"), Name: orgName, Created: now}
		d.Users = append(d.Users, u)
		d.LegacyOrg = o.ID
		d.Orgs = append(d.Orgs, o)
		d.Members = append(d.Members, Member{Org: o.ID, User: u.ID, Role: Owner, Added: now})
		return nil
	})
	return u, o, err
}

// ---------- users ----------

// dummyHash keeps a login for an unknown address as slow as one for a known address.
var dummyHash, _ = HashPassword("graftdeck-no-such-user")

// Authenticate checks an e-mail and password.
func (s *Store) Authenticate(email, password string) (User, error) {
	return s.AuthenticateAfter(email, password, nil)
}

// AuthenticateAfter reserves capacity before charging a rate-limited attempt.
// The callback runs before any password work, outside the identity lock.
func (s *Store) AuthenticateAfter(email, password string, admit func() error) (User, error) {
	select {
	case s.checks <- struct{}{}:
		defer func() { <-s.checks }()
	default:
		return User{}, ErrBusy
	}
	if admit != nil {
		if err := admit(); err != nil {
			return User{}, err
		}
	}
	email = strings.ToLower(strings.TrimSpace(email))
	var u User
	found := false
	_ = s.read(func(d *Data) error {
		for _, x := range d.Users {
			if x.Email == email {
				u, found = x, true
			}
		}
		return nil
	})
	if !found {
		VerifyPassword(dummyHash, password)
		return User{}, ErrBadLogin
	}
	if !VerifyPassword(u.Password, password) {
		return User{}, ErrBadLogin
	}
	if u.Disabled {
		return User{}, ErrUserDisabled
	}
	return u, nil
}

func (s *Store) Users() []User {
	var out []User
	_ = s.read(func(d *Data) error { out = append(out, d.Users...); return nil })
	sort.Slice(out, func(i, j int) bool { return out[i].Created.Before(out[j].Created) })
	return out
}

func (s *Store) User(id string) (User, error) {
	var u User
	err := s.read(func(d *Data) error {
		for _, x := range d.Users {
			if x.ID == id {
				u = x
				return nil
			}
		}
		return ErrNotFound
	})
	return u, err
}

func (s *Store) UserByEmail(email string) (User, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	var u User
	err := s.read(func(d *Data) error {
		for _, x := range d.Users {
			if x.Email == email {
				u = x
				return nil
			}
		}
		return ErrNotFound
	})
	return u, err
}

// CreateUser adds an account (used when an invitation is accepted, or by an instance admin).
func (s *Store) CreateUser(email, name, password string) (User, error) {
	var u User
	email, err := NormEmail(email)
	if err != nil {
		return u, err
	}
	if err := CheckPassword(password, email); err != nil {
		return u, err
	}
	hash, err := HashPassword(password)
	if err != nil {
		return u, err
	}
	err = s.write(func(d *Data) error {
		for _, x := range d.Users {
			if x.Email == email {
				return fmt.Errorf("an account with %s %w", email, ErrExists)
			}
		}
		u = User{ID: newID("u"), Email: email, Name: cleanName(name, 80), Password: hash, Created: s.Now()}
		d.Users = append(d.Users, u)
		return nil
	})
	return u, err
}

// UpdateUser changes what a user may change about themselves (name).
func (s *Store) UpdateUser(id, name string) error {
	return s.write(func(d *Data) error {
		for i := range d.Users {
			if d.Users[i].ID == id {
				d.Users[i].Name = cleanName(name, 80)
				return nil
			}
		}
		return ErrNotFound
	})
}

// SetPassword sets a new password and signs the user out everywhere else (keep = the session to keep, or "").
func (s *Store) SetPassword(id, password, keep string) error {
	u, err := s.User(id)
	if err != nil {
		return err
	}
	if err := CheckPassword(password, u.Email); err != nil {
		return err
	}
	hash, err := HashPassword(password)
	if err != nil {
		return err
	}
	return s.write(func(d *Data) error {
		for i := range d.Users {
			if d.Users[i].ID == id {
				d.Users[i].Password = hash
			}
		}
		d.Sessions = filterSessions(d.Sessions, func(w WebSession) bool { return w.User != id || w.Hash == keep })
		return nil
	})
}

// SetAdmin makes a user an instance admin or not; the last instance admin cannot be removed.
func (s *Store) SetAdmin(id string, admin bool) error {
	return s.write(func(d *Data) error {
		n, found := 0, false
		for _, u := range d.Users {
			if u.InstanceAdmin && !u.Disabled {
				n++
			}
		}
		for i := range d.Users {
			if d.Users[i].ID == id {
				found = true
				if !admin && d.Users[i].InstanceAdmin && n <= 1 {
					return errors.New("the installation needs at least one admin")
				}
				d.Users[i].InstanceAdmin = admin
			}
		}
		if !found {
			return ErrNotFound
		}
		return nil
	})
}

// SetDisabled turns an account off (signs it out, its tokens stop working) or on again.
func (s *Store) SetDisabled(id string, off bool) error {
	return s.write(func(d *Data) error {
		found := false
		admins := 0
		for _, u := range d.Users {
			if u.InstanceAdmin && !u.Disabled {
				admins++
			}
		}
		for i := range d.Users {
			if d.Users[i].ID == id {
				found = true
				if off && d.Users[i].InstanceAdmin && admins <= 1 {
					return errors.New("the installation needs at least one active admin")
				}
				d.Users[i].Disabled = off
			}
		}
		if !found {
			return ErrNotFound
		}
		if off {
			d.Sessions = filterSessions(d.Sessions, func(w WebSession) bool { return w.User != id })
		}
		return nil
	})
}

// DeleteUser removes an account, its memberships, sessions and personal tokens. Organizations it alone owns keep
// running only if another owner exists; otherwise the deletion is refused.
func (s *Store) DeleteUser(id string) error {
	return s.write(func(d *Data) error {
		idx := -1
		for i, u := range d.Users {
			if u.ID == id {
				idx = i
			}
		}
		if idx < 0 {
			return ErrNotFound
		}
		if d.Users[idx].InstanceAdmin {
			admins := 0
			for _, u := range d.Users {
				if u.InstanceAdmin {
					admins++
				}
			}
			if admins <= 1 {
				return errors.New("the installation needs at least one admin")
			}
		}
		for _, m := range d.Members {
			if m.User == id && m.Role == Owner && owners(d, m.Org) <= 1 {
				return fmt.Errorf("%w: give another member the owner role in %s first", ErrLastOwner, orgName(d, m.Org))
			}
		}
		d.revokeInvites("", id, s.Now())
		d.Users = append(d.Users[:idx], d.Users[idx+1:]...)
		d.Members = filterMembers(d.Members, func(m Member) bool { return m.User != id })
		d.Sessions = filterSessions(d.Sessions, func(w WebSession) bool { return w.User != id })
		now := s.Now()
		for i := range d.Tokens {
			if d.Tokens[i].Kind == Personal && d.Tokens[i].User == id && d.Tokens[i].Revoked == nil {
				d.Tokens[i].Revoked = &now
			}
		}
		return nil
	})
}

// ---------- organizations and members ----------

func orgName(d *Data, id string) string {
	for _, o := range d.Orgs {
		if o.ID == id {
			return o.Name
		}
	}
	return id
}

func owners(d *Data, org string) int {
	n := 0
	for _, m := range d.Members {
		if m.Org == org && m.Role == Owner {
			n++
		}
	}
	return n
}

func filterMembers(ms []Member, keep func(Member) bool) []Member {
	out := ms[:0]
	for _, m := range ms {
		if keep(m) {
			out = append(out, m)
		}
	}
	return out
}

func filterSessions(ws []WebSession, keep func(WebSession) bool) []WebSession {
	out := ws[:0]
	for _, w := range ws {
		if keep(w) {
			out = append(out, w)
		}
	}
	return out
}

func (s *Store) Orgs() []Org {
	var out []Org
	_ = s.read(func(d *Data) error { out = append(out, d.Orgs...); return nil })
	sort.Slice(out, func(i, j int) bool { return out[i].Created.Before(out[j].Created) })
	return out
}

func (s *Store) Org(id string) (Org, error) {
	var o Org
	err := s.read(func(d *Data) error {
		for _, x := range d.Orgs {
			if x.ID == id {
				o = x
				return nil
			}
		}
		return ErrNotFound
	})
	return o, err
}

// LegacyOrg never transfers old sessions to a different organization.
func (s *Store) LegacyOrg() string {
	var id string
	_ = s.read(func(d *Data) error {
		for _, o := range d.Orgs {
			if d.LegacyOrg == o.ID {
				id = o.ID
				break
			}
		}
		return nil
	})
	return id
}

// FirstOrg is the default for a local caller.
func (s *Store) FirstOrg() string {
	os := s.Orgs()
	if len(os) == 0 {
		return ""
	}
	return os[0].ID
}

// OrgRole is an organization with the user's role in it.
type OrgRole struct {
	Org
	Role Role `json:"role"`
}

// OrgsOf lists the organizations a user is a member of.
func (s *Store) OrgsOf(user string) []OrgRole {
	var out []OrgRole
	_ = s.read(func(d *Data) error {
		for _, m := range d.Members {
			if m.User != user {
				continue
			}
			for _, o := range d.Orgs {
				if o.ID == m.Org {
					out = append(out, OrgRole{Org: o, Role: m.Role})
				}
			}
		}
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Created.Before(out[j].Created) })
	return out
}

// RoleIn is the user's role in an organization ("" when not a member).
func (s *Store) RoleIn(org, user string) Role {
	var r Role
	_ = s.read(func(d *Data) error {
		r = d.role(org, user)
		return nil
	})
	return r
}

func (s *Store) CreateOrg(name, owner string) (Org, error) {
	var o Org
	name = cleanName(name, 60)
	if name == "" {
		return o, errors.New("an organization needs a name")
	}
	err := s.write(func(d *Data) error {
		found := false
		for _, u := range d.Users {
			found = found || u.ID == owner
		}
		if !found {
			return fmt.Errorf("user %w", ErrNotFound)
		}
		now := s.Now()
		o = Org{ID: newID("o"), Name: name, Created: now}
		d.Orgs = append(d.Orgs, o)
		d.Members = append(d.Members, Member{Org: o.ID, User: owner, Role: Owner, Added: now})
		return nil
	})
	return o, err
}

func (s *Store) RenameOrg(id, name string) error {
	name = cleanName(name, 60)
	if name == "" {
		return errors.New("an organization needs a name")
	}
	return s.write(func(d *Data) error {
		for i := range d.Orgs {
			if d.Orgs[i].ID == id {
				d.Orgs[i].Name = name
				return nil
			}
		}
		return ErrNotFound
	})
}

func (s *Store) SetLimits(id string, l Limits) error {
	if l.LiveSessions < 0 {
		return errors.New("limits cannot be negative")
	}
	return s.write(func(d *Data) error {
		for i := range d.Orgs {
			if d.Orgs[i].ID == id {
				d.Orgs[i].Limits = l
				return nil
			}
		}
		return ErrNotFound
	})
}

// DeleteOrg removes an organization with its members, invitations and tokens (its sessions stay on disk, closed by
// the caller first). The last organization cannot be deleted.
func (s *Store) DeleteOrg(id string) error {
	return s.write(func(d *Data) error {
		idx := -1
		for i, o := range d.Orgs {
			if o.ID == id {
				idx = i
			}
		}
		if idx < 0 {
			return ErrNotFound
		}
		if len(d.Orgs) == 1 {
			return errors.New("the installation needs at least one organization")
		}
		d.Orgs = append(d.Orgs[:idx], d.Orgs[idx+1:]...)
		d.Members = filterMembers(d.Members, func(m Member) bool { return m.Org != id })
		d.Trusts = slices.DeleteFunc(d.Trusts, func(r TrustRule) bool { return r.Org == id })
		now := s.Now()
		for i := range d.Invites {
			if d.Invites[i].Org == id && d.Invites[i].Revoked == nil {
				d.Invites[i].Revoked = &now
			}
		}
		for i := range d.Tokens {
			if d.Tokens[i].Org == id && d.Tokens[i].Revoked == nil {
				d.Tokens[i].Revoked = &now
			}
		}
		for i := range d.Sessions {
			if d.Sessions[i].Org == id {
				d.Sessions[i].Org = ""
			}
		}
		return nil
	})
}

// MemberInfo is a member with their account's public fields.
type MemberInfo struct {
	User      string     `json:"user"`
	Email     string     `json:"email"`
	Name      string     `json:"name"`
	Role      Role       `json:"role"`
	Added     time.Time  `json:"added"`
	LastLogin *time.Time `json:"last_login,omitempty"`
	Disabled  bool       `json:"disabled,omitempty"`
}

func (s *Store) Members(org string) []MemberInfo {
	var out []MemberInfo
	_ = s.read(func(d *Data) error {
		for _, m := range d.Members {
			if m.Org != org {
				continue
			}
			for _, u := range d.Users {
				if u.ID == m.User {
					out = append(out, MemberInfo{User: u.ID, Email: u.Email, Name: u.Name, Role: m.Role, Added: m.Added, LastLogin: u.LastLogin, Disabled: u.Disabled})
				}
			}
		}
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Added.Before(out[j].Added) })
	return out
}

func (d *Data) user(id string) *User {
	for i := range d.Users {
		if d.Users[i].ID == id {
			return &d.Users[i]
		}
	}
	return nil
}

func (d *Data) role(org, user string) Role {
	for _, m := range d.Members {
		if m.Org == org && m.User == user {
			return m.Role
		}
	}
	return ""
}

func (d *Data) canInvite(org, by string, role Role, now time.Time) bool {
	if !role.Valid() {
		return false
	}
	// Local setup-key requests have the stable subject "local". No empty or
	// unknown subject is a substitute for an issuer.
	if by == "local" {
		return true
	}
	if id, ok := strings.CutPrefix(by, "token:"); ok && id != "" {
		for _, t := range d.Tokens {
			if t.ID == id && t.Org == org && t.Kind == Agent && t.Revoked == nil && (t.Expires == nil || now.Before(*t.Expires)) {
				return t.Role.AtLeast(Admin) && t.Role.AtLeast(role)
			}
		}
		return false
	}
	u := d.user(by)
	issuer := d.role(org, by)
	return u != nil && !u.Disabled && (u.InstanceAdmin || issuer.AtLeast(Admin) && issuer.AtLeast(role))
}

func (d *Data) revokeInvites(org, user string, now time.Time) {
	for i := range d.Invites {
		inv := &d.Invites[i]
		if (org == "" || inv.Org == org) && inv.By == user && inv.Used == nil && inv.Revoked == nil {
			inv.Revoked = &now
		}
	}
}

// Recheck the caller's authority while the membership is locked.
func (d *Data) authority(p Principal, now time.Time) Role {
	role := p.Role
	if p.Token != nil {
		valid := false
		for _, t := range d.Tokens {
			if t.ID == p.Token.ID && t.Revoked == nil && (t.Expires == nil || now.Before(*t.Expires)) {
				valid = true
				break
			}
		}
		if !valid {
			return ""
		}
	}
	if p.User != nil {
		u := d.user(p.User.ID)
		if u == nil || u.Disabled {
			return ""
		}
		if !u.InstanceAdmin {
			current := d.role(p.Org, u.ID)
			if !current.AtLeast(role) {
				role = current
			}
		}
	}
	return role
}

// ChangeMember changes an existing member. An empty role removes them.
func (s *Store) ChangeMember(p Principal, user string, role Role) (Role, error) {
	var old Role
	err := s.write(func(d *Data) error {
		old = d.role(p.Org, user)
		if old == "" {
			return ErrNotFound
		}
		actor := d.authority(p, s.Now())
		if !actor.AtLeast(Admin) || !actor.AtLeast(old) || role != "" && (!role.Valid() || !actor.AtLeast(role)) {
			return ErrForbidden
		}
		return d.changeMember(p.Org, user, role, s.Now())
	})
	return old, err
}

func (s *Store) AddMember(org, user string, role Role) error {
	if !role.Valid() {
		return fmt.Errorf("unknown role %q", role)
	}
	return s.write(func(d *Data) error {
		found := false
		for _, o := range d.Orgs {
			found = found || o.ID == org
		}
		if d.user(user) == nil || !found {
			return ErrNotFound
		}
		if d.role(org, user) != "" {
			return d.changeMember(org, user, role, s.Now())
		}
		d.Members = append(d.Members, Member{Org: org, User: user, Role: role, Added: s.Now()})
		return nil
	})
}

func (s *Store) RemoveMember(org, user string) error {
	return s.write(func(d *Data) error { return d.changeMember(org, user, "", s.Now()) })
}

func (d *Data) changeMember(org, user string, role Role, now time.Time) error {
	for i, m := range d.Members {
		if m.Org != org || m.User != user {
			continue
		}
		if m.Role == Owner && role != Owner && owners(d, org) <= 1 {
			return ErrLastOwner
		}
		if !role.AtLeast(Admin) {
			d.revokeInvites(org, user, now)
		}
		if role != "" {
			d.Members[i].Role = role
			return nil
		}
		d.Members = append(d.Members[:i], d.Members[i+1:]...)
		for j, w := range d.Sessions {
			if w.User == user && w.Org == org {
				d.Sessions[j].Org = ""
			}
		}
		for j, t := range d.Tokens {
			if t.Kind == Personal && t.User == user && t.Org == org && t.Revoked == nil {
				d.Tokens[j].Revoked = &now
			}
		}
		return nil
	}
	return ErrNotFound
}

// ---------- invitations ----------

// CreateInvite makes an invitation link secret (shown once). ttl is capped to 30 days.
func (s *Store) CreateInvite(org string, role Role, email, note, by string, ttl time.Duration) (string, Invite, error) {
	var inv Invite
	if !role.Valid() {
		return "", inv, fmt.Errorf("unknown role %q", role)
	}
	if email != "" {
		e, err := NormEmail(email)
		if err != nil {
			return "", inv, err
		}
		email = e
	}
	if ttl <= 0 || ttl > 30*24*time.Hour {
		ttl = 7 * 24 * time.Hour
	}
	raw := Secret("gdi")
	err := s.write(func(d *Data) error {
		found := false
		for _, o := range d.Orgs {
			found = found || o.ID == org
		}
		if !found {
			return ErrNotFound
		}
		if !d.canInvite(org, by, role, s.Now()) {
			return ErrForbidden
		}
		now := s.Now()
		inv = Invite{ID: newID("i"), Org: org, Role: role, Email: email, Note: cleanName(note, 120), Hash: Hash(raw), By: by, Created: now, Expires: now.Add(ttl)}
		d.Invites = append(d.Invites, inv)
		return nil
	})
	if err != nil {
		return "", inv, err
	}
	return raw, inv, nil
}

// Invites lists an organization's invitations that are still open.
func (s *Store) Invites(org string) []Invite {
	var out []Invite
	now := s.Now()
	_ = s.read(func(d *Data) error {
		for _, i := range d.Invites {
			if i.Org == org && i.Used == nil && i.Revoked == nil && now.Before(i.Expires) {
				out = append(out, i)
			}
		}
		return nil
	})
	return out
}

func (s *Store) RevokeInvite(org, id string) error {
	return s.write(func(d *Data) error {
		for i := range d.Invites {
			if d.Invites[i].ID == id && d.Invites[i].Org == org {
				now := s.Now()
				d.Invites[i].Revoked = &now
				return nil
			}
		}
		return ErrNotFound
	})
}

// InviteInfo is what the invitation page shows before anyone signs in.
type InviteInfo struct {
	Org     string    `json:"org"`
	OrgName string    `json:"org_name"`
	Role    Role      `json:"role"`
	Email   string    `json:"email,omitempty"`
	By      string    `json:"by"`
	Expires time.Time `json:"expires"`
}

func (s *Store) LookupInvite(raw string) (InviteInfo, error) {
	var info InviteInfo
	h := Hash(raw)
	now := s.Now()
	err := s.read(func(d *Data) error {
		for _, i := range d.Invites {
			if i.Hash != h {
				continue
			}
			if i.Used != nil || i.Revoked != nil || !now.Before(i.Expires) {
				return fmt.Errorf("this invitation %w or was already used", ErrExpired)
			}
			by := i.By
			for _, u := range d.Users {
				if u.ID == i.By {
					by = firstNonEmpty(u.Name, u.Email)
				}
			}
			info = InviteInfo{Org: i.Org, OrgName: orgName(d, i.Org), Role: i.Role, Email: i.Email, By: by, Expires: i.Expires}
			return nil
		}
		return fmt.Errorf("invitation %w", ErrNotFound)
	})
	return info, err
}

// AcceptInvite adds the user to the invitation's organization (keeping a higher role they already have) and uses
// the invitation up.
func (s *Store) AcceptInvite(raw, user string) (Org, Role, error) {
	var o Org
	var role Role
	h := Hash(raw)
	err := s.write(func(d *Data) error {
		now := s.Now()
		for idx := range d.Invites {
			i := &d.Invites[idx]
			if i.Hash != h {
				continue
			}
			if i.Used != nil || i.Revoked != nil || !now.Before(i.Expires) {
				return fmt.Errorf("this invitation %w or was already used", ErrExpired)
			}
			var u *User
			for k := range d.Users {
				if d.Users[k].ID == user {
					u = &d.Users[k]
				}
			}
			if u == nil {
				return fmt.Errorf("user %w", ErrNotFound)
			}
			if i.Email != "" && i.Email != u.Email {
				return fmt.Errorf("this invitation is for %s; you are signed in as %s", i.Email, u.Email)
			}
			if !d.canInvite(i.Org, i.By, i.Role, now) {
				return ErrForbidden
			}
			role = i.Role
			found := false
			for k := range d.Members {
				if d.Members[k].Org == i.Org && d.Members[k].User == user {
					found = true
					if role.AtLeast(d.Members[k].Role) {
						d.Members[k].Role = role
					}
					role = d.Members[k].Role
				}
			}
			if !found {
				d.Members = append(d.Members, Member{Org: i.Org, User: user, Role: role, Added: now})
			}
			i.Used, i.UsedBy = &now, user
			for _, x := range d.Orgs {
				if x.ID == i.Org {
					o = x
				}
			}
			return nil
		}
		return fmt.Errorf("invitation %w", ErrNotFound)
	})
	return o, role, err
}

func firstNonEmpty(v ...string) string {
	for _, x := range v {
		if x != "" {
			return x
		}
	}
	return ""
}

// ---------- browser sessions ----------

// SessionTTL is how long a browser stays signed in without being used.
const SessionTTL = 30 * 24 * time.Hour

// StartSession signs a browser in; the raw value goes into the cookie.
func (s *Store) StartSession(user, org, ip, agent string) (string, error) {
	u, err := s.User(user)
	if err != nil {
		return "", err
	}
	return s.StartVerifiedSession(u, org, ip, agent)
}

// The password may have changed since verification.
func (s *Store) StartVerifiedSession(verified User, org, ip, agent string) (string, error) {
	user := verified.ID
	raw := Secret("gds")
	if len(agent) > 200 {
		agent = agent[:200]
	}
	err := s.write(func(d *Data) error {
		now := s.Now()
		u := d.user(user)
		if u == nil || u.Disabled || u.Password != verified.Password {
			return ErrBadLogin
		}
		u.LastLogin = &now
		// drop expired sessions while here
		d.Sessions = filterSessions(d.Sessions, func(w WebSession) bool { return now.Before(w.Expires) })
		d.Sessions = append(d.Sessions, WebSession{Hash: Hash(raw), User: user, Org: org, Created: now, Expires: now.Add(SessionTTL), LastSeen: now, IP: ip, Agent: agent})
		return nil
	})
	return raw, err
}

// Session finds a signed-in browser and its user. It refreshes LastSeen and the expiry at most every 10 minutes.
func (s *Store) Session(raw string) (WebSession, User, error) {
	var w WebSession
	var u User
	h := Hash(raw)
	now := s.Now()
	touch := false
	err := s.read(func(d *Data) error {
		for _, x := range d.Sessions {
			if x.Hash == h {
				if !now.Before(x.Expires) {
					return ErrExpired
				}
				w = x
				touch = now.Sub(x.LastSeen) > 10*time.Minute
				for _, y := range d.Users {
					if y.ID == x.User {
						u = y
					}
				}
				if u.ID == "" {
					return ErrNotFound
				}
				if u.Disabled {
					return ErrUserDisabled
				}
				return nil
			}
		}
		return ErrNotFound
	})
	if err == nil && touch {
		_ = s.write(func(d *Data) error {
			for i := range d.Sessions {
				if d.Sessions[i].Hash == h {
					d.Sessions[i].LastSeen, d.Sessions[i].Expires = now, now.Add(SessionTTL)
				}
			}
			return nil
		})
	}
	return w, u, err
}

// SwitchOrg moves a signed-in browser to another organization the user is a member of.
func (s *Store) SwitchOrg(raw, org string) error {
	h := Hash(raw)
	return s.write(func(d *Data) error {
		for i := range d.Sessions {
			if d.Sessions[i].Hash != h {
				continue
			}
			for _, m := range d.Members {
				if m.Org == org && m.User == d.Sessions[i].User {
					d.Sessions[i].Org = org
					return nil
				}
			}
			return errors.New("not a member of that organization")
		}
		return ErrNotFound
	})
}

// ForceOrg moves a signed-in browser into any organization (an instance admin looking into one they are not in).
func (s *Store) ForceOrg(raw, org string) error {
	h := Hash(raw)
	return s.write(func(d *Data) error {
		for i := range d.Sessions {
			if d.Sessions[i].Hash == h {
				d.Sessions[i].Org = org
				return nil
			}
		}
		return ErrNotFound
	})
}

// EndSession signs a browser out.
func (s *Store) EndSession(raw string) error {
	h := Hash(raw)
	known := false
	if err := s.read(func(d *Data) error {
		for _, w := range d.Sessions {
			if w.Hash == h {
				known = true
				break
			}
		}
		return nil
	}); err != nil || !known {
		return err
	}
	return s.write(func(d *Data) error {
		d.Sessions = filterSessions(d.Sessions, func(w WebSession) bool { return w.Hash != h })
		return nil
	})
}

// SessionsOf lists a user's signed-in browsers (hash prefixes as ids).
func (s *Store) SessionsOf(user string) []WebSession {
	var out []WebSession
	now := s.Now()
	_ = s.read(func(d *Data) error {
		for _, w := range d.Sessions {
			if w.User == user && now.Before(w.Expires) {
				out = append(out, w)
			}
		}
		return nil
	})
	return out
}

// EndSessionByPrefix signs out one of the user's browsers by the id the list shows (first 12 hex of its hash).
func (s *Store) EndSessionByPrefix(user, prefix string) error {
	if len(prefix) < 12 {
		return ErrNotFound
	}
	return s.write(func(d *Data) error {
		n := len(d.Sessions)
		d.Sessions = filterSessions(d.Sessions, func(w WebSession) bool { return !(w.User == user && strings.HasPrefix(w.Hash, prefix)) })
		if len(d.Sessions) == n {
			return ErrNotFound
		}
		return nil
	})
}

// ---------- tokens ----------

// MaxTokenTTL caps a token's life.
var MaxTokenTTL = 365 * 24 * time.Hour

// CreateToken makes a token (shown once). A personal token's role caps the user's role in the org ("" = theirs).
func (s *Store) CreateToken(kind TokenKind, org, user, label string, role Role, ttl time.Duration) (string, Token, error) {
	var t Token
	label = cleanName(label, 60)
	if label == "" {
		return "", t, errors.New("a token needs a name")
	}
	if kind != Personal && kind != Agent {
		return "", t, fmt.Errorf("unknown token kind %q", kind)
	}
	if role != "" && !role.Valid() {
		return "", t, fmt.Errorf("unknown role %q", role)
	}
	if kind == Agent && role == "" {
		role = Developer
	}
	if role == Owner {
		return "", t, errors.New("a token cannot be an owner")
	}
	if ttl > MaxTokenTTL {
		return "", t, fmt.Errorf("a token lasts at most %d days", int(MaxTokenTTL.Hours()/24))
	}
	raw := Secret("gdk")
	err := s.write(func(d *Data) error {
		found := false
		for _, o := range d.Orgs {
			found = found || o.ID == org
		}
		if !found {
			return fmt.Errorf("organization %w", ErrNotFound)
		}
		if kind == Personal {
			u := d.user(user)
			if u == nil || u.Disabled {
				return ErrForbidden
			}
			own := d.role(org, user)
			if !u.InstanceAdmin && (!own.AtLeast(Developer) || role != "" && !own.AtLeast(role)) {
				return ErrForbidden
			}
		}
		now := s.Now()
		t = Token{ID: newID("t"), Kind: kind, Org: org, User: user, Label: label, Role: role, Hash: Hash(raw), Created: now}
		if ttl > 0 {
			e := now.Add(ttl)
			t.Expires = &e
		}
		d.Tokens = append(d.Tokens, t)
		return nil
	})
	if err != nil {
		return "", t, err
	}
	return raw, t, nil
}

// ImportToken adds a token whose hash is already known (migration of agent-tokens.json).
func (s *Store) ImportToken(t Token) error {
	migrated := false
	err := s.write(func(d *Data) error {
		for _, x := range d.Tokens {
			if x.Hash == t.Hash {
				return nil
			}
		}
		migrated = expireLegacy(&t, s.Now().Add(s.legacyTTL))
		if t.ID == "" {
			t.ID = newID("t")
		}
		d.Tokens = append(d.Tokens, t)
		return nil
	})
	if err == nil && migrated {
		warnExpiry(1, *t.Expires)
	}
	return err
}

// Tokens lists an organization's tokens (agent tokens, and personal ones when user is set: only that user's).
func (s *Store) Tokens(org string, kind TokenKind, user string) []Token {
	var out []Token
	_ = s.read(func(d *Data) error {
		for _, t := range d.Tokens {
			if t.Org == org && t.Kind == kind && (user == "" || t.User == user) && t.Revoked == nil {
				out = append(out, t)
			}
		}
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
	return out
}

// Token finds a live token by id.
func (s *Store) Token(id string) (Token, error) {
	var t Token
	err := s.read(func(d *Data) error {
		for _, x := range d.Tokens {
			if x.ID == id {
				t = x
				return nil
			}
		}
		return ErrNotFound
	})
	return t, err
}

func (s *Store) RevokeToken(id string) error {
	return s.write(func(d *Data) error {
		for i := range d.Tokens {
			if d.Tokens[i].ID == id {
				if d.Tokens[i].Revoked == nil {
					now := s.Now()
					d.Tokens[i].Revoked = &now
				}
				return nil
			}
		}
		return ErrNotFound
	})
}

// CheckToken finds the token a raw value names, if it is live, with its user (personal tokens).
func (s *Store) CheckToken(raw string) (Token, *User, error) {
	var t Token
	var u *User
	h := Hash(raw)
	now := s.Now()
	touch := false
	err := s.read(func(d *Data) error {
		for _, x := range d.Tokens {
			if x.Hash != h {
				continue
			}
			if x.Revoked != nil {
				return errors.New("this token was revoked")
			}
			if x.Expires != nil && !now.Before(*x.Expires) {
				return fmt.Errorf("this token %w", ErrExpired)
			}
			t = x
			touch = x.LastUsed == nil || now.Sub(*x.LastUsed) > time.Minute
			if x.Kind == Personal {
				for _, y := range d.Users {
					if y.ID == x.User {
						yy := y
						u = &yy
					}
				}
				if u == nil {
					return errors.New("this token's user no longer exists")
				}
				if u.Disabled {
					return ErrUserDisabled
				}
			}
			return nil
		}
		return ErrNotFound
	})
	if err == nil && touch {
		_ = s.write(func(d *Data) error {
			for i := range d.Tokens {
				if d.Tokens[i].Hash == h {
					d.Tokens[i].LastUsed = &now
				}
			}
			return nil
		})
	}
	return t, u, err
}

// ---------- password resets ----------

// CreateReset makes a one-time link secret that sets the user's password (24 h).
func (s *Store) CreateReset(user string) (string, error) {
	raw := Secret("gdr")
	err := s.write(func(d *Data) error {
		found := false
		for _, u := range d.Users {
			found = found || u.ID == user
		}
		if !found {
			return ErrNotFound
		}
		now := s.Now()
		d.Resets = append(d.Resets, Reset{Hash: Hash(raw), User: user, Created: now, Expires: now.Add(24 * time.Hour)})
		return nil
	})
	return raw, err
}

// ResetUser is the account a reset link belongs to (for its page).
func (s *Store) ResetUser(raw string) (User, error) {
	var u User
	h := Hash(raw)
	now := s.Now()
	err := s.read(func(d *Data) error {
		for _, r := range d.Resets {
			if r.Hash == h {
				if r.Used != nil || !now.Before(r.Expires) {
					return fmt.Errorf("this link %w or was already used", ErrExpired)
				}
				for _, x := range d.Users {
					if x.ID == r.User {
						u = x
						return nil
					}
				}
			}
		}
		return ErrNotFound
	})
	return u, err
}

// UseReset sets the password named by a reset link and signs the user out everywhere.
func (s *Store) UseReset(raw, password string) (User, error) {
	u, err := s.ResetUser(raw)
	if err != nil {
		return u, err
	}
	if err := CheckPassword(password, u.Email); err != nil {
		return u, err
	}
	hash, err := HashPassword(password)
	if err != nil {
		return u, err
	}
	h := Hash(raw)
	err = s.write(func(d *Data) error {
		now := s.Now()
		for i := range d.Resets {
			r := &d.Resets[i]
			if r.Hash != h || r.User != u.ID {
				continue
			}
			if r.Used != nil || !now.Before(r.Expires) {
				return ErrExpired
			}
			current := d.user(u.ID)
			if current == nil {
				return ErrNotFound
			}
			r.Used = &now
			current.Password = hash
			d.Sessions = filterSessions(d.Sessions, func(w WebSession) bool { return w.User != u.ID })
			u = *current
			return nil
		}
		return ErrNotFound
	})
	return u, err
}
