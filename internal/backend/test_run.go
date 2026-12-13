// Device tests are an optional backend capability, like recording.
package backend

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"io/fs"
	"strings"
)

type TestRequest struct {
	Session, Run, Workspace string
	Scheme, Target          string
	App, Bundle             string            // paths relative to the synced workspace
	Component               string            // Android package/runner, when discovery is ambiguous
	Flow                    string            // a Maestro flow file or folder relative to the workspace (Android)
	Env                     map[string]string // the flow's variables (maestro test -e); secrets are masked in its log
	MaxBytes                int64
}

type TestOutput struct {
	JUnit       []byte
	Screenshots [][]byte
}

type TestRunner interface {
	Test(context.Context, Device, TestRequest, io.Writer) (TestOutput, error)
}

type testSuite struct {
	XMLName  xml.Name   `xml:"testsuite"`
	Name     string     `xml:"name,attr"`
	Tests    int        `xml:"tests,attr"`
	Failures int        `xml:"failures,attr"`
	Skipped  int        `xml:"skipped,attr"`
	Time     float64    `xml:"time,attr"`
	Cases    []testCase `xml:"testcase"`
}

type testCase struct {
	Class   string       `xml:"classname,attr"`
	Name    string       `xml:"name,attr"`
	Skipped *struct{}    `xml:"skipped"`
	Failure *testFailure `xml:"failure"`
}

type testFailure struct {
	Message string `xml:"message,attr"`
	File    string `xml:"file,attr,omitempty"`
	Line    int    `xml:"line,attr,omitempty"`
	Detail  string `xml:",chardata"`
}

func (s *testSuite) add(c testCase) {
	s.Cases = append(s.Cases, c)
	s.Tests++
	if c.Failure != nil {
		s.Failures++
	}
	if c.Skipped != nil {
		s.Skipped++
	}
}

func safeTestPath(name string) bool {
	return name != "." && fs.ValidPath(name) && !strings.ContainsAny(name, "\\\x00\r\n")
}

// TestVerdictExit is a process verdict that must agree with a failing JUnit
// case before it is treated as a completed run.
type TestVerdictExit struct{ Code int }

func (e TestVerdictExit) Error() string { return fmt.Sprintf("test command exited %d", e.Code) }
