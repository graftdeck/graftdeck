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
	if !role.Valid() || role == Owner {
		return "", "", t, fmt.Errorf("bad role %q", role)
	}
	access, refresh = Secret("gdk"), Secret("gdo")
	err = s.write(func(d *Data) error {
		now := s.Now()
		ae, re := now.Add(accessTTL), now.Add(refreshTTL)
		t = Token{ID: newID("t"), Kind: Personal, Org: org, User: user, Label: cleanName(clientName, 60), Role: role, Hash: Hash(access),
			Created: now, Expires: &ae, Client: client, Audience: audience, RefreshHash: Hash(refresh), RefreshExpires: &re}
		if t.Label == "" {
			t.Label = "MCP client"
		}
		d.Tokens = append(d.Tokens, t)
		return nil
	})
	return access, refresh, t, err
}

// RefreshOAuth trades a refresh token for new tokens (the old pair stops working: rotation). A refresh token used
// twice revokes the new pair too (it was stolen or replayed).
func (s *Store) RefreshOAuth(refresh, client string, accessTTL, refreshTTL time.Duration) (string, string, Token, error) {
	h := Hash(refresh)
	var old Token
	replay := false
	err := s.write(func(d *Data) error {
		now := s.Now()
		for i := range d.Tokens {
			t := &d.Tokens[i]
			if t.RefreshHash != h {
				continue
			}
			if t.Client != client {
				return errors.New("this refresh token belongs to another client")
			}
			if t.Revoked != nil {
				// replay of a rotated refresh token: revoke whatever it was rotated into (saved, then refused below)
				for j := range d.Tokens {
					if d.Tokens[j].Client == client && d.Tokens[j].User == t.User && d.Tokens[j].Revoked == nil && !d.Tokens[j].Created.Before(t.Created) {
						d.Tokens[j].Revoked = &now
					}
				}
				replay = true
				return nil
			}
			if t.RefreshExpires == nil || !now.Before(*t.RefreshExpires) {
				return fmt.Errorf("refresh token %w", ErrExpired)
			}
			old = *t
			t.Revoked = &now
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
	if u, err := s.User(old.User); err != nil || u.Disabled {
		return "", "", Token{}, errors.New("the account behind this token is gone or disabled")
	}
	if s.RoleIn(old.Org, old.User) == "" {
		if u, _ := s.User(old.User); !u.InstanceAdmin {
			return "", "", Token{}, errors.New("the account is no longer in that organization")
		}
	}
	// the person approved the agent for a period: a refresh renews the tokens within it, never beyond its end
	left := old.RefreshExpires.Sub(s.Now())
	refreshTTL, accessTTL = min(refreshTTL, left), min(accessTTL, left)
	return s.CreateOAuthToken(old.Org, old.User, old.Client, old.Label, old.Audience, old.Role, accessTTL, refreshTTL)
}

// ClientName is what the consent page shows for a client id.
func ClientLabel(c Client) string { return strings.TrimSpace(c.Name) }
