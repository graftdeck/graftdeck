package audit

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAddQueryAndRotate(t *testing.T) {
	l := &Log{Path: filepath.Join(t.TempDir(), "audit.jsonl"), MaxSize: 300}
	base := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 6; i++ {
		org := "o1"
		if i%2 == 1 {
			org = "o2"
		}
		if err := l.Add(Entry{Time: base.Add(time.Duration(i) * time.Minute), Org: org, Actor: "user:u", Name: "U", Action: "login"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(l.Path + ".1"); err != nil {
		t.Fatal("not rotated past MaxSize")
	}
	all, _ := l.Query("", 0)
	o1, _ := l.Query("o1", 0)
	if len(o1) == 0 || len(o1) > 3 || !all[0].Time.After(all[len(all)-1].Time) {
		t.Fatalf("query: %d o1 of %d", len(o1), len(all))
	}
	for _, e := range o1 {
		if e.Org != "o1" {
			t.Fatalf("other org in the filter: %+v", e)
		}
	}
	fi, _ := os.Stat(l.Path)
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
	var nilLog *Log
	if nilLog.Add(Entry{}) != nil {
		t.Fatal("a nil log fails")
	}
}
