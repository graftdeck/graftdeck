package panel

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/store"
)

func writeTestConfig(t *testing.T, f *panelFixture, file string) {
	t.Helper()
	f.ConfigFile = filepath.Join(t.TempDir(), "graftdeck.json")
	if err := os.WriteFile(f.ConfigFile, []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestEngineSettingsPermissionsValidationBackupAndAudit(t *testing.T) {
	f := fixture(t)
	_, admin := f.member(t, identity.Admin)
	_, viewer := f.member(t, identity.Viewer)
	_, dev := f.member(t, identity.Developer)
	_, teamOwner := f.addSavedOrg(t)
	const original = `// preserve this installation comment
{
  "name": "Lab",
  "backend": {"kind":"x86sim"},
  "session": {"warm_pool": 1}
}
`
	writeTestConfig(t, f, original)
	const engine = `{"kind":"emulator","sdk_root":"/opt/Android SDK","system_image":"system-images;android-36;google_apis;x86_64"}`
	read := func(path string) string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	call := func(method, path, cookie, body string, status int) string {
		t.Helper()
		w := f.call(method, path, cookie, body)
		if w.Code != status {
			t.Fatalf("%s %s: want %d, got %d %s", method, path, status, w.Code, w.Body)
		}
		return w.Body.String()
	}
	for _, cookie := range []string{"", admin, viewer, dev, teamOwner} {
		status := http.StatusForbidden
		if cookie == "" {
			status = http.StatusUnauthorized
		}
		call("GET", "/api/engine-settings", cookie, "", status)
		call("POST", "/api/engine-settings/check", cookie, engine, status)
		call("POST", "/api/engine-settings", cookie, engine, status)
		call("PUT", "/api/engine-settings/pools", cookie, `{"backend":"x86sim","size":0}`, status)
		call("PUT", "/api/engine-settings/defaults", cookie, `{"platform":"ios"}`, status)
		call("POST", "/api/restart", cookie, "", status)
	}
	bad := func(method, path, body string) { call(method, path, f.cookie, body, http.StatusBadRequest) }
	bad("POST", "/api/engine-settings", `{"kind":"emulator","system_image":"unrecognized-image"}`)
	bad("POST", "/api/engine-settings", `{"kind":"emulator","host":"example.com"}`)
	bad("POST", "/api/engine-settings", `{"kind":"emulator","backend.enabled":["android"]}`)
	bad("POST", "/api/engine-settings", `{"kind":"emulator"}{}`)
	bad("POST", "/api/engine-settings", `{"kind":"xnulinux","host":"host;id"}`)
	bad("PUT", "/api/engine-settings/pools", `{"backend":"android","size":1}`)
	bad("PUT", "/api/engine-settings/pools", `{"backend":"x86sim","size":-1}`)
	bad("PUT", "/api/engine-settings/defaults", `{"platform":"android"}`)
	if got := read(f.ConfigFile); got != original {
		t.Fatalf("invalid requests changed the file: %s", got)
	}
	if _, err := os.Stat(f.ConfigFile + ".bak"); !os.IsNotExist(err) {
		t.Fatalf("invalid request backed up the file: %v", err)
	}

	response := call("POST", "/api/engine-settings", f.cookie, engine, http.StatusOK)
	if !strings.Contains(response, `"can_restart":false`) || !strings.Contains(response, config.Default().Panel.RestartCommand) {
		t.Fatalf("manual restart response: %s", response)
	}
	restarted := make(chan struct{}, 1)
	f.Restart = func() error { restarted <- struct{}{}; return nil }
	call("POST", "/api/restart", f.cookie, "", http.StatusOK)
	select {
	case <-restarted:
	case <-time.After(3 * time.Second):
		t.Fatal("authorized restart did not call the restart hook")
	}
	c, _, err := config.Load(f.ConfigFile)
	if err != nil || strings.Join(c.Backend.Enabled, ",") != "x86sim,android" || !c.Backend.Android.IsEmulator() ||
		c.Backend.Android.Emulator.SDKRoot != "/opt/Android SDK" || c.Backend.Android.Emulator.SystemImage != "system-images;android-36;google_apis;x86_64" {
		t.Fatalf("saved settings: %+v %v", c.Backend.Android, err)
	}
	if backup, file := read(f.ConfigFile+".bak"), read(f.ConfigFile); backup != original || !strings.HasPrefix(file, "// preserve this installation comment") {
		t.Fatalf("wrong backup or comment lost: backup %q, file %q", backup, file)
	}
	bad("POST", "/api/engine-settings", engine)
	bad("POST", "/api/engine-settings", `{"kind":"cuttlefish"}`)
	bad("PUT", "/api/engine-settings/pools", `{"backend":"android","size":3}`)
	t.Setenv("GRAFTDECK_BACKEND_ANDROID_POOL_SIZE", "0")
	bad("PUT", "/api/engine-settings/pools", `{"backend":"android","size":1}`)
	if err := os.Unsetenv("GRAFTDECK_BACKEND_ANDROID_POOL_SIZE"); err != nil {
		t.Fatal(err)
	}
	previous := read(f.ConfigFile)
	call("PUT", "/api/engine-settings/pools", f.cookie, `{"backend":"android","size":1}`, http.StatusOK)
	if backup := read(f.ConfigFile + ".bak"); backup != previous {
		t.Fatalf("pool edit backed up the wrong revision: %s", backup)
	}
	call("PUT", "/api/engine-settings/pools", f.cookie, `{"backend":"x86sim","size":0}`, http.StatusOK)
	call("PUT", "/api/engine-settings/defaults", f.cookie, `{"platform":"android","ios_engine":"x86sim","ios_model":"iPhone 17","android_model":"Tablet"}`, http.StatusOK)
	c, _, err = config.Load(f.ConfigFile)
	iosPool, _ := c.ResolvedX86SimPool()
	if err != nil || iosPool.Size != 0 || c.Session.WarmPool != 0 || c.Backend.Android.Pool.Size != 1 ||
		c.Session.DefaultPlatform != "android" || c.Session.DefaultIOSEngine != "x86sim" || c.Session.DefaultDevice != "iPhone 17" ||
		c.Backend.Android.DefaultModel != "Tablet" {
		t.Fatalf("pool and defaults did not persist: %s (%v)", read(f.ConfigFile), err)
	}
	if summary := call("GET", "/api/engine-settings", f.cookie, "", http.StatusOK); !strings.Contains(summary, `"id":"cuttlefish","label":"Android · Cuttlefish","backend":"android","platform":"android","enabled":false,"blocked":true`) {
		t.Fatalf("missing Android slot status: %s", summary)
	}
	entries, err := f.Audit.Query("", 20)
	if err != nil || len(entries) != 4 {
		t.Fatalf("audit: %+v %v", entries, err)
	}
	for i, want := range []struct{ action, target string }{{"config.device.defaults", "session"}, {"config.pool.set", "x86sim"}, {"config.pool.set", "android"}, {"config.engine.add", "emulator"}} {
		if e := entries[i]; e.Action != want.action || e.Target != want.target || e.Actor != "user:"+f.owner.ID {
			t.Errorf("entry %d: %+v", i, e)
		}
	}
}

func TestEngineSettingsReusesReadOnlyChecksWithCandidateConfig(t *testing.T) {
	f := fixture(t)
	const base = `{"backend":{"kind":"x86sim"}}`
	writeTestConfig(t, f, base)
	root := filepath.Join(t.TempDir(), "Candidate SDK's files")
	image := "system-images;android-36;google_apis;x86_64"
	w := f.call("POST", "/api/engine-settings/check", f.cookie, fmt.Sprintf(`{"kind":"emulator","sdk_root":%q,"system_image":%q}`, root, image))
	var r struct{ Checks []backend.Check }
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &r) != nil || len(r.Checks) < 5 {
		t.Fatalf("host checks %d: %s", w.Code, w.Body)
	}
	fixes := map[string]string{}
	for _, check := range r.Checks {
		fixes[check.Name] = check.Fix
	}
	if !strings.Contains(fixes["Android image"], "--install '"+image+"'") ||
		!strings.Contains(fixes["Android SDK licences"], "--licenses") ||
		!strings.Contains(fixes["SDK root"], `Candidate SDK'\''s files`) {
		t.Fatalf("did not report the backend's quoted host-side commands: %#v", fixes)
	}
	if b, _ := os.ReadFile(f.ConfigFile); string(b) != base {
		t.Fatalf("check saved the candidate: %s", b)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("check ran a remediation command: %v", err)
	}
}

type readyPanelEngine struct {
	*fake
	name    string
	status  backend.PoolStatus
	targets chan backend.Target
}

func (e *readyPanelEngine) Name() string              { return e.name }
func (e *readyPanelEngine) StartPool(context.Context) {}
func (e *readyPanelEngine) PoolStatus(context.Context) (backend.PoolStatus, error) {
	return e.status, nil
}
func (e *readyPanelEngine) Create(ctx context.Context, id string, target backend.Target) (backend.Device, error) {
	e.targets <- target
	return e.fake.Create(ctx, id, target)
}

func TestReadyDeviceAndOwnDeviceStartNormalSessions(t *testing.T) {
	f := fixture(t)
	_, viewer := f.member(t, identity.Viewer)
	_, developer := f.member(t, identity.Developer)
	android := &readyPanelEngine{fake: &fake{}, name: "android",
		status: backend.PoolStatus{Size: 2, Ready: 1, Model: "Tablet", Runtime: "android-image"}, targets: make(chan backend.Target, 1)}
	ios := &readyPanelEngine{fake: &fake{}, name: "x86sim", targets: make(chan backend.Target, 1)}
	f.Manager.Backends["android"], f.Manager.Backends["x86sim"] = android, ios
	active := config.Default()
	active.Backend.Android.Engine = config.AndroidEmulatorEngine
	active.Session.DefaultPlatform, active.Session.DefaultIOSEngine = "android", "x86sim"
	f.ConfigJSON = func() any { return active }
	options := f.call("GET", "/api/options", f.cookie, "")
	if options.Code != http.StatusOK || !strings.Contains(options.Body.String(), `"default_platform":"android"`) ||
		!strings.Contains(options.Body.String(), `"name":"x86sim","platform":"ios","platform_default":true`) {
		t.Fatalf("active dialog defaults missing: %d %s", options.Code, options.Body)
	}
	w := f.call("GET", "/api/options?ready=1", viewer, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Android · Emulator") ||
		!strings.Contains(w.Body.String(), `"ready":1`) || strings.Contains(w.Body.String(), `"projects"`) {
		t.Fatalf("viewer Ready devices: %d %s", w.Code, w.Body)
	}
	if w := f.call("POST", "/api/sessions", viewer, `{"backend":"android","ready":true}`); w.Code != http.StatusForbidden {
		t.Fatalf("viewer opened a device: %d %s", w.Code, w.Body)
	}
	start := func(e *readyPanelEngine, body string, want backend.Target) {
		t.Helper()
		var j job
		w := f.call("POST", "/api/sessions", developer, body)
		if w.Code != http.StatusAccepted || json.Unmarshal(w.Body.Bytes(), &j) != nil {
			t.Fatalf("opening device: %d %s", w.Code, w.Body)
		}
		pending, ok := f.jobs.get(j.ID)
		if !ok {
			t.Fatal("device job not registered")
		}
		select {
		case <-pending.completed:
		case <-time.After(3 * time.Second):
			t.Fatal("device job did not finish")
		}
		select {
		case got := <-e.targets:
			if got != want {
				t.Fatalf("engine got %+v, want %+v", got, want)
			}
		default:
			t.Fatal("device was never created")
		}
		if s, err := f.Manager.Store.Get(j.Session); err != nil || s.State != store.Ready || s.Org != f.org {
			t.Fatalf("normal session missing: %+v %v", s, err)
		}
	}
	start(android, `{"backend":"android","ready":true}`, backend.Target{Device: "Tablet", Runtime: "android-image"})
	android.status.Ready = 0
	if w := f.call("POST", "/api/sessions", developer, `{"backend":"android","ready":true}`); w.Code != http.StatusConflict {
		t.Fatalf("depleted pool opened: %d %s", w.Code, w.Body)
	}
	start(ios, `{"backend":"x86sim","device":"Phone","pool":false}`, backend.Target{Device: "Phone", NoPool: true})
	if w := f.call("POST", "/api/sessions", developer, `{"backend":"android","pool":false}`); w.Code != http.StatusBadRequest {
		t.Fatalf("engine that does not honor pool=false accepted it: %d %s", w.Code, w.Body)
	}
}

func TestEngineSettingsAddsEverySupportedBackendKind(t *testing.T) {
	for _, tc := range []struct {
		name, base, request string
		verify              func(config.Config) bool
	}{
		{"x86sim", `{"panel":{"device_listen":"127.0.0.1:13001"},"backend":{"x86sim":{"serve":{"listen":"127.0.0.1:13002"}}}}`,
			`{"kind":"x86sim"}`, func(c config.Config) bool {
				return strings.Join(c.Backend.Enabled, ",") == "xnulinux,x86sim" && c.Backend.X86Sim.Serve.URL == "http://127.0.0.1:13002"
			}},
		{"cuttlefish", `{}`, `{"kind":"cuttlefish","build":"aosp/custom","image_dir":"/opt/images"}`, func(c config.Config) bool {
			return strings.Join(c.Backend.Enabled, ",") == "xnulinux,android" && c.Backend.Android.Engine == config.AndroidCuttlefish &&
				c.Backend.Android.Build == "aosp/custom" && c.Backend.Android.ImageDir == "/opt/images"
		}},
		{"xnulinux", `{"backend":{"kind":"x86sim"}}`,
			`{"kind":"xnulinux","host":"hosted-mac","user":"builder","jump":"agent@jump.example:2222","linux_host":"agent@linux.example"}`, func(c config.Config) bool {
				x := c.Backend.XNULinux
				return strings.Join(c.Backend.Enabled, ",") == "x86sim,xnulinux" && x.Host == "hosted-mac" && x.User == "builder" &&
					x.Jump == "agent@jump.example:2222" && x.LinuxHost == "agent@linux.example"
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fixture(t)
			writeTestConfig(t, f, tc.base)
			w := f.call("POST", "/api/engine-settings", f.cookie, tc.request)
			if w.Code != http.StatusOK {
				t.Fatalf("add %s: %d %s", tc.name, w.Code, w.Body)
			}
			c, _, err := config.Load(f.ConfigFile)
			if err != nil || !tc.verify(c) {
				t.Fatalf("%s did not persist: %v", tc.name, err)
			}
		})
	}
}

type idleAndroid struct{ *fake }

func (idleAndroid) Devices(context.Context) ([]backend.DeviceState, error) { return nil, nil }

func TestEngineSettingsSwitchesTheAndroidEngineOnlyWhenNothingOfItRuns(t *testing.T) {
	f := fixture(t)
	writeTestConfig(t, f, `{"backend":{"kind":"x86sim","enabled":["x86sim","android"],"android":{"pool":{"size":1}}}}`)
	post := func(path, body string) (int, string) {
		w := f.call("POST", path, f.cookie, body)
		return w.Code, w.Body.String()
	}
	const toEmulator = `{"kind":"emulator","system_image":"system-images;android-36;google_apis;x86_64"}`
	if code, body := post("/api/engine-settings", toEmulator); code != http.StatusBadRequest || !strings.Contains(body, "switch the Android engine instead") {
		t.Fatalf("adding a second Android engine without switching: %d %s", code, body)
	}
	switchTo := strings.Replace(toEmulator, `{`, `{"switch":true,`, 1)
	// the check takes the switched draft, so the Emulator host can be checked before anything is turned off
	if code, body := post("/api/engine-settings/check", switchTo); code != http.StatusOK {
		t.Fatalf("check of a switch: %d %s", code, body)
	}
	if code, body := post("/api/engine-settings", switchTo); code != http.StatusBadRequest || !strings.Contains(body, "turn off ready devices for Android · Cuttlefish first") {
		t.Fatalf("switch with a ready device: %d %s", code, body)
	}
	if code, body := post("/api/engine-settings", `{"kind":"xnulinux","switch":true,"host":"mac","user":"me"}`); code != http.StatusBadRequest || !strings.Contains(body, "only the Android engine can be switched") {
		t.Fatalf("switch of a non-Android engine: %d %s", code, body)
	}
	writeTestConfig(t, f, `{"backend":{"kind":"x86sim","enabled":["x86sim","android"]}}`)
	if err := f.Manager.Store.Create(&store.Session{ID: "droid", Org: f.org, Backend: "android", State: store.Ready}); err != nil {
		t.Fatal(err)
	}
	if code, body := post("/api/engine-settings", switchTo); code != http.StatusBadRequest || !strings.Contains(body, "close the 1 open Android · Cuttlefish device(s)") {
		t.Fatalf("switch with an open device: %d %s", code, body)
	}
	droid, _ := f.Manager.Store.Get("droid")
	droid.State = store.Closed
	if err := f.Manager.Store.Save(droid); err != nil {
		t.Fatal(err)
	}
	f.Manager.Backends["android"] = &fake{} // lists running devices
	if code, body := post("/api/engine-settings", switchTo); code != http.StatusBadRequest || !strings.Contains(body, "2 Android · Cuttlefish device(s) still run") {
		t.Fatalf("switch while devices still run: %d %s", code, body)
	}
	f.Manager.Backends["android"] = idleAndroid{&fake{}}
	if code, body := post("/api/engine-settings", switchTo); code != http.StatusOK {
		t.Fatalf("switch: %d %s", code, body)
	}
	c, _, err := config.Load(f.ConfigFile)
	if err != nil || c.Backend.Android.Engine != config.AndroidEmulatorEngine || strings.Join(c.Backend.Enabled, ",") != "x86sim,android" {
		t.Fatalf("switch did not persist: %+v %v", c.Backend, err)
	}
}

func TestEngineSettingsRemovesAnEngineAndMovesTheDefaultsThatNamedIt(t *testing.T) {
	f := fixture(t)
	writeTestConfig(t, f, `{"backend":{"kind":"xnulinux","enabled":["x86sim","android","xnulinux"],"android":{"pool":{"size":1}}},
		"session":{"default_ios_engine":"xnulinux","default_platform":"android"}}`)
	remove := func(name string) (int, string) {
		w := f.call("POST", "/api/engine-settings/remove", f.cookie, `{"backend":"`+name+`"}`)
		return w.Code, w.Body.String()
	}
	if code, body := remove("android"); code != http.StatusBadRequest || !strings.Contains(body, "turn off ready devices") {
		t.Fatalf("remove with ready devices: %d %s", code, body)
	}
	if code, body := remove("nothing"); code != http.StatusBadRequest || !strings.Contains(body, "not enabled") {
		t.Fatalf("remove of an unknown engine: %d %s", code, body)
	}
	if err := f.Manager.Store.Create(&store.Session{ID: "mac", Org: f.org, Backend: "xnulinux", State: store.Ready}); err != nil {
		t.Fatal(err)
	}
	if code, body := remove("xnulinux"); code != http.StatusBadRequest || !strings.Contains(body, "close the 1 open") {
		t.Fatalf("remove with an open device: %d %s", code, body)
	}
	mac, _ := f.Manager.Store.Get("mac")
	mac.State = store.Closed
	if err := f.Manager.Store.Save(mac); err != nil {
		t.Fatal(err)
	}
	if code, body := remove("xnulinux"); code != http.StatusOK {
		t.Fatalf("remove: %d %s", code, body)
	}
	c, _, err := config.Load(f.ConfigFile)
	if err != nil || strings.Join(c.Backend.Enabled, ",") != "x86sim,android" || c.Backend.Kind != "x86sim" || c.Session.DefaultIOSEngine != "" ||
		c.Session.DefaultPlatform != "android" {
		t.Fatalf("remove did not persist or left a default on the removed engine: %+v %+v %v", c.Backend.Enabled, c.Session, err)
	}
	writeTestConfig(t, f, `{"backend":{"kind":"x86sim","enabled":["x86sim"]},"session":{"default_platform":"ios"}}`)
	if code, body := remove("x86sim"); code != http.StatusBadRequest || !strings.Contains(body, "keep at least one engine") {
		t.Fatalf("remove of the last engine: %d %s", code, body)
	}
	audit, _ := os.ReadFile(f.Audit.Path)
	if !strings.Contains(string(audit), "config.engine.remove") {
		t.Fatal("removal not audited")
	}
}

// An engine already in use gets new settings through the same request, once nothing of it runs; a request that
// changes nothing is refused.
func TestEngineSettingsUpdatesAnEngineInUse(t *testing.T) {
	f := fixture(t)
	f.Manager.Backends["android"] = idleAndroid{&fake{}}
	post := func(body string) (int, string) {
		w := f.call("POST", "/api/engine-settings", f.cookie, body)
		return w.Code, w.Body.String()
	}
	const sdk = `{"kind":"emulator","sdk_root":"/home/agent/android-sdk"}`
	writeTestConfig(t, f, `{"backend":{"kind":"x86sim","enabled":["x86sim","android"],"android":{"engine":"emulator","pool":{"size":1}}}}`)
	if code, body := post(sdk); code != http.StatusBadRequest || !strings.Contains(body, "turn off ready devices for Android · Emulator first") {
		t.Fatalf("update with a ready device: %d %s", code, body)
	}
	writeTestConfig(t, f, `{"backend":{"kind":"x86sim","enabled":["x86sim","android"],"android":{"engine":"emulator"}}}`)
	if err := f.Manager.Store.Create(&store.Session{ID: "droid", Org: f.org, Backend: "android", State: store.Lost}); err != nil {
		t.Fatal(err)
	}
	if code, body := post(sdk); code != http.StatusBadRequest || !strings.Contains(body, "close the 1 open Android · Emulator device(s) before changing the settings of this engine") {
		t.Fatalf("update with an open device: %d %s", code, body)
	}
	droid, _ := f.Manager.Store.Get("droid")
	droid.State = store.Closed
	if err := f.Manager.Store.Save(droid); err != nil {
		t.Fatal(err)
	}
	if code, body := post(sdk); code != http.StatusOK {
		t.Fatalf("update: %d %s", code, body)
	}
	c, _, err := config.Load(f.ConfigFile)
	if err != nil || c.Backend.Android.Emulator.SDKRoot != "/home/agent/android-sdk" || c.Backend.Android.Engine != config.AndroidEmulatorEngine ||
		strings.Join(c.Backend.Enabled, ",") != "x86sim,android" {
		t.Fatalf("update did not persist as it should: %+v %v", c.Backend, err)
	}
	if code, body := post(sdk); code != http.StatusBadRequest || !strings.Contains(body, "already enabled with these settings") {
		t.Fatalf("an update that changes nothing: %d %s", code, body)
	}
	if code, body := post(`{"kind":"emulator","host":"mac"}`); code != http.StatusBadRequest || !strings.Contains(body, "does not apply") {
		t.Fatalf("an update with another engine's field: %d %s", code, body)
	}
	writeTestConfig(t, f, `{"backend":{"kind":"xnulinux","xnulinux":{"host":"old-mac","user":"me"}}}`)
	if code, body := post(`{"kind":"xnulinux","host":"new-mac"}`); code != http.StatusOK {
		t.Fatalf("xnulinux update: %d %s", code, body)
	}
	if c, _, err := config.Load(f.ConfigFile); err != nil || c.Backend.XNULinux.Host != "new-mac" || c.Backend.XNULinux.User != "me" {
		t.Fatalf("xnulinux update did not persist: %+v %v", c.Backend.XNULinux, err)
	}
	entries, err := f.Audit.Query("", 5)
	if err != nil || len(entries) != 2 || entries[0].Action != "config.engine.update" || entries[0].Target != "xnulinux" || entries[1].Action != "config.engine.update" {
		t.Fatalf("audit: %+v %v", entries, err)
	}
}

// A switch of the Android engine needs its pool at 0 and nothing turned it back on; the switch now keeps one ready
// device when the memory estimate has room for it, and leaves the pool off when it has not or memory is unknown.
func TestAndroidEngineSwitchTurnsThePoolBackOnWhenItFits(t *testing.T) {
	file := []byte(`{"backend":{"kind":"x86sim","enabled":["x86sim","android"],"x86sim":{"pool":{"size":2}},"android":{"pool":{"size":0}}}}`)
	image := "system-images;android-35;google_apis_playstore;x86_64"
	for _, tc := range []struct {
		memory float64
		want   int
	}{
		{23000, 1}, // 6144 host + 2 iPhones x 3584 + 3584 = 16896 MiB fits
		{16000, 0}, // does not fit
		{0, 0},     // unknown
	} {
		req := addEngineRequest{Kind: config.AndroidEmulatorEngine, Switch: true, SystemImage: &image, hostMemoryMiB: tc.memory}
		out, err := req.apply(file)
		if err != nil {
			t.Fatal(err)
		}
		c, err := config.Parse(out)
		if err != nil || c.Backend.Android.Engine != config.AndroidEmulatorEngine || c.Backend.Android.Pool.Size != tc.want {
			t.Fatalf("memory %v MiB: engine %q pool %d, want pool %d (%v)", tc.memory, c.Backend.Android.Engine, c.Backend.Android.Pool.Size, tc.want, err)
		}
	}
}

// Physical phones are an Android engine of their own: the switch keeps their pool off (a phone is leased as it is,
// and the configuration refuses a pool for phones) and the engine is labelled an Android one.
func TestAndroidEngineSwitchToPhysicalPhones(t *testing.T) {
	file := []byte(`{"backend":{"kind":"x86sim","enabled":["x86sim","android"],"android":{"pool":{"size":0},
		"models":{"Pixel 8":""},"default_model":"Pixel 8","phones":[{"serial":"35221FDH2000AB","model":"Pixel 8","organization":"o_a1"}]}}}`)
	req := addEngineRequest{Kind: config.AndroidPhysicalEngine, Switch: true, hostMemoryMiB: 64000}
	out, err := req.apply(file)
	if err != nil {
		t.Fatal(err)
	}
	c, err := config.Parse(out)
	if err != nil || !c.Backend.Android.IsPhysical() || c.Backend.Android.Pool.Size != 0 {
		t.Fatalf("engine %q pool %d (%v)", c.Backend.Android.Engine, c.Backend.Android.Pool.Size, err)
	}
	if k := kindForBackend("android", c); k.ID != config.AndroidPhysicalEngine || k.Platform != "android" || k.Label != "Android · Physical phones" {
		t.Fatalf("kind: %+v", k)
	}
}
