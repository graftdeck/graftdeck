package panel

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/mcp"
	"github.com/graftdeck/graftdeck/internal/store"
)

// ---------- me ----------

var allPerms = []identity.Perm{identity.PermView, identity.PermUse, identity.PermManage, identity.PermMembers,
	identity.PermTokens, identity.PermOrg, identity.PermInstance}

func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r)
	perms := []string{}
	for _, x := range allPerms {
		if p.Can(x) {
			perms = append(perms, x.String())
		}
	}
	out := map[string]any{"panel_url": s.base(r), "kind": p.Kind, "via": p.Via, "role": p.Role, "instance_admin": p.InstanceAdmin, "perms": perms, "name": p.Name()}
	if p.User != nil {
		out["user"] = map[string]any{"id": p.User.ID, "email": p.User.Email, "name": p.User.Name}
		if p.Token == nil {
			out["orgs"] = s.Identity.OrgsOf(p.User.ID)
		}
	}
	if o, err := s.Identity.Org(p.Org); err == nil {
		out["org"] = o
		if p.Token != nil {
			out["orgs"] = []identity.OrgRole{{Org: o, Role: p.Role}}
		}
	}
	writeJSON(w, out)
}

func (s *Server) updateMe(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r)
	var req struct {
		Name string `json:"name"`
	}
	if err := decode(r, &req); err != nil || p.User == nil {
		badRequest(w, "name is required")
		return
	}
	if err := s.Identity.UpdateUser(p.User.ID, req.Name); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r)
	var req struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if err := decode(r, &req); err != nil || p.User == nil || p.Token != nil {
		badRequest(w, "sign in with your password to change it")
		return
	}
	ip := s.clientIP(r)
	if _, err := s.checkPassword(w, p.User.Email, req.Current, "ip:"+ip); err != nil {
		if errors.Is(err, identity.ErrBusy) {
			return
		}
		writeError(w, http.StatusForbidden, "the current password is wrong")
		return
	}
	s.limits.ok("ip:" + ip)
	keep := ""
	if c, err := r.Cookie(s.cookieFor(r)); err == nil {
		keep = identity.Hash(c.Value)
	}
	if err := s.Identity.SetPassword(p.User.ID, req.New, keep); err != nil {
		badRequest(w, err.Error())
		return
	}
	s.audit(r, p, "", "password.change", p.User.Email, nil)
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) myBrowsers(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r)
	if p.User == nil {
		writeJSON(w, []any{})
		return
	}
	cur := ""
	if c, err := r.Cookie(s.cookieFor(r)); err == nil {
		cur = identity.Hash(c.Value)
	}
	out := []map[string]any{}
	for _, b := range s.Identity.SessionsOf(p.User.ID) {
		out = append(out, map[string]any{"id": b.Hash[:12], "created": b.Created, "last_seen": b.LastSeen, "ip": b.IP, "agent": b.Agent, "current": b.Hash == cur})
	}
	writeJSON(w, out)
}

func (s *Server) endBrowser(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r)
	if p.User == nil {
		writeError(w, http.StatusBadRequest, "not a user")
		return
	}
	if err := s.Identity.EndSessionByPrefix(p.User.ID, r.PathValue("bid")); err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) switchOrg(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Org string `json:"org"`
	}
	_ = decode(r, &req)
	c, err := r.Cookie(s.cookieFor(r))
	if err != nil {
		badRequest(w, "only a signed-in browser switches organization")
		return
	}
	if err := s.Identity.SwitchOrg(c.Value, req.Org); err != nil {
		p := principalOf(r)
		if !p.InstanceAdmin {
			writeError(w, http.StatusForbidden, err.Error())
			return
		}
		// an instance admin may look into any organization
		if _, err := s.Identity.Org(req.Org); err != nil {
			writeError(w, http.StatusNotFound, "no such organization")
			return
		}
		if err := s.Identity.ForceOrg(c.Value, req.Org); err != nil {
			fail(w, err)
			return
		}
	}
	writeJSON(w, map[string]any{"ok": true})
}

// ---------- tokens ----------

type tokenView struct {
	ID       string        `json:"id"`
	Kind     string        `json:"kind"`
	Label    string        `json:"label"`
	Role     identity.Role `json:"role"`
	Created  time.Time     `json:"created"`
	Expires  *time.Time    `json:"expires,omitempty"`
	LastUsed *time.Time    `json:"last_used,omitempty"`
	By       string        `json:"by,omitempty"`
	Client   string        `json:"client,omitempty"`
}

func (s *Server) viewTokens(ts []identity.Token) []tokenView {
	out := []tokenView{}
	for _, t := range ts {
		v := tokenView{ID: t.ID, Kind: string(t.Kind), Label: t.Label, Role: t.Role, Created: t.Created, Expires: t.Expires, LastUsed: t.LastUsed, Client: t.Client}
		if u, err := s.Identity.User(t.User); err == nil {
			v.By = u.Email
		}
		out = append(out, v)
	}
	return out
}

// tokens: personal tokens of the caller, and the organization's agent tokens for those who manage them.
func (s *Server) tokens(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r)
	out := map[string]any{"personal": []tokenView{}, "agent": []tokenView{}, "may_manage_agents": p.Can(identity.PermTokens)}
	if p.Kind == "user" && p.User != nil {
		out["personal"] = s.viewTokens(s.Identity.Tokens(p.Org, identity.Personal, p.User.ID))
	}
	if p.Can(identity.PermTokens) {
		out["agent"] = s.viewTokens(s.Identity.Tokens(p.Org, identity.Agent, ""))
	}
	writeJSON(w, out)
}

func (s *Server) createTokenFor(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r)
	var req struct {
		Kind    string `json:"kind"` // personal | agent
		Label   string `json:"label"`
		Role    string `json:"role"`
		TTLDays int    `json:"ttl_days"`
	}
	if err := decode(r, &req); err != nil {
		badRequest(w, "body: "+err.Error())
		return
	}
	kind := identity.TokenKind(req.Kind)
	role := identity.Role(req.Role)
	user := ""
	if p.User != nil {
		user = p.User.ID
	}
	switch kind {
	case identity.Personal:
		if p.User == nil || p.Token != nil {
			writeError(w, http.StatusForbidden, "personal tokens are made by a signed-in user")
			return
		}
		if !p.Can(identity.PermUse) || role != "" && !p.Role.AtLeast(role) {
			writeError(w, http.StatusForbidden, "a developer or admin may issue a token up to their own role")
			return
		}
	case identity.Agent:
		if !p.Can(identity.PermTokens) {
			writeError(w, http.StatusForbidden, "only an organization's admins make agent tokens")
			return
		}
		if role != "" && !p.Role.AtLeast(role) {
			writeError(w, http.StatusForbidden, "a token cannot have a higher role than yours")
			return
		}
	default:
		badRequest(w, "kind is personal or agent")
		return
	}
	max := s.MaxTokenDays
	if max <= 0 {
		max = 365
	}
	if req.TTLDays == 0 {
		req.TTLDays = max
	}
	if req.TTLDays < 1 || req.TTLDays > max {
		badRequest(w, fmt.Sprintf("a token lasts 1 to %d days here (agents.max_ttl_days)", max))
		return
	}
	raw, t, err := s.Identity.CreateToken(kind, p.Org, user, req.Label, role, time.Duration(req.TTLDays)*24*time.Hour)
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	s.audit(r, p, p.Org, "token.create", t.Label, map[string]string{"kind": string(t.Kind), "role": string(t.Role), "id": t.ID})
	writeJSON(w, map[string]any{"token": raw, "record": s.viewTokens([]identity.Token{t})[0]})
}

func (s *Server) revokeTokenByID(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r)
	t, err := s.Identity.Token(r.PathValue("tid"))
	if err != nil || t.Org != p.Org && !p.InstanceAdmin {
		writeError(w, http.StatusNotFound, "no such token")
		return
	}
	if t.Kind == identity.Personal && p.Token != nil && p.Token.Kind == identity.Personal {
		writeError(w, http.StatusForbidden, "sign in with a browser")
		return
	}
	mine := t.Kind == identity.Personal && p.User != nil && t.User == p.User.ID
	if !mine && !p.Can(identity.PermTokens) {
		writeError(w, http.StatusForbidden, "only the token's owner or an organization admin revokes it")
		return
	}
	if err := s.Identity.RevokeToken(t.ID); err != nil {
		fail(w, err)
		return
	}
	s.audit(r, p, t.Org, "token.revoke", t.Label, map[string]string{"id": t.ID})
	writeJSON(w, map[string]any{"ok": true})
}

// ---------- organization ----------

func (s *Server) orgInfo(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r)
	o, err := s.Identity.Org(p.Org)
	if err != nil {
		fail(w, err)
		return
	}
	live := 0
	if l, err := s.Manager.Store.List(true); err == nil {
		for _, x := range l {
			if s.sessionOrg(x.Org) == o.ID {
				live++
			}
		}
	}
	writeJSON(w, map[string]any{"org": o, "members": s.Identity.Members(o.ID), "live_sessions": live, "your_role": p.Role})
}

func (s *Server) renameOrg(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r)
	var req struct {
		Name string `json:"name"`
	}
	_ = decode(r, &req)
	if err := s.Identity.RenameOrg(p.Org, req.Name); err != nil {
		badRequest(w, err.Error())
		return
	}
	s.audit(r, p, p.Org, "org.rename", req.Name, nil)
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) setMemberRole(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r)
	var req struct {
		Role string `json:"role"`
	}
	_ = decode(r, &req)
	user, role := r.PathValue("uid"), identity.Role(req.Role)
	if !role.Valid() {
		badRequest(w, "invalid role")
		return
	}
	cur, err := s.Identity.ChangeMember(p, user, role)
	if err != nil {
		memberError(w, err)
		return
	}
	if !role.AtLeast(cur) {
		s.revokeViewer(r, p.Org, user)
	}
	s.audit(r, p, p.Org, "member.role", user, map[string]string{"from": string(cur), "to": string(role)})
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) removeMember(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r)
	user := r.PathValue("uid")
	cur, err := s.Identity.ChangeMember(p, user, "")
	if err != nil {
		memberError(w, err)
		return
	}
	s.revokeViewer(r, p.Org, user)
	s.audit(r, p, p.Org, "member.remove", user, map[string]string{"role": string(cur)})
	writeJSON(w, map[string]any{"ok": true})
}

// leaveOrg: a member leaves the organization they are working in.
func (s *Server) leaveOrg(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r)
	if p.User == nil || p.Token != nil {
		badRequest(w, "only a signed-in user leaves an organization")
		return
	}
	if err := s.Identity.RemoveMember(p.Org, p.User.ID); err != nil {
		badRequest(w, err.Error())
		return
	}
	s.revokeViewer(r, p.Org, p.User.ID)
	s.audit(r, p, p.Org, "member.leave", p.User.Email, nil)
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) invites(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r)
	out := []map[string]any{}
	for _, i := range s.Identity.Invites(p.Org) {
		by := i.By
		if u, err := s.Identity.User(i.By); err == nil {
			by = u.Email
		}
		out = append(out, map[string]any{"id": i.ID, "role": i.Role, "email": i.Email, "note": i.Note, "by": by, "created": i.Created, "expires": i.Expires})
	}
	writeJSON(w, out)
}

func (s *Server) createInvite(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r)
	var req struct {
		Role    string `json:"role"`
		Email   string `json:"email"`
		Note    string `json:"note"`
		TTLDays int    `json:"ttl_days"`
	}
	if err := decode(r, &req); err != nil {
		badRequest(w, "body: "+err.Error())
		return
	}
	role := identity.Role(req.Role)
	if role == "" {
		role = identity.Developer
	}
	if !p.Role.AtLeast(role) && !p.InstanceAdmin || role == identity.Owner && !p.Can(identity.PermOrg) {
		writeError(w, http.StatusForbidden, "you cannot invite with a role above your own")
		return
	}
	by := p.Subject()
	if p.User != nil {
		by = p.User.ID
	}
	raw, inv, err := s.Identity.CreateInvite(p.Org, role, req.Email, req.Note, by, time.Duration(req.TTLDays)*24*time.Hour)
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	s.audit(r, p, p.Org, "invite.create", inv.ID, map[string]string{"role": string(role), "email": inv.Email})
	writeJSON(w, map[string]any{"url": s.base(r) + "/#/invite/" + raw, "invite": map[string]any{"id": inv.ID, "role": inv.Role, "expires": inv.Expires}})
}

func (s *Server) revokeInvite(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r)
	if err := s.Identity.RevokeInvite(p.Org, r.PathValue("iid")); err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	s.audit(r, p, p.Org, "invite.revoke", r.PathValue("iid"), nil)
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) auditLog(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r)
	org := p.Org
	if r.URL.Query().Get("all") == "1" && p.InstanceAdmin {
		org = ""
	}
	n, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	es, err := s.Audit.Query(org, n)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, es)
}

// ---------- instance admin: users and organizations ----------

func (s *Server) adminUsers(w http.ResponseWriter, r *http.Request) {
	out := []map[string]any{}
	for _, u := range s.Identity.Users() {
		var orgs []map[string]any
		for _, o := range s.Identity.OrgsOf(u.ID) {
			orgs = append(orgs, map[string]any{"id": o.ID, "name": o.Name, "role": o.Role})
		}
		out = append(out, map[string]any{"id": u.ID, "email": u.Email, "name": u.Name, "instance_admin": u.InstanceAdmin,
			"disabled": u.Disabled, "created": u.Created, "last_login": u.LastLogin, "orgs": orgs})
	}
	writeJSON(w, out)
}

// adminCreateUser makes an account without a password and returns a link that lets its person set one; with org and
// role it is also added to an organization.
func (s *Server) adminCreateUser(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r)
	var req struct {
		Email string `json:"email"`
		Name  string `json:"name"`
		Org   string `json:"org"`
		Role  string `json:"role"`
	}
	if err := decode(r, &req); err != nil {
		badRequest(w, "body: "+err.Error())
		return
	}
	u, err := s.Identity.CreateUser(req.Email, req.Name, identity.Secret("tmp"))
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	if req.Org != "" {
		role := identity.Role(req.Role)
		if role == "" {
			role = identity.Developer
		}
		if err := s.Identity.AddMember(req.Org, u.ID, role); err != nil {
			_ = s.Identity.DeleteUser(u.ID)
			badRequest(w, err.Error())
			return
		}
	}
	raw, err := s.Identity.CreateReset(u.ID)
	if err != nil {
		fail(w, err)
		return
	}
	s.audit(r, p, req.Org, "user.create", u.Email, map[string]string{"role": req.Role})
	writeJSON(w, map[string]any{"user": u.ID, "url": s.base(r) + "/#/reset/" + raw})
}

func (s *Server) adminUpdateUser(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r)
	id := r.PathValue("uid")
	var req struct {
		InstanceAdmin *bool `json:"instance_admin"`
		Disabled      *bool `json:"disabled"`
	}
	if err := decode(r, &req); err != nil {
		badRequest(w, "body: "+err.Error())
		return
	}
	if req.InstanceAdmin != nil {
		if err := s.Identity.SetAdmin(id, *req.InstanceAdmin); err != nil {
			badRequest(w, err.Error())
			return
		}
		if !*req.InstanceAdmin {
			s.revokeViewer(r, "", id)
		}
		s.audit(r, p, "", "user.admin", id, map[string]string{"admin": strconv.FormatBool(*req.InstanceAdmin)})
	}
	if req.Disabled != nil {
		if err := s.Identity.SetDisabled(id, *req.Disabled); err != nil {
			badRequest(w, err.Error())
			return
		}
		if *req.Disabled {
			s.revokeViewer(r, "", id)
		}
		s.audit(r, p, "", "user.disable", id, map[string]string{"disabled": strconv.FormatBool(*req.Disabled)})
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) adminResetUser(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r)
	id := r.PathValue("uid")
	raw, err := s.Identity.CreateReset(id)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	s.audit(r, p, "", "user.reset_link", id, nil)
	writeJSON(w, map[string]any{"url": s.base(r) + "/#/reset/" + raw})
}

func (s *Server) adminDeleteUser(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r)
	id := r.PathValue("uid")
	if p.User != nil && p.User.ID == id {
		badRequest(w, "you cannot delete your own account here")
		return
	}
	if err := s.Identity.DeleteUser(id); err != nil {
		badRequest(w, err.Error())
		return
	}
	s.revokeViewer(r, "", id)
	s.audit(r, p, "", "user.delete", id, nil)
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) adminOrgs(w http.ResponseWriter, r *http.Request) {
	live := map[string]int{}
	if l, err := s.Manager.Store.List(true); err == nil {
		for _, x := range l {
			live[s.sessionOrg(x.Org)]++
		}
	}
	out := []map[string]any{}
	for _, o := range s.Identity.Orgs() {
		out = append(out, map[string]any{"id": o.ID, "name": o.Name, "created": o.Created, "limits": o.Limits,
			"members": len(s.Identity.Members(o.ID)), "live_sessions": live[o.ID]})
	}
	writeJSON(w, out)
}

func (s *Server) adminCreateOrg(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r)
	var req struct {
		Name string `json:"name"`
	}
	_ = decode(r, &req)
	if p.User == nil {
		badRequest(w, "an organization is made by a signed-in user (its first owner)")
		return
	}
	o, err := s.Identity.CreateOrg(req.Name, p.User.ID)
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	s.audit(r, p, o.ID, "org.create", o.Name, nil)
	writeJSON(w, o)
}

func (s *Server) adminSetOrg(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r)
	var req struct {
		Limits identity.Limits `json:"limits"`
	}
	if err := decode(r, &req); err != nil {
		badRequest(w, "body: "+err.Error())
		return
	}
	if err := s.Identity.SetLimits(r.PathValue("oid"), req.Limits); err != nil {
		badRequest(w, err.Error())
		return
	}
	s.audit(r, p, r.PathValue("oid"), "org.limits", r.PathValue("oid"), map[string]string{"live_sessions": strconv.Itoa(req.Limits.LiveSessions)})
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) adminDeleteOrg(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r)
	id := r.PathValue("oid")
	if l, err := s.Manager.Store.List(true); err == nil {
		for _, x := range l {
			if s.sessionOrg(x.Org) == id {
				writeError(w, http.StatusConflict, "close the organization's live sessions first")
				return
			}
		}
	}
	if err := s.Identity.DeleteOrg(id); err != nil {
		if errors.Is(err, identity.ErrNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		badRequest(w, err.Error())
		return
	}
	s.audit(r, p, id, "org.delete", id, nil)
	writeJSON(w, map[string]any{"ok": true})
}

// AdmitSession enforces an organization's limit of live sessions (called before a session is created).
func (s *Server) AdmitSession(org string) error {
	if org == "" {
		org = s.Identity.LegacyOrg()
		if org == "" && s.Identity.NeedsSetup() {
			return nil
		}
	}
	o, err := s.Identity.Org(org)
	if err != nil {
		return err
	}
	if o.Limits.LiveSessions <= 0 {
		return nil
	}
	n := 0
	l, err := s.Manager.Store.LiveForAdmission()
	if err != nil {
		return err
	}
	for _, x := range l {
		if s.sessionOrg(x.Org) == org {
			n++
		}
	}
	if n >= o.Limits.LiveSessions {
		return store.LimitError("your organization already has " + strconv.Itoa(n) + " live sessions, its limit: close one first")
	}
	return nil
}

// agentTools lists the MCP tools an agent with the caller's rights gets.
func (s *Server) agentTools(w http.ResponseWriter, r *http.Request) {
	if s.MCPServer == nil {
		writeJSON(w, []any{})
		return
	}
	writeJSON(w, s.MCPServer.Tools(r.Context(), mcp.Caller{P: principalOf(r), DefaultOrg: s.Identity.LegacyOrg()}))
}

func memberError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, identity.ErrNotFound):
		writeError(w, http.StatusNotFound, "not a member")
	case errors.Is(err, identity.ErrForbidden):
		writeError(w, http.StatusForbidden, "only an owner changes owners, and nobody gives a role above their own")
	default:
		badRequest(w, err.Error())
	}
}

func (s *Server) revokeViewer(r *http.Request, org, user string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), min(engineTimeout, 5*time.Second))
	defer cancel()
	if err := s.Manager.RevokeViewer(ctx, "user:"+user, func(id string) bool { return org == "" || s.sessionOrg(id) == org }); err != nil {
		s.log.Warn("revoking member links failed", "event", "live.revoke", "err", err.Error())
	}
}
