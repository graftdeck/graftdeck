package identity

import (
	"errors"
	"slices"
	"testing"
	"time"
)

func createTestUser(t *testing.T, s *Store, email string) User {
	t.Helper()
	u, err := s.CreateUser(email, "Colleague", "another strong password")
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func browserCookie(t *testing.T, s *Store, u User, org Org) string {
	t.Helper()
	raw, err := s.StartSession(u.ID, org.ID, "", "test browser")
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestUsersListByCreationAndFindNormalizedEmail(t *testing.T) {
	s := newStore(t)
	now := time.Now()
	s.Now = func() time.Time { return now }
	owner, _ := setup(t, s)
	now = now.Add(-time.Hour)
	early := createTestUser(t, s, "early@example.com")
	users := s.Users()
	if len(users) != 2 || users[0].ID != early.ID || users[1].ID != owner.ID {
		t.Fatalf("user directory is not ordered by creation: %+v", users)
	}
	if u, err := s.UserByEmail(" EARLY@Example.COM "); err != nil || u.ID != early.ID {
		t.Fatalf("normalized email lookup = %q, %v", u.ID, err)
	}
	if _, err := s.UserByEmail("missing@example.com"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown email: %v", err)
	}
}

func TestSetPasswordKeepsOnlyTheSelectedBrowserForThatUser(t *testing.T) {
	s := newStore(t)
	u, o := setup(t, s)
	other := createTestUser(t, s, "colleague@example.com")
	keep, old, unrelated := browserCookie(t, s, u, o), browserCookie(t, s, u, o), browserCookie(t, s, other, o)
	if err := s.SetPassword(u.ID, "weak", Hash(keep)); err == nil {
		t.Fatal("accepted weak password")
	}
	if _, _, err := s.Session(old); err != nil {
		t.Fatalf("invalid password change signed out a browser: %v", err)
	}
	if err := s.SetPassword(u.ID, "a new long password", Hash(keep)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(u.Email, "correct horse battery"); !errors.Is(err, ErrBadLogin) {
		t.Fatalf("old password login: %v", err)
	}
	if got, err := s.Authenticate(u.Email, "a new long password"); err != nil || got.ID != u.ID {
		t.Fatalf("new password login = %q, %v", got.ID, err)
	}
	if _, _, err := s.Session(old); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other browser still signed in: %v", err)
	}
	for raw, want := range map[string]string{keep: u.ID, unrelated: other.ID} {
		if _, got, err := s.Session(raw); err != nil || got.ID != want {
			t.Fatalf("preserved browser: user %q, want %q, error %v", got.ID, want, err)
		}
	}
	if err := s.SetPassword("missing", "a new long password", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("changing a missing account: %v", err)
	}
}

func TestEndSessionByPrefixIsScopedToTheSelectedUserAndBrowser(t *testing.T) {
	s := newStore(t)
	u, o := setup(t, s)
	other := createTestUser(t, s, "colleague@example.com")
	raw, keep := browserCookie(t, s, u, o), browserCookie(t, s, u, o)
	sessions := s.SessionsOf(u.ID)
	if len(sessions) != 2 {
		t.Fatalf("want two signed-in browsers, got %d", len(sessions))
	}
	idx := slices.IndexFunc(sessions, func(w WebSession) bool { return w.Hash == Hash(raw) })
	if idx < 0 {
		t.Fatal("new browser missing from session list")
	}
	prefix := sessions[idx].Hash[:12]
	for _, tc := range []struct{ user, prefix string }{{other.ID, prefix}, {u.ID, prefix[:11]}} {
		if err := s.EndSessionByPrefix(tc.user, tc.prefix); !errors.Is(err, ErrNotFound) {
			t.Fatalf("sign-out accepted another user or short ID: %v", err)
		}
	}
	if _, _, err := s.Session(raw); err != nil {
		t.Fatalf("invalid request signed out the browser: %v", err)
	}
	if err := s.EndSessionByPrefix(u.ID, prefix); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Session(raw); !errors.Is(err, ErrNotFound) {
		t.Fatalf("selected browser still signed in: %v", err)
	}
	if _, _, err := s.Session(keep); err != nil {
		t.Fatalf("second browser lost its session: %v", err)
	}
	if err := s.EndSessionByPrefix(u.ID, prefix); !errors.Is(err, ErrNotFound) {
		t.Fatalf("repeat sign-out: %v", err)
	}
}

func TestExpiredResetLeavesPasswordAndBrowserUsable(t *testing.T) {
	s := newStore(t)
	now := time.Now()
	s.Now = func() time.Time { return now }
	u, o := setup(t, s)
	cookie := browserCookie(t, s, u, o)
	raw, err := s.CreateReset(u.ID)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(24*time.Hour - time.Nanosecond)
	if got, err := s.ResetUser(raw); err != nil || got.ID != u.ID {
		t.Fatalf("reset before expiry = %q, %v", got.ID, err)
	}
	now = now.Add(time.Nanosecond)
	if _, err := s.UseReset(raw, "a different password"); !errors.Is(err, ErrExpired) {
		t.Fatalf("reset at expiry: %v", err)
	}
	if _, err := s.Authenticate(u.Email, "correct horse battery"); err != nil {
		t.Fatalf("password changed by expired reset: %v", err)
	}
	if _, _, err := s.Session(cookie); err != nil {
		t.Fatalf("expired reset signed out the browser: %v", err)
	}
}
