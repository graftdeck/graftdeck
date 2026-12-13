package identity

import (
	"cmp"
	"errors"
	"time"
)

// Perm is something a request may need. Each panel route and MCP tool names one.
type Perm int

const (
	PermPublic   Perm = iota // no sign-in (setup, login, invitation and reset pages)
	PermSignedIn             // any signed-in user, whatever their role (own profile, own tokens, switching organization)
	PermView                 // see the organization's sessions, timelines, apps and logs; watch live screens
	PermUse                  // open sessions, run apps, drive one's own sessions
	PermManage               // drive and close every session of the organization
	PermMembers              // members and invitations
	PermTokens               // the organization's agent tokens
	PermOrg                  // rename or delete the organization
	PermInstance             // engines, Xcode, runtimes, simulators, settings, users, Graftdeck's log, restart
)

var permNames = map[Perm]string{PermPublic: "public", PermSignedIn: "signed-in", PermView: "view", PermUse: "use",
	PermManage: "manage", PermMembers: "members", PermTokens: "tokens", PermOrg: "org", PermInstance: "instance"}

func (p Perm) String() string { return permNames[p] }

// roleNeeded is the lowest organization role that has a permission.
var roleNeeded = map[Perm]Role{PermView: Viewer, PermUse: Developer, PermManage: Admin, PermMembers: Admin,
	PermTokens: Admin, PermOrg: Owner}

// Principal is who a request acts as: a signed-in user, a token, or this machine (the setup key, stdio).
type Principal struct {
	Expires       time.Time `json:"-"`
	Kind          string    `json:"kind"` // user | token | local
	User          *User     `json:"-"`
	Token         *Token    `json:"-"`
	Org           string    `json:"org"`
	Role          Role      `json:"role"` // effective role in Org ("" = none)
	InstanceAdmin bool      `json:"instance_admin"`
	Via           string    `json:"via"` // session | token | oauth | setup-key | stdio
}

// Subject is who owns what this principal creates: a user (also through their personal token) or an agent token.
func (p Principal) Subject() string {
	switch {
	case p.Kind == "local":
		return "local"
	case p.Token != nil && p.Token.Kind == Agent:
		return "token:" + p.Token.ID
	case p.User != nil:
		return "user:" + p.User.ID
	}
	return ""
}

// Name is how the principal appears in timelines and lists.
func (p Principal) Name() string {
	switch {
	case p.Token != nil && p.Token.Kind == Agent:
		return p.Token.Label
	case p.User != nil && p.Token != nil:
		return firstNonEmpty(p.User.Name, p.User.Email) + " (" + p.Token.Label + ")"
	case p.User != nil:
		return firstNonEmpty(p.User.Name, p.User.Email)
	}
	return "this machine"
}

// ActorKind: a person in the browser, or an agent (any token, stdio).
func (p Principal) ActorKind() string {
	if p.Kind == "user" && p.Token == nil {
		return "human"
	}
	return "agent"
}

// Can says whether the principal has a permission in its organization.
func (p Principal) Can(perm Perm) bool {
	switch perm {
	case PermPublic:
		return true
	case PermSignedIn:
		return p.Kind != ""
	case PermInstance:
		return p.InstanceAdmin
	}
	// an installation admin has every organization permission (also before any organization exists: the setup key)
	if p.InstanceAdmin {
		return true
	}
	if p.Org == "" {
		return false
	}
	need, ok := roleNeeded[perm]
	return ok && p.Role.AtLeast(need)
}

// CanSession says whether the principal may see (control=false) or drive (control=true) a session of org owned by
// owner. An instance admin may do both everywhere.
func (p Principal) CanSession(org, owner string, control bool) bool {
	if org == "" {
		return p.InstanceAdmin && (p.Kind == "user" || p.Kind == "local")
	}
	if p.InstanceAdmin {
		return true
	}
	if org != p.Org || p.Org == "" {
		return false
	}
	if !control {
		return p.Can(PermView)
	}
	if owner != "" && owner == p.Subject() {
		return p.Can(PermUse)
	}
	return p.Can(PermManage)
}

// ErrForbidden is returned when a principal lacks a permission.
var ErrForbidden = errors.New("forbidden")

// ForUser is a signed-in user's principal in an organization (their membership role; instance admins act as owners).
func (s *Store) ForUser(u User, org string) Principal {
	p := Principal{Kind: "user", User: &u, InstanceAdmin: u.InstanceAdmin, Via: "session"}
	if org != "" {
		p.Org = org
		p.Role = s.RoleIn(org, u.ID)
		if p.Role == "" && !u.InstanceAdmin {
			p.Org = ""
		}
		if u.InstanceAdmin {
			p.Role = Owner
		}
	}
	return p
}

// ForToken is a token's principal: an agent token has its own role; a personal token has its user's, capped by the
// token's role when one is set (and then no instance rights).
func (s *Store) ForToken(t Token, u *User) Principal {
	tt := t
	p := Principal{Kind: "token", Token: &tt, Org: t.Org, Via: "token"}
	if t.Expires != nil {
		p.Expires = *t.Expires
	}
	if t.Client != "" {
		p.Via = "oauth"
	}
	if t.Kind == Agent {
		p.Role = t.Role
		return p
	}
	if u == nil {
		return Principal{}
	}
	up := s.ForUser(*u, t.Org)
	p.User, p.Role, p.InstanceAdmin = up.User, up.Role, up.InstanceAdmin
	if p.Org != up.Org {
		p.Org, p.Role = "", ""
	}
	if t.Role != "" {
		p.InstanceAdmin = false
		if p.Role.AtLeast(t.Role) {
			p.Role = t.Role
		}
	}
	return p
}

// Lapses is when p's credential ends at the latest: its token's expiry or, for an MCP sign-in (OAuth), its grant's
// end, since a refresh replaces the access token but never extends the grant (RefreshOAuth). Zero: no fixed end (this
// machine; a browser session, which slides with use).
func (p Principal) Lapses() time.Time {
	switch {
	case p.Token == nil:
		return time.Time{}
	case p.Token.renews():
		return *p.Token.RefreshExpires
	case p.Token.Expires != nil:
		return *p.Token.Expires
	}
	return time.Time{}
}

// Holds says whether p's token still stands with the rights p was let in with: it is neither revoked nor expired
// (for an MCP sign-in, its grant: a refresh revokes the access token it replaces), and a personal token's user is
// neither disabled nor below p's role or instance rights now. A principal without a token (this machine, a browser
// session) holds. It only reads, without the raw token: work that outlives its request (an MCP task) asks it again
// while it runs, as the panel's live streams recheck theirs. A document that cannot be read does not hold.
func (s *Store) Holds(p Principal) bool {
	if p.Token == nil {
		return true
	}
	now := s.Now()
	held := false
	_ = s.read(func(d *Data) error {
		held = d.holds(p, now)
		return nil
	})
	return held
}

func (d *Data) holds(p Principal, now time.Time) bool {
	live := false
	grant := cmp.Or(p.Token.Grant, p.Token.ID) // a sign-in's first token is its grant until a refresh names it
	for _, t := range d.Tokens {
		switch {
		case t.Revoked != nil:
		case p.Token.renews():
			live = cmp.Or(t.Grant, t.ID) == grant && t.RefreshExpires != nil && now.Before(*t.RefreshExpires)
		default:
			live = t.ID == p.Token.ID && (t.Expires == nil || now.Before(*t.Expires))
		}
		if live {
			break
		}
	}
	if !live {
		return false
	}
	if p.User == nil { // an agent token: its own role, which no one changes
		return true
	}
	u := d.user(p.User.ID)
	switch {
	case u == nil || u.Disabled || p.InstanceAdmin && !u.InstanceAdmin:
		return false
	case u.InstanceAdmin || p.Role == "":
		return true
	}
	return d.role(p.Org, u.ID).AtLeast(p.Role)
}

// renews: an MCP sign-in's access token, which a refresh replaces within its grant (issueOAuth).
func (t *Token) renews() bool { return t.Client != "" && t.RefreshExpires != nil }

// Local is this machine's principal (the setup key, `graftdeck mcp` on stdio): an instance admin in org.
func Local(org, via string) Principal {
	return Principal{Kind: "local", Org: org, Role: Owner, InstanceAdmin: true, Via: via}
}
