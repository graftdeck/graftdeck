package panel

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/projects"
	"github.com/graftdeck/graftdeck/internal/store"
)

type gitRetryEngine struct {
	*fake
	failLaunch bool
}

func (b *gitRetryEngine) Sync(_ context.Context, _, project string) (string, error) {
	_, err := os.Stat(filepath.Join(project, "Example.xcodeproj"))
	return "/remote/Example", err
}

func (b *gitRetryEngine) Launch(ctx context.Context, d backend.Device, bundle string) error {
	if b.failLaunch {
		return errors.New("first launch failed")
	}
	return b.fake.Launch(ctx, d, bundle)
}

func TestGitCheckoutSurvivesAnAutorunFailureUntilSessionCleanup(t *testing.T) {
	f := fixture(t)
	b := &gitRetryEngine{fake: &fake{}, failLaunch: true}
	f.Manager.Backends["fake"] = b
	f.KeepUploads = time.Hour
	bin := t.TempDir()
	// Stand in for the HTTPS transport, leaving source recognition and the session's filesystem flow real.
	script := "#!/bin/sh\nwhile [ \"$1\" = -c ]; do shift 2; done\nif [ \"$1\" = clone ]; then\n  for dst do :; done\n  mkdir -p \"$dst/Example.xcodeproj\"\nfi\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	start := func(path, body string) job {
		t.Helper()
		w := f.call("POST", path, f.cookie, body)
		var started job
		if w.Code != http.StatusAccepted || json.Unmarshal(w.Body.Bytes(), &started) != nil || started.ID == "" {
			t.Fatalf("POST %s: %d %s", path, w.Code, w.Body)
		}
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if done, ok := f.jobs.get(started.ID); ok && done.State != "running" {
				return done
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("job %s did not finish", started.ID)
		return job{}
	}
	first := start("/api/sessions", `{"git":"https://8.8.8.8/Example.git","run":true}`)
	if first.State != "failed" || !strings.Contains(first.Err, "first launch failed") {
		t.Fatalf("first run: %+v", first)
	}
	sess, err := f.Manager.Store.Get(first.Session)
	if err != nil || sess.State != store.Ready {
		t.Fatalf("session should still accept a retry: %+v, %v", sess, err)
	}
	checkout := filepath.Dir(sess.Project)
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(checkout, old, old); err != nil {
		t.Fatalf("checkout disappeared after the launch failed: %v", err)
	}
	if n := f.pruneUploads(); n != 0 {
		t.Fatalf("pruned %d live checkouts", n)
	}
	b.failLaunch = false
	path := "/api/sessions/" + first.Session
	if retry := start(path+"/run", "{}"); retry.State != "done" {
		t.Fatalf("retry: %+v", retry)
	}
	if closed := start(path+"/down", "{}"); closed.State != "done" {
		t.Fatalf("close: %+v", closed)
	}
	if n := f.pruneUploads(); n != 1 {
		t.Fatalf("pruned %d checkouts after closing, want 1", n)
	}
	if _, err := os.Stat(checkout); !os.IsNotExist(err) {
		t.Fatalf("closed checkout still exists: %v", err)
	}
}

// sendUpload uploads data as cookie c would from the browser (one chunk) and returns the upload's id.
func (e *env) sendUpload(t *testing.T, c *http.Cookie, name string, data []byte) string {
	t.Helper()
	code, b, _ := e.send(t, c, "POST", "/api/uploads", map[string]any{"name": name, "size": len(data)})
	var st struct {
		URL    string
		Upload projects.Upload
	}
	json.Unmarshal(b, &st)
	if code != 200 || st.Upload.ID == "" {
		t.Fatalf("start upload: %d %s", code, b)
	}
	req, _ := http.NewRequest("PUT", e.srv.URL+st.URL, bytes.NewReader(data))
	req.AddCookie(c)
	req.Header.Set("Origin", e.srv.URL)
	req.Header.Set("Upload-Offset", "0")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("chunk: %d", resp.StatusCode)
	}
	return st.Upload.ID
}

func zipWith(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var zb bytes.Buffer
	zw := zip.NewWriter(&zb)
	for name, body := range files {
		w, _ := zw.Create(name)
		w.Write(body)
	}
	zw.Close()
	return zb.Bytes()
}

type appsAnswer struct {
	Apps     []appItem `json:"apps"`
	KeepDays int       `json:"keep_days"`
	MaxMB    int64     `json:"max_mb"`
}

func (e *env) apps(t *testing.T, c *http.Cookie) appsAnswer {
	t.Helper()
	code, b, _ := e.send(t, c, "GET", "/api/apps", nil)
	if code != 200 {
		t.Fatalf("apps: %d %s", code, b)
	}
	var a appsAnswer
	if err := json.Unmarshal(b, &a); err != nil {
		t.Fatal(err)
	}
	return a
}

// The library: what the organization uploaded, what each upload is, who may run and who may delete it.
func TestAppLibraryListsRunsAndDeletes(t *testing.T) {
	e := newEnv(t)
	e.s.KeepUploads = 14 * 24 * time.Hour
	// the library's device build runs on an engine that converts one (as x86sim does); see security_test.go for one that cannot
	e.m.Backends["fake"] = convertingFake{&fake{}, "fake"}
	plist, _ := os.ReadFile(filepath.Join("..", "projects", "testdata", "Info.device.bin.plist"))
	ipa := e.sendUpload(t, e.owner, "Hello.ipa", zipWith(t, map[string][]byte{"Payload/Hello.app/Info.plist": plist}))
	dev := e.member(t, "dev@example.com", identity.Developer)
	viewer := e.member(t, "viewer@example.com", identity.Viewer)
	proj := e.sendUpload(t, dev, "Weather.zip", zipWith(t, map[string][]byte{"Weather.xcodeproj/project.pbxproj": []byte("x"), "Sources/App.swift": []byte("x")}))
	e.sendUpload(t, dev, "notes.zip", zipWith(t, map[string][]byte{"notes.txt": []byte("hi")}))
	// an upload still on its way is not in the library
	if code, b, _ := e.send(t, dev, "POST", "/api/uploads", map[string]any{"name": "half.zip", "size": 100}); code != 200 {
		t.Fatalf("%d %s", code, b)
	}

	a := e.apps(t, e.owner)
	if len(a.Apps) != 3 || a.KeepDays != 14 || a.MaxMB != projects.DefaultLimits.MaxUpload>>20 {
		t.Fatalf("list: %+v", a)
	}
	by := map[string]appItem{}
	for _, it := range a.Apps {
		by[it.Name] = it
	}
	h := by["Hello.ipa"]
	if h.ID != ipa || h.Title != "Hello Device" || h.Kind != "app" || h.Platform != "device" || h.BundleID != "dev.graftdeck.hello" || h.Size == 0 ||
		!h.Mine || !h.CanDelete || h.OwnerName != "Owner" || h.Error != "" || h.LastUsed != nil {
		t.Fatalf("ipa: %+v", h)
	}
	if h.Expires == nil || time.Until(*h.Expires) < 13*24*time.Hour || time.Until(*h.Expires) > 14*24*time.Hour+time.Minute {
		t.Fatalf("expires: %v", h.Expires)
	}
	if w := by["Weather.zip"]; w.ID != proj || w.Kind != "project" || w.Title != "Weather" || w.Platform != "ios" || w.Mine || !w.CanDelete || w.OwnerName != "dev@example.com" {
		t.Fatalf("project: %+v (the owner is an admin: may delete it)", w)
	}
	if n := by["notes.zip"]; n.Kind != "" || !strings.Contains(n.Error, "no app or project") || n.Title != "notes.zip" {
		t.Fatalf("unrecognized: %+v", n)
	}
	// a member sees the same library, runs what a colleague uploaded, and may delete only their own
	for _, it := range e.apps(t, dev).Apps {
		if want := it.Name != "Hello.ipa"; it.Mine != want || it.CanDelete != want {
			t.Fatalf("as the developer: %+v", it)
		}
	}
	if code, _, _ := e.send(t, viewer, "GET", "/api/apps", nil); code != 403 {
		t.Fatalf("a viewer reads the library: %d", code)
	}
	var first, second job
	code, b, _ := e.send(t, dev, "POST", "/api/sessions", map[string]any{"upload": ipa, "run": true})
	json.Unmarshal(b, &first)
	if code != 202 || e.waitJob(t, first.ID).State != "done" {
		t.Fatalf("a colleague's upload: %d %s", code, b)
	}
	code, b = e.do(t, "POST", "/api/sessions", map[string]any{"upload": ipa}) // a second simulator from the same upload
	json.Unmarshal(b, &second)
	if code != 202 || e.waitJob(t, second.ID).State != "done" {
		t.Fatalf("second session: %d %s", code, b)
	}
	x, _ := e.m.Store.Get(first.Session)
	if x.Stats["app_platform"] != "device" || x.Stats["autorun"] != true || x.Stats["source"] != "Hello.ipa" {
		t.Fatalf("session stats: %v", x.Stats)
	}
	if h := e.apps(t, e.owner).Apps; len(h) != 3 {
		t.Fatalf("after running: %+v", h)
	}
	for _, it := range e.apps(t, e.owner).Apps {
		if it.ID == ipa && (it.LastUsed == nil || time.Since(*it.LastUsed) > time.Minute) {
			t.Fatalf("use not recorded: %+v", it)
		}
	}
	// deleting: not someone else's, not while a simulator runs from it
	if code, b, _ := e.send(t, dev, "DELETE", "/api/apps/"+ipa, nil); code != 403 || !strings.Contains(string(b), "Owner") {
		t.Fatalf("a member deleted a colleague's upload: %d %s", code, b)
	}
	if code, b := e.do(t, "DELETE", "/api/apps/"+ipa, nil); code != 409 || !strings.Contains(string(b), first.Session) || !strings.Contains(string(b), second.Session) {
		t.Fatalf("deleted under running simulators: %d %s", code, b)
	}
	for _, id := range []string{first.Session, second.Session} {
		code, b := e.do(t, "POST", "/api/sessions/"+id+"/down", nil)
		var j job
		json.Unmarshal(b, &j)
		if code != 202 || e.waitJob(t, j.ID).State != "done" {
			t.Fatalf("close: %d %s", code, b)
		}
	}
	if code, b := e.do(t, "DELETE", "/api/apps/"+ipa, nil); code != 200 {
		t.Fatalf("delete: %d %s", code, b)
	}
	if code, b, _ := e.send(t, dev, "DELETE", "/api/apps/"+proj, nil); code != 200 {
		t.Fatalf("delete my own: %d %s", code, b)
	}
	if code, _ := e.do(t, "DELETE", "/api/apps/"+ipa, nil); code != 404 {
		t.Fatalf("deleted twice: %d", code)
	}
	if code, _ := e.do(t, "DELETE", "/api/apps/up_..%2F..%2Fidentity", nil); code != 404 {
		t.Fatalf("a path as an id: %d", code)
	}
	if left := e.apps(t, e.owner).Apps; len(left) != 1 || left[0].Name != "notes.zip" {
		t.Fatalf("left: %+v", left)
	}
	// what was added and deleted is in the organization's record
	_, b = e.do(t, "GET", "/api/audit?limit=50", nil)
	for _, want := range []string{`"app.add"`, `"app.delete"`, "Hello.ipa"} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("audit lacks %s: %s", want, b)
		}
	}
}

func TestAppUploadDeduplicatesByBytesWithinOrganization(t *testing.T) {
	f := fixture(t)
	_, developer := f.member(t, identity.Developer)
	f.KeepUploads = time.Hour
	startAndFinish := func(cookie string, content []byte) (string, projects.Upload) {
		t.Helper()
		w := f.call("POST", "/api/uploads", cookie, `{"name":"Weather.zip","size":`+strconv.Itoa(len(content))+`}`)
		var start struct {
			URL    string
			Upload projects.Upload
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &start) != nil || start.URL == "" {
			t.Fatalf("start: %d %s", w.Code, w.Body)
		}
		r := f.req("PUT", start.URL, cookie, string(content))
		r.Header.Set("Upload-Offset", "0")
		w = httptest.NewRecorder()
		f.h.ServeHTTP(w, r)
		var got projects.Upload
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil || !got.Done || w.Header().Get("Upload-Offset") != strconv.Itoa(len(content)) {
			t.Fatalf("finish: %d %s", w.Code, w.Body)
		}
		return start.Upload.ID, got
	}
	library := func(cookie string) []appItem {
		t.Helper()
		w := f.call("GET", "/api/apps", cookie, "")
		var a appsAnswer
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &a) != nil {
			t.Fatalf("library: %d %s", w.Code, w.Body)
		}
		return a.Apps
	}
	content := zipWith(t, map[string][]byte{"Weather.xcodeproj/project.pbxproj": []byte("one")})
	_, first := startAndFinish(f.cookie, content)
	if apps := library(f.cookie); len(apps) != 1 || apps[0].ID != first.ID {
		t.Fatalf("initial library: %+v", apps)
	}
	dir, _ := f.Uploads.Dir(f.org, first.ID)
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(dir, old, old); err != nil {
		t.Fatal(err)
	}
	retryID, duplicate := startAndFinish(developer, content)
	if duplicate.ID != first.ID || duplicate.Owner != first.Owner || !duplicate.Created.After(first.Created) || retryID == first.ID {
		t.Fatalf("duplicate response: %+v, original: %+v", duplicate, first)
	}
	removed, _ := f.Uploads.Dir(f.org, retryID)
	if _, err := os.Stat(removed); !os.IsNotExist(err) {
		t.Fatalf("duplicate directory still exists: %v", err)
	}
	if apps := library(developer); len(apps) != 1 || apps[0].ID != first.ID || apps[0].Mine || apps[0].Expires == nil || apps[0].Expires.Before(time.Now()) {
		t.Fatalf("duplicate should refresh the original without changing ownership: %+v", apps)
	}
	status := f.call("GET", "/api/uploads/"+retryID, developer, "")
	if status.Code != http.StatusOK || !strings.Contains(status.Body.String(), `"id":"`+first.ID+`"`) {
		t.Fatalf("recover final response: %d %s", status.Code, status.Body)
	}
	_, version := startAndFinish(developer, zipWith(t, map[string][]byte{"Weather.xcodeproj/project.pbxproj": []byte("two")}))
	if apps := library(developer); len(apps) != 2 || version.ID == first.ID {
		t.Fatalf("same name, different bytes: %+v", apps)
	}
	other, err := f.Identity.CreateOrg("Other", f.owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	cookie, err := f.Identity.StartSession(f.owner.ID, other.ID, "", "")
	if err != nil {
		t.Fatal(err)
	}
	_, separate := startAndFinish(cookie, content)
	if apps := library(cookie); len(apps) != 1 || apps[0].ID != separate.ID || separate.ID == first.ID || separate.Org != other.ID {
		t.Fatalf("same bytes in another organization: %+v", apps)
	}
	if w := f.call("GET", "/api/uploads/"+retryID, cookie, ""); w.Code != http.StatusNotFound {
		t.Fatalf("duplicate receipt in another organization: %d %s", w.Code, w.Body)
	}
}

func TestAppPlatformInspectsLocalSourcesWithoutGit(t *testing.T) {
	f := fixture(t)
	_, developer := f.member(t, identity.Developer)
	if err := os.MkdirAll(filepath.Join(f.ProjectsDir, "Weather", "Weather.xcodeproj"), 0700); err != nil {
		t.Fatal(err)
	}
	data := zipWith(t, map[string][]byte{"Weather.xcodeproj/project.pbxproj": nil})
	u, err := f.Uploads.Start(f.org, "user:"+f.owner.ID, "Weather.zip", int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Uploads.Append(f.org, u.ID, 0, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	t.Setenv("GD_GIT_CALLS", filepath.Join(bin, "calls"))
	script := `#!/bin/sh
printf '%s\n' "$1" >> "$GD_GIT_CALLS"
if [ "$1" = clone ]; then
  for dst do :; done
  mkdir -p "$dst"
  case "$dst" in
    */Phone) touch "$dst/build.gradle.kts" ;;
    */Weather) touch "$dst/Package.swift" ;;
    *) touch "$dst/package.json" ;;
  esac
fi
`
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, tc := range []struct{ body, platform string }{
		{`{"project":"Weather"}`, "ios"},
		{`{"upload":"` + u.ID + `"}`, "ios"},
		{`{"project":"../Weather"}`, ""},
		{`{"git":"https://git.example.test/Weather.git"}`, ""},
		{`{"git":"https://git.example.test/Phone.git"}`, ""},
		{`{"git":"https://git.example.test/Unknown.git"}`, ""},
	} {
		w := f.call("POST", "/api/apps/platform", developer, tc.body)
		var out struct{ Platform string }
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Platform != tc.platform {
			t.Errorf("%s: %d %s, want %q", tc.body, w.Code, w.Body, tc.platform)
		}
	}
	if b, err := os.ReadFile(filepath.Join(bin, "calls")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("platform preview ran git: %q (%v)", b, err)
	}
}

// Another organization neither sees nor runs nor deletes these uploads.
func TestAppLibraryIsPerOrganization(t *testing.T) {
	e := newEnv(t)
	plist, _ := os.ReadFile(filepath.Join("..", "projects", "testdata", "Info.sim.xml.plist"))
	id := e.sendUpload(t, e.owner, "Hello.ipa", zipWith(t, map[string][]byte{"Payload/Hello.app/Info.plist": plist}))
	code, b := e.do(t, "POST", "/api/admin/orgs", map[string]any{"name": "Other"})
	var org struct{ ID string }
	json.Unmarshal(b, &org)
	if code != 200 || org.ID == "" {
		t.Fatalf("org: %d %s", code, b)
	}
	if code, b := e.do(t, "POST", "/api/me/org", map[string]any{"org": org.ID}); code != 200 {
		t.Fatalf("switch: %d %s", code, b)
	}
	if a := e.apps(t, e.owner); len(a.Apps) != 0 {
		t.Fatalf("another organization's library: %+v", a.Apps)
	}
	if code, _ := e.do(t, "POST", "/api/sessions", map[string]any{"upload": id}); code != 400 {
		t.Fatalf("ran another organization's upload: %d", code)
	}
	if code, _ := e.do(t, "DELETE", "/api/apps/"+id, nil); code != 404 {
		t.Fatalf("deleted another organization's upload: %d", code)
	}
}
