package panel

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/projects"
)

func TestAndroidPanelUploadOpenLiveAndFetch(t *testing.T) {
	f := fixture(t)
	root := t.TempDir()
	a := config.Default().Backend.Android
	a.ImageDir = filepath.Join(root, "image")
	a.Workspace = filepath.Join(root, "projects")
	cvd, _ := filepath.Abs("../backend/testdata/android/cvd.sh")
	adb, _ := filepath.Abs("../backend/testdata/android/adb.sh")
	a.CVD, a.ADB = []string{"sh", cvd, root}, []string{"sh", adb, root}
	// no network in a unit test: the image fetch now fetches the scrcpy server first (backend tests cover it)
	a.Scrcpy.Enabled = "off"
	f.Manager.Backends["android"] = backend.NewAndroid(a, filepath.Join(root, "local"), false, 4096)
	f.DevicePublicURL = ""
	f.h = f.Handler()
	_, viewer := f.member(t, identity.Viewer)
	if w := f.call("GET", "/api/options", f.cookie, ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"default_device":"Phone"`) {
		t.Fatalf("Android model default missing: %d %s", w.Code, w.Body)
	}
	if w := f.call("POST", "/api/engines/android/image/fetch", viewer, ""); w.Code != 403 {
		t.Fatalf("viewer could fetch image: %d %s", w.Code, w.Body)
	}
	fetch := f.call("POST", "/api/engines/android/image/fetch", f.cookie, "")
	fetchJob := androidPanelJob(t, f, fetch)
	if fetchJob.Kind != "image.fetch" || !strings.Contains(strings.Join(fetchJob.Log, "\n"), "Downloading image 50%") {
		t.Fatalf("fetch job = %+v", fetchJob)
	}
	apk, err := os.ReadFile("../projects/testdata/android.apk")
	if err != nil {
		t.Fatal(err)
	}
	w := f.call("POST", "/api/uploads", f.cookie, fmt.Sprintf(`{"name":"Test.apk","size":%d}`, len(apk)))
	var upload struct {
		Upload projects.Upload `json:"upload"`
		URL    string          `json:"url"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &upload); w.Code != 200 || err != nil || upload.Upload.ID == "" {
		t.Fatalf("upload: %d %s", w.Code, w.Body)
	}
	r := f.req("PUT", upload.URL, f.cookie, string(apk))
	r.Header.Set("Upload-Offset", "0")
	w = httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("upload PUT: %d %s", w.Code, w.Body)
	}
	w = f.call("GET", "/api/apps", f.cookie, "")
	for _, metadata := range []string{`"platform":"android"`, `"bundle_id":"com.example.graftdeck"`, `"version":"1.2"`} {
		if w.Code != 200 || !strings.Contains(w.Body.String(), metadata) {
			t.Fatalf("Apps did not show %s: %d %s", metadata, w.Code, w.Body)
		}
	}
	if w := f.call("POST", "/api/sessions", f.cookie, fmt.Sprintf(`{"backend":"fake","upload":%q}`, upload.Upload.ID)); w.Code != 400 ||
		!strings.Contains(w.Body.String(), "Android APK") {
		t.Fatalf("iOS received an APK: %d %s", w.Code, w.Body)
	}
	w = f.call("POST", "/api/sessions", f.cookie, fmt.Sprintf(`{"backend":"android","upload":%q,"run":true}`, upload.Upload.ID))
	id := androidPanelJob(t, f, w).Session
	if x, err := f.Manager.Store.Get(id); err != nil || x.Device != "Phone" || x.Stats["app"] != "com.example.graftdeck" {
		t.Fatalf("session = %+v, %v", x, err)
	}
	for _, tc := range []struct {
		cookie string
		drive  bool
	}{{viewer, false}, {f.cookie, true}} {
		w := f.call("POST", "/api/sessions/"+id+"/live", tc.cookie, "")
		var live struct {
			URL     string
			Viewer  bool
			Control bool
		}
		if err := json.Unmarshal(w.Body.Bytes(), &live); err != nil || w.Code != 200 || !live.Viewer || live.Control != tc.drive ||
			!strings.HasPrefix(live.URL, f.PublicURL+"/android-live/") {
			t.Fatalf("panel live URL = %d %s", w.Code, w.Body)
		}
		u, _ := url.Parse(live.URL)
		w = f.call("GET", u.RequestURI(), "", "")
		if w.Code != 200 || !bytes.Contains(w.Body.Bytes(), []byte("viewer.js")) {
			t.Fatalf("relay page = %d %s", w.Code, w.Body)
		}
	}
	androidPanelJob(t, f, f.call(http.MethodPost, "/api/sessions/"+id+"/down", f.cookie, ""))
}

func androidPanelJob(t *testing.T, f *panelFixture, w *httptest.ResponseRecorder) job {
	t.Helper()
	var j job
	if err := json.Unmarshal(w.Body.Bytes(), &j); err != nil || w.Code != 202 || j.ID == "" {
		t.Fatalf("job did not start: %d %s", w.Code, w.Body)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		got := f.call("GET", "/api/jobs/"+j.ID, f.cookie, "")
		if err := json.Unmarshal(got.Body.Bytes(), &j); err != nil || got.Code != 200 {
			t.Fatalf("get job: %d %s", got.Code, got.Body)
		}
		switch j.State {
		case "done":
			return j
		case "failed":
			t.Fatalf("job failed: %s\n%s", j.Err, strings.Join(j.Log, "\n"))
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("job did not finish: %+v", j)
	return job{}
}
