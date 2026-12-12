package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/projects"
	"github.com/graftdeck/graftdeck/internal/store"
)

// xcodeFailure fails a build or a test run the way x86sim did in the Windows stranger test (P6, P13): the reason is an
// "error:" line, and the log ends with the list of failed commands, which does not say why.
type xcodeFailure struct{ fake }

const xcodeFailureLog = "Command line invocation:\n    xcodebuild -scheme MyApp -configuration Debug build\n\n" +
	"error: Unknown configuration \"Debug\" (configurations: Development, Production)\n** BUILD FAILED **\n\n" +
	"The following build commands failed:\n\tBuilding project MyApp with scheme MyApp\n(1 failure)\n"

func (*xcodeFailure) Build(_ context.Context, _ string, _ backend.Device, _, _ string, w io.Writer) (backend.BuildResult, error) {
	io.WriteString(w, xcodeFailureLog)
	return backend.BuildResult{}, errors.New("x86sim dev build exited 1 (log: /remote/build.log)")
}

func (*xcodeFailure) Test(_ context.Context, _ backend.Device, _ backend.TestRequest, w io.Writer) (backend.TestOutput, error) {
	io.WriteString(w, "error: 'swift' not found on PATH (run 'sweetpad setup' to install the pinned Swift)\n** TEST FAILED **\n")
	return backend.TestOutput{}, errors.New("x86sim exited 65 without a readable JUnit report within the configured limit; see the test log")
}

func panelAgent(id string, role identity.Role) *Caller {
	c := agentTok(id, id, role)
	c.PanelURL = "http://panel.test"
	return c
}

func TestSessionRunFailureAnswerStartsWithTheErrorLines(t *testing.T) {
	s, m, _ := newServer(t)
	m.Backends["fake"] = &xcodeFailure{}
	dev := panelAgent("dev", identity.Developer)
	x := openToolSession(t, m, dev, "")
	txt, failed := toolText(t, callTool(t, s, dev, "session_run", map[string]any{"session": x.ID}))
	head := "error: Unknown configuration \"Debug\" (configurations: Development, Production)\n" +
		"x86sim dev build exited 1 (log: /remote/build.log)\n" +
		"build log: build-"
	logURL := "http://panel.test/api/sessions/" + x.ID + "/files/logs/build-"
	if !failed || !strings.HasPrefix(txt, head) || !strings.Contains(txt, logURL) || !strings.Contains(txt, "session_log") ||
		!strings.HasSuffix(txt, "\n--- end of the build log ---\n"+xcodeFailureLog) {
		t.Fatalf("failed session_run answer:\n%s", txt)
	}
}

func TestSessionTestFailureCarriesTheErrorLines(t *testing.T) {
	s, m, _ := newServer(t)
	m.Backends["fake"] = &xcodeFailure{}
	dev := panelAgent("dev", identity.Developer)
	x := openToolSession(t, m, dev, t.TempDir())
	reply := callTool(t, s, dev, "session_test", map[string]any{"session": x.ID})
	txt, failed := toolText(t, reply)
	structured, _ := reply["result"].(map[string]any)["structuredContent"].(map[string]any)
	errs, _ := structured["errors"].([]any)
	if !failed || len(errs) != 1 || errs[0] != "error: 'swift' not found on PATH (run 'sweetpad setup' to install the pinned Swift)" ||
		!strings.HasPrefix(structured["error"].(string), errs[0].(string)+"\nx86sim exited 65") ||
		!strings.Contains(txt, `"errors": [`) || structured["log_url"] != "http://panel.test/api/sessions/"+x.ID+"/files/logs/"+structured["log"].(string) ||
		!strings.Contains(txt, `"log_url": "http://panel.test/api/sessions/`+x.ID+`/files/logs/test-`) {
		t.Fatalf("failed session_test answer: %v", reply)
	}
}

func TestSessionGetGivesFileURLs(t *testing.T) {
	s, m, _ := newServer(t)
	dev := panelAgent("dev", identity.Developer)
	x := openToolSession(t, m, dev, "")
	if _, err := m.Run(t.Context(), store.Actor{Kind: "agent", Name: dev.Name(), Org: dev.P.Org, Owner: dev.P.Subject()}, x.ID, "", nil); err != nil {
		t.Fatal(err)
	}
	reply := callTool(t, s, dev, "session_get", map[string]any{"session": x.ID})
	txt, failed := toolText(t, reply)
	var got struct {
		Files map[string][]string
		URLs  map[string][]string
	}
	if err := json.Unmarshal([]byte(txt), &got); failed || err != nil || len(got.Files["logs"]) != 1 || len(got.URLs["logs"]) != 1 {
		t.Fatalf("session_get: %s, %v", txt, err)
	}
	name := filepath.Base(got.Files["logs"][0])
	if !filepath.IsAbs(got.Files["logs"][0]) || got.URLs["logs"][0] != "http://panel.test/api/sessions/"+x.ID+"/files/logs/"+name {
		t.Fatalf("log %q, url %q", got.Files["logs"][0], got.URLs["logs"][0])
	}
}

func TestSessionLogReadsTailsAndGrepsWithinBounds(t *testing.T) {
	s, m, _ := newServer(t)
	m.Backends["fake"] = &xcodeFailure{}
	dev := panelAgent("dev", identity.Developer)
	x := openToolSession(t, m, dev, "")
	callTool(t, s, dev, "session_run", map[string]any{"session": x.ID})

	txt, failed := toolText(t, callTool(t, s, dev, "session_log", map[string]any{"session": x.ID, "tail": 2}))
	// the log ends with Graftdeck's line on how the run ended (the reason first), after the build's own output
	if failed || !strings.HasPrefix(txt, "build-") || !strings.Contains(txt, "/files/logs/build-") ||
		!strings.Contains(txt, "the last 2 lines:\n== graftdeck run failed after 0s: error: Unknown configuration \"Debug\"") ||
		!strings.HasSuffix(txt, "x86sim dev build exited 1 (log: /remote/build.log)") {
		t.Fatalf("tail: %s", txt)
	}
	txt, failed = toolText(t, callTool(t, s, dev, "session_log", map[string]any{"session": x.ID, "grep": "UNKNOWN configuration"}))
	// the build's own line (after the two header lines) and Graftdeck's closing line that repeats the reason
	if failed || !strings.Contains(txt, "2 lines contain") ||
		!strings.Contains(txt, "\n6: error: Unknown configuration \"Debug\" (configurations: Development, Production)\n") ||
		!strings.HasSuffix(txt, ": == graftdeck run failed after 0s: error: Unknown configuration \"Debug\" (configurations: Development, Production)") {
		t.Fatalf("grep: %s", txt)
	}
	requireToolError(t, s, dev, "session_log", map[string]any{"session": x.ID, "name": "../session.json"}, "no log")

	// a log of many MB: the answer stays small
	big := strings.Repeat("CompileSwift normal arm64 "+strings.Repeat("/very/long/path", 20)+"\n", 30000)
	if err := os.WriteFile(filepath.Join(m.Store.Dir(x.ID), "logs", "test-big.log"), []byte(big), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range []map[string]any{{"tail": 2000}, {"tail": 1e9, "grep": "compileswift"}} {
		args["session"], args["name"] = x.ID, "test-big.log"
		txt, failed = toolText(t, callTool(t, s, dev, "session_log", args))
		if failed || len(txt) > sessionLogBytes+1000 || !strings.Contains(txt, "narrow it") {
			t.Fatalf("big log answer %d bytes: %.300s", len(txt), txt)
		}
	}

	// the same permission as reading the session: its organization's members may, another organization may not
	viewer := panelAgent("viewer", identity.Viewer)
	if txt, failed = toolText(t, callTool(t, s, viewer, "session_log", map[string]any{"session": x.ID, "name": "test-big.log", "tail": 1})); failed {
		t.Fatalf("a viewer of the organization could not read the log: %s", txt)
	}
	other := panelAgent("other", identity.Admin)
	other.P.Org, other.P.Token.Org = "o2", "o2"
	requireToolError(t, s, other, "session_log", map[string]any{"session": x.ID}, "no session")
}

// The example upload_start gives is run as it is: one PUT up to max_chunk_bytes, chunks above it (P5).
func TestUploadExampleRuns(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl is not installed")
	}
	const token = "test-token-value"
	type upload struct {
		mu       sync.Mutex
		received int64
		puts     int
		hash     hash.Hash
	}
	serve := func(t *testing.T, chunk int64, u *upload) *httptest.Server {
		h := sha256.New()
		u.hash = h
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			u.mu.Lock()
			defer u.mu.Unlock()
			off, err := strconv.ParseInt(r.Header.Get("Upload-Offset"), 10, 64)
			if r.Method != http.MethodPut || r.Header.Get("Authorization") != "Bearer "+token || err != nil || off != u.received {
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			n, err := io.Copy(h, http.MaxBytesReader(w, r.Body, chunk))
			if err != nil || n == 0 {
				http.Error(w, "request body too large or empty", http.StatusBadRequest)
				return
			}
			u.received += n
			u.puts++
			fmt.Fprintf(w, `{"received":%d}`, u.received)
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	for _, tc := range []struct {
		name        string
		size, chunk int64
		puts        int
	}{
		{"one PUT", 3000, 1024 * 4, 1},
		{"exact multiple", 3 * 1024, 1024, 3},
		{"remainder", 3*1024 + 7, 1024, 4},
		{"over max_chunk_bytes", uploadChunkBytes + 1000, uploadChunkBytes, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			name := "My App.zip"
			f, err := os.Create(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			// sparse, with marks at the start and the end so the order of the chunks counts
			if err := f.Truncate(tc.size); err != nil {
				t.Fatal(err)
			}
			f.WriteAt([]byte("start"), 0)
			f.WriteAt([]byte("end"), tc.size-3)
			f.Close()
			want := sha256.New()
			in, _ := os.Open(f.Name())
			io.Copy(want, in)
			in.Close()

			u := &upload{}
			srv := serve(t, tc.chunk, u)
			example := uploadExample(name, srv.URL+"/api/uploads/up_1", tc.size, tc.chunk)
			if strings.Contains(example, "\n") {
				t.Fatalf("example is not one line: %s", example)
			}
			cmd := exec.Command("sh", "-c", example)
			cmd.Dir, cmd.Env = dir, append(os.Environ(), "TOKEN="+token)
			out, err := cmd.CombinedOutput()
			u.mu.Lock()
			defer u.mu.Unlock()
			if err != nil || u.received != tc.size || u.puts != tc.puts || !bytes.Equal(u.hash.Sum(nil), want.Sum(nil)) ||
				strings.Contains(string(out), "stopped") {
				t.Fatalf("example %q: %v, received %d of %d in %d PUTs (want %d), output %s", example, err, u.received, tc.size, u.puts, tc.puts, out)
			}
		})
	}
}

func TestUploadStartGivesAChunkedExampleOverTheChunkLimit(t *testing.T) {
	s, m, _ := newServer(t)
	Register(s, Deps{Manager: m, Uploads: &projects.Store{Root: t.TempDir(), Limits: projects.DefaultLimits}, PanelURL: "http://panel.test"})
	dev := agentTok("dev", "dev", identity.Developer)
	for size, want := range map[int]string{1000: "curl -sSf -X PUT --data-binary @'App.zip'", uploadChunkBytes + 1: `wc -c < "$f"`} {
		txt, failed := toolText(t, callTool(t, s, dev, "upload_start", map[string]any{"name": "App.zip", "size": size}))
		var got struct {
			URL, Example string
			Chunk        int `json:"max_chunk_bytes"`
		}
		if err := json.Unmarshal([]byte(txt), &got); failed || err != nil || got.Chunk != uploadChunkBytes ||
			got.Example != uploadExample("App.zip", got.URL, int64(size), uploadChunkBytes) || !strings.Contains(got.Example, want) ||
			strings.Contains(txt, `\u003c`) {
			t.Fatalf("upload_start for %d bytes: %s", size, txt)
		}
	}
}
