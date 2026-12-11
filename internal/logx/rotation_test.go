package logx

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOperationalLogRotatesSessionWrites(t *testing.T) {
	dir := t.TempDir()
	if err := InitRotation(dir, "info", "json", 256, 2); err != nil {
		t.Fatal(err)
	}
	l, closeLog, err := Session("worker", "one", "test", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer closeLog()
	if err := os.WriteFile(filepath.Join(dir, "graftdeck.jsonl.3"), []byte("older retention setting"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, msg := range []string{"first", "second", "third", "fourth"} {
		l.Info(msg + strings.Repeat("x", 180))
	}
	For("main").Info("after rotation")
	p := filepath.Join(dir, "graftdeck.jsonl")
	for suffix, want := range map[string]string{"": "after rotation", ".1": "fourth", ".2": "third"} {
		b, err := os.ReadFile(p + suffix)
		if err != nil || !strings.Contains(string(b), want) {
			t.Errorf("log %q contains %q, %v", suffix, b, err)
		}
	}
	if _, err := os.Stat(p + ".3"); !os.IsNotExist(err) {
		t.Errorf("extra log: %v", err)
	}
}

func TestTailKeepsLastBytesAcrossWrites(t *testing.T) {
	tail := Tail{Limit: 5}
	for _, step := range []struct{ in, want string }{{"ab", "ab"}, {"cdef", "bcdef"}, {"gh", "defgh"}, {"", "defgh"}, {"1234567", "34567"}, {"8", "45678"}} {
		n, err := tail.Write([]byte(step.in))
		if n != len(step.in) || err != nil || tail.String() != step.want {
			t.Fatalf("after %q: %q, %d, %v", step.in, tail.String(), n, err)
		}
	}
}
