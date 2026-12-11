package audit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A visitor's values (the e-mail of a failed sign-in) are cut short, so a few large requests cannot rotate the history
// away; and a line too long to read hides nothing after it.
func TestEntriesAreCappedAndAnOversizedLineHidesNothing(t *testing.T) {
	l := &Log{Path: filepath.Join(t.TempDir(), "audit.jsonl")}
	big := strings.Repeat("a", 200<<10) + "@example.com"
	if err := l.Add(Entry{Action: "login.failed", Target: big, Detail: map[string]string{"email": big}}); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(l.Path); fi.Size() > 2*MaxText+1024 {
		t.Fatalf("one failed sign-in wrote %d bytes", fi.Size())
	}
	// a line written before the cap existed (or by hand): too long to use, but the entries after it still show
	f, _ := os.OpenFile(l.Path, os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString(`{"action":"old","target":"` + strings.Repeat("x", 2<<20) + "\"}\n")
	f.Close()
	if err := l.Add(Entry{Action: "login", Target: "after@example.com"}); err != nil {
		t.Fatal(err)
	}
	got, err := l.Query("", 10)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range got {
		found = found || e.Target == "after@example.com"
		if len(e.Target) > MaxText+4 {
			t.Fatalf("an entry kept %d bytes", len(e.Target))
		}
	}
	if !found {
		t.Fatalf("the entry after an oversized line is missing: %+v", got)
	}
}
