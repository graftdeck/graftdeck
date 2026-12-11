package identity

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func init() { TestIterations = 1000 }

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "identity.json"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func setup(t *testing.T, s *Store) (User, Org) {
	t.Helper()
	u, o, err := s.Setup("Owner@Example.com", "Owner", "correct horse battery", "Team")
	if err != nil {
		t.Fatal(err)
	}
	return u, o
}

func TestPasswordHashAndCheck(t *testing.T) {
	h, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "pbkdf2-sha256$1000$") || !VerifyPassword(h, "correct horse battery") || VerifyPassword(h, "correct horse batterz") {
		t.Fatalf("hash %q", h)
	}
	for _, bad := range []string{"", "x$y", "pbkdf2-sha256$abc$AA$AA", "bcrypt$1$AA$AA"} {
		if VerifyPassword(bad, "anything") {
			t.Fatalf("%q matched", bad)
		}
	}
	for pw, ok := range map[string]bool{"short": false, "aaaaaaaaaaaa": false, "a@b.co.uk.x": true, "owner@example.com": false} {
		if err := CheckPassword(pw, "owner@example.com"); (err == nil) != ok {
			t.Fatalf("CheckPassword(%q) = %v", pw, err)
		}
	}
	// the stored hash never contains the password
	if strings.Contains(h, "horse") {
		t.Fatal(h)
	}
}

func TestSetupOnceAndLogin(t *testing.T) {
	s := newStore(t)
	if !s.NeedsSetup() {
		t.Fatal("new store needs setup")
	}
	u, o := setup(t, s)
	if u.Email != "owner@example.com" || !u.InstanceAdmin || s.RoleIn(o.ID, u.ID) != Owner || s.NeedsSetup() {
		t.Fatalf("%+v %+v", u, o)
	}
	if _, _, err := s.Setup("b@example.com", "B", "another password1", "X"); !errors.Is(err, ErrSetupDone) {
		t.Fatalf("second setup: %v", err)
	}
	if _, err := s.Authenticate("OWNER@example.com ", "correct horse battery"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate("owner@example.com", "wrong password!"); !errors.Is(err, ErrBadLogin) {
		t.Fatal(err)
	}
	if _, err := s.Authenticate("nobody@example.com", "correct horse battery"); !errors.Is(err, ErrBadLogin) {
		t.Fatal(err)
	}
	fi, err := os.Stat(s.Path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("identity file mode %v %v", fi.Mode(), err)
	}
	b, _ := os.ReadFile(s.Path)
	if strings.Contains(string(b), "correct horse") {
		t.Fatal("password stored in clear")
	}
}

func TestSessionsSwitchAndDisable(t *testing.T) {
	s := newStore(t)
	u, o := setup(t, s)
	o2, err := s.CreateOrg("Second", u.ID)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := s.StartSession(u.ID, o.ID, "127.0.0.1", "test")
	if err != nil {
		t.Fatal(err)
	}
	w, uu, err := s.Session(raw)
	if err != nil || uu.ID != u.ID || w.Org != o.ID {
		t.Fatalf("%v %+v", err, w)
	}
	if err := s.SwitchOrg(raw, o2.ID); err != nil {
		t.Fatal(err)
	}
	if w, _, _ := s.Session(raw); w.Org != o2.ID {
		t.Fatalf("switch: %+v", w)
	}
	other, _ := s.CreateUser("dev@example.com", "Dev", "developer password")
	if err := s.SwitchOrg(raw, "o_nope"); err == nil {
		t.Fatal("switched to an org the user is not in")
	}
	r2, _ := s.StartSession(other.ID, "", "", "")
	if err := s.SetDisabled(other.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Session(r2); err == nil {
		t.Fatal("disabled user's session still valid")
	}
	if _, err := s.Authenticate("dev@example.com", "developer password"); !errors.Is(err, ErrUserDisabled) {
		t.Fatal(err)
	}
	// the last admin can be neither disabled nor demoted
	if err := s.SetDisabled(u.ID, true); err == nil {
		t.Fatal("disabled the last admin")
	}
	if err := s.SetAdmin(u.ID, false); err == nil {
		t.Fatal("demoted the last admin")
	}
	if err := s.EndSession(raw); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Session(raw); err == nil {
		t.Fatal("ended session still valid")
	}
	// an expired session is refused
	s.Now = func() time.Time { return time.Now().Add(-SessionTTL - time.Hour) }
	old, _ := s.StartSession(u.ID, o.ID, "", "")
	s.Now = time.Now
	if _, _, err := s.Session(old); !errors.Is(err, ErrExpired) {
		t.Fatalf("expired session: %v", err)
	}
}

func TestMembersRolesAndLastOwner(t *testing.T) {
	s := newStore(t)
	u, o := setup(t, s)
	d, _ := s.CreateUser("dev@example.com", "Dev", "developer password")
	if err := s.AddMember(o.ID, d.ID, Developer); err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(o.ID, d.ID, "boss"); err == nil {
		t.Fatal("unknown role accepted")
	}
	if err := s.AddMember(o.ID, u.ID, Admin); !errors.Is(err, ErrLastOwner) {
		t.Fatalf("demoting the last owner: %v", err)
	}
	if err := s.RemoveMember(o.ID, u.ID); !errors.Is(err, ErrLastOwner) {
		t.Fatalf("removing the last owner: %v", err)
	}
	if err := s.AddMember(o.ID, d.ID, Owner); err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(o.ID, u.ID, Admin); err != nil {
		t.Fatalf("with two owners one may step down: %v", err)
	}
	ms := s.Members(o.ID)
	if len(ms) != 2 || ms[0].Role != Admin || ms[1].Role != Owner {
		t.Fatalf("%+v", ms)
	}
	if !Admin.AtLeast(Developer) || Viewer.AtLeast(Developer) || Role("x").AtLeast(Viewer) {
		t.Fatal("role order")
	}
	if err := s.DeleteUser(d.ID); !errors.Is(err, ErrLastOwner) {
		t.Fatalf("deleting the only owner: %v", err)
	}
}

func TestInvites(t *testing.T) {
	s := newStore(t)
	u, o := setup(t, s)
	raw, inv, err := s.CreateInvite(o.ID, Developer, "", "for Ali", u.ID, 0)
	if err != nil || !strings.HasPrefix(raw, "gdi_") || inv.Expires.Sub(inv.Created) != 7*24*time.Hour {
		t.Fatalf("%v %+v", err, inv)
	}
	info, err := s.LookupInvite(raw)
	if err != nil || info.OrgName != "Team" || info.Role != Developer || info.By != "Owner" {
		t.Fatalf("%v %+v", err, info)
	}
	friend, _ := s.CreateUser("friend@example.com", "Ali", "friend password")
	if _, role, err := s.AcceptInvite(raw, friend.ID); err != nil || role != Developer || s.RoleIn(o.ID, friend.ID) != Developer {
		t.Fatalf("%v %v", err, role)
	}
	if _, _, err := s.AcceptInvite(raw, friend.ID); !errors.Is(err, ErrExpired) {
		t.Fatalf("used twice: %v", err)
	}
	// an invitation for a named address refuses another account
	raw2, _, _ := s.CreateInvite(o.ID, Viewer, "someone@example.com", "", u.ID, time.Hour)
	if _, _, err := s.AcceptInvite(raw2, friend.ID); err == nil || !strings.Contains(err.Error(), "someone@example.com") {
		t.Fatalf("wrong account accepted: %v", err)
	}
	// a lower role never lowers an existing member
	raw3, _, _ := s.CreateInvite(o.ID, Viewer, "", "", u.ID, time.Hour)
	if _, role, err := s.AcceptInvite(raw3, friend.ID); err != nil || role != Developer {
		t.Fatalf("%v %v", err, role)
	}
	// revoked and expired invitations are refused
	raw4, inv4, _ := s.CreateInvite(o.ID, Viewer, "", "", u.ID, time.Hour)
	_ = s.RevokeInvite(o.ID, inv4.ID)
	if _, err := s.LookupInvite(raw4); err == nil {
		t.Fatal("revoked invitation found")
	}
	s.Now = func() time.Time { return time.Now().Add(-2 * time.Hour) }
	raw5, _, _ := s.CreateInvite(o.ID, Viewer, "", "", u.ID, time.Hour)
	s.Now = time.Now
	if _, err := s.LookupInvite(raw5); !errors.Is(err, ErrExpired) {
		t.Fatalf("expired: %v", err)
	}
	if len(s.Invites(o.ID)) != 1 { // only raw2 is still open
		t.Fatalf("%+v", s.Invites(o.ID))
	}
}

func TestTokens(t *testing.T) {
	s := newStore(t)
	u, o := setup(t, s)
	raw, tk, err := s.CreateToken(Agent, o.ID, u.ID, "ci-bot", "", 0)
	if err != nil || tk.Role != Developer || !strings.HasPrefix(raw, "gdk_") {
		t.Fatalf("%v %+v", err, tk)
	}
	got, user, err := s.CheckToken(raw)
	if err != nil || got.ID != tk.ID || user != nil {
		t.Fatalf("%v %+v", err, got)
	}
	if _, _, err := s.CreateToken(Agent, o.ID, u.ID, "x", Owner, 0); err == nil {
		t.Fatal("owner token made")
	}
	praw, _, _ := s.CreateToken(Personal, o.ID, u.ID, "laptop", "", time.Hour)
	if _, user, err := s.CheckToken(praw); err != nil || user == nil || user.ID != u.ID {
		t.Fatalf("personal: %v", err)
	}
	if err := s.RevokeToken(tk.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CheckToken(raw); err == nil {
		t.Fatal("revoked token accepted")
	}
	if _, _, err := s.CheckToken("gdk_nope"); err == nil {
		t.Fatal("unknown token accepted")
	}
	if len(s.Tokens(o.ID, Agent, "")) != 0 || len(s.Tokens(o.ID, Personal, u.ID)) != 1 {
		t.Fatal("token lists")
	}
	if _, _, err := s.CreateToken(Agent, o.ID, u.ID, "long", Developer, 2*MaxTokenTTL); err == nil {
		t.Fatal("over-long token made")
	}
}

func TestResetAndDelete(t *testing.T) {
	s := newStore(t)
	u, o := setup(t, s)
	d, _ := s.CreateUser("dev@example.com", "Dev", "developer password")
	_ = s.AddMember(o.ID, d.ID, Developer)
	sess, _ := s.StartSession(d.ID, o.ID, "", "")
	raw, err := s.CreateReset(d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UseReset(raw, "short"); err == nil {
		t.Fatal("short password set")
	}
	if _, err := s.UseReset(raw, "a brand new password"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Session(sess); err == nil {
		t.Fatal("old session survived a reset")
	}
	if _, err := s.Authenticate("dev@example.com", "a brand new password"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UseReset(raw, "another new password"); err == nil {
		t.Fatal("reset link used twice")
	}
	if err := s.DeleteUser(d.ID); err != nil {
		t.Fatal(err)
	}
	if s.RoleIn(o.ID, d.ID) != "" {
		t.Fatal("membership survived")
	}
	if err := s.DeleteUser(u.ID); err == nil {
		t.Fatal("deleted the last admin")
	}
}

// Two stores on one file (the server and a command) see each other's changes and never lose one.
func TestTwoWritersOneFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "identity.json")
	a, _ := Open(p)
	b, _ := Open(p)
	u, o, err := a.Setup("owner@example.com", "Owner", "correct horse battery", "Team")
	if err != nil {
		t.Fatal(err)
	}
	if b.NeedsSetup() {
		t.Fatal("second store did not see the setup")
	}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			st := a
			if i%2 == 1 {
				st = b
			}
			if _, _, err := st.CreateToken(Agent, o.ID, u.ID, "t", Developer, 0); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	if n := len(a.Tokens(o.ID, Agent, "")); n != 20 {
		t.Fatalf("%d tokens, want 20", n)
	}
}

func TestPrincipals(t *testing.T) {
	s := newStore(t)
	u, o := setup(t, s)
	dev, _ := s.CreateUser("dev@example.com", "Dev", "developer password")
	view, _ := s.CreateUser("view@example.com", "View", "viewer password1")
	_ = s.AddMember(o.ID, dev.ID, Developer)
	_ = s.AddMember(o.ID, view.ID, Viewer)
	o2, _ := s.CreateOrg("Other", u.ID)

	pd := s.ForUser(dev, o.ID)
	pv := s.ForUser(view, o.ID)
	po := s.ForUser(u, o.ID)
	if !pd.Can(PermUse) || pd.Can(PermManage) || pd.Can(PermInstance) || pd.Subject() != "user:"+dev.ID || pd.ActorKind() != "human" {
		t.Fatalf("developer %+v", pd)
	}
	if pv.Can(PermUse) || !pv.Can(PermView) {
		t.Fatalf("viewer %+v", pv)
	}
	if !po.Can(PermInstance) || !po.Can(PermOrg) {
		t.Fatalf("owner %+v", po)
	}
	// a user outside an organization has nothing there
	if p := s.ForUser(dev, o2.ID); p.Org != "" || p.Can(PermView) {
		t.Fatalf("non-member %+v", p)
	}
	mine, others := pd.Subject(), "user:"+u.ID
	cases := []struct {
		p       Principal
		org     string
		owner   string
		control bool
		want    bool
	}{
		{pd, o.ID, mine, true, true},    // own session
		{pd, o.ID, others, true, false}, // someone else's: watch only
		{pd, o.ID, others, false, true}, //
		{pv, o.ID, mine, true, false},   // viewers never drive
		{pv, o.ID, others, false, true}, //
		{pd, o2.ID, mine, false, false}, // other organization
		{po, o2.ID, "x", true, true},    // instance admin everywhere
	}
	for i, c := range cases {
		if got := c.p.CanSession(c.org, c.owner, c.control); got != c.want {
			t.Errorf("case %d: got %v", i, got)
		}
	}
	// agent tokens carry their own role; personal tokens their user's, capped
	_, at, _ := s.CreateToken(Agent, o.ID, u.ID, "bot", Viewer, 0)
	pa := s.ForToken(at, nil)
	if pa.Can(PermUse) || !pa.Can(PermView) || pa.Subject() != "token:"+at.ID || pa.ActorKind() != "agent" || pa.Name() != "bot" {
		t.Fatalf("agent token %+v", pa)
	}
	_, pt, _ := s.CreateToken(Personal, o.ID, u.ID, "laptop", Developer, 0)
	pp := s.ForToken(pt, &u)
	if pp.InstanceAdmin || pp.Can(PermManage) || !pp.Can(PermUse) || pp.Subject() != "user:"+u.ID {
		t.Fatalf("capped personal token %+v", pp)
	}
	_, pt2, _ := s.CreateToken(Personal, o.ID, dev.ID, "laptop", "", 0)
	if p := s.ForToken(pt2, &dev); p.Role != Developer || p.InstanceAdmin {
		t.Fatalf("personal token %+v", p)
	}
	if l := Local(o.ID, "stdio"); !l.Can(PermInstance) || l.Subject() != "local" {
		t.Fatalf("local %+v", l)
	}
	// before any organization exists, this machine's key still sees and manages everything
	if l := Local("", "setup-key"); !l.Can(PermView) || !l.Can(PermManage) || !l.CanSession("", "x", true) {
		t.Fatalf("local before setup %+v", l)
	}
}
