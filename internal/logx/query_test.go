package logx

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestQueryFiltersNewestFirst(t *testing.T) {
	p := filepath.Join(t.TempDir(), "graftdeck.jsonl")
	lines := []string{
		`{"ts":"1","level":"INFO","component":"panel","msg":"a"}`,
		`{"ts":"2","level":"WARN","component":"relay","msg":"b","session_id":"S1"}`,
		`not json`,
		`{"ts":"3","level":"ERROR","component":"relay","msg":"c Timeout"}`,
		`{"ts":"4","level":"DEBUG","component":"relay","msg":"d"}`,
	}
	os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
	got, err := Query(p, "", "WARN", "relay", "", 10)
	if err != nil || len(got) != 2 || !strings.Contains(got[0], `"ts":"3"`) {
		t.Fatalf("level+component: %v %v", got, err)
	}
	if got, _ := Query(p, "timeout", "", "", "", 10); len(got) != 1 {
		t.Fatalf("text is case-insensitive: %v", got)
	}
	if got, _ := Query(p, "", "", "", "S1", 10); len(got) != 1 {
		t.Fatalf("session: %v", got)
	}
	if got, _ := Query(p, "", "", "", "", 2); len(got) != 2 {
		t.Fatalf("limit: %v", got)
	}
}
