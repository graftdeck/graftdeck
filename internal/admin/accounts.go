package admin

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/graftdeck/graftdeck/internal/identity"
)

type TokenView struct {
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

func (s *Service) ViewTokens(ts []identity.Token) []TokenView {
	out := []TokenView{}
	for _, t := range ts {
		v := TokenView{ID: t.ID, Kind: string(t.Kind), Label: t.Label, Role: t.Role, Created: t.Created, Expires: t.Expires, LastUsed: t.LastUsed, Client: t.Client}
		if u, err := s.Identity.User(t.User); err == nil {
			v.By = u.Email
		}
		out = append(out, v)
	}
	return out
}

// tokens: personal tokens of the caller, and the organization's agent tokens for those who manage them.
func (s *Service) Tokens(r Request) Result {
	p := r.Principal
	out := map[string]any{"personal": []TokenView{}, "agent": []TokenView{}, "may_manage_agents": p.Can(identity.PermTokens)}
	if p.Kind == "user" && p.User != nil {
		out["personal"] = s.ViewTokens(s.Identity.Tokens(p.Org, identity.Personal, p.User.ID))
	}
	if p.Can(identity.PermTokens) {
		out["agent"] = s.ViewTokens(s.Identity.Tokens(p.Org, identity.Agent, ""))
	}
	return success(out)
}

func (s *Service) RevokeToken(r Request) Result {
	p := r.Principal
	t, err := s.Identity.Token(r.PathValue("tid"))
	if err != nil || t.Org != p.Org && !p.InstanceAdmin {
		return problem(http.StatusNotFound, "no such token")
	}
	if t.Kind == identity.Personal && p.Token != nil && p.Token.Kind == identity.Personal {
		return problem(http.StatusForbidden, "sign in with a browser")
	}
	mine := t.Kind == identity.Personal && p.User != nil && t.User == p.User.ID
	if !mine && !p.Can(identity.PermTokens) {
		return problem(http.StatusForbidden, "only the token's owner or an organization admin revokes it")
	}
	if err := s.Identity.RevokeToken(t.ID); err != nil {
		return Failure(err)
	}
	s.audit(r, t.Org, "token.revoke", t.Label, map[string]string{"id": t.ID})
	return success(map[string]any{"ok": true})
}

// ---------- organization ----------

func (s *Service) OrgInfo(r Request) Result {
	p := r.Principal
	o, err := s.Identity.Org(p.Org)
	if err != nil {
		return Failure(err)
	}
	live := 0
	if l, err := s.Manager.Store.List(true); err == nil {
		for _, x := range l {
			if s.sessionOrg(x.Org) == o.ID {
				live++
			}
		}
	}
	return success(map[string]any{"org": o, "members": s.Identity.Members(o.ID), "live_sessions": live, "your_role": p.Role})
}

func (s *Service) RenameOrg(r Request) Result {
	p := r.Principal
	var req struct {
		Name string `json:"name"`
	}
	_ = r.decode(&req)
	if err := s.Identity.RenameOrg(p.Org, req.Name); err != nil {
		return badRequest(err.Error())
	}
	s.audit(r, p.Org, "org.rename", req.Name, nil)
	return success(map[string]any{"ok": true})
}

func (s *Service) SetMemberRole(r Request) Result {
	p := r.Principal
	var req struct {
		Role string `json:"role"`
	}
	_ = r.decode(&req)
	user, role := r.PathValue("uid"), identity.Role(req.Role)
	if !role.Valid() {
		return badRequest("invalid role")
	}
	cur, err := s.Identity.ChangeMember(p, user, role)
	if err != nil {
		return memberError(err)
	}
	if !role.AtLeast(cur) {
		s.RevokeViewer(r.Context, p.Org, user)
	}
	s.audit(r, p.Org, "member.role", user, map[string]string{"from": string(cur), "to": string(role)})
	return success(map[string]any{"ok": true})
}

func (s *Service) RemoveMember(r Request) Result {
	p := r.Principal
	user := r.PathValue("uid")
	cur, err := s.Identity.ChangeMember(p, user, "")
	if err != nil {
		return memberError(err)
	}
	s.RevokeViewer(r.Context, p.Org, user)
	s.audit(r, p.Org, "member.remove", user, map[string]string{"role": string(cur)})
	return success(map[string]any{"ok": true})
}

func (s *Service) Invites(r Request) Result {
	p := r.Principal
	out := []map[string]any{}
	for _, i := range s.Identity.Invites(p.Org) {
		by := i.By
		if u, err := s.Identity.User(i.By); err == nil {
			by = u.Email
		}
		out = append(out, map[string]any{"id": i.ID, "role": i.Role, "email": i.Email, "note": i.Note, "by": by, "created": i.Created, "expires": i.Expires})
	}
	return success(out)
}

func (s *Service) CreateInvite(r Request) Result {
	p := r.Principal
	var req struct {
		Role    string `json:"role"`
		Email   string `json:"email"`
		Note    string `json:"note"`
		TTLDays int    `json:"ttl_days"`
	}
	if err := r.decode(&req); err != nil {
		return badRequest("body: " + err.Error())
	}
	role := identity.Role(req.Role)
	if role == "" {
		role = identity.Developer
	}
	if !p.Role.AtLeast(role) && !p.InstanceAdmin || role == identity.Owner && !p.Can(identity.PermOrg) {
		return problem(http.StatusForbidden, "you cannot invite with a role above your own")
	}
	by := p.Subject()
	if p.User != nil {
		by = p.User.ID
	}
	raw, inv, err := s.Identity.CreateInvite(p.Org, role, req.Email, req.Note, by, time.Duration(req.TTLDays)*24*time.Hour)
	if err != nil {
		return badRequest(err.Error())
	}
	s.audit(r, p.Org, "invite.create", inv.ID, map[string]string{"role": string(role), "email": inv.Email})
	return success(map[string]any{"url": r.Base + "/#/invite/" + raw, "invite": map[string]any{"id": inv.ID, "role": inv.Role, "expires": inv.Expires}})
}

func (s *Service) RevokeInvite(r Request) Result {
	p := r.Principal
	if err := s.Identity.RevokeInvite(p.Org, r.PathValue("iid")); err != nil {
		return problem(http.StatusNotFound, err.Error())
	}
	s.audit(r, p.Org, "invite.revoke", r.PathValue("iid"), nil)
	return success(map[string]any{"ok": true})
}

func (s *Service) Users(r Request) Result {
	out := []map[string]any{}
	for _, u := range s.Identity.Users() {
		var orgs []map[string]any
		for _, o := range s.Identity.OrgsOf(u.ID) {
			orgs = append(orgs, map[string]any{"id": o.ID, "name": o.Name, "role": o.Role})
		}
		out = append(out, map[string]any{"id": u.ID, "email": u.Email, "name": u.Name, "instance_admin": u.InstanceAdmin,
			"disabled": u.Disabled, "created": u.Created, "last_login": u.LastLogin, "orgs": orgs})
	}
	return success(out)
}

// adminCreateUser makes an account without a password and returns a link that lets its person set one; with org and
// role it is also added to an organization.
func (s *Service) CreateUser(r Request) Result {
	var req struct {
		Email string `json:"email"`
		Name  string `json:"name"`
		Org   string `json:"org"`
		Role  string `json:"role"`
	}
	if err := r.decode(&req); err != nil {
		return badRequest("body: " + err.Error())
	}
	u, err := s.Identity.CreateUser(req.Email, req.Name, identity.Secret("tmp"))
	if err != nil {
		return badRequest(err.Error())
	}
	if req.Org != "" {
		role := identity.Role(req.Role)
		if role == "" {
			role = identity.Developer
		}
		if err := s.Identity.AddMember(req.Org, u.ID, role); err != nil {
			_ = s.Identity.DeleteUser(u.ID)
			return badRequest(err.Error())
		}
	}
	raw, err := s.Identity.CreateReset(u.ID)
	if err != nil {
		return Failure(err)
	}
	s.audit(r, req.Org, "user.create", u.Email, map[string]string{"role": req.Role})
	return success(map[string]any{"user": u.ID, "url": r.Base + "/#/reset/" + raw})
}

func (s *Service) UpdateUser(r Request) Result {
	id := r.PathValue("uid")
	var req struct {
		InstanceAdmin *bool `json:"instance_admin"`
		Disabled      *bool `json:"disabled"`
	}
	if err := r.decode(&req); err != nil {
		return badRequest("body: " + err.Error())
	}
	if req.InstanceAdmin != nil {
		if err := s.Identity.SetAdmin(id, *req.InstanceAdmin); err != nil {
			return badRequest(err.Error())
		}
		if !*req.InstanceAdmin {
			s.RevokeViewer(r.Context, "", id)
		}
		s.audit(r, "", "user.admin", id, map[string]string{"admin": strconv.FormatBool(*req.InstanceAdmin)})
	}
	if req.Disabled != nil {
		if err := s.Identity.SetDisabled(id, *req.Disabled); err != nil {
			return badRequest(err.Error())
		}
		if *req.Disabled {
			s.RevokeViewer(r.Context, "", id)
		}
		s.audit(r, "", "user.disable", id, map[string]string{"disabled": strconv.FormatBool(*req.Disabled)})
	}
	return success(map[string]any{"ok": true})
}

func (s *Service) ResetUser(r Request) Result {
	id := r.PathValue("uid")
	raw, err := s.Identity.CreateReset(id)
	if err != nil {
		return problem(http.StatusNotFound, err.Error())
	}
	s.audit(r, "", "user.reset_link", id, nil)
	return success(map[string]any{"url": r.Base + "/#/reset/" + raw})
}

func (s *Service) Orgs(r Request) Result {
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
	return success(out)
}

func (s *Service) CreateOrg(r Request) Result {
	p := r.Principal
	var req struct {
		Name string `json:"name"`
	}
	_ = r.decode(&req)
	if p.User == nil {
		return badRequest("an organization is made by a signed-in user (its first owner)")
	}
	o, err := s.Identity.CreateOrg(req.Name, p.User.ID)
	if err != nil {
		return badRequest(err.Error())
	}
	s.audit(r, o.ID, "org.create", o.Name, nil)
	return success(o)
}

func (s *Service) SetOrgLimits(r Request) Result {
	var req struct {
		Limits identity.Limits `json:"limits"`
	}
	if err := r.decode(&req); err != nil {
		return badRequest("body: " + err.Error())
	}
	if err := s.Identity.SetLimits(r.PathValue("oid"), req.Limits); err != nil {
		return badRequest(err.Error())
	}
	s.audit(r, r.PathValue("oid"), "org.limits", r.PathValue("oid"), map[string]string{"live_sessions": strconv.Itoa(req.Limits.LiveSessions)})
	return success(map[string]any{"ok": true})
}

func (s *Service) DeleteOrg(r Request) Result {
	id := r.PathValue("oid")
	if l, err := s.Manager.Store.List(true); err == nil {
		for _, x := range l {
			if s.sessionOrg(x.Org) == id {
				return problem(http.StatusConflict, "close the organization's live sessions first")
			}
		}
	}
	if err := s.Identity.DeleteOrg(id); err != nil {
		if errors.Is(err, identity.ErrNotFound) {
			return problem(http.StatusNotFound, err.Error())
		}
		return badRequest(err.Error())
	}
	s.audit(r, id, "org.delete", id, nil)
	return success(map[string]any{"ok": true})
}

func memberError(err error) Result {
	switch {
	case errors.Is(err, identity.ErrNotFound):
		return problem(http.StatusNotFound, "not a member")
	case errors.Is(err, identity.ErrForbidden):
		return problem(http.StatusForbidden, "only an owner changes owners, and nobody gives a role above their own")
	default:
		return badRequest(err.Error())
	}
}

func (s *Service) RevokeViewer(ctx context.Context, org, user string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), min(s.engineTimeout(), 5*time.Second))
	defer cancel()
	if err := s.Manager.RevokeViewer(ctx, "user:"+user, func(id string) bool { return org == "" || s.sessionOrg(id) == org }); err != nil {
		s.logger().Warn("revoking member links failed", "event", "live.revoke", "err", err.Error())
	}
}
