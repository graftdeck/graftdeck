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
	// "failed" line; it waits here for that line, matched by the full names (assertionOf), not the cut ones it keeps.
	assertion   *TestFailure
	assertionOf string

	// the Android status block being read
	class, test, stack string
}

const (
	progressLineWindow  = 16 << 10 // the start of a line that is kept; verdict lines are short
	progressMaxFailures = 200
	progressMessage     = 400
	// a class, test or file name: the uploaded project writes these lines, so each kept field is bounded, or 200
	// failures of 16 KiB names made a summary of tens of MB
	progressName = 256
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
		p.assertion = &TestFailure{Class: cutName(m[3]), Test: cutName(m[4]), Message: cut(m[5]), File: cutName(m[1]), Line: n}
		p.assertionOf = strings.Clone(m[3] + " " + m[4])
		return
	}
	m := xctestCase.FindStringSubmatch(line)
	if m == nil {
		return
	}
	class, test := splitTestName(m[1])
	of := class + " " + test
	class, test = cutName(class), cutName(test)
	switch m[2] {
	case "started":
		p.assertion = nil
	case "passed":
		p.passed++
	case "skipped":
		p.skipped++
	case "failed":
		f := TestFailure{Class: class, Test: test, Message: "failed (read from the test log)"}
		if a := p.assertion; a != nil && p.assertionOf == of {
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
		p.class = cutName(value)
	case "test":
		p.test = cutName(value)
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

func cut(s string) string { return cutTo(s, progressMessage) }

func cutName(s string) string { return cutTo(s, progressName) }

// cutTo keeps at most n bytes of s, as a copy: a kept field must not hold the line it was read from.
func cutTo(s string, n int) string {
	if len(s) <= n {
		return strings.Clone(s)
	}
	return strings.ToValidUTF8(s[:n], "") + "…"
}
