package identity

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Client is an OAuth client an MCP client registered itself as (RFC 7591 dynamic client registration). It holds no
// secret: clients are public and prove themselves with PKCE. Clients that use a Client ID Metadata Document are not
// stored: their client_id is the document's https URL.
type Client struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	RedirectURIs []string   `json:"redirect_uris"`
	Created      time.Time  `json:"created"`
	LastUsed     *time.Time `json:"last_used,omitempty"`
}

// MaxClients bounds dynamic registrations (they need no sign-in).
const MaxClients = 1000

// ValidRedirect: an https address, or http on the loopback (a CLI's local callback).
func ValidRedirect(u string) error {
	p, err := url.Parse(u)
	if err != nil || p.Fragment != "" || p.Host == "" {
		return fmt.Errorf("redirect_uri %q is not an absolute address", u)
	}
	h := p.Hostname()
	switch {
	case p.Scheme == "https":
		return nil
	case p.Scheme == "http" && (h == "localhost" || h == "127.0.0.1" || h == "::1"):
		return nil
	}
	return fmt.Errorf("redirect_uri %q must be https or http on localhost", u)
}

func (s *Store) RegisterClient(name string, redirects []string) (Client, error) {
	var c Client
	if len(redirects) == 0 || len(redirects) > 10 {
		return c, errors.New("redirect_uris: 1 to 10 addresses")
	}
	for _, r := range redirects {
		if err := ValidRedirect(r); err != nil {
			return c, err
		}
	}
	name = cleanName(name, 80)
	if name == "" {
		name = "MCP client"
	}
	err := s.write(func(d *Data) error {
		if len(d.Clients) >= MaxClients {
			// forget the oldest unused registrations first
			oldest := -1
			for i, x := range d.Clients {
				if x.LastUsed == nil && (oldest < 0 || x.Created.Before(d.Clients[oldest].Created)) {
					oldest = i
				}
			}
			if oldest < 0 {
				return errors.New("too many registered clients")
			}
			d.Clients = append(d.Clients[:oldest], d.Clients[oldest+1:]...)
		}
		c = Client{ID: "gdc_" + randHex(12), Name: name, RedirectURIs: redirects, Created: s.Now()}
		d.Clients = append(d.Clients, c)
		return nil
	})
	return c, err
}

func (s *Store) Client(id string) (Client, error) {
	var c Client
	err := s.read(func(d *Data) error {
		for _, x := range d.Clients {
			if x.ID == id {
				c = x
				return nil
			}
		}
		return ErrNotFound
	})
	return c, err
}

// CreateOAuthToken issues an access token for audience (valid accessTTL) and a refresh token (valid refreshTTL),
// acting as user in org with at most role. Both are shown once.
func (s *Store) CreateOAuthToken(org, user, client, clientName, audience string, role Role, accessTTL, refreshTTL time.Duration) (access, refresh string, t Token, err error) {
	return s.CreateOAuthTokenUntil(org, user, client, clientName, audience, role, accessTTL, s.Now().Add(refreshTTL))
}

// The grant starts at consent, even if the client exchanges its code later.
func (s *Store) CreateOAuthTokenUntil(org, user, client, clientName, audience string, role Role, accessTTL time.Duration, end time.Time) (access, refresh string, t Token, err error) {
	if !role.Valid() || role == Owner {
		return "", "", t, fmt.Errorf("bad role %q", role)
	}
	err = s.write(func(d *Data) error {
		t = Token{Kind: Personal, Org: org, User: user, Label: cleanName(clientName, 60), Role: role, Client: client, Audience: audience, Grant: newID("g")}
		if t.Label == "" {
			t.Label = "MCP client"
		}
		now := s.Now()
		if !now.Before(end) {
			return ErrExpired
		}
		access, refresh = issueOAuth(d, &t, now, accessTTL, end.Sub(now))
		return nil
	})
	if err != nil {
		return "", "", Token{}, err
	}
	return
}

func issueOAuth(d *Data, t *Token, now time.Time, accessTTL, refreshTTL time.Duration) (string, string) {
	access, refresh := Secret("gdk"), Secret("gdo")
	ae, re := now.Add(min(accessTTL, refreshTTL)), now.Add(refreshTTL)
	t.ID, t.Hash, t.RefreshHash = newID("t"), Hash(access), Hash(refresh)
	t.Created, t.Expires, t.RefreshExpires = now, &ae, &re
	t.Revoked, t.LastUsed = nil, nil
	d.Tokens = append(d.Tokens, *t)
	return access, refresh
}

// RefreshOAuth rotates the pair in the same write that invalidates the old one.
func (s *Store) RefreshOAuth(refresh, client string, accessTTL, refreshTTL time.Duration) (string, string, Token, error) {
	h := Hash(refresh)
	if err := s.read(func(d *Data) error {
		for _, t := range d.Tokens {
			if t.RefreshHash == h && t.Client == client {
				return nil
			}
		}
		return ErrNotFound
	}); err != nil {
		return "", "", Token{}, err
	}
	var access, next string
	var tok Token
	replay := false
	err := s.write(func(d *Data) error {
		now := s.Now()
		for i := range d.Tokens {
			t := &d.Tokens[i]
			if t.RefreshHash != h || t.Client != client {
				continue
			}
			if t.Grant == "" {
				t.Grant = t.ID
			}
			if t.Revoked != nil {
				for j, v := range d.Tokens {
					if v.Grant == t.Grant && v.Revoked == nil {
						d.Tokens[j].Revoked = &now
					}
				}
				replay = true
				return nil
			}
			if t.RefreshExpires == nil || !now.Before(*t.RefreshExpires) {
				return fmt.Errorf("refresh token %w", ErrExpired)
			}
			u := d.user(t.User)
			if u == nil || u.Disabled || !u.InstanceAdmin && d.role(t.Org, t.User) == "" {
				return ErrForbidden
			}
			tok = *t
			t.Revoked = &now
			access, next = issueOAuth(d, &tok, now, accessTTL, min(refreshTTL, t.RefreshExpires.Sub(now)))
			return nil
		}
		return ErrNotFound
	})
	if err != nil {
		return "", "", Token{}, err
	}
	if replay {
		return "", "", Token{}, errors.New("this refresh token was already used: its newer tokens are revoked")
	}
	return access, next, tok, nil
}

// ClientName is what the consent page shows for a client id.
func ClientLabel(c Client) string { return strings.TrimSpace(c.Name) }
