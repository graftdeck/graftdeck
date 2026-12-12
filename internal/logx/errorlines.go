package logx

import (
	"bytes"
	"sync"
	"unicode/utf8"
)

// ErrorLines keeps the first distinct error lines of a build or test log while the log streams through it, so a
// failed run can say why without anyone reading the log back. It knows:
//   - Xcode, Swift, clang, ld and javac diagnostics: "error:" or "fatal error:" at the start of a line or after
//     "path:line:col: " or "tool: "; the first severity on a line decides, so a warning that quotes an error is not one.
//     An error that ends in ":" ("Run custom shell script … failed:") takes the next line, which says why, with it.
//     The commands Xcode lists after "The following build commands failed:" are not errors, nor are the source lines
//     of a Swift diagnostic ("220 | …").
//   - x86sim: its test runner ("x86sim test: …") and its xcodebuild ("xcodebuild: unsupported …").
//   - Gradle and Kotlin: "FAILURE: …", "* What went wrong:" with the line after it, "e: file…".
//
// It holds at most the first 16 KB of the line being written besides what it keeps, never fails a write, and may be
// written from several goroutines. The zero value keeps 20 lines of at most 400 bytes.
type ErrorLines struct {
	Max       int // lines kept (0: 20)
	LineBytes int // each line is cut to this many bytes (0: 400)

	mu        sync.Mutex
	line      []byte // the line being written: its first errorLineWindow bytes
	lines     []string
	seen      map[string]bool
	pending   string // an error that ends in ":", waiting for the line that says why
	pendingAt int    // where its diagnostic starts (cutting keeps it)
	failedCmd bool   // inside Xcode's list of failed commands
}

const errorLineWindow = 16 << 10

var (
	failedCommandsHeader = []byte("The following build commands failed:")
	whatWentWrong        = []byte("* What went wrong:")
	severities           = [][]byte{[]byte("error:"), []byte("warning:"), []byte("note:")}
)

func (e *ErrorLines) Write(p []byte) (int, error) {
	n := len(p)
	e.mu.Lock()
	defer e.mu.Unlock()
	for len(p) > 0 && !e.full() {
		i := bytes.IndexByte(p, '\n')
		part := p
		if i >= 0 {
			part = p[:i]
		}
		if room := errorLineWindow - len(e.line); room > 0 {
			e.line = append(e.line, part[:min(len(part), room)]...)
		}
		if i < 0 {
			break
		}
		e.endLine(e.line)
		e.line = e.line[:0]
		p = p[i+1:]
	}
	return n, nil
}

// Lines returns the error lines found so far, in the order they came; a last line without a newline counts.
func (e *ErrorLines) Lines() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	c := &ErrorLines{Max: e.Max, LineBytes: e.LineBytes, lines: append([]string(nil), e.lines...), seen: map[string]bool{},
		pending: e.pending, pendingAt: e.pendingAt, failedCmd: e.failedCmd}
	for k := range e.seen {
		c.seen[k] = true
	}
	if len(e.line) > 0 && !c.full() {
		c.endLine(e.line)
	}
	if c.pending != "" {
		c.add(c.pending, c.pendingAt)
	}
	return c.lines
}

// First is the first error line, or "".
func (e *ErrorLines) First() string {
	if l := e.Lines(); len(l) > 0 {
		return l[0]
	}
	return ""
}

func (e *ErrorLines) full() bool { return len(e.lines) >= cmpOr(e.Max, 20) }

func (e *ErrorLines) endLine(raw []byte) {
	if bytes.IndexByte(raw, 0x1b) >= 0 {
		raw = stripANSI(raw)
	}
	text := bytes.TrimSpace(raw)
	if e.failedCmd {
		if len(text) == 0 || text[0] == '(' && bytes.Contains(text, []byte("failure")) {
			e.failedCmd = false
		}
		return
	}
	if e.pending != "" {
		if bytes.HasPrefix(text, []byte("/*")) && bytes.HasSuffix(text, []byte("*/")) {
			return // actool's "/* com.apple.actool.errors */" between the header and its errors
		}
		pending, at := e.pending, e.pendingAt
		e.pending = ""
		if len(text) > 0 && !bytes.HasPrefix(text, []byte("** ")) && !bytes.Equal(text, failedCommandsHeader) {
			e.add(pending+" "+string(bytes.TrimLeft(text, ": ")), at)
			return
		}
		e.add(pending, at)
	}
	switch {
	case bytes.Equal(text, failedCommandsHeader):
		e.failedCmd = true
		return
	case bytes.Equal(text, whatWentWrong):
		e.pending, e.pendingAt = string(text), 0
		return
	}
	at, ok := errorAt(text)
	if !ok {
		return
	}
	if text[len(text)-1] == ':' {
		e.pending, e.pendingAt = string(text), at
		return
	}
	e.add(string(text), at)
}

func (e *ErrorLines) add(s string, at int) {
	if e.full() {
		return
	}
	s = clipAround(s, at, cmpOr(e.LineBytes, 400))
	if e.seen[s] {
		return
	}
	if e.seen == nil {
		e.seen = map[string]bool{}
	}
	e.seen[s] = true
	e.lines = append(e.lines, s)
}

// errorAt says whether a trimmed line is an error and where its diagnostic starts.
func errorAt(s []byte) (int, bool) {
	switch {
	case len(s) == 0 || isSourceExcerpt(s):
		return 0, false
	case bytes.HasPrefix(s, []byte("x86sim test: ")), bytes.HasPrefix(s, []byte("FAILURE: ")), bytes.HasPrefix(s, []byte("e: ")),
		bytes.HasPrefix(s, []byte("ERROR:")), bytes.HasPrefix(s, []byte("Error:")),
		bytes.HasPrefix(s, []byte("xcodebuild: unsupported ")):
		return 0, true
	}
	kind, at := -1, len(s)
	for k, marker := range severities {
		for off := 0; off < at; {
			i := bytes.Index(s[off:], marker)
			if i < 0 || off+i >= at {
				break
			}
			i += off
			off = i + 1
			if end := i + len(marker); end < len(s) && s[end] != ' ' && s[end] != '\t' {
				continue
			}
			start := i
			if k == 0 && bytes.HasSuffix(s[:i], []byte("fatal ")) {
				start -= len("fatal ")
			}
			if start == 0 || bytes.HasSuffix(s[:start], []byte(": ")) {
				kind, at = k, start
				break
			}
		}
	}
	return at, kind == 0
}

// isSourceExcerpt: a line of the source a Swift diagnostic quotes ("220 |  code", "    |  `- error: …").
func isSourceExcerpt(s []byte) bool {
	s = bytes.TrimLeft(s, "0123456789")
	s = bytes.TrimLeft(s, " ")
	return len(s) > 0 && s[0] == '|'
}

// clipAround cuts s to at most n bytes on rune boundaries. When the diagnostic starts far into the line (a long path
// before "error:"), the start of the line goes first.
func clipAround(s string, at, n int) string {
	const ellipsis = "…"
	if len(s) <= n {
		return s
	}
	prefix := ""
	if at > n/2 {
		start := at - n/4
		for start < len(s) && !utf8.RuneStart(s[start]) {
			start++
		}
		s, prefix = s[start:], ellipsis
	}
	if len(prefix)+len(s) > n {
		end := n - len(prefix) - len(ellipsis)
		for end > 0 && !utf8.RuneStart(s[end]) {
			end--
		}
		s = s[:end] + ellipsis
	}
	return prefix + s
}

// stripANSI removes terminal escape sequences (colours) from a line.
func stripANSI(b []byte) []byte {
	out := make([]byte, 0, len(b))
	for i := 0; i < len(b); i++ {
		if b[i] != 0x1b {
			out = append(out, b[i])
			continue
		}
		if i+1 < len(b) && b[i+1] == '[' { // CSI: parameters, then one final byte in @..~
			i += 2
			for i < len(b) && (b[i] < 0x40 || b[i] > 0x7e) {
				i++
			}
		} else {
			i++ // a two-byte escape
		}
	}
	return out
}

func cmpOr(v, or int) int {
	if v > 0 {
		return v
	}
	return or
}
