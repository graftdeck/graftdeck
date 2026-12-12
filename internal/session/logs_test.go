package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLogOpensTheNewestBuildOrTestLogByDefault(t *testing.T) {
	m := newTestManager(t, &fakeBackend{})
	s := up(t, m)
	if _, err := m.Log(s.ID, ""); err == nil || !strings.Contains(err.Error(), "no build or test log yet") {
		t.Fatalf("empty session: %v", err)
	}
	dir := filepath.Join(m.Store.Dir(s.ID), "logs")
	now := time.Now()
	// names do not sort by time: build-HHMMSS.log and test-<random>.log
	for name, age := range map[string]time.Duration{"build-235959.log": 3 * time.Minute, "test-1.log": time.Minute, "build-000001.log": 2 * time.Minute, "notes.txt": 0} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, now.Add(-age), now.Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	f, err := m.Log(s.ID, "")
	if err != nil || filepath.Base(f.Name()) != "test-1.log" {
		t.Fatalf("newest log: %v, %v", f, err)
	}
	f.Close()
	if f, err = m.Log(s.ID, "build-235959.log"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := os.Symlink(filepath.Join(m.Store.Dir(s.ID), "session.json"), filepath.Join(dir, "link.log")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"../session.json", "missing.log", "link.log", ".", "..", "logs/test-1.log"} {
		if f, err := m.Log(s.ID, name); err == nil {
			f.Close()
			t.Fatalf("%q was opened", name)
		}
	}
}
