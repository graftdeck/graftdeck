package panel

import (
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
	if p.Org == "" { // the setup key before the first account: a token belongs to an organization
		writeError(w, http.StatusConflict, identity.ErrNoOrgYet.Error())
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
	writeJSON(w, map[string]any{"token": raw, "record": s.adminService().ViewTokens([]identity.Token{t})[0]})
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

// AdmitSession checks the organization's admitted sessions, including devices still being released.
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

func (s *Server) revokeViewer(r *http.Request, org, user string) {
	s.adminService().RevokeViewer(r.Context(), org, user)
}
