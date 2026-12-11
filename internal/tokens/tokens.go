// Package tokens keeps the agent tokens of an Graftdeck installation: one per agent (or agent team), with a label, a
// scope, an expiry and a revocation, so the owner never hands the panel token to an agent.
//
// Scopes:
//   - agent: Graftdeck's session tools and the device tools, only on sessions this token opened (the sessions' actor is
//     agent:<label>); no installation tools (configuration, restart, devices outside sessions).
//   - team:  as agent, on every session.
//   - admin: everything the panel token can do through MCP.
//
// Only a SHA-256 of each token is stored (<home>/agent-tokens.json, mode 0600); the token is shown once at creation.
package tokens

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
	"time"
)

var Scopes = []string{"agent", "team", "admin"}

type Token struct {
	ID       string     `json:"id"`
	Label    string     `json:"label"`
	Scope    string     `json:"scope"`
	Hash     string     `json:"hash"`
	Created  time.Time  `json:"created"`
	Expires  *time.Time `json:"expires,omitempty"`
	LastUsed *time.Time `json:"last_used,omitempty"`
	Revoked  *time.Time `json:"revoked,omitempty"`
}

// Active is true for a token that is neither revoked nor expired.
func (t Token) Active(now time.Time) bool {
	return t.Revoked == nil && (t.Expires == nil || now.Before(*t.Expires))
}

type Store struct {
	Path   string
	MaxTTL time.Duration // longest lifetime a token may get (0 = no limit)
	mu     sync.Mutex
}

var labelRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,47}$`)

func (s *Store) load() ([]Token, error) {
	b, err := os.ReadFile(s.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var l []Token
	if err := json.Unmarshal(b, &l); err != nil {
		return nil, fmt.Errorf("%s: %w", s.Path, err)
	}
	return l, nil
}

func (s *Store) save(l []Token) error {
	b, _ := json.MarshalIndent(l, "", "  ")
	if err := os.MkdirAll(filepath.Dir(s.Path), 0o700); err != nil {
		return err
	}
	tmp := s.Path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.Path)
}

func hash(tok string) string {
	h := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(h[:])
}

// Create makes a token and returns it in clear (the only time it is shown) with its record. ttl 0 = MaxTTL (or none).
func (s *Store) Create(label, scope string, ttl time.Duration) (string, Token, error) {
	if !labelRe.MatchString(label) {
		return "", Token{}, fmt.Errorf("label %q: 1-48 letters, digits, '.', '_' or '-' (it names the agent in timelines)", label)
	}
	ok := false
	for _, x := range Scopes {
		ok = ok || x == scope
	}
	if !ok {
		return "", Token{}, fmt.Errorf("scope %q: agent, team or admin", scope)
	}
	if s.MaxTTL > 0 && (ttl <= 0 || ttl > s.MaxTTL) {
		ttl = s.MaxTTL
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	l, err := s.load()
	if err != nil {
		return "", Token{}, err
	}
	for _, t := range l {
		if t.Label == label && t.Active(time.Now()) {
			return "", Token{}, fmt.Errorf("an active token is already labelled %q (revoke it or pick another label)", label)
		}
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return "", Token{}, err
	}
	tok := "gdk_" + hex.EncodeToString(raw)
	id := make([]byte, 4)
	_, _ = rand.Read(id)
	now := time.Now().UTC()
	t := Token{ID: hex.EncodeToString(id), Label: label, Scope: scope, Hash: hash(tok), Created: now}
	if ttl > 0 {
		e := now.Add(ttl)
		t.Expires = &e
	}
	l = append(l, t)
	return tok, t, s.save(l)
}

// List returns every token (newest first) without hashes.
func (s *Store) List() ([]Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, err := s.load()
	for i := range l {
		l[i].Hash = ""
	}
	sort.Slice(l, func(i, j int) bool { return l[i].Created.After(l[j].Created) })
	if l == nil {
		l = []Token{}
	}
	return l, err
}

// Revoke ends a token at once.
func (s *Store) Revoke(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, err := s.load()
	if err != nil {
		return err
	}
	for i := range l {
		if l[i].ID == id {
			if l[i].Revoked == nil {
				now := time.Now().UTC()
				l[i].Revoked = &now
			}
			return s.save(l)
		}
	}
	return fmt.Errorf("no token %q", id)
}

// Check finds the active token tok is; it records the use (at most once a minute per token).
func (s *Store) Check(tok string) (Token, bool) {
	if len(tok) < 10 {
		return Token{}, false
	}
	h := hash(tok)
	s.mu.Lock()
	defer s.mu.Unlock()
	l, err := s.load()
	if err != nil {
		return Token{}, false
	}
	now := time.Now().UTC()
	for i, t := range l {
		if subtle.ConstantTimeCompare([]byte(t.Hash), []byte(h)) == 1 {
			if !t.Active(now) {
				return Token{}, false
			}
			if t.LastUsed == nil || now.Sub(*t.LastUsed) > time.Minute {
				l[i].LastUsed = &now
				_ = s.save(l)
			}
			t.Hash = ""
			return t, true
		}
	}
	return Token{}, false
}
