package identity

import (
	"testing"
	"time"
)

// A refresh renews an agent's tokens within the period the person approved, never past its end (before, every refresh
// granted the installation's maximum again, so an approved "1 day" never ended while the agent kept refreshing).
func TestRefreshNeverExtendsTheApprovedPeriod(t *testing.T) {
	s := newStore(t)
	u, o := setup(t, s)
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	_, rt, first, err := s.CreateOAuthToken(o.ID, u.ID, "client-1", "Claude Code", "mcp", Developer, time.Hour, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	end := *first.RefreshExpires
	for i := 0; i < 3; i++ {
		now = now.Add(5 * time.Hour)
		var tok Token
		_, rt, tok, err = s.RefreshOAuth(rt, "client-1", time.Hour, 30*24*time.Hour) // the installation would allow 30 days
		if err != nil {
			t.Fatalf("refresh %d: %v", i, err)
		}
		if !tok.RefreshExpires.Equal(end) || tok.Expires.After(end) {
			t.Fatalf("refresh %d moved the end: refresh until %v, access until %v, approved until %v", i, tok.RefreshExpires, tok.Expires, end)
		}
	}
	now = end.Add(time.Second)
	if _, _, _, err := s.RefreshOAuth(rt, "client-1", time.Hour, 30*24*time.Hour); err == nil {
		t.Fatal("a refresh after the approved period worked")
	}
}
