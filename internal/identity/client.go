package identity

import "time"

// Client is an OAuth client an MCP client registered itself as (RFC 7591 dynamic client registration). It holds no
// secret: clients are public and prove themselves with PKCE.
type Client struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	RedirectURIs []string   `json:"redirect_uris"`
	Created      time.Time  `json:"created"`
	LastUsed     *time.Time `json:"last_used,omitempty"`
}
