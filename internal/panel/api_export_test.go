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
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/logx"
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

// A viewer of the organization downloads one session as a zip: README.txt first with what a stranger needs, the
// activity, the logs, test results and Graftdeck's own lines about it; screenshots and recordings only named; every
// secret masked and ordinary log text kept.
func TestSessionExportZip(t *testing.T) {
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
			"event": "build.end", "ok": false, "duration_ms": 12300, "err": "build: exit status 65", "first_error": "Hello.swift:3:1: error: cannot find 'Foo' in scope", "log": "build-101010.log"},
		map[string]any{"ts": at(2 * time.Second), "level": "INFO", "msg": "device tool", "component": "session", "session_id": id, "actor": "agent:claude",
			"event": "tool.type", "ok": true, "args": `text="Authorization: Bearer ` + secretToken + `"`},
		map[string]any{"ts": at(3 * time.Second), "level": "ERROR", "msg": "tests finished", "component": "session", "session_id": id, "actor": "agent:claude",
			"event": "test.end", "run": "test-abc", "ok": false, "passed": 3, "failed": 1, "skipped": 0, "duration_ms": 40000, "err": "1 test failed"})
	put(t, filepath.Join(dir, "logs", "build-101010.log"), "CompileSwift /Users/dev/src/Hello/Hello.swift\nCopyPNGFile AppIcon60x60@2x.png\n"+
		"export DB_PASSWORD=hunter2\ngit clone https://okan:s3cretpw@github.com/o/r.git\n-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEAu1SU1LfVLPHCozMxH2Mo4lgOEePzNm0t\n"+
		"-----END RSA PRIVATE KEY-----\nsetup key "+token+"\nHello.swift:3:1: error: cannot find 'Foo' in scope\n** BUILD FAILED **\n", time.Time{})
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
	for _, s := range []string{"Graftdeck          test", "Session            " + id, "Engine             fake", "Opened by          human: d***@example.com",
		"Ended              not yet", "Last build         failed after 12.3 s", "first error      Hello.swift:3:1: error: cannot find 'Foo' in scope",
		"error            build: exit status 65", "Last test run      3 passed, 1 failed, 0 skipped; failed after 40.0 s", "Project            none",
		"screenshots/shot-1.png", "recordings/rec-1.mp4", "tests/test-abc/screenshot-1.png", "logs/crash.bin  12 bytes  (not a text file)",
		fmt.Sprintf("%-22s %s", "logs/", "build, test and device logs (1)"), "Masked", "private key blocks"} {
		if !strings.Contains(readme, s) {
			t.Errorf("README.txt lacks %q:\n%s", s, readme)
		}
	}
	activity := files["activity.txt"]
	if !regexp.MustCompile(`(?m)^\S+ \S+  build\.end\s+failed\s+12\.3 s  human:d\*\*\*@example\.com  Hello\.swift:3:1: error: cannot find 'Foo' in scope · build: exit status 65$`).MatchString(activity) {
		t.Errorf("activity.txt lacks the failed build row:\n%s", activity)
	}
	for _, name := range []string{"activity.jsonl", "graftdeck.jsonl"} {
		sc := bufio.NewScanner(strings.NewReader(files[name]))
		n := 0
		for sc.Scan() {
			if n++; !json.Valid(sc.Bytes()) {
				t.Errorf("%s line %d is not JSON after masking: %s", name, n, sc.Text())
			}
		}
		if n == 0 {
			t.Errorf("%s is empty", name)
		}
	}
	if !strings.Contains(files["activity.jsonl"], `Authorization: Bearer [masked]`) {
		t.Errorf("activity.jsonl: %s", files["activity.jsonl"])
	}
	own := files["graftdeck.jsonl"]
	if !strings.Contains(own, "for this session") || strings.Index(own, "rotated line") > strings.Index(own, "for this session") ||
		strings.Contains(own, "other session") || strings.Contains(own, "ffffffff") || !strings.Contains(own, `"to":"d***@example.com"`) {
		t.Errorf("graftdeck.jsonl: want this session's lines, oldest file first:\n%s", own)
	}
	build := files["logs/build-101010.log"]
	for _, s := range []string{"/Users/dev/src/Hello/Hello.swift", "AppIcon60x60@2x.png", "DB_PASSWORD=[masked]", "https://[masked]@github.com/o/r.git",
		"[masked private key]\nsetup key [masked]\nHello.swift:3:1: error: cannot find 'Foo' in scope\n** BUILD FAILED **"} {
		if !strings.Contains(build, s) {
			t.Errorf("build log lacks %q:\n%s", s, build)
		}
	}
	for name, content := range files {
		for _, secret := range []string{token, secretToken, secretSess, "hunter2", "s3cretpw", "MIIEow", "dev@example.com"} {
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

// Graftdeck's own log is exported to the installation's admins only, filtered like /api/logs plus a time window, oldest
// first across rotated files, masked and gzipped.
func TestLogExportForInstallationAdmins(t *testing.T) {
	e := newEnv(t)
	viewer := e.member(t, "viewer@example.com", identity.Viewer)
	orgAdmin := e.member(t, "admin@example.com", identity.Admin)
	put(t, filepath.Join(e.s.LogsDir, "graftdeck.jsonl.1"), `{"ts":"2026-12-10T08:00:00Z","level":"INFO","msg":"older line","component":"relay","session_id":"sess-a"}`+"\n"+
		`{"ts":"2026-12-10T08:00:01Z","level":"WARN","msg":"older b","component":"relay","session_id":"sess-b"}`+"\nnot json\n", time.Time{})
	logx.For("relay").Warn("relay failed", "event", "relay.error", "session_id", "sess-a", "authorization", "Bearer "+secretToken, "user", "ops@example.com")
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
		raw, _ := io.ReadAll(zr)
		if bytes.Contains(raw, []byte(secretToken)) || bytes.Contains(raw, []byte("ops@example.com")) {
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
	if len(got) != 2 || got[0]["msg"] != "older line" || got[1]["msg"] != "relay failed" || got[1]["authorization"] != "[masked]" || got[1]["user"] != "o***@example.com" {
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
