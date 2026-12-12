package panel

import (
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/logx"
	"github.com/graftdeck/graftdeck/internal/session"
	"github.com/graftdeck/graftdeck/internal/store"
)

// get sends a GET as a browser with cookie c and returns the whole answer, headers included.
func (e *env) get(t *testing.T, c *http.Cookie, path string) (*http.Response, []byte) {
	t.Helper()
	req, _ := http.NewRequest("GET", e.srv.URL+path, nil)
	if c != nil {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

// unzip returns an archive's files by name, in their order in the archive.
func unzip(t *testing.T, b []byte) (map[string]string, []string) {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatalf("not a zip: %v (%d bytes: %.200s)", err, len(b), b)
	}
	files, names := map[string]string{}, []string{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(rc)
		rc.Close()
		files[f.Name], names = string(data), append(names, f.Name)
	}
	return files, names
}

func checkJSONLines(t *testing.T, name, content string) int {
	t.Helper()
	sc := bufio.NewScanner(strings.NewReader(content))
	n := 0
	for sc.Scan() {
		n++
		if !json.Valid(sc.Bytes()) {
			t.Errorf("%s line %d is not JSON: %s", name, n, sc.Text())
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("reading %s: %v", name, err)
	}
	return n
}

func put(t *testing.T, path, content string, mod time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if !mod.IsZero() {
		os.Chtimes(path, mod, mod)
	}
}

func appendEvents(t *testing.T, dir string, lines ...map[string]any) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(dir, "events.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, l := range lines {
		b, _ := json.Marshal(l)
		f.Write(append(b, '\n'))
	}
}

const (
	secretToken = "gdk_0123456789abcdef0123456789abcdef0123456789abcdef"
	secretSess  = "gds_aabbccddeeff00112233445566778899aabbccddeeff0011"
)

type exportAppLogEngine struct {
	fake
	captures int
}

func (b *exportAppLogEngine) AppLog(ctx context.Context, d backend.Device, bundle string, lines int, follow bool, w io.Writer) error {
	deadline, bounded := ctx.Deadline()
	if !bounded || time.Until(deadline) > 20*time.Second || d.ID != "DEV-1" || bundle != "lab.x" || lines != 5000 || follow {
		return fmt.Errorf("unexpected app log request: %s, %s, %d lines, follow=%t, deadline=%v", d.ID, bundle, lines, follow, deadline)
	}
	b.captures++
	_, err := fmt.Fprintf(w, "app output %d\nlast crash report\n", b.captures)
	return err
}

func TestSessionExportCapturesLiveAppLogsAndKeepsThemAfterClose(t *testing.T) {
	f := fixture(t)
	b := &exportAppLogEngine{}
	f.Manager.Backends["fake"] = b
	actor := store.Actor{Kind: "human", Name: "Owner", Org: f.org, Owner: "user:" + f.owner.ID}
	s, err := f.Manager.Up(t.Context(), actor, "fake", backend.Target{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Manager.Run(t.Context(), actor, s.ID, "", nil); err != nil {
		t.Fatal(err)
	}
	_, viewer := f.member(t, identity.Viewer)
	path := "/api/sessions/" + s.ID
	export := func() map[string]string {
		t.Helper()
		w := f.call("GET", path+"/export", viewer, "")
		if w.Code != http.StatusOK {
			t.Fatalf("export: %d %s", w.Code, w.Body.String())
		}
		files, _ := unzip(t, w.Body.Bytes())
		return files
	}
	live := export()
	name := ""
	for n, data := range live {
		if strings.HasPrefix(n, "logs/app-lab.x-") && strings.HasSuffix(n, ".log") && strings.Contains(data, " · export\napp output 1\nlast crash report\n") {
			name = n
		}
	}
	if name == "" || !strings.Contains(live["README.txt"], "app logs") {
		t.Fatalf("live archive has no app log, README:\n%s", live["README.txt"])
	}
	if err := f.Manager.Down(t.Context(), actor, s.ID, "test"); err != nil {
		t.Fatal(err)
	}
	closed := export()
	if b.captures != 2 || closed[name] != live[name] {
		t.Fatalf("closed export made %d captures and kept %q", b.captures, closed[name])
	}
	for n, data := range closed {
		if strings.HasPrefix(n, "logs/app-lab.x-") && strings.Contains(data, " · session closed\napp output 2\nlast crash report\n") {
			w := f.call("GET", path+"/files/"+n, viewer, "")
			if w.Code != http.StatusOK || w.Body.String() != data {
				t.Fatalf("saved file: %d %q", w.Code, w.Body.String())
			}
			return
		}
	}
	t.Fatal("closed archive is missing the snapshot taken at release")
}

// A viewer of the organization downloads one session as a zip: README.txt first with what a stranger needs, the
// activity, the logs, test results and Graftdeck's own lines about it; screenshots and recordings only named; every
// secret masked and ordinary log text kept.
func TestSessionExportZip(t *testing.T) {
	const home = "/home/agent"
	const firstError = "/src/Hello/Hello.swift:3:1: error: cannot find 'Foo' in scope"
	t.Setenv("HOME", home)
	e := newEnv(t)
	viewer := e.member(t, "viewer@example.com", identity.Viewer)
	sess, err := e.m.Up(context.Background(), store.Actor{Kind: "human", Name: "dev@example.com", Org: e.org, Owner: "user:x"}, "", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	id, dir, now := sess.ID, e.m.Store.Dir(sess.ID), time.Now().UTC()
	at := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339Nano) }
	appendEvents(t, dir,
		map[string]any{"ts": at(time.Second), "level": "ERROR", "msg": "build failed", "component": "session", "session_id": id, "actor": "human:dev@example.com",
			"event": "build.end", "ok": false, "duration_ms": 12300, "err": "build: exit status 65", "first_error": home + firstError, "log": "build-101010.log"},
		map[string]any{"ts": at(2 * time.Second), "level": "INFO", "msg": "device tool", "component": "session", "session_id": id, "actor": "agent:claude",
			"event": "tool.type", "ok": true, "args": `text="Authorization: Bearer ` + secretToken + `"`},
		map[string]any{"ts": at(3 * time.Second), "level": "ERROR", "msg": "tests finished", "component": "session", "session_id": id, "actor": "agent:claude",
			"event": "test.end", "run": "test-abc", "ok": false, "passed": 3, "failed": 1, "skipped": 0, "duration_ms": 40000, "err": "1 test failed"})
	put(t, filepath.Join(dir, "logs", "build-101010.log"), "CompileSwift "+home+"/Library/Developer/Hello.swift /home/agent2/src/Hello.swift /src/Hello.swift\n"+
		"CopyPNGFile AppIcon60x60@2x.png\n"+
		"export DB_PASSWORD=hunter2\ngit clone https://okan:s3cretpw@github.com/o/r.git\n-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEAu1SU1LfVLPHCozMxH2Mo4lgOEePzNm0t\n"+
		"-----END RSA PRIVATE KEY-----\nsetup key "+token+"\n"+home+firstError+"\n** BUILD FAILED **\n", time.Time{})
	put(t, filepath.Join(dir, "logs", "crash.bin"), "MDMP\x00\x00binary", time.Time{})
	put(t, filepath.Join(dir, "terminal", "shell-1.cast"), "{\"version\":2}\n[0.1,\"o\",\"$ curl -H 'Cookie: graftdeck_session="+secretSess+"' /api/me\\r\\n\"]\n", time.Time{})
	put(t, filepath.Join(dir, "tests", "test-abc", "junit.xml"), `<testsuite tests="4" failures="1"><testcase name="testLogin"/></testsuite>`, time.Time{})
	put(t, filepath.Join(dir, "tests", "test-abc", "summary.json"), `{"id":"test-abc","passed":3,"failed":1}`, time.Time{})
	put(t, filepath.Join(dir, "tests", "test-abc", "screenshot-1.png"), "\x89PNG", time.Time{})
	put(t, filepath.Join(dir, "screenshots", "shot-1.png"), "\x89PNG picture", time.Time{})
	put(t, filepath.Join(dir, "recordings", "rec-1.mp4"), "video", time.Time{})
	// Graftdeck's own log: a rotated older file and the current one, with another session's lines between
	put(t, filepath.Join(e.s.LogsDir, "graftdeck.jsonl.1"), `{"ts":"`+at(-time.Second)+`","level":"INFO","msg":"rotated line","component":"relay","session_id":"`+id+`"}`+"\n"+
		`{"ts":"`+at(-time.Second)+`","level":"INFO","msg":"other session","component":"relay","session_id":"20261212-000000-ffffffffffffffffffffffff"}`+"\n", time.Time{})
	logx.For("panel").Info("for this session", "event", "x", "session_id", id, "to", "dev@example.com", "authorization", "Bearer "+secretToken)
	logx.For("panel").Info("other session", "event", "x", "session_id", "20261212-000000-ffffffffffffffffffffffff")

	resp, b := e.get(t, viewer, "/api/sessions/"+id+"/export")
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/zip" ||
		resp.Header.Get("Content-Disposition") != `attachment; filename="graftdeck-`+id+`.zip"` {
		t.Fatalf("viewer export: %d %v %.300s", resp.StatusCode, resp.Header, b)
	}
	files, names := unzip(t, b)
	want := []string{"README.txt", "activity.txt", "activity.jsonl", "logs/build-101010.log", "terminal/shell-1.cast",
		"tests/test-abc/junit.xml", "tests/test-abc/summary.json", "graftdeck.jsonl"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("archive holds %v, want %v", names, want)
	}

	readme := files["README.txt"]
	if !strings.HasPrefix(readme, "Graftdeck export of one device session\n======================================\n\n"+
		"Masking is automatic and best-effort. Before you share this archive, look through it for credentials,\n"+
		"personal data, local paths and private project details.\n") {
		t.Errorf("README.txt does not open with the review advice:\n%s", readme)
	}
	for _, s := range []string{"Graftdeck          test", "Session            " + id, "Engine             fake", "Opened by          human: [email]",
		"Ended              not yet", "Last build         failed after 12.3 s", "first error      ~" + firstError,
		"error            build: exit status 65", "Last test run      3 passed, 1 failed, 0 skipped; failed after 40.0 s", "Project            none",
		"screenshots/shot-1.png", "recordings/rec-1.mp4", "tests/test-abc/screenshot-1.png", "logs/crash.bin  12 bytes  (not a text file)",
		fmt.Sprintf("%-22s %s", "logs/", "build and test logs, saved app logs and other device logs (1)"), "Masked\n------", "private key blocks",
		"e-mail addresses are replaced with [email]", "the server's home directory in paths is replaced with ~"} {
		if !strings.Contains(readme, s) {
			t.Errorf("README.txt lacks %q:\n%s", s, readme)
		}
	}
	activity := files["activity.txt"]
	if !regexp.MustCompile(`(?m)^\S+ \S+  build\.end\s+failed\s+12\.3 s  human:\[email\]  ` + regexp.QuoteMeta("~"+firstError) + ` · build: exit status 65$`).MatchString(activity) {
		t.Errorf("activity.txt lacks the failed build row:\n%s", activity)
	}
	for _, name := range []string{"activity.jsonl", "graftdeck.jsonl"} {
		if checkJSONLines(t, name, files[name]) == 0 {
			t.Errorf("%s is empty", name)
		}
	}
	if !strings.Contains(files["activity.jsonl"], `Authorization: Bearer [masked]`) {
		t.Errorf("activity.jsonl: %s", files["activity.jsonl"])
	}
	own := files["graftdeck.jsonl"]
	if !strings.Contains(own, "for this session") || strings.Index(own, "rotated line") > strings.Index(own, "for this session") ||
		strings.Contains(own, "other session") || strings.Contains(own, "ffffffff") || !strings.Contains(own, `"to":"[email]"`) {
		t.Errorf("graftdeck.jsonl: want this session's lines, oldest file first:\n%s", own)
	}
	build := files["logs/build-101010.log"]
	for _, s := range []string{"CompileSwift ~/Library/Developer/Hello.swift /home/agent2/src/Hello.swift /src/Hello.swift", "AppIcon60x60@2x.png",
		"DB_PASSWORD=[masked]", "https://[masked]@github.com/o/r.git", "[masked private key]\nsetup key [masked]\n~" + firstError + "\n** BUILD FAILED **"} {
		if !strings.Contains(build, s) {
			t.Errorf("build log lacks %q:\n%s", s, build)
		}
	}
	for name, content := range files {
		for _, secret := range []string{token, secretToken, secretSess, "hunter2", "s3cretpw", "MIIEow", "example.com", home + "/"} {
			if strings.Contains(content, secret) {
				t.Errorf("%s still holds %q", name, secret)
			}
		}
	}
}

// Another organization's session cannot be exported (it does not exist for them); signed out, nothing.
func TestSessionExportStaysInsideTheOrganization(t *testing.T) {
	e := newEnv(t)
	sess, err := e.m.Up(context.Background(), store.Actor{Kind: "human", Name: "Owner", Org: e.org, Owner: "user:x"}, "", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	code, b := e.do(t, "POST", "/api/admin/orgs", map[string]any{"name": "Other"})
	var o2 identity.Org
	json.Unmarshal(b, &o2)
	if code != 200 {
		t.Fatalf("org: %d %s", code, b)
	}
	if code, _ := e.do(t, "POST", "/api/me/org", map[string]any{"org": o2.ID}); code != 200 {
		t.Fatalf("switch: %d", code)
	}
	outsider := e.member(t, "out@example.com", identity.Admin)
	if resp, b := e.get(t, outsider, "/api/sessions/"+sess.ID+"/export"); resp.StatusCode != 404 || resp.Header.Get("Content-Type") == "application/zip" {
		t.Fatalf("another organization's session exported: %d %.200s", resp.StatusCode, b)
	}
	if resp, _ := e.get(t, nil, "/api/sessions/"+sess.ID+"/export"); resp.StatusCode != 401 {
		t.Fatalf("signed out: %d", resp.StatusCode)
	}
}

// Over its size cap an export leaves out the oldest log files and says so; past its time limit it still ends as a
// zip that opens, with INCOMPLETE.txt naming what is missing.
func TestSessionExportCapAndTimeLimit(t *testing.T) {
	e := newEnv(t)
	sess, err := e.m.Up(context.Background(), store.Actor{Kind: "human", Name: "Owner", Org: e.org, Owner: "user:x"}, "", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	dir := e.m.Store.Dir(sess.ID)
	put(t, filepath.Join(dir, "logs", "old.log"), strings.Repeat("old line\n", 8<<10), time.Now().Add(-2*time.Hour))
	put(t, filepath.Join(dir, "logs", "new.log"), "new line\n", time.Time{})
	var used int64
	for _, p := range []string{filepath.Join(dir, "events.jsonl"), filepath.Join(dir, "logs", "new.log"), filepath.Join(e.s.LogsDir, ownLog)} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		used += fi.Size()
	}
	defer func(n int64) { exportMaxBytes = n }(exportMaxBytes)
	exportMaxBytes = used + 32<<10 // old.log (72 KB) does not fit; lines the log gains meanwhile do

	code, b := e.do(t, "GET", "/api/sessions/"+sess.ID+"/export", nil)
	files, _ := unzip(t, b)
	if code != 200 || files["logs/new.log"] != "new line\n" || files["logs/old.log"] != "" ||
		!regexp.MustCompile(`Left out\n  logs/old\.log  72 KB  \(over the \d+ KB an export reads \(the oldest files go first\)\)`).MatchString(files["README.txt"]) {
		t.Fatalf("capped export: %d %v\n%s", code, len(files), files["README.txt"])
	}

	defer func(d time.Duration) { exportTimeout = d }(exportTimeout)
	exportTimeout = time.Nanosecond
	code, b = e.do(t, "GET", "/api/sessions/"+sess.ID+"/export", nil)
	files, names := unzip(t, b)
	if code != 200 || names[0] != "README.txt" || names[len(names)-1] != "INCOMPLETE.txt" ||
		!strings.Contains(files["INCOMPLETE.txt"], "activity.txt\n  activity.jsonl\n  logs/new.log") {
		t.Fatalf("export past its time limit: %d %v\n%s", code, names, files["INCOMPLETE.txt"])
	}
}

type exportPauseWriter struct {
	*httptest.ResponseRecorder
	entry string
}

func (w *exportPauseWriter) Write(p []byte) (int, error) {
	// The ZIP header carries the entry's name, so the timer fires while its contents are being written.
	if w.entry != "" && bytes.Contains(p, []byte(w.entry)) {
		w.entry = ""
		time.Sleep(exportTimeout + time.Second)
	}
	return w.ResponseRecorder.Write(p)
}

func TestSessionExportTimeLimitKeepsJSONLinesValid(t *testing.T) {
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sess := &store.Session{ID: store.NewID(), Created: time.Now()}
	if err := st.Create(sess); err != nil {
		t.Fatal(err)
	}
	s := &Server{Manager: &session.Manager{Store: st}, log: logx.For("panel")}
	const name = "logs/events.jsonl"
	const lines = 4096
	var log strings.Builder
	// Data that does not compress away makes the ZIP flush before the entry ends.
	random := rand.NewChaCha8([32]byte{})
	var payload [64]byte
	for range lines {
		random.Read(payload[:])
		fmt.Fprintf(&log, "{\"msg\":\"%x\"}\n", payload[:])
	}
	put(t, filepath.Join(st.Dir(sess.ID), name), log.String(), time.Time{})

	synctest.Test(t, func(t *testing.T) {
		r := httptest.NewRequest("GET", "/api/sessions/"+sess.ID+"/export", nil)
		r.SetPathValue("id", sess.ID)
		w := &exportPauseWriter{ResponseRecorder: httptest.NewRecorder(), entry: name}
		s.exportSession(w, r)
		files, names := unzip(t, w.Body.Bytes())
		if w.Code != 200 || !strings.Contains(files["INCOMPLETE.txt"], name+" (from byte ") {
			t.Fatalf("export did not stop partway through %s: %d %v\n%s", name, w.Code, names, files["INCOMPLETE.txt"])
		}
		for _, entry := range names {
			if strings.HasSuffix(entry, ".jsonl") {
				n := checkJSONLines(t, entry, files[entry])
				if entry == name && (n == 0 || n >= lines) {
					t.Errorf("%s has %d lines, want a partial entry", entry, n)
				}
			}
		}
	})
}

// Graftdeck's own log is exported to the installation's admins only, filtered like /api/logs plus a time window, oldest
// first across rotated files, masked and gzipped.
func TestLogExportForInstallationAdmins(t *testing.T) {
	t.Setenv("HOME", "/home/agent")
	e := newEnv(t)
	viewer := e.member(t, "viewer@example.com", identity.Viewer)
	orgAdmin := e.member(t, "admin@example.com", identity.Admin)
	put(t, filepath.Join(e.s.LogsDir, "graftdeck.jsonl.1"), `{"ts":"2026-12-10T08:00:00Z","level":"INFO","msg":"older line","component":"relay","session_id":"sess-a"}`+"\n"+
		`{"ts":"2026-12-10T08:00:01Z","level":"WARN","msg":"older b","component":"relay","session_id":"sess-b"}`+"\nnot json\n", time.Time{})
	logx.For("relay").Warn("relay failed", "event", "relay.error", "session_id", "sess-a", "authorization", "Bearer "+secretToken,
		"user", "ops@example.com", "file", "/home/agent/relay.log")
	logx.For("panel").Info("for b", "event", "x", "session_id", "sess-b")

	for _, c := range []*http.Cookie{viewer, orgAdmin} {
		if resp, b := e.get(t, c, "/api/logs/export?session=sess-a"); resp.StatusCode != 403 {
			t.Fatalf("not an admin of the installation: %d %s", resp.StatusCode, b)
		}
	}
	if resp, _ := e.get(t, nil, "/api/logs/export"); resp.StatusCode != 401 {
		t.Fatalf("signed out: %d", resp.StatusCode)
	}
	lines := func(query string) []map[string]any {
		t.Helper()
		resp, b := e.get(t, e.owner, "/api/logs/export?"+query)
		if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/gzip" || resp.Header.Get("Content-Encoding") != "" ||
			!regexp.MustCompile(`^attachment; filename="graftdeck-logs-\d{8}-\d{6}\.jsonl\.gz"$`).MatchString(resp.Header.Get("Content-Disposition")) {
			t.Fatalf("%s: %d %v", query, resp.StatusCode, resp.Header)
		}
		zr, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		defer zr.Close()
		raw, err := io.ReadAll(zr)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(raw, []byte(secretToken)) || bytes.Contains(raw, []byte("example.com")) {
			t.Fatalf("%s: not masked: %s", query, raw)
		}
		var out []map[string]any
		for _, l := range bytes.Split(bytes.TrimSpace(raw), []byte("\n")) {
			var m map[string]any
			if err := json.Unmarshal(l, &m); err != nil {
				t.Fatalf("%s: %q is not JSON", query, l)
			}
			out = append(out, m)
		}
		return out
	}
	got := lines("session=sess-a")
	if len(got) != 2 || got[0]["msg"] != "older line" || got[1]["msg"] != "relay failed" || got[1]["authorization"] != "[masked]" ||
		got[1]["user"] != "[email]" || got[1]["file"] != "~/relay.log" {
		t.Fatalf("session=sess-a: %v", got)
	}
	if got := lines("session=sess-a&since=2026-12-11"); len(got) != 1 || got[0]["msg"] != "relay failed" {
		t.Fatalf("since: %v", got)
	}
	if got := lines("level=warn&component=relay&q=OLDER"); len(got) != 1 || got[0]["msg"] != "older b" {
		t.Fatalf("level, component and text: %v", got)
	}
	if code, b, _ := e.send(t, e.owner, "GET", "/api/logs/export?until=yesterday", nil); code != 400 || !strings.Contains(string(b), "until") {
		t.Fatalf("a wrong time: %d %s", code, b)
	}
	defer func(d time.Duration) { exportTimeout = d }(exportTimeout)
	exportTimeout = 0
	if got := lines("session=sess-a"); len(got) != 1 || got[0]["event"] != "logs.export.cut" ||
		!strings.Contains(fmt.Sprint(got[0]["msg"]), "stopped at its time limit") {
		t.Fatalf("timed-out log export: %v", got)
	}
}

// README.txt names where the project came from, never its path or a repository's address: a folder on the server, an
// upload, a git checkout.
func TestSessionExportNamesTheProjectSource(t *testing.T) {
	e := newEnv(t)
	readme := func(body map[string]any) string {
		t.Helper()
		code, b := e.do(t, "POST", "/api/sessions", body)
		var j job
		json.Unmarshal(b, &j)
		if code != 202 || e.waitJob(t, j.ID).State != "done" {
			t.Fatalf("session %v: %d %s", body, code, b)
		}
		code, b = e.do(t, "GET", "/api/sessions/"+j.Session+"/export", nil)
		files, _ := unzip(t, b)
		if code != 200 {
			t.Fatalf("export: %d", code)
		}
		return files["README.txt"]
	}
	if r := readme(map[string]any{"project": "HelloWorld"}); !strings.Contains(r, "\nProject            folder (HelloWorld)\n") {
		t.Errorf("folder project:\n%s", r)
	}
	plist, err := os.ReadFile(filepath.Join("..", "projects", "testdata", "Info.bin.plist"))
	if err != nil {
		t.Fatal(err)
	}
	ipa := e.sendUpload(t, e.owner, "Hello.ipa", zipWith(t, map[string][]byte{"Payload/Hello.app/Info.plist": plist}))
	if r := readme(map[string]any{"upload": ipa}); !strings.Contains(r, "\nProject            upload of a built app (Hello.ipa)\n") || strings.Contains(r, e.home) {
		t.Errorf("uploaded app:\n%s", r)
	}
	checkout := &store.Session{Project: filepath.Join(e.s.CheckoutsDir, e.org, "20261212-000000-abcdef012345"), Stats: map[string]any{"source": "app"}}
	if got := e.s.projectKind(checkout); got != "git repository (app)" {
		t.Errorf("git checkout: %q", got)
	}
}
