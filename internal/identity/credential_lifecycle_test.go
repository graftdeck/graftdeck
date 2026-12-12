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
