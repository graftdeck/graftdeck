package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/graftdeck/graftdeck/internal/backend"
)

// failingBuild writes an Xcode-like log whose end (the list of failed commands) does not say why, as x86sim's
// builds did in the Windows stranger test (P11).
type failingBuild struct{ fakeBackend }

const failingBuildLog = "CompileSwift normal arm64 /src/A.swift\n" +
	"/src/A.swift:3:1: error: cannot find 'x' in scope\n" +
	"** BUILD FAILED **\n\nThe following build commands failed:\n\tCompileSwift normal arm64 /src/A.swift\n(1 failure)\n"

func (b *failingBuild) Build(_ context.Context, _ string, _ backend.Device, _, _ string, w io.Writer) (backend.BuildResult, error) {
	io.WriteString(w, failingBuildLog)
	return backend.BuildResult{}, errors.New("x86sim dev build exited 1 (log: /remote/build.log): …(1 failure)")
}

func eventsNamed(t *testing.T, m *Manager, id, name string) []Entry {
	t.Helper()
	ev, err := m.events(id)
	if err != nil {
		t.Fatal(err)
	}
	var out []Entry
	for _, e := range ev {
		if e.Event == name {
			out = append(out, e)
		}
	}
	return out
}

func TestFailedBuildReportsItsErrorLines(t *testing.T) {
	m := newTestManager(t, &failingBuild{})
	s := up(t, m)
	res, err := m.Run(t.Context(), agent, s.ID, "App", nil)
	const first = "/src/A.swift:3:1: error: cannot find 'x' in scope"
	// callers (the panel's job, Activity, an agent) read the reason first, then the engine's error
	if err == nil || !strings.HasPrefix(err.Error(), first+"\nx86sim dev build exited 1") || len(res.Errors) != 1 || res.Errors[0] != first ||
		!strings.HasPrefix(res.Log, "build-") {
		t.Fatalf("run = %+v, %v", res, err)
	}
	// the log holds the build's output between a header (what ran where) and a last line (how it ended)
	if log, err := os.ReadFile(filepath.Join(m.Store.Dir(s.ID), "logs", res.Log)); err != nil || !strings.Contains(string(log), failingBuildLog) ||
		!strings.HasPrefix(string(log), "== graftdeck run · session "+s.ID+" · started ") || !strings.Contains(string(log), "\n== engine fake · project ") ||
		!strings.Contains(string(log), "\n== graftdeck run failed after ") || !strings.Contains(string(log), " failed after 0s: "+first) {
		t.Fatalf("build log %q: %v", log, err)
	}
	// the panel's run job keeps this result: the errors come first
	raw, _ := json.Marshal(res)
	if !bytes.HasPrefix(raw, []byte(`{"errors":["/src/A.swift:3:1: error: cannot find 'x' in scope"],"log":"build-`)) {
		t.Fatalf("run result JSON: %s", raw)
	}
	ends := eventsNamed(t, m, s.ID, "build.end")
	if len(ends) != 1 || ends[0].Level != "ERROR" || ends[0].Fields["first_error"] != first || fmt.Sprint(ends[0].Fields["errors"]) != "["+first+"]" ||
		ends[0].Fields["err"] != err.Error() {
		t.Fatalf("build.end events: %+v", ends)
	}
	steps, err := m.Progress(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range steps {
		if st.ID == StepBuild && (st.State != StepFailed || st.Note != first) {
			t.Fatalf("build step: %+v", st)
		}
	}
}

func TestSuccessfulBuildHasNoErrorLines(t *testing.T) {
	m := newTestManager(t, &fakeBackend{})
	s := up(t, m)
	res, err := m.Run(t.Context(), agent, s.ID, "App", nil)
	if raw, _ := json.Marshal(res); err != nil || res.Errors != nil || bytes.Contains(raw, []byte(`"errors"`)) || res.Log == "" {
		t.Fatalf("run = %s, %v", raw, err)
	}
}

// A run that ends without a verdict says why at the top, even when the reason is past the log's cap (P13, P14, P15).
func TestFailedTestRunReportsItsErrorLinesPastTheLogCap(t *testing.T) {
	const reason = "xcodebuild: unsupported test-plan option 'storeKitConfigurationFileReference'; supply an .xctestrun with the required testing policy"
	const last = "xcodebuild: error: no .xctestrun to run (build-for-testing made none)"
	b := &scriptedTestBackend{run: func(_ context.Context, _ backend.TestRequest, w io.Writer) (backend.TestOutput, error) {
		io.WriteString(w, "Command line invocation:\n")
		io.WriteString(w, strings.Repeat("CompileSwift normal arm64 /src/Big.swift\n", 2000))
		io.WriteString(w, reason+"\n"+last+"\n")
		return backend.TestOutput{}, errors.New("x86sim exited 65 without a readable JUnit report within the configured limit; see the test log")
	}}
	m := newTestManager(t, b)
	m.InspectBytes = 4096
	s := up(t, m)
	var streamed bytes.Buffer
	result, err := m.Test(t.Context(), agent, s.ID, TestOptions{}, &streamed)
	const why = reason + "\n" + last + "\nx86sim exited 65 without a readable JUnit report"
	if err == nil || !strings.HasPrefix(err.Error(), why) || result == nil || !strings.HasPrefix(result.Error, why) ||
		len(result.Errors) != 2 || result.Errors[0] != reason || result.Errors[1] != last || !result.LogTruncated {
		t.Fatalf("test result %+v, %v", result, err)
	}
	raw, _ := json.Marshal(result)
	if !bytes.HasPrefix(raw, []byte(`{"id":"`+result.ID+`","error":"xcodebuild: unsupported`)) || !bytes.Contains(raw, []byte(`"errors":["xcodebuild: unsupported`)) {
		t.Fatalf("result JSON: %s", raw)
	}
	if latest, err := m.LatestTest(s.ID); err != nil || len(latest.Errors) != 2 {
		t.Fatalf("saved result lost the errors: %+v, %v", latest, err)
	}
	// the stored log keeps its start and its end, within the cap
	log, err := os.ReadFile(filepath.Join(m.Store.Dir(s.ID), "logs", result.Log))
	if err != nil || int64(len(log)) > m.InspectBytes || !bytes.HasPrefix(log, []byte("== graftdeck test · ")) || !bytes.Contains(log, []byte("\nCommand line invocation:\n")) ||
		!bytes.Contains(log, []byte(" bytes left out ")) || !bytes.Contains(log, []byte(reason+"\n"+last+"\n")) ||
		!bytes.Contains(log[bytes.LastIndex(log, []byte("\n== graftdeck test failed after ")):], []byte(reason)) {
		t.Fatalf("stored log (%d bytes): head %q … tail %q, %v", len(log), log[:min(len(log), 60)], log[max(0, len(log)-200):], err)
	}
	// so does what the panel streams
	if !bytes.HasPrefix(streamed.Bytes(), []byte("Command line invocation:\n")) || !bytes.Contains(streamed.Bytes(), []byte(" bytes left out ")) ||
		!bytes.HasSuffix(streamed.Bytes(), []byte(last+"\n\n")) {
		t.Fatalf("streamed log tail %q", streamed.Bytes()[max(0, streamed.Len()-200):])
	}
	ends := eventsNamed(t, m, s.ID, "test.end")
	if len(ends) != 1 || ends[0].Level != "ERROR" || ends[0].Fields["first_error"] != reason || len(ends[0].Fields["errors"].([]any)) != 2 ||
		ends[0].Fields["err"] != result.Error {
		t.Fatalf("test.end events: %+v", ends)
	}
}

func TestTestRunWithFailedAssertionsHasNoErrorLines(t *testing.T) {
	b := &scriptedTestBackend{run: func(_ context.Context, _ backend.TestRequest, w io.Writer) (backend.TestOutput, error) {
		io.WriteString(w, "/src/LoginTests.swift:42: error: -[LoginTests testBadPassword] : XCTAssertEqual failed\n")
		return backend.TestOutput{JUnit: []byte(x86JUnit)}, backend.TestVerdictExit{Code: 1}
	}}
	m := newTestManager(t, b)
	s := up(t, m)
	result, err := m.Test(t.Context(), agent, s.ID, TestOptions{}, nil)
	if err != nil || result.Failed != 2 || result.Errors != nil {
		t.Fatalf("result %+v, %v", result, err)
	}
	ends := eventsNamed(t, m, s.ID, "test.end")
	if len(ends) != 1 || ends[0].Level != "INFO" || ends[0].Fields["err"] != nil || *ends[0].OK {
		t.Fatalf("test.end events: %+v", ends)
	}
}

// testLog writes the stream as it comes up to its limit; past it the file keeps the first quarter and the newest
// bytes with one line between them that says how many were left out, and the live view gets the same end.
func TestTestLogKeepsHeadAndTail(t *testing.T) {
	const limit = 1024
	var stream []byte
	for i := 0; len(stream) < 20*limit; i++ {
		stream = fmt.Appendf(stream, "line %05d\n", i)
	}
	for _, n := range []int{10, limit - 1, limit, limit + 1, limit + 100, 2*limit - 200, 2 * limit, 3*limit + 5, 20 * limit} {
		for _, chunk := range []int{1, 7, n} {
			t.Run(fmt.Sprintf("%d bytes in %d", n, chunk), func(t *testing.T) {
				f, err := os.Create(filepath.Join(t.TempDir(), "test.log"))
				if err != nil {
					t.Fatal(err)
				}
				defer f.Close()
				var live bytes.Buffer
				w := newTestLog(f, &live, limit)
				in := stream[:n]
				for rest := in; len(rest) > 0; {
					k := min(chunk, len(rest))
					if got, err := w.Write(rest[:k]); got != k || err != nil {
						t.Fatalf("write = %d, %v", got, err)
					}
					rest = rest[k:]
				}
				if err := w.finish(); err != nil {
					t.Fatal(err)
				}
				file, err := os.ReadFile(f.Name())
				if err != nil {
					t.Fatal(err)
				}
				wantFile, wantLive := string(in), string(in)
				if n > limit {
					tail := w.tail.Limit
					wantFile = string(in[:limit/4]) + fmt.Sprintf(testLogMarker, n-limit/4-tail) + string(in[n-tail:])
					if n-tail > limit {
						wantLive = string(in[:limit]) + fmt.Sprintf(testLogMarker, n-tail-limit) + string(in[n-tail:])
					}
				}
				if w.truncated != (n > limit) || len(file) > limit || string(file) != wantFile || live.String() != wantLive {
					t.Fatalf("truncated %t, file %d bytes:\n%q\nwant\n%q\nlive %q\nwant %q", w.truncated, len(file), file, wantFile, live.String(), wantLive)
				}
			})
		}
	}
}
