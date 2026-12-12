package logx

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeLog(t *testing.T, content string) *os.File {
	t.Helper()
	p := filepath.Join(t.TempDir(), "build.log")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

func numbered(n int) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	return b.String()
}

func TestReadExcerptLastLines(t *testing.T) {
	f := writeLog(t, numbered(10))
	ex, err := ReadExcerpt(f, "", 3, 1000)
	if err != nil || strings.Join(ex.Lines, "|") != "line 8|line 9|line 10" || ex.Matched != 0 || ex.Cut {
		t.Fatalf("excerpt = %+v, %v", ex, err)
	}
	// a long log: only its end is read, and the line the window starts in is left out
	f = writeLog(t, numbered(100000)+"the end without a newline")
	ex, err = ReadExcerpt(f, "", 2000, 200)
	if err != nil || len(ex.Lines) == 0 || ex.Lines[len(ex.Lines)-1] != "the end without a newline" || ex.Lines[0] != "line 99986" ||
		len(strings.Join(ex.Lines, "\n")) > 200 || !ex.Cut {
		t.Fatalf("excerpt = %+v, %v", ex, err)
	}
}

func TestReadExcerptGrep(t *testing.T) {
	long := "CompileC " + strings.Repeat("-I/include ", 5000) + "error: deep in a long line " + strings.Repeat("x", 100<<10)
	f := writeLog(t, "Error: first\n"+numbered(50)+"warning: nothing\n/src/A.swift:3:1: error: second\n"+long+"\n")
	ex, err := ReadExcerpt(f, "ERROR:", 200, 60000)
	if err != nil || ex.Matched != 3 || len(ex.Lines) != 3 || ex.Lines[0] != "1: Error: first" ||
		ex.Lines[1] != "53: /src/A.swift:3:1: error: second" || !strings.HasPrefix(ex.Lines[2], "54: …") ||
		!strings.Contains(ex.Lines[2], "error: deep in a long line") || len(ex.Lines[2]) > 2010 || ex.Cut {
		t.Fatalf("excerpt = %d matched, %q, %v", ex.Matched, ex.Lines, err)
	}
	// the last n of many matches
	ex, err = ReadExcerpt(writeLog(t, numbered(5000)), "LINE 4", 3, 60000)
	if err != nil || ex.Matched != 1111 || strings.Join(ex.Lines, "|") != "4997: line 4997|4998: line 4998|4999: line 4999" {
		t.Fatalf("excerpt = %d matched, %q, %v", ex.Matched, ex.Lines, err)
	}
	// the byte budget keeps the newest
	ex, err = ReadExcerpt(writeLog(t, numbered(5000)), "line", 2000, 100)
	if err != nil || ex.Matched != 5000 || ex.Lines[len(ex.Lines)-1] != "5000: line 5000" || len(strings.Join(ex.Lines, "\n")) > 100 || !ex.Cut {
		t.Fatalf("excerpt = %d matched, %q, %v", ex.Matched, ex.Lines, err)
	}
	if ex, err = ReadExcerpt(writeLog(t, numbered(5)), "nothing like it", 10, 100); err != nil || ex.Matched != 0 || len(ex.Lines) != 0 {
		t.Fatalf("excerpt = %+v, %v", ex, err)
	}
}
