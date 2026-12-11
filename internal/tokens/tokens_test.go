package tokens

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCreateCheckRevoke(t *testing.T) {
	s := &Store{Path: filepath.Join(t.TempDir(), "agent-tokens.json"), MaxTTL: 30 * 24 * time.Hour}
	tok, rec, err := s.Create("claude-laptop", "agent", 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(tok, "alab_") || rec.Expires == nil || rec.Expires.Sub(rec.Created) != 30*24*time.Hour {
		t.Fatalf("token %q record %+v (no ttl must get the max)", tok, rec)
	}
	b, _ := os.ReadFile(s.Path)
	if strings.Contains(string(b), tok) {
		t.Fatal("the token is stored in clear")
	}
	if fi, _ := os.Stat(s.Path); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
	got, ok := s.Check(tok)
	if !ok || got.Label != "claude-laptop" || got.Scope != "agent" || got.Hash != "" {
		t.Fatalf("check: %v %+v", ok, got)
	}
	if _, ok := s.Check(tok + "x"); ok {
		t.Fatal("a wrong token passed")
	}
	if _, _, err := s.Create("claude-laptop", "agent", time.Hour); err == nil {
		t.Fatal("two active tokens with one label")
	}
	if err := s.Revoke(rec.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Check(tok); ok {
		t.Fatal("a revoked token passed")
	}
	if _, _, err := s.Create("claude-laptop", "agent", time.Hour); err != nil {
		t.Fatalf("label free again after revoking: %v", err)
	}
}

func TestExpiredTokenFailsAndBadInputIsRefused(t *testing.T) {
	s := &Store{Path: filepath.Join(t.TempDir(), "t.json")}
	tok, _, err := s.Create("ci", "team", time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	if _, ok := s.Check(tok); ok {
		t.Fatal("an expired token passed")
	}
	for _, c := range [][2]string{{"bad label!", "agent"}, {"", "agent"}, {"x", "root"}} {
		if _, _, err := s.Create(c[0], c[1], 0); err == nil {
			t.Fatalf("accepted %v", c)
		}
	}
	l, _ := s.List()
	if len(l) != 1 || l[0].Hash != "" {
		t.Fatalf("list %+v", l)
	}
}
