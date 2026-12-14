package backend

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
)

const testPackage = "com.example.graftdeck"

func androidFixture(t *testing.T) (*Android, string) {
	t.Helper()
	root := t.TempDir()
	cfg := config.Default().Backend.Android
	cfg.Capacity = "fixed"
	cvd, _ := filepath.Abs("testdata/android/cvd.sh")
	adb, _ := filepath.Abs("testdata/android/adb.sh")
	cfg.CVD = []string{"sh", cvd, root}
	cfg.ADB = []string{"sh", adb, root}
	cfg.ImageDir = filepath.Join(root, "image space ' test")
	cfg.Workspace = filepath.Join(root, "workspace space ' test")
	cfg.BootTimeout = "3s"
	cfg.FetchTimeout = "5s"
	writeAndroidFile(t, filepath.Join(cfg.ImageDir, "bin/launch_cvd"), []byte("fake tool"), 0o700)
	writeAndroidFile(t, filepath.Join(cfg.ImageDir, "boot.img"), []byte("manual image"), 0o600)
	var frame bytes.Buffer
	if err := png.Encode(&frame, image.NewRGBA(image.Rect(0, 0, 2, 3))); err != nil {
		t.Fatal(err)
	}
	writeAndroidFile(t, filepath.Join(root, "frame.png"), frame.Bytes(), 0o600)
	// A live screen that finds no scrcpy server fetches it in the background. In a test that fetch goes nowhere (it
	// reached GitHub from CI and wrote the server into root after the test had ended, so removing the test's folders
	// failed with "directory not empty", Security workflow, 14 Dec 2026), and it is over before the folders go.
	cfg.Scrcpy.URL = "http://127.0.0.1:1/scrcpy-server-v{version}"
	a := NewAndroid(cfg, filepath.Join(root, "local"), false, 4096)
	t.Cleanup(func() { waitScrcpyFetch(t, a) })
	return a, root
}

// waitScrcpyFetch waits for a background fetch of the scrcpy server to end.
func waitScrcpyFetch(t *testing.T, a *Android) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); a.scrcpyFetching.Load(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Error("the background fetch of the scrcpy server did not finish")
			return
		}
	}
}

func androidAutoFixture(t *testing.T) (*Android, string) {
	t.Helper()
	a, root := androidFixture(t)
	a.cfg.Capacity = "auto"
	a.cfg.Pool.MeminfoPath = filepath.Join(root, "meminfo")
	loadPath := filepath.Join(root, "loadavg")
	engineShell := filepath.Join(root, "engine.sh")
	writeAndroidFile(t, engineShell, []byte(`case "$1" in
'nproc && exec cat /proc/loadavg') printf '4\n'; exec cat "$2" ;;
*) exec sh -c "$1" ;;
esac
`), 0o700)
	a.cfg.Shell = []string{"sh", "-c", `exec sh "$0" "$2" "$1"`, engineShell, loadPath}
	writeAndroidFile(t, loadPath, []byte("0.10 1.00 2.00 1/100 200\n"), 0o600)
	return a, root
}

func TestAndroidAutoCapacityReadsTheEngineHost(t *testing.T) {
	a, root := androidAutoFixture(t)
	loadPath := filepath.Join(root, "loadavg")
	setAndroidMemAvailable(t, a, (3584+2048)*1024-1)
	refuse := func(reason string) {
		t.Helper()
		d, err := a.Create(t.Context(), "one", Target{})
		var room RoomError
		if d.ID != "" || !errors.As(err, &room) || !strings.Contains(room.Error(), reason) {
			t.Fatalf("create returned %+v, %v, want refusal for %q", d, err, reason)
		}
		if groups, err := a.fleet(t.Context()); err != nil || len(groups) != 0 {
			t.Fatalf("capacity refusal reserved a group: %+v, %v", groups, err)
		}
	}
	refuse("needs 5632 MiB")
	setAndroidMemAvailable(t, a, (3584+2048)*1024)
	writeAndroidFile(t, loadPath, []byte("8.00 1.00 2.00 1/100 200\n"), 0o600)
	refuse("load 8.00 must be below 8.00")
	writeAndroidFile(t, loadPath, []byte("7.99 1.00 2.00 1/100 200\n"), 0o600)
	d, err := a.Create(t.Context(), "one", Target{})
	if d.ID == "" || err != nil {
		t.Fatalf("create with room: %+v, %v", d, err)
	}
	if _, err := a.Create(t.Context(), "two", Target{}); err == nil || !strings.Contains(err.Error(), "needs 9216 MiB") {
		t.Fatalf("pending reservation did not count against memory: %v", err)
	}
	// a host whose load or memory cannot be read: the open goes on under the slot ceiling rather than failing
	_ = os.Remove(a.cfg.Pool.MeminfoPath)
	unreadable, err := a.Create(t.Context(), "unreadable", Target{})
	if unreadable.ID == "" || err != nil {
		t.Fatalf("create with an unreadable meminfo: %+v, %v", unreadable, err)
	}
	if err := a.Release(t.Context(), unreadable); err != nil {
		t.Fatal(err)
	}
	a.cfg.Capacity = "fixed"
	a.cfg.MaxInstances = 2
	setAndroidMemAvailable(t, a, 0)
	if d, err := a.Create(t.Context(), "two", Target{}); d.ID == "" || err != nil {
		t.Fatalf("fixed create without host room: %+v, %v", d, err)
	}
	if _, err := a.Create(t.Context(), "three", Target{}); err == nil || !strings.Contains(err.Error(), "limit reached (2 slots)") {
		t.Fatalf("fixed ceiling: %v", err)
	}
}

func writeAndroidFile(t *testing.T, path string, b []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, mode); err != nil {
		t.Fatal(err)
	}
}

func startFakeAndroid(t *testing.T, a *Android, session, model string) Device {
	t.Helper()
	d, err := a.Create(t.Context(), session, Target{Device: model})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Boot(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	return d
}

// After the Android engine is switched, the previous engine's devices are still this installation's: a session's
// device is released through the engine that made it (it failed with "invalid Android session device ID" and its VMs
// kept running, the Windows test PC, 14 Dec 2026), and the new engine's pool start stops any it left.
func TestAndroidReleasesDevicesOfThePreviousEngine(t *testing.T) {
	ctx := t.Context()
	a, root := androidFixture(t)
	d1 := startFakeAndroid(t, a, "before-switch", "")
	d2 := startFakeAndroid(t, a, "spare-before-switch", "")
	foreign := NewAndroid(a.cfg, filepath.Join(root, "other-installation", "local"), false, 0)
	foreign.groupPrefix = a.groupPrefix // identical paths on separate controllers hash to the same prefix
	d3 := startFakeAndroid(t, foreign, "other-installation-session", "")
	switched := a.cfg
	switched.Engine = config.AndroidEmulatorEngine
	e := NewAndroid(switched, a.state, a.syncGit, a.inspectBytes)
	if e.owns(d1.ID) {
		t.Fatal("the emulator engine names devices like Cuttlefish")
	}
	if err := e.Release(ctx, d1); err != nil {
		t.Fatalf("releasing the previous engine's device: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "group-"+d1.ID)); !os.IsNotExist(err) {
		t.Fatalf("the previous engine's device is still there: %v", err)
	}
	calls, _ := os.ReadFile(filepath.Join(root, "calls"))
	for _, want := range []string{"--group_name=" + d1.ID + " stop", "--group_name=" + d1.ID + " remove"} {
		if !strings.Contains(string(calls), want) {
			t.Fatalf("cvd was not asked to %q:\n%s", want, calls)
		}
	}
	// a second release (a retry) finds nothing to do
	if err := e.Release(ctx, d1); err != nil {
		t.Fatalf("a repeated release: %v", err)
	}
	// the new engine's pool start stops what the previous one left running, also when cvd aborts after stopping it
	writeAndroidFile(t, filepath.Join(root, "stop-aborts"), nil, 0o600)
	// d2 stands for a device made before ownership records: its own live-link folder here is the local proof.
	if err := os.Remove(a.groupOwnerPath(d2.ID)); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(a.linksDir(d2.ID), 0o700); err != nil {
		t.Fatal(err)
	}
	e.retireOtherEngines(ctx)
	if _, err := os.Stat(filepath.Join(root, "group-"+d2.ID)); !os.IsNotExist(err) {
		t.Fatalf("the previous engine's other device is still there: %v", err)
	}
	groups, err := a.fleet(ctx)
	if g := findAndroidVM(groups, d3.ID); err != nil || g == nil || !strings.EqualFold(g.Instances[0].Status, "running") {
		t.Fatalf("sweep touched another installation's live device: %+v, %v", g, err)
	}
	// a device of no engine of this installation is still refused
	if err := e.Release(ctx, Device{ID: "gd000000000000" + strings.Repeat("a", 20)}); err == nil {
		t.Fatal("released a device of no engine of this installation")
	}
}

// The app in front is the resumed activity's package; the launcher (the HOME intent's activity) in front is the
// home screen. Activity names as Cuttlefish's Android 17 prints them (Windows test PC, 14 Dec 2026).
func TestAndroidForegroundApp(t *testing.T) {
	ctx := t.Context()
	a, root := androidFixture(t)
	d := startFakeAndroid(t, a, "one", "")
	if app, err := a.ForegroundApp(ctx, d); err != nil || app != (ForegroundApp{}) {
		t.Fatalf("home screen: %+v %v", app, err)
	}
	writeAndroidFile(t, filepath.Join(root, "front-app"), []byte(testPackage+"\n"), 0o600)
	if app, err := a.ForegroundApp(ctx, d); err != nil || app != (ForegroundApp{ID: testPackage, PID: 321}) {
		t.Fatalf("app in front: %+v %v", app, err)
	}
	// a new run of the app is a new PID
	writeAndroidFile(t, filepath.Join(root, "app-pid"), []byte("654\n"), 0o600)
	if app, err := a.ForegroundApp(ctx, d); err != nil || app.PID != 654 {
		t.Fatalf("restarted app: %+v %v", app, err)
	}
	// Android 9 and older name the field mResumedActivity
	writeAndroidFile(t, filepath.Join(root, "old-dumpsys"), nil, 0o600)
	if app, err := a.ForegroundApp(ctx, d); err != nil || app.ID != testPackage {
		t.Fatalf("Android 9: %+v %v", app, err)
	}
	// in front but its process not found (yet): the app without a PID
	writeAndroidFile(t, filepath.Join(root, "app-stopped"), nil, 0o600)
	if app, err := a.ForegroundApp(ctx, d); err != nil || app != (ForegroundApp{ID: testPackage}) {
		t.Fatalf("no process: %+v %v", app, err)
	}
	if _, err := a.ForegroundApp(ctx, Device{ID: "not-ours"}); err == nil {
		t.Fatal("asked a device of another backend")
	}
}

func TestAndroidLifecycleAndApps(t *testing.T) {
	ctx := t.Context()
	a, root := androidFixture(t)
	a.cfg.InstanceBase = 2
	a.cfg.MaxInstances = 2 // two slots, so the third open meets a full engine
	models, err := a.Models(ctx)
	if err != nil || strings.Join(models, ",") != "Phone,Tablet,Phone (Full HD),Foldable (open)" { // smallest screen first
		t.Fatalf("models %v, %v", models, err)
	}
	if _, err := a.Create(ctx, "no", Target{Device: "unknown"}); err == nil {
		t.Fatal("unknown model accepted")
	}
	d1 := startFakeAndroid(t, a, "one", "Tablet")
	// A second process uses the fleet rather than repeating the first process's reservation.
	again := NewAndroid(a.cfg, a.state, a.syncGit, a.inspectBytes)
	d2 := startFakeAndroid(t, again, "two", "")
	if d1.ID == d2.ID || d2.Name != "Phone" {
		t.Fatalf("unexpected leases %+v %+v", d1, d2)
	}
	// a full engine answers with a RoomError, which the session waits on instead of failing
	var room RoomError
	if _, err := again.Create(ctx, "three", Target{}); !errors.As(err, &room) || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("over capacity: %v", err)
	}
	if devices, err := a.Devices(ctx); err != nil || len(devices) != 2 || !devices[0].Running || !devices[1].Running {
		t.Fatalf("devices = %+v, %v", devices, err)
	}
	src := filepath.Join(root, "-project with ' quote")
	apk := filepath.Join(src, "Demo App.APK")
	prebuilt, _ := os.ReadFile("../projects/testdata/android.apk")
	writeAndroidFile(t, apk, prebuilt, 0o600)
	writeAndroidFile(t, filepath.Join(src, ".git/config"), []byte("ignored"), 0o600)
	remote, err := a.Sync(ctx, "one", src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(remote, ".git")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf(".git copied: %v", err)
	}
	if err := a.Install(ctx, d1, remote+"/Demo App.APK"); err != nil {
		t.Fatal(err)
	}
	if err := a.Install(ctx, d1, remote+"/Demo.app"); err == nil || !strings.Contains(err.Error(), ".apk") {
		t.Fatalf("iOS app accepted: %v", err)
	}
	writeAndroidFile(t, filepath.Join(root, "fail-install"), nil, 0o600)
	if err := a.Install(ctx, d1, remote+"/Demo App.APK"); err == nil || !strings.Contains(err.Error(), "INVALID_APK") {
		t.Fatalf("adb failure disappeared: %v", err)
	}
	if err := a.Launch(ctx, d1, testPackage); err != nil {
		t.Fatal(err)
	}
	if err := a.Launch(ctx, d1, "com.bad; exit 1"); err == nil {
		t.Fatal("invalid package accepted")
	}
	// am start -W gave up waiting ("Status: timeout") on a slow first launch: the app counts as launched when its
	// process runs, and the launch fails when it does not
	writeAndroidFile(t, filepath.Join(root, "launch-timeout"), nil, 0o600)
	if err := a.Launch(ctx, d1, testPackage); err != nil {
		t.Fatalf("slow launch with the app running: %v", err)
	}
	writeAndroidFile(t, filepath.Join(root, "app-stopped"), nil, 0o600)
	if err := a.Launch(ctx, d1, testPackage); err == nil || !strings.Contains(err.Error(), "Status: timeout") {
		t.Fatalf("timed-out launch without a process: %v", err)
	}
	for _, f := range []string{"launch-timeout", "app-stopped"} {
		if err := os.Remove(filepath.Join(root, f)); err != nil {
			t.Fatal(err)
		}
	}
	if apps, err := a.ListApps(ctx, d1); err != nil || len(apps) != 2 || apps[0].BundleID != testPackage || apps[0].Type != "User" || apps[1].Type != "System" {
		t.Fatalf("apps = %+v %v", apps, err)
	}
	for _, follow := range []bool{false, true} {
		var logs bytes.Buffer
		if err := a.AppLog(ctx, d1, testPackage, 12, follow, &logs); err != nil || logs.String() != "App log line\n" {
			t.Fatalf("log = %q %v", logs.String(), err)
		}
	}
	// a stopped app's earlier lines come by its user ID (not the test package's); following it needs a process
	writeAndroidFile(t, filepath.Join(root, "app-stopped"), nil, 0o600)
	var earlier bytes.Buffer
	if err := a.AppLog(ctx, d1, testPackage, 12, false, &earlier); err != nil ||
		earlier.String() != "12-13 03:55:42.000 10123  3422  3422 I App: Earlier app log line\n12-13 03:55:44.000 10123  3422  3427 E App: Last app log line\n" {
		t.Fatalf("stopped app's log = %q %v", earlier.String(), err)
	}
	earlier.Reset()
	if err := a.AppLog(ctx, d1, testPackage, 1, false, &earlier); err != nil || earlier.String() != "12-13 03:55:44.000 10123  3422  3427 E App: Last app log line\n" {
		t.Fatalf("stopped app's newest line = %q %v", earlier.String(), err)
	}
	if err := a.AppLog(ctx, d1, testPackage, 12, true, &earlier); err == nil || !strings.Contains(err.Error(), "running PID") {
		t.Fatalf("following a stopped app: %v", err)
	}
	if err := os.Remove(filepath.Join(root, "app-stopped")); err != nil {
		t.Fatal(err)
	}
	if err := a.Terminate(ctx, d1, testPackage); err != nil {
		t.Fatal(err)
	}
	if err := a.Uninstall(ctx, d1, testPackage); err != nil {
		t.Fatal(err)
	}
	var frame bytes.Buffer
	if err := a.Screenshot(ctx, d1, &frame); err != nil || frame.Len() == 0 {
		t.Fatalf("screenshot length %d: %v", frame.Len(), err)
	}
	cfg := a.cfg
	cfg.MaxFrameBytes = 8
	bounded := NewAndroid(cfg, a.state, false, 4096)
	if err := bounded.Screenshot(ctx, d1, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "exceeds 8 bytes") {
		t.Fatalf("unbounded screenshot: %v", err)
	}
	writeAndroidFile(t, filepath.Join(root, "wrong-serial"), nil, 0o600)
	if err := a.Screenshot(ctx, d1, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "does not belong") {
		t.Fatalf("accepted another device's ADB transport: %v", err)
	}
	if err := a.Release(ctx, Device{ID: "external"}); err == nil {
		t.Fatal("external group released")
	}
	if err := a.Release(ctx, d1); err != nil {
		t.Fatal(err)
	}
	if err := again.Release(ctx, d1); err != nil {
		t.Fatalf("retry releasing an absent group: %v", err)
	}
	if ds, err := again.Devices(ctx); err != nil || len(ds) != 1 || ds[0].ID != d2.ID {
		t.Fatalf("release affected the second device: %+v, %v", ds, err)
	}
	if _, err := os.Stat(remote); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("release left the workspace: %v", err)
	}
	calls, _ := os.ReadFile(filepath.Join(root, "calls"))
	for _, want := range []string{
		"--nostart --num_instances=1 --base_instance_num=2", "--base_instance_num=3",
		"--cpus=2 --memory_mb=4096 --serial_number=" + d1.ID,
		"--display0=width=1600,height=1000,dpi=240", "adb connect localhost:6521", "adb connect localhost:6522",
		"adb -t 2 logcat -v threadtime --pid=321 -t 12", "adb -t 2 logcat -v threadtime --pid=321 -T 12",
		"cvd --group_name=" + d1.ID + " stop", "cvd --group_name=" + d1.ID + " remove",
	} {
		if !strings.Contains(string(calls), want) {
			t.Errorf("missing command fragment %q", want)
		}
	}
}

func TestAndroidPartialCreateTimeoutAndReleaseRetry(t *testing.T) {
	a, dir := androidFixture(t)
	ctx := t.Context()
	partial := filepath.Join(dir, "partial-create")
	writeAndroidFile(t, partial, nil, 0o600)
	d, err := a.Create(ctx, "partial", Target{})
	if err == nil || d.ID == "" {
		t.Fatalf("partial create lost its lease: %+v %v", d, err)
	}
	failRemove := filepath.Join(dir, "fail-remove")
	writeAndroidFile(t, failRemove, nil, 0o600)
	if err := a.Release(ctx, d); err == nil || !strings.Contains(err.Error(), "remove failed") {
		t.Fatalf("release confirmed too early: %v", err)
	}
	os.Remove(failRemove)
	if err := a.Release(ctx, d); err != nil {
		t.Fatal(err)
	}
	os.Remove(partial)
	d, err = a.Create(ctx, "slow", Target{})
	if err != nil {
		t.Fatal(err)
	}
	writeAndroidFile(t, filepath.Join(dir, "never-boot"), nil, 0o600)
	a.cfg.BootTimeout = "600ms"
	if err := a.Boot(ctx, d); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "sys.boot_completed") {
		t.Fatalf("expected boot deadline, got %v", err)
	}
	if err := a.Release(ctx, d); err != nil {
		t.Fatal(err)
	}
	writeAndroidFile(t, filepath.Join(dir, "bad-fleet"), nil, 0o600)
	if _, err := a.Devices(ctx); err == nil || !strings.Contains(err.Error(), "no groups array") {
		t.Fatalf("invalid fleet became empty fleet: %v", err)
	}
}

func TestAndroidExplicitImageFetchAndHealth(t *testing.T) {
	a, dir := androidFixture(t)
	ctx := t.Context()
	a.cfg.ImageDir = filepath.Join(dir, "empty")
	a.cfg.Build = "one/known-build"
	if _, err := a.Create(ctx, "not-yet", Target{}); err == nil || !strings.Contains(err.Error(), "android-image fetch") {
		t.Fatalf("missing image did not stop create: %v", err)
	}
	facts, err := a.Health(ctx)
	if err == nil || facts["cvd"] != "Cuttlefish test 1.57.15" || !strings.Contains(facts["adb"], "Android Debug Bridge") ||
		!strings.Contains(facts["Android image"], a.cfg.ImageDir) || !strings.Contains(err.Error(), "android-image fetch") {
		t.Fatalf("health = %v %v", facts, err)
	}
	calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
	if strings.Contains(string(calls), "cvd fetch") {
		t.Fatal("image fetched implicitly")
	}
	var progress bytes.Buffer
	if err := a.FetchImage(ctx, &progress); err != nil || !strings.Contains(progress.String(), "Downloading image 50%") {
		t.Fatalf("image fetch: %q %v", progress.String(), err)
	}
	d := startFakeAndroid(t, a, "active", "Phone")
	if err := a.FetchImage(ctx, &progress); err == nil || !strings.Contains(err.Error(), "close all Android sessions") {
		t.Fatalf("updated image with active session: %v", err)
	}
	if err := a.Release(ctx, d); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(a.cfg.ImageDir, "current", "boot.img")
	a.cfg.Build = "two/known-build"
	fail := filepath.Join(dir, "fail-fetch")
	writeAndroidFile(t, fail, nil, 0o600)
	if err := a.FetchImage(ctx, &progress); err == nil {
		t.Fatal("failed fetch returned success")
	}
	b, _ := os.ReadFile(target)
	if string(b) != "one/known-build" {
		t.Fatalf("failed update replaced the previous image: %q", b)
	}
	os.Remove(fail)
	if err := a.FetchImage(ctx, &progress); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(target)
	if string(b) != a.cfg.Build {
		t.Fatalf("update did not replace image: %q", b)
	}
	if dirs, err := os.ReadDir(a.cfg.ImageDir); err != nil || len(dirs) != 2 {
		t.Fatalf("left staging files or old images: %v %v", dirs, err)
	}
	tc, err := a.Toolchain(ctx)
	if err != nil || len(tc.Runtimes) != 1 || tc.Runtimes[0].Build != a.cfg.Build || tc.SDKReady {
		t.Fatalf("image check = %+v %v", tc, err)
	}
}

func TestAndroidGradleRequiresAcceptedSDK(t *testing.T) {
	if _, err := exec.LookPath("unzip"); err != nil {
		t.Skip("unzip is required to read the fake build's manifest")
	}
	a, root := androidFixture(t)
	ctx := t.Context()
	a.SetSingleOrganization(func() string { return "only" })
	src := filepath.Join(root, "trusted source")
	apk, _ := filepath.Abs("../projects/testdata/android.apk")
	wrapper := `#!/bin/sh
set -eu
test "$*" = '--no-daemon --build-cache assembleDebug'
test "$ANDROID_HOME" = "$ANDROID_SDK_ROOT"
test -s "$ANDROID_HOME/licenses/android-sdk-license"
mkdir -p app/build/outputs/apk/debug
cp ` + shellQuote(apk) + ` app/build/outputs/apk/debug/demo-debug.apk
echo 'BUILD SUCCESSFUL'
`
	writeAndroidFile(t, filepath.Join(src, "gradlew"), []byte(wrapper), 0o700)
	if _, err := a.Build(ctx, "", Device{}, src, "", nil); err == nil || !strings.Contains(err.Error(), "accept the SDK licences yourself") {
		t.Fatalf("source build without SDK: %v", err)
	}
	a.cfg.SDKDir = filepath.Join(root, "sdk ' dir")
	if err := os.MkdirAll(filepath.Join(a.cfg.SDKDir, "platforms"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Build(ctx, "", Device{}, src, "", nil); err == nil || !strings.Contains(err.Error(), "accepted licences missing") {
		t.Fatalf("source build without licences: %v", err)
	}
	writeAndroidFile(t, filepath.Join(a.cfg.SDKDir, "licenses/android-sdk-license"), []byte("accepted by test operator"), 0o600)
	dir, err := a.Sync(ctx, "source", src)
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	res, err := a.Build(ctx, "source", Device{}, dir, "", &logs)
	if err != nil || res.BundleID != testPackage || !strings.HasSuffix(res.App, "/demo-debug.apk") || !strings.Contains(logs.String(), "BUILD SUCCESSFUL") {
		t.Fatalf("build = %+v logs %q err %v", res, logs.String(), err)
	}
}

func TestAndroidLiveRelayIsScopedAndRevocable(t *testing.T) {
	a, root := androidFixture(t)
	ctx := t.Context()
	d := startFakeAndroid(t, a, "live", "")
	other := startFakeAndroid(t, a, "other", "")
	share, err := a.LiveLink(ctx, d, "session-share", time.Hour, false)
	if err != nil {
		t.Fatal(err)
	}
	drive, err := a.LiveLink(ctx, d, "session-drive", time.Hour, true)
	if err != nil {
		t.Fatal(err)
	}
	// Serve through a fresh backend to cover links minted by the CLI and stdio MCP.
	relayEngine := NewAndroid(a.cfg, a.state, false, 4096)
	h := relayEngine.LiveRelay([]string{"https://panel.example"})
	request := func(method, link, action, payload string) *httptest.ResponseRecorder {
		u, err := url.Parse(link)
		if err != nil {
			t.Fatal(err)
		}
		u.Path += action
		r := httptest.NewRequest(method, u.String(), strings.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := request(http.MethodGet, share.Path, "", ""); w.Code != 200 ||
		!strings.Contains(w.Header().Get("Content-Security-Policy"), "script-src 'self'") ||
		!strings.Contains(w.Header().Get("Content-Security-Policy"), "https://panel.example") ||
		!strings.Contains(w.Body.String(), "viewer.js") {
		t.Fatalf("viewer = %d %v %s", w.Code, w.Header(), w.Body)
	}
	if w := request(http.MethodGet, share.Path, "screen", ""); w.Code != 200 || w.Header().Get("Content-Type") != "image/png" || w.Header().Get("X-Graftdeck-Control") != "" {
		t.Fatalf("watch frame = %d %v", w.Code, w.Header())
	}
	tap := `{"type":"tap","x":12,"y":34}`
	if w := request(http.MethodPost, share.Path, "input", tap); w.Code != 403 {
		t.Fatalf("watch-only input = %d", w.Code)
	}
	if w := request(http.MethodGet, strings.Replace(share.Path, d.ID, other.ID, 1), "screen", ""); w.Code != 404 {
		t.Fatalf("share link crossed devices: %d", w.Code)
	}
	for _, input := range []string{
		tap, `{"type":"swipe","x1":1,"y1":2,"x2":3,"y2":4,"duration_ms":200}`,
		`{"type":"key","key":"Enter"}`, `{"type":"type","text":"'hi; $(exit 5)"}`,
	} {
		if w := request(http.MethodPost, drive.Path, "input", input); w.Code != 204 {
			t.Fatalf("control input = %d %s", w.Code, w.Body)
		}
	}
	if w := request(http.MethodPost, drive.Path, "input", `{"type":"tap","x":1}`); w.Code != 400 {
		t.Fatalf("incomplete input = %d", w.Code)
	}
	b, _ := os.ReadFile(filepath.Join(root, "input"))
	for _, want := range []string{"input tap 12 34", "input swipe 1 2 3 4 200", "input keyevent KEYCODE_ENTER", "input text 'hi;%s$(exit%s5)"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("input %q absent from %q", want, b)
		}
	}
	if err := a.RevokeLinks(ctx, d, "session"); err != nil {
		t.Fatal(err)
	}
	if w := request(http.MethodPost, drive.Path, "input", tap); w.Code != 404 {
		t.Fatalf("revoked input = %d", w.Code)
	}
	expired, err := a.LiveLink(ctx, d, "expired", time.Nanosecond, true)
	if err != nil {
		t.Fatal(err)
	}
	if w := request(http.MethodGet, expired.Path, "screen", ""); w.Code != 404 {
		t.Fatalf("expired link access = %d", w.Code)
	}
	if _, err := a.CallDeviceTool(ctx, other, "tap", map[string]any{"x": 1, "y": 2}); err != nil {
		t.Fatal(fmt.Errorf("device tool: %w", err))
	}
	// an iOS-only device tool on an Android session says what Android has instead
	if _, err := a.CallDeviceTool(ctx, other, "app_terminate", map[string]any{"bundle_id": testPackage}); err == nil ||
		!strings.Contains(err.Error(), "device_app_terminate is not available on Android") || !strings.Contains(err.Error(), "session_app") {
		t.Fatalf("iOS-only tool on Android: %v", err)
	}
	defs, _ := a.DeviceTools(ctx)
	var names []string
	for _, def := range defs {
		names = append(names, def.Name)
	}
	if !slices.Equal(names, androidToolOrder) {
		t.Fatalf("Android device tools %v, accepted names %v", names, androidToolOrder)
	}
}

func TestAndroidConcurrentCreatesReserveDifferentSlots(t *testing.T) {
	a, root := androidFixture(t)
	b := NewAndroid(a.cfg, a.state, false, 4096)
	type result struct {
		d   Device
		err error
	}
	results := make(chan result, 2)
	for i, engine := range []*Android{a, b} {
		go func() {
			d, err := engine.Create(t.Context(), fmt.Sprintf("concurrent-%d", i), Target{})
			results <- result{d, err}
		}()
	}
	first, second := <-results, <-results
	if first.err != nil || second.err != nil || first.d.ID == second.d.ID {
		t.Fatalf("leases = %+v %+v", first, second)
	}
	one, err := os.ReadFile(filepath.Join(root, "group-"+first.d.ID))
	if err != nil {
		t.Fatal(err)
	}
	two, err := os.ReadFile(filepath.Join(root, "group-"+second.d.ID))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Fields(string(one))[3] == strings.Fields(string(two))[3] {
		t.Fatalf("both groups used the same slot: %s %s", one, two)
	}
}

// crosvm's sandbox cannot start in WSL2, so "auto" turns it off there and only there; "on" and "off" are kept as set.
func TestAndroidCrosvmSandboxFollowsTheHost(t *testing.T) {
	for _, c := range []struct {
		mode, kernel string
		off          bool
	}{
		{"auto", "6.18.58.1-microsoft-standard-WSL2", true},
		{"auto", "6.8.0-49-generic", false},
		{"off", "6.8.0-49-generic", true},
		{"on", "6.18.58.1-microsoft-standard-WSL2", false},
	} {
		a, root := androidFixture(t)
		a.cfg.CrosvmSandbox = c.mode
		bin := filepath.Join(root, "bin")
		writeAndroidFile(t, filepath.Join(bin, "uname"), []byte("#!/bin/sh\necho "+c.kernel+"\n"), 0o700)
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		startFakeAndroid(t, a, "s-"+c.mode+c.kernel, "")
		calls, _ := os.ReadFile(filepath.Join(root, "calls"))
		var start string
		for _, line := range strings.Split(string(calls), "\n") {
			if strings.Contains(line, " start ") {
				start = line
			}
		}
		if start == "" || strings.Contains(start, "--enable_sandbox=false") != c.off {
			t.Errorf("%s on %s: start call %q, want sandbox off=%v", c.mode, c.kernel, start, c.off)
		}
	}
}

// With a user systemd the device starts in a scope of its own, so it outlives a restart of Graftdeck's service;
// without one, or with systemd_scope off, cvd runs directly.
func TestAndroidStartsDevicesInTheirOwnScope(t *testing.T) {
	for _, c := range []struct {
		mode    string
		manager bool
		scoped  bool
	}{
		{"auto", true, true},
		{"auto", false, false},
		{"off", true, false},
	} {
		a, root := androidFixture(t)
		a.cfg.SystemdScope = c.mode
		bin := filepath.Join(root, "bin")
		scoped := filepath.Join(root, "scoped")
		run := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + shellQuote(scoped) + "\n" +
			"while [ $# -gt 0 ]; do case $1 in --*) shift;; *) break;; esac; done\nexec \"$@\"\n"
		writeAndroidFile(t, filepath.Join(bin, "systemd-run"), []byte(run), 0o700)
		status := "1"
		if c.manager {
			status = "0"
		}
		writeAndroidFile(t, filepath.Join(bin, "systemctl"), []byte("#!/bin/sh\nexit "+status+"\n"), 0o700)
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		d := startFakeAndroid(t, a, "scope-"+c.mode, "")
		b, _ := os.ReadFile(scoped)
		want := "--user --scope --quiet --collect --unit=graftdeck-android-" + d.ID + " "
		if got := strings.HasPrefix(string(b), want) && strings.Contains(string(b), " start "); got != c.scoped {
			t.Errorf("%s (manager %v): systemd-run calls %q, want scoped=%v", c.mode, c.manager, b, c.scoped)
		}
	}
}

// After boot a device is made usable from the panel (no lock screen, screen kept on), unless keep_awake is off.
func TestAndroidBootKeepsTheDeviceAwake(t *testing.T) {
	for _, on := range []bool{true, false} {
		a, root := androidFixture(t)
		a.cfg.KeepAwake = on
		d := startFakeAndroid(t, a, fmt.Sprint("awake-", on), "")
		awake := filepath.Join(root, "awake")
		b, _ := os.ReadFile(awake)
		got := strings.Contains(string(b), "locksettings set-disabled true") && strings.Contains(string(b), "svc power stayon true")
		if got != on {
			t.Errorf("keep_awake=%v: guest commands %q", on, b)
		}
		restarted := NewAndroid(a.cfg, a.state, false, 4096)
		if err := restarted.Boot(t.Context(), Device{ID: d.ID}); err != nil {
			t.Fatal(err)
		}
		after, _ := os.ReadFile(awake)
		if !bytes.Equal(b, after) {
			t.Errorf("Boot repeated guest configuration on an already booted device: %q", after)
		}
		if _, ok := restarted.addresses.Load(d.ID); !ok {
			t.Error("Boot did not record the ADB address")
		}
	}
}

// Health names Cuttlefish's tap devices: without them every start fails ("Failed to validate tap interface").
func TestAndroidHealthChecksTheTapDevices(t *testing.T) {
	for _, taps := range []bool{true, false} {
		a, root := androidFixture(t)
		bin := filepath.Join(root, "bin")
		out := ""
		if taps {
			out = "109: cvd-wtap-01: <NO-CARRIER,BROADCAST,MULTICAST,UP> mtu 1500"
		}
		writeAndroidFile(t, filepath.Join(bin, "ip"), []byte("#!/bin/sh\necho '"+out+"'\n"), 0o700)
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		facts, err := a.Health(t.Context())
		missing := err != nil && strings.Contains(err.Error(), "Cuttlefish network") &&
			strings.Contains(err.Error(), "sudo systemctl restart cuttlefish-host-resources")
		if taps == missing || (taps && facts["Cuttlefish network"] != "tap devices ready") {
			t.Errorf("taps=%v: facts %q, err %v", taps, facts["Cuttlefish network"], err)
		}
	}
}

// The scrcpy server is fetched even while Android devices run: a ready spare always runs, and the image check that
// refuses to update the image under running devices used to come first, so the server never arrived.
func TestAndroidScrcpyServerIsFetchedWhileDevicesRun(t *testing.T) {
	a, _ := androidFixture(t)
	a.cfg.Scrcpy.Enabled = "auto"
	a.cfg.Scrcpy.URL = "https://127.0.0.1:1/scrcpy-server-v{version}" // nothing answers: the attempt is what counts
	a.cfg.Scrcpy.DownloadTimeout = "2s"
	d := startFakeAndroid(t, a, "running", "Phone")
	defer a.Release(context.Background(), d)
	var progress bytes.Buffer
	err := a.FetchImage(t.Context(), &progress)
	if err == nil || !strings.Contains(err.Error(), "close all Android sessions") || !strings.Contains(progress.String(), "Fetching scrcpy server") {
		t.Fatalf("fetch with a running device: %v, progress %q", err, progress.String())
	}
}

func TestAndroidAppFingerprintTracksAPKBytes(t *testing.T) {
	a, root := androidFixture(t)
	apk := filepath.Join(root, "an APK with ' quotes.apk")
	writeAndroidFile(t, apk, []byte("first"), 0600)
	first, err := a.AppFingerprint(t.Context(), apk)
	if err != nil || first == "" {
		t.Fatalf("first fingerprint = %q, %v", first, err)
	}
	if again, err := a.AppFingerprint(t.Context(), apk); err != nil || again != first {
		t.Fatalf("unchanged fingerprint = %q, %v, want %q", again, err, first)
	}
	writeAndroidFile(t, apk, []byte("other"), 0600)
	if changed, err := a.AppFingerprint(t.Context(), apk); err != nil || changed == "" || changed == first {
		t.Fatalf("changed fingerprint = %q, %v", changed, err)
	}
	if err := os.Remove(apk); err != nil {
		t.Fatal(err)
	}
	if digest, err := a.AppFingerprint(t.Context(), apk); err == nil || digest != "" {
		t.Fatalf("missing APK fingerprint = %q, %v", digest, err)
	}
}
