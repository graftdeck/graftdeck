package session

import (
	"bytes"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// testProgress reads a test run's output while it streams and keeps the verdict of every test that finished. A run
// that stops before its engine writes a JUnit report (the call that started it was closed, its deadline passed, the
// engine died) then still reports what had run instead of 0/0. It reads XCTest's console lines, which xcodebuild
// also prints for Swift Testing ("Test case '…' passed on '…'"), and the status blocks of Android's `am instrument -r`.
// It reads the whole stream, also what the stored log's cap leaves out.
type testProgress struct {
	mu                      sync.Mutex
	line                    []byte
	passed, failed, skipped int
	failures                []TestFailure
	moreFailures            int

	// XCTest prints a failed assertion ("File.swift:12: error: -[Module.Class test] : message") before the test's
	// "failed" line; it waits here for that line.
	assertion *TestFailure

	// the Android status block being read
	class, test, stack string
}

const (
	progressLineWindow  = 16 << 10 // the start of a line that is kept; verdict lines are short
	progressMaxFailures = 200
	progressMessage     = 400
)

var (
	xctestCase      = regexp.MustCompile(`^\s*Test [Cc]ase '(.+?)' (started|passed|failed|skipped)\b`)
	xctestMethod    = regexp.MustCompile(`^-\[(\S+) (\S+)\]$`)
	xctestAssertion = regexp.MustCompile(`^(.+?):(\d+): error: -\[(\S+) (\S+)\] : (.*)$`)
)

func (p *testProgress) Write(b []byte) (int, error) {
	n := len(b)
	p.mu.Lock()
	defer p.mu.Unlock()
	for len(b) > 0 {
		i := bytes.IndexByte(b, '\n')
		part := b
		if i >= 0 {
			part = b[:i]
		}
		if room := progressLineWindow - len(p.line); room > 0 {
			p.line = append(p.line, part[:min(len(part), room)]...)
		}
		if i < 0 {
			break
		}
		p.readLine(strings.TrimSuffix(string(p.line), "\r"))
		p.line = p.line[:0]
		b = b[i+1:]
	}
	return n, nil
}

func (p *testProgress) readLine(line string) {
	if strings.HasPrefix(line, "INSTRUMENTATION_STATUS") {
		p.readInstrumentation(line)
		return
	}
	if m := xctestAssertion.FindStringSubmatch(line); m != nil {
		n, _ := strconv.Atoi(m[2])
		p.assertion = &TestFailure{Class: m[3], Test: m[4], Message: cut(m[5]), File: m[1], Line: n}
		return
	}
	m := xctestCase.FindStringSubmatch(line)
	if m == nil {
		return
	}
	class, test := splitTestName(m[1])
	switch m[2] {
	case "started":
		p.assertion = nil
	case "passed":
		p.passed++
	case "skipped":
		p.skipped++
	case "failed":
		f := TestFailure{Class: class, Test: test, Message: "failed (read from the test log)"}
		if a := p.assertion; a != nil && a.Class == class && a.Test == test {
			f = *a
		}
		p.fail(f)
		p.assertion = nil
	}
}

// readInstrumentation follows `am instrument -r`: each test sends a block of "INSTRUMENTATION_STATUS: key=value"
// lines ending in a status code (1 started, 0 passed, -1 error, -2 failed, -3 ignored, -4 assumption failed).
func (p *testProgress) readInstrumentation(line string) {
	if code, ok := strings.CutPrefix(line, "INSTRUMENTATION_STATUS_CODE: "); ok {
		status, err := strconv.Atoi(strings.TrimSpace(code))
		if err == nil && p.class != "" && p.test != "" {
			switch status {
			case 0:
				p.passed++
			case -1, -2:
				message := p.stack
				if message == "" {
					message = "failed (read from the test log)"
				}
				p.fail(TestFailure{Class: p.class, Test: p.test, Message: cut(message)})
			case -3, -4:
				p.skipped++
			}
		}
		p.class, p.test, p.stack = "", "", ""
		return
	}
	key, value, _ := strings.Cut(strings.TrimPrefix(line, "INSTRUMENTATION_STATUS: "), "=")
	switch key {
	case "class":
		p.class = value
	case "test":
		p.test = value
	case "stack":
		p.stack = value // the first line names the exception and its message
	}
}

func (p *testProgress) fail(f TestFailure) {
	p.failed++
	if len(p.failures) < progressMaxFailures {
		p.failures = append(p.failures, f)
	} else {
		p.moreFailures++
	}
}

// finished is how many tests reached a verdict.
func (p *testProgress) finished() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.passed + p.failed + p.skipped
}

// fill puts the counts and failures into a result whose engine gave no report.
func (p *testProgress) fill(r *TestResult) {
	p.mu.Lock()
	defer p.mu.Unlock()
	r.Passed, r.Failed, r.Skipped = p.passed, p.failed, p.skipped
	r.Failures = append([]TestFailure{}, p.failures...)
	if p.moreFailures > 0 {
		r.Failures = append(r.Failures, TestFailure{Message: strconv.Itoa(p.moreFailures) + " more failed tests; the test log lists them"})
	}
	r.Partial = true
}

func splitTestName(name string) (class, test string) {
	if m := xctestMethod.FindStringSubmatch(name); m != nil {
		return m[1], m[2]
	}
	if i := strings.LastIndexAny(name, "./"); i > 0 {
		return name[:i], name[i+1:]
	}
	return "", name
}

func cut(s string) string {
	if len(s) <= progressMessage {
		return s
	}
	return strings.ToValidUTF8(s[:progressMessage], "") + "…"
}
