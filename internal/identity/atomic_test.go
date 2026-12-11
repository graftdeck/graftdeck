package identity

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"
)

func TestInviteAuthority(t *testing.T) {
	s := newStore(t)
	owner, o := setup(t, s)
	issuer, _ := s.CreateUser("admin@example.com", "Admin", "another strong password")
	guest, _ := s.CreateUser("guest@example.com", "Guest", "guest password")
	if err := s.AddMember(o.ID, issuer.ID, Owner); err != nil {
		t.Fatal(err)
	}
	raw, _, err := s.CreateInvite(o.ID, Owner, "", "", issuer.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetDisabled(issuer.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AcceptInvite(raw, guest.ID); err == nil {
		t.Fatal("disabled issuer granted owner")
	}
	if err := s.SetDisabled(issuer.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(o.ID, issuer.ID, Admin); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AcceptInvite(raw, guest.ID); err == nil {
		t.Error("admin granted owner")
	}
	for _, r := range []Role{Developer, ""} {
		s.AddMember(o.ID, issuer.ID, Admin)
		raw, _, err := s.CreateInvite(o.ID, Viewer, "", "", issuer.ID, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		if r == "" {
			s.RemoveMember(o.ID, issuer.ID)
		} else {
			s.AddMember(o.ID, issuer.ID, r)
		}
		if _, err := s.LookupInvite(raw); err == nil {
			t.Error("invite still open")
		}
		if _, _, err := s.AcceptInvite(raw, owner.ID); err == nil {
			t.Error("accepted revoked invite")
		}
	}
}

func TestResetSingleWinner(t *testing.T) {
	s := newStore(t)
	u, o := setup(t, s)
	raw, _ := s.CreateReset(u.ID)
	cookie, _ := s.StartSession(u.ID, o.ID, "", "")
	gate := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() { <-gate; _, err := s.UseReset(raw, "new secret password"); results <- err }()
	}
	close(gate)
	a, b := <-results, <-results
	if (a == nil) == (b == nil) || !errors.Is(errors.Join(a, b), ErrExpired) {
		t.Fatalf("reset results %v %v", a, b)
	}
	if _, _, err := s.Session(cookie); err == nil {
		t.Fatal("old browser still valid")
	}
}

func TestGrantReplayScope(t *testing.T) {
	s := newStore(t)
	u, o := setup(t, s)
	other, _ := s.CreateOrg("Other", u.ID)
	_, refresh, _, _ := s.CreateOAuthToken(o.ID, u.ID, "client", "App", "mcp", Developer, time.Hour, time.Hour)
	for _, org := range []string{o.ID, other.ID} {
		at, _, _, err := s.CreateOAuthToken(org, u.ID, "client", "App", "mcp", Developer, time.Hour, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if _, _, err := s.CheckToken(at); err != nil {
				t.Errorf("other grant in %s revoked: %v", org, err)
			}
		})
	}
	at, _, _, err := s.RefreshOAuth(refresh, "client", time.Hour, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.RefreshOAuth(refresh, "client", time.Hour, time.Hour); err == nil {
		t.Fatal("replay")
	}
	if _, _, err := s.CheckToken(at); err == nil {
		t.Fatal("rotated grant survived")
	}
}

func TestApprovedExpiry(t *testing.T) {
	s := newStore(t)
	u, o := setup(t, s)
	now := time.Now()
	s.Now = func() time.Time { return now }
	_, _, tok, err := s.CreateOAuthToken(o.ID, u.ID, "client", "App", "mcp", Developer, time.Hour, time.Minute)
	if err != nil || tok.Expires.Sub(tok.Created) != time.Minute {
		t.Fatal("approval exceeded", err)
	}
	if err := s.ImportToken(Token{Kind: Agent, Hash: Hash("old"), Org: o.ID}); err != nil {
		t.Fatal(err)
	}
	if ts := s.Tokens(o.ID, Agent, ""); len(ts) != 1 || ts[0].Expires == nil {
		t.Fatal("unbounded import")
	}
}

func TestUnknownCredentialsReadOnly(t *testing.T) {
	s := newStore(t)
	setup(t, s)
	if err := os.Remove(s.Path + ".lock"); err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(s.Path)
	if err := s.EndSession("absent"); err != nil {
		t.Error(err)
	}
	if _, _, _, err := s.RefreshOAuth("absent", "client", time.Hour, time.Hour); err == nil {
		t.Error("refreshed unknown token")
	}
	after, _ := os.Stat(s.Path)
	if _, err := os.Stat(s.Path + ".lock"); !os.IsNotExist(err) || !os.SameFile(before, after) {
		t.Fatal("unknown credentials caused writes")
	}
}

func TestFailedSaveIsInvisible(t *testing.T) {
	s := newStore(t)
	u, _ := setup(t, s)
	if err := os.Mkdir(s.Path+".tmp", 0700); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateUser(u.ID, "not saved"); err == nil {
		t.Fatal("expected failure")
	}
	if got, err := s.User(u.ID); err != nil || got.Name != u.Name {
		t.Fatal("uncommitted change visible", err)
	}
}

func TestVerifiedPasswordCannotOutliveReset(t *testing.T) {
	s := newStore(t)
	u, o := setup(t, s)
	verified, err := s.Authenticate(u.Email, "correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := s.CreateReset(u.ID)
	if _, err = s.UseReset(raw, "a different password"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.StartVerifiedSession(verified, o.ID, "", ""); !errors.Is(err, ErrBadLogin) {
		t.Fatalf("stale sign-in: %v", err)
	}
	if len(s.SessionsOf(u.ID)) != 0 {
		t.Fatal("old verification created a session")
	}
}

func TestMemberChangeRechecksRoles(t *testing.T) {
	s := newStore(t)
	owner, o := setup(t, s)
	admin, _ := s.CreateUser("member@example.org", "member", "member password")
	dev, _ := s.CreateUser("dev@example.org", "dev", "developer password")
	s.AddMember(o.ID, admin.ID, Admin)
	s.AddMember(o.ID, dev.ID, Developer)
	p := s.ForUser(admin, o.ID)
	if err := s.AddMember(o.ID, admin.ID, Viewer); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ChangeMember(p, dev.ID, Admin); !errors.Is(err, ErrForbidden) {
		t.Error("demoted admin changed member", err)
	}
	s.AddMember(o.ID, admin.ID, Admin)
	s.AddMember(o.ID, dev.ID, Owner)
	if _, err := s.ChangeMember(p, dev.ID, ""); !errors.Is(err, ErrForbidden) {
		t.Error("admin removed new owner", err)
	}
	if err := s.RemoveMember(o.ID, dev.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ChangeMember(s.ForUser(owner, o.ID), dev.ID, Viewer); !errors.Is(err, ErrNotFound) || s.RoleIn(o.ID, dev.ID) != "" {
		t.Error("former member re-added", err)
	}
}

func TestIdentityMigrationPersists(t *testing.T) {
	s := newStore(t)
	if _, err := os.Stat(s.Path); !os.IsNotExist(err) {
		t.Fatal("created empty file", err)
	}
	var log bytes.Buffer
	old := slog.Default()
	defer slog.SetDefault(old)
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	doc := `{"version":1,"orgs":[{"id":"other","created":"2026-02-01T00:00:00Z"},{"id":"first","created":"2026-01-01T00:00:00Z"}],"tokens":[{"id":"old","kind":"agent","org":"other"}]}`
	if err := os.WriteFile(s.Path, []byte(doc), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := OpenWithLimits(s.Path, time.Hour, 1)
	if err != nil || s.LegacyOrg() != "first" {
		t.Fatal("missing first organization", err)
	}
	token, err := s.Token("old")
	if err != nil || token.Expires == nil || time.Until(*token.Expires) > time.Hour || time.Until(*token.Expires) < 59*time.Minute {
		t.Fatal("bad migration lifetime", err)
	}
	if !strings.Contains(log.String(), "count=1") || !strings.Contains(log.String(), token.Expires.UTC().Format(time.RFC3339)) {
		t.Fatal(log.String())
	}
	log.Reset()
	if err = s.DeleteOrg("first"); err != nil {
		t.Fatal(err)
	}
	s, err = Open(s.Path)
	if err != nil {
		t.Fatal(err)
	}
	same, _ := s.Token("old")
	if log.Len() != 0 || s.LegacyOrg() != "" || same.Expires == nil || !same.Expires.Equal(*token.Expires) {
		t.Fatal("migration repeated")
	}
}

func TestPasswordCheckCapacity(t *testing.T) {
	s := newStore(t)
	u, _ := setup(t, s)
	for range cap(s.checks) {
		s.checks <- struct{}{}
	}
	if _, err := s.Authenticate(u.Email, "correct horse battery"); err == nil {
		t.Fatal("password queue exceeded")
	}
	<-s.checks
	if _, err := s.Authenticate(u.Email, "correct horse battery"); err != nil {
		t.Fatal(err)
	}
}

func TestInviteIssuerTypes(t *testing.T) {
	s := newStore(t)
	root, _ := setup(t, s)
	other, _ := s.CreateUser("other@example.org", "Other", "strong password")
	org, _ := s.CreateOrg("Other", other.ID)
	guest, _ := s.CreateUser("guest@example.org", "Guest", "another password")
	_, token, err := s.CreateToken(Agent, org.ID, "", "team", Admin, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for _, issuer := range []string{root.ID, "local", "token:" + token.ID} {
		raw, _, err := s.CreateInvite(org.ID, Developer, "", "", issuer, time.Hour)
		if err != nil {
			t.Fatal(issuer, err)
		}
		if _, _, err = s.AcceptInvite(raw, guest.ID); err != nil {
			t.Fatal(issuer, err)
		}
	}
	for _, issuer := range []string{"", "unknown", "token:" + token.ID} {
		if _, _, err := s.CreateInvite(org.ID, Owner, "", "", issuer, time.Hour); !errors.Is(err, ErrForbidden) {
			t.Error("issuer granted owner", issuer, err)
		}
	}
	raw, _, err := s.CreateInvite(org.ID, Admin, "", "", "token:"+token.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RevokeToken(token.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.AcceptInvite(raw, guest.ID); !errors.Is(err, ErrForbidden) {
		t.Fatal("revoked issuer", err)
	}
	if _, err := s.ChangeMember(s.ForUser(root, org.ID), guest.ID, Admin); err != nil {
		t.Error(err)
	}
}
