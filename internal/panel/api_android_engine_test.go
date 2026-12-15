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
	a.Capacity = "fixed"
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

func TestAndroidEmulatorPanelSelectsInstalledImagesAndGuardsAdminJobs(t *testing.T) {
	f := fixture(t)
	root := t.TempDir()
	t.Setenv("FAKE_ANDROID_ROOT", root)
	a := config.Default().Backend.Android
	a.Capacity = "fixed"
	a.Engine = config.AndroidEmulatorEngine
	a.Emulator.SDKRoot = filepath.Join(root, "Android SDK")
	a.Emulator.IsolateHostLoopback = false // these fake tools use no host sockets
	a.Emulator.BootPoll = "25ms"
	a.Emulator.StopGrace = "200ms"
	a.Emulator.ProbeTimeout = "1s"
	a.SystemdScope = "off"
	a.Scrcpy.Enabled = "off"
	a.Workspace = filepath.Join(root, "projects")
	state := filepath.Join(root, "local")
	f.Manager.Backends["android"] = backend.NewAndroid(a, state, false, 0)
	f.h = f.Handler()
	write := func(relative, contents string, mode os.FileMode) {
		t.Helper()
		path := filepath.Join(a.Emulator.SDKRoot, relative)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), mode); err != nil {
			t.Fatal(err)
		}
	}
	emulator, err := os.ReadFile("../backend/testdata/android/emulator.sh")
	if err != nil {
		t.Fatal(err)
	}
	adb, err := filepath.Abs("../backend/testdata/android/adb.sh")
	if err != nil {
		t.Fatal(err)
	}
	write("emulator/emulator", string(emulator), 0o700)
	// The fake adb is shared with the backend tests. Quote the temporary paths as shell arguments.
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
	write("platform-tools/adb", "#!/bin/sh\nexec sh "+quote(adb)+" "+quote(root)+" \"$@\"\n", 0o700)
	const other = "system-images;android-34;google_apis;x86_64"
	for _, image := range []struct{ spec, api string }{{a.Emulator.SystemImage, "36"}, {other, "34"}} {
		dir := strings.ReplaceAll(image.spec, ";", "/")
		for _, file := range []string{"system.img", "ramdisk.img", "kernel-ranchu", "userdata.img"} {
			write(filepath.Join(dir, file), "test image", 0o600)
		}
		write(filepath.Join(dir, "source.properties"), "SystemImage.Abi=x86_64\nAndroidVersion.ApiLevel="+image.api+"\n", 0o600)
	}
	write("cmdline-tools/latest/bin/sdkmanager", "#!/bin/sh\nprintf 'Available Packages:\\n'\n", 0o700)

	const images = "/api/engines/android/images"
	_, developer := f.member(t, identity.Developer)
	for _, operation := range []struct{ method, path string }{
		{"GET", images}, {"POST", images + "/" + url.PathEscape(other) + "/install"}, {"POST", images + "/" + url.PathEscape(other) + "/remove"},
	} {
		if w := f.call(operation.method, operation.path, developer, ""); w.Code != 403 {
			t.Fatalf("%s %s: developer received %d %s", operation.method, operation.path, w.Code, w.Body)
		}
	}
	w := f.call("GET", images, f.cookie, "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), other) || !strings.Contains(w.Body.String(), `"default":"`+a.Emulator.SystemImage+`"`) {
		t.Fatalf("admin SDK catalogue: %d %s", w.Code, w.Body)
	}
	w = f.call("GET", "/api/options", developer, "")
	var options struct {
		Backends []struct {
			Name     string
			Emulator bool `json:"android_emulator"`
			Runtimes []backend.Runtime
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &options); err != nil || w.Code != 200 {
		t.Fatalf("device options: %d %s (%v)", w.Code, w.Body, err)
	}
	found := false
	for _, b := range options.Backends {
		if b.Name == "android" {
			found = b.Emulator && len(b.Runtimes) == 2 && b.Runtimes[0].Build == a.Emulator.SystemImage &&
				b.Runtimes[1].Build == other && b.Runtimes[1].Label == "Android 14 (API 34) · Google APIs"
		}
	}
	if !found {
		t.Fatalf("missing ordered Android images in options: %s", w.Body)
	}
	w = f.call("POST", "/api/sessions", developer, fmt.Sprintf(`{"backend":"android","runtime":%q}`, other))
	// Use the installation admin to check the developer's session job.
	id := androidPanelJob(t, f, w).Session
	saved, err := f.Manager.Store.Get(id)
	if err != nil || saved.Runtime != other {
		t.Fatalf("selected runtime did not reach the session: %+v (%v)", saved, err)
	}
	data, err := os.ReadFile(filepath.Join(state, "avd", saved.Endpoints["device"]+".avd", "config.ini"))
	if err != nil || !bytes.Contains(data, []byte("image.sysdir.1=system-images/android-34/google_apis/x86_64/\n")) {
		t.Fatalf("selected runtime did not reach the AVD: %s (%v)", data, err)
	}
	w = f.call("POST", images+"/"+url.PathEscape(other)+"/remove", f.cookie, "")
	var removal job
	if err := json.Unmarshal(w.Body.Bytes(), &removal); w.Code != 202 || err != nil || removal.ID == "" || removal.Kind != "image.remove" {
		t.Fatalf("remove did not start a job: %d %s (%v)", w.Code, w.Body, err)
	}
	w = f.call("GET", "/api/jobs/"+removal.ID, developer, "")
	if w.Code != 404 {
		t.Fatalf("developer could read an installation job: %d %s", w.Code, w.Body)
	}
	w = f.call("GET", "/api/jobs/"+removal.ID+"?wait=1", f.cookie, "")
	if err := json.Unmarshal(w.Body.Bytes(), &removal); w.Code != 200 || err != nil || removal.State != "failed" || !strings.Contains(removal.Err, "in use") {
		t.Fatalf("remove job failed to protect the open device: %d %s (%v)", w.Code, w.Body, err)
	}
	androidPanelJob(t, f, f.call("POST", "/api/sessions/"+id+"/down", developer, ""))
}
