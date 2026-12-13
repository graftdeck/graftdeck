package identity

import (
	"errors"
	"testing"
	"time"
)

func TestInviteAcceptanceEnforcesExpiryAndOrganizationScopedRevocation(t *testing.T) {
	s := newStore(t)
	now := time.Now()
	s.Now = func() time.Time { return now }
	owner, o := setup(t, s)
	guest := createTestUser(t, s, "guest@example.com")
	other, err := s.CreateOrg("Other team", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	expiring, _, err := s.CreateInvite(o.ID, Developer, "", "", owner.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	revoked, inv, err := s.CreateInvite(o.ID, Viewer, "", "", owner.ID, 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeInvite(other.ID, inv.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("wrong organization revoked an invitation: %v", err)
	}
	if _, err := s.LookupInvite(revoked); err != nil {
		t.Fatalf("invite is no longer open after wrong-organization revoke: %v", err)
	}
	if err := s.RevokeInvite(o.ID, inv.ID); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	for name, raw := range map[string]string{"expired": expiring, "revoked": revoked} {
		if _, _, err := s.AcceptInvite(raw, guest.ID); !errors.Is(err, ErrExpired) {
			t.Errorf("accepting %s invitation: %v", name, err)
		}
	}
	if len(s.Invites(o.ID)) != 0 || s.RoleIn(o.ID, guest.ID) != "" {
		t.Fatal("dead invites are visible or granted membership")
	}
}

func TestInviteIssuerCannotGrantAHigherRole(t *testing.T) {
	s := newStore(t)
	_, o := setup(t, s)
	issuer := createTestUser(t, s, "admin@example.com")
	if err := s.AddMember(o.ID, issuer.ID, Admin); err != nil {
		t.Fatal(err)
	}
	if raw, _, err := s.CreateInvite(o.ID, Owner, "", "", issuer.ID, time.Hour); !errors.Is(err, ErrForbidden) || raw != "" {
		t.Fatalf("organization admin issued an owner invite: %v", err)
	}
	if len(s.Invites(o.ID)) != 0 {
		t.Fatal("failed issuance left an open invitation")
	}
	raw, _, err := s.CreateInvite(o.ID, Admin, "", "", issuer.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	guest := createTestUser(t, s, "guest@example.com")
	if _, got, err := s.AcceptInvite(raw, guest.ID); err != nil || got != Admin || s.RoleIn(o.ID, guest.ID) != Admin {
		t.Fatalf("admin invite: role %q, error %v", got, err)
	}
}

func TestTokenExpiryStartsAtTheExactDeadline(t *testing.T) {
	s := newStore(t)
	now := time.Now()
	s.Now = func() time.Time { return now }
	u, o := setup(t, s)
	raw, token, err := s.CreateToken(Agent, o.ID, u.ID, "Short job", Developer, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour - time.Nanosecond)
	if got, _, err := s.CheckToken(raw); err != nil || got.ID != token.ID {
		t.Fatalf("token before expiry = %q, %v", got.ID, err)
	}
	now = now.Add(time.Nanosecond)
	if _, _, err := s.CheckToken(raw); !errors.Is(err, ErrExpired) {
		t.Fatalf("token at expiry: %v", err)
	}
}

func TestTokenRevocationIsDurableAndIdempotent(t *testing.T) {
	s := newStore(t)
	now := time.Now()
	s.Now = func() time.Time { return now }
	u, o := setup(t, s)
	raw, token, err := s.CreateToken(Personal, o.ID, u.ID, "Laptop", Viewer, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CheckToken(raw); err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeToken(token.ID); err != nil {
		t.Fatal(err)
	}
	revoked := now
	now = now.Add(time.Minute)
	if err := s.RevokeToken(token.ID); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(s.Path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := reopened.Token(token.ID)
	if err != nil || got.Revoked == nil || !got.Revoked.Equal(revoked) {
		t.Fatalf("first revocation timestamp was lost: %v, %v", got.Revoked, err)
	}
	if _, _, err := reopened.CheckToken(raw); err == nil || len(reopened.Tokens(o.ID, Personal, u.ID)) != 0 {
		t.Fatalf("revoked token still authenticates or is listed: %v", err)
	}
	if err := reopened.RevokeToken("missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoke missing token: %v", err)
	}
}

func TestPersonalTokenCannotExceedCurrentMembership(t *testing.T) {
	s := newStore(t)
	_, o := setup(t, s)
	u := createTestUser(t, s, "developer@example.com")
	if err := s.AddMember(o.ID, u.ID, Developer); err != nil {
		t.Fatal(err)
	}
	if raw, _, err := s.CreateToken(Personal, o.ID, u.ID, "Laptop", Admin, time.Hour); !errors.Is(err, ErrForbidden) || raw != "" {
		t.Fatalf("developer minted an admin token: %v", err)
	}
	raw, _, err := s.CreateToken(Personal, o.ID, u.ID, "Laptop", Developer, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(o.ID, u.ID, Viewer); err != nil {
		t.Fatal(err)
	}
	token, user, err := s.CheckToken(raw)
	if err != nil {
		t.Fatal(err)
	}
	if p := s.ForToken(token, user); p.Role != Viewer || !p.Can(PermView) || p.Can(PermUse) {
		t.Fatalf("token kept developer access after demotion: %+v", p)
	}
}

// Holds follows the credential a principal was let in with, without its raw value: an agent token until it is revoked
// or expires; a personal token while its user keeps the role; an MCP sign-in across refreshes (each revokes the access
// token it replaces) until its grant is revoked. Lapses is the token's end, and a sign-in's grant end.
func TestHoldsFollowsTheCredential(t *testing.T) {
	s := newStore(t)
	now := time.Now()
	s.Now = func() time.Time { return now }
	owner, o := setup(t, s)
	_, agent, err := s.CreateToken(Agent, o.ID, owner.ID, "ci", Developer, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pa := s.ForToken(agent, nil)
	if !s.Holds(pa) || !pa.Lapses().Equal(*agent.Expires) {
		t.Fatalf("a new agent token: holds %v, lapses %v", s.Holds(pa), pa.Lapses())
	}
	now = now.Add(2 * time.Hour)
	if s.Holds(pa) {
		t.Fatal("an expired agent token holds")
	}
	now = now.Add(-2 * time.Hour)
	if err := s.RevokeToken(agent.ID); err != nil || s.Holds(pa) {
		t.Fatalf("a revoked agent token holds (%v)", err)
	}

	dev := createTestUser(t, s, "dev@example.com")
	if err := s.AddMember(o.ID, dev.ID, Developer); err != nil {
		t.Fatal(err)
	}
	_, personal, err := s.CreateToken(Personal, o.ID, dev.ID, "laptop", "", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pp := s.ForToken(personal, &dev)
	if !s.Holds(pp) {
		t.Fatal("a new personal token does not hold")
	}
	if err := s.AddMember(o.ID, dev.ID, Viewer); err != nil || s.Holds(pp) {
		t.Fatalf("a personal token holds after its user's role was lowered (%v)", err)
	}
	if err := s.AddMember(o.ID, dev.ID, Developer); err != nil || !s.Holds(pp) {
		t.Fatalf("a personal token does not hold with its user's role back (%v)", err)
	}
	if err := s.SetDisabled(dev.ID, true); err != nil || s.Holds(pp) {
		t.Fatalf("a disabled user's token holds (%v)", err)
	}
	if err := s.SetDisabled(dev.ID, false); err != nil {
		t.Fatal(err)
	}

	_, refresh, signIn, err := s.CreateOAuthToken(o.ID, dev.ID, "client-1", "Claude Code", "mcp", Developer, time.Hour, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	po := s.ForToken(signIn, &dev)
	if !s.Holds(po) || !po.Lapses().Equal(*signIn.RefreshExpires) {
		t.Fatalf("a sign-in: holds %v, lapses %v (want the grant's end %v)", s.Holds(po), po.Lapses(), *signIn.RefreshExpires)
	}
	now = now.Add(2 * time.Hour) // the access token has expired; the client refreshes it
	_, _, renewed, err := s.RefreshOAuth(refresh, "client-1", time.Hour, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Holds(po) {
		t.Fatal("a refresh ended the sign-in's grant")
	}
	// the refreshed token is the same principal to an MCP task (subject, organization, role), so it still finds it
	if pr := s.ForToken(renewed, &dev); pr.Subject() != po.Subject() || pr.Org != po.Org || pr.Role != po.Role || pr.InstanceAdmin != po.InstanceAdmin {
		t.Fatalf("after a refresh: %s %s %s, before: %s %s %s", pr.Subject(), pr.Org, pr.Role, po.Subject(), po.Org, po.Role)
	}
	if err := s.RevokeToken(renewed.ID); err != nil || s.Holds(po) {
		t.Fatalf("a revoked sign-in holds (%v)", err)
	}
	if !s.Holds(Local(o.ID, "stdio")) {
		t.Fatal("this machine does not hold")
	}
}
