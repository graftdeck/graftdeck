package session

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type junitIssue struct {
	Message string `xml:"message,attr"`
	File    string `xml:"file,attr"`
	Line    int    `xml:"line,attr"`
	Detail  string `xml:",chardata"`
}

type junitCase struct {
	Class   string       `xml:"classname,attr"`
	Name    string       `xml:"name,attr"`
	File    string       `xml:"file,attr"`
	Line    int          `xml:"line,attr"`
	Time    string       `xml:"time,attr"`
	Failure []junitIssue `xml:"failure"`
	Errors  []junitIssue `xml:"error"`
	Skipped *struct{}    `xml:"skipped"`
}

var junitLocation = regexp.MustCompile(`(?m)^\s*(.+\.(?:swift|m|mm|h|cc|cpp|c|java|kt)):(\d+)(?::\d+)?(?::[ \t]*|[ \t]*$)`)

// Some x86sim versions put location in the failure text or place reports
// from multiple targets under testsuites. Count actual cases, including skips.
func (r *TestResult) readJUnit(data []byte) error {
	dec := xml.NewDecoder(bytes.NewReader(data))
	var rootSeen bool
	var depth, suiteDepth int
	var overall, suiteTime, caseTime float64
	parsed := TestResult{Failures: []TestFailure{}}
	for {
		token, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("invalid JUnit report: %w", err)
		}
		switch x := token.(type) {
		case xml.Directive:
			return errors.New("JUnit reports must not contain XML directives")
		case xml.CharData:
			if depth == 0 && len(bytes.TrimSpace(x)) != 0 {
				return errors.New("unexpected text outside the JUnit document")
			}
		case xml.StartElement:
			depth++
			if depth == 1 {
				if rootSeen || x.Name.Local != "testsuite" && x.Name.Local != "testsuites" {
					return errors.New("expected one JUnit testsuite or testsuites document")
				}
				rootSeen = true
				overall = junitTime(x)
			}
			if x.Name.Local == "testsuite" && suiteDepth == 0 {
				suiteDepth = depth
				suiteTime += junitTime(x)
			}
			if x.Name.Local == "testcase" && suiteDepth > 0 {
				var c junitCase
				if err := dec.DecodeElement(&c, &x); err != nil {
					return fmt.Errorf("invalid JUnit case: %w", err)
				}
				depth--
				caseTime += parseJUnitSeconds(c.Time)
				parsed.addCase(c)
			}
		case xml.EndElement:
			if depth == suiteDepth {
				suiteDepth = 0
			}
			depth--
		}
	}
	if !rootSeen || parsed.Passed+parsed.Failed+parsed.Skipped == 0 {
		return errors.New("JUnit report contains no test cases")
	}
	r.Passed, r.Failed, r.Skipped, r.Failures = parsed.Passed, parsed.Failed, parsed.Skipped, parsed.Failures
	switch {
	case overall > 0:
	case suiteTime > 0:
		overall = suiteTime
	default:
		overall = caseTime
	}
	if overall > 0 && overall < float64(math.MaxInt64)/float64(time.Second) {
		r.DurationMS = int64(overall * 1000)
	}
	return nil
}

func junitTime(x xml.StartElement) float64 {
	for _, attr := range x.Attr {
		if attr.Name.Local == "time" {
			return parseJUnitSeconds(attr.Value)
		}
	}
	return 0
}

func parseJUnitSeconds(raw string) float64 {
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil || value < 0 || math.IsNaN(value) || math.IsInf(value, 0) {
		return 0
	}
	return value
}

func (r *TestResult) addCase(c junitCase) {
	issues := append(c.Failure, c.Errors...)
	switch {
	case len(issues) != 0:
		r.Failed++
	case c.Skipped != nil:
		r.Skipped++
	default:
		r.Passed++
	}
	for _, issue := range issues {
		f := TestFailure{Class: c.Class, Test: c.Name, Message: strings.TrimSpace(issue.Message),
			File: issue.File, Line: issue.Line}
		detail := strings.TrimSpace(issue.Detail)
		if f.Message == "" {
			f.Message = detail
		}
		if f.File == "" {
			f.File, f.Line = c.File, c.Line
		}
		if f.File == "" || f.Line <= 0 {
			for _, text := range []string{detail, f.Message} {
				if match := junitLocation.FindStringSubmatch(text); match != nil {
					f.File = strings.TrimSpace(match[1])
					f.Line, _ = strconv.Atoi(match[2])
					break
				}
			}
		}
		r.Failures = append(r.Failures, f)
	}
}
