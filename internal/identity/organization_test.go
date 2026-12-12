package identity

import (
	"errors"
	"slices"
	"testing"
	"time"
)

func TestOrganizationDirectoryOrdersAndScopesMemberships(t *testing.T) {
	s := newStore(t)
	if got := s.FirstOrg(); got != "" {
		t.Fatalf("first organization in empty store: %q", got)
	}
	now := time.Now()
	s.Now = func() time.Time { return now }
	owner, later := setup(t, s)
	member := createTestUser(t, s, "member@example.com")
	now = now.Add(-time.Hour)
	earlier, err := s.CreateOrg("Earlier team", member.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(earlier.ID, owner.ID, Viewer); err != nil {
		t.Fatal(err)
	}
	orgs := s.Orgs()
	if len(orgs) != 2 || orgs[0].ID != earlier.ID || orgs[1].ID != later.ID || s.FirstOrg() != earlier.ID {
		t.Fatalf("organization directory: %+v", orgs)
	}
	for _, tc := range []struct {
		user string
		want []OrgRole
	}{
		{owner.ID, []OrgRole{{Org: earlier, Role: Viewer}, {Org: later, Role: Owner}}},
		{member.ID, []OrgRole{{Org: earlier, Role: Owner}}},
		{"missing", nil},
	} {
		got := s.OrgsOf(tc.user)
		if !slices.EqualFunc(got, tc.want, func(a, b OrgRole) bool {
			return a.ID == b.ID && a.Name == b.Name && a.Role == b.Role
		}) {
			t.Errorf("organizations of %s = %+v, want %+v", tc.user, got, tc.want)
		}
	}
}

func TestRenameOrgUpdatesLookupWithoutChangingMembership(t *testing.T) {
	s := newStore(t)
	u, o := setup(t, s)
	if err := s.RenameOrg(o.ID, " \t "); err == nil {
		t.Fatal("accepted blank organization name")
	}
	if got, err := s.Org(o.ID); err != nil || got.Name != o.Name {
		t.Fatalf("failed rename changed the organization: %+v, %v", got, err)
	}
	if err := s.RenameOrg(o.ID, "  New\t Team  "); err != nil {
		t.Fatal(err)
	}
	got, err := s.Org(o.ID)
	if err != nil || got.Name != "New Team" || !got.Created.Equal(o.Created) || s.RoleIn(o.ID, u.ID) != Owner {
		t.Fatalf("renamed organization: %+v, %v", got, err)
	}
	if err := s.RenameOrg("missing", "New name"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rename missing organization: %v", err)
	}
	if _, err := s.Org("missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("lookup missing organization: %v", err)
	}
}

func TestForceOrgMovesOnlyTheSelectedAdminBrowser(t *testing.T) {
	s := newStore(t)
	u, o := setup(t, s)
	other := createTestUser(t, s, "other@example.com")
	target, err := s.CreateOrg("Other team", other.ID)
	if err != nil {
		t.Fatal(err)
	}
	raw, keep := browserCookie(t, s, u, o), browserCookie(t, s, u, o)
	if err := s.SwitchOrg(raw, target.ID); err == nil {
		t.Fatal("normal switch allowed a non-member")
	}
	if err := s.ForceOrg(raw, target.ID); err != nil {
		t.Fatal(err)
	}
	for cookie, want := range map[string]string{raw: target.ID, keep: o.ID} {
		if w, got, err := s.Session(cookie); err != nil || got.ID != u.ID || w.Org != want {
			t.Fatalf("browser has organization %q, want %q, error %v", w.Org, want, err)
		}
	}
	if err := s.ForceOrg("missing", target.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown browser: %v", err)
	}
}

func TestDeleteOrgRemovesAccessAndPreservesOtherOrganizations(t *testing.T) {
	s := newStore(t)
	u, legacy := setup(t, s)
	keep, err := s.CreateOrg("Keep team", u.ID)
	if err != nil {
		t.Fatal(err)
	}
	cookie := browserCookie(t, s, u, legacy)
	invite, _, err := s.CreateInvite(legacy.ID, Viewer, "", "", u.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := s.CreateToken(Agent, legacy.ID, u.ID, "CI", Developer, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	survivor, _, err := s.CreateToken(Agent, keep.ID, u.ID, "Other CI", Developer, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteOrg(legacy.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Org(legacy.ID); !errors.Is(err, ErrNotFound) || s.RoleIn(legacy.ID, u.ID) != "" {
		t.Fatalf("deleted organization or membership remains: %v", err)
	}
	if _, err := s.LookupInvite(invite); !errors.Is(err, ErrExpired) {
		t.Fatalf("deleted organization's invite still works: %v", err)
	}
	if _, _, err := s.CheckToken(token); err == nil {
		t.Fatal("deleted organization's token still works")
	}
	if _, _, err := s.CheckToken(survivor); err != nil {
		t.Fatalf("unrelated token lost access: %v", err)
	}
	if w, _, err := s.Session(cookie); err != nil || w.Org != "" {
		t.Fatalf("browser should remain signed in with no active organization: %q, %v", w.Org, err)
	}
	if s.LegacyOrg() != "" || s.FirstOrg() != keep.ID {
		t.Fatal("legacy data was assigned to the remaining team")
	}
	if err := s.DeleteOrg(keep.ID); err == nil {
		t.Fatal("deleted the last organization")
	}
}

func TestOrganizationPermissionThresholds(t *testing.T) {
	s := newStore(t)
	_, o := setup(t, s)
	u := createTestUser(t, s, "member@example.com")
	for _, tc := range []struct {
		role Role
		want []Perm
	}{
		{"", []Perm{PermPublic, PermSignedIn}},
		{Viewer, []Perm{PermPublic, PermSignedIn, PermView}},
		{Developer, []Perm{PermPublic, PermSignedIn, PermView, PermUse}},
		{Admin, []Perm{PermPublic, PermSignedIn, PermView, PermUse, PermManage, PermMembers, PermTokens}},
		{Owner, []Perm{PermPublic, PermSignedIn, PermView, PermUse, PermManage, PermMembers, PermTokens, PermOrg}},
	} {
		if tc.role != "" {
			if err := s.AddMember(o.ID, u.ID, tc.role); err != nil {
				t.Fatal(err)
			}
		}
		p := s.ForUser(u, o.ID)
		for perm := PermPublic; perm <= PermInstance; perm++ {
			if want := slices.Contains(tc.want, perm); p.Can(perm) != want {
				t.Errorf("role %q: Can(%s) = %t, want %t", tc.role, perm, !want, want)
			}
		}
	}
}
