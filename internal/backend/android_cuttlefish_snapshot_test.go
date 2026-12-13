package backend

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/logx"
)

const androidSnapshotStartFlags = " --snapshot_compatible --enable_virtiofs=false --enable_usb=false --gpu_mode=guest_swiftshader"

// The pool fixture with snapshot_reset on; the sandbox and scope settings are fixed so start lines do not depend on the
// test host.
func androidSnapshotFixture(t *testing.T) (*Android, string) {
	t.Helper()
	a, root := androidPoolFixture(t)
	a.cfg.SnapshotReset = "on"
	a.cfg.CrosvmSandbox = "on"
	a.cfg.SystemdScope = "off"
	return a, root
}

func androidCallLines(t *testing.T, root string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, "calls"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

// androidCallsInOrder checks that each fragment is in a call after the previous fragment's call.
func androidCallsInOrder(t *testing.T, calls []string, fragments ...string) {
	t.Helper()
	at := 0
	for _, fragment := range fragments {
		i := slices.IndexFunc(calls[at:], func(c string) bool { return strings.Contains(c, fragment) })
		if i < 0 {
			t.Fatalf("no call with %q after call %d in:\n%s", fragment, at, strings.Join(calls, "\n"))
		}
		at += i + 1
	}
}

func androidNoCall(t *testing.T, calls []string, fragments ...string) {
	t.Helper()
	for _, c := range calls {
		for _, fragment := range fragments {
			if strings.Contains(c, fragment) {
				t.Fatalf("unexpected call %q (matches %q)", c, fragment)
			}
		}
	}
}

func androidSlotDir(a *Android, num int) string {
	return filepath.Join(a.cfg.Workspace, ".snapshots", fmt.Sprintf("slot-%d", num))
}

func androidSpareRecord(t *testing.T, a *Android, id string) (androidSpare, bool) {
	t.Helper()
	spares, err := a.readSpareRecords()
	if err != nil {
		t.Fatal(err)
	}
	s, ok := spares[id]
	return s, ok
}

func onlyAndroidGroup(t *testing.T, a *Android) string {
	t.Helper()
	ids := androidFleetIDs(t, a)
	if len(ids) != 1 {
		t.Fatalf("want one Cuttlefish group: %v", ids)
	}
	return ids[0]
}

func androidSnapshotLogs(t *testing.T) func(event string) []map[string]any {
	t.Helper()
	logs := t.TempDir()
	if err := logx.Init(logs, "info", "json"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logx.Init("", "info", "text") })
	return func(event string) []map[string]any {
		b, _ := os.ReadFile(filepath.Join(logs, "graftdeck.jsonl"))
		var found []map[string]any
		for _, line := range strings.Split(string(b), "\n") {
			var entry map[string]any
			if json.Unmarshal([]byte(line), &entry) == nil && entry["event"] == event {
				found = append(found, entry)
			}
		}
		return found
	}
}

// The pool's first spare boots with the snapshot flags, waits for the home screen, takes its slot's snapshot, sets
// the clock the take's suspend left behind, and records what the snapshot was made from.
func TestAndroidSnapshotFirstSpareTakesSnapshot(t *testing.T) {
	a, root := androidSnapshotFixture(t)
	checkAndroidPool(t, a)
	g := onlyAndroidGroup(t, a)
	slot := androidSlotDir(a, 1)
	calls := androidCallLines(t, root)
	androidCallsInOrder(t, calls,
		"cvd --group_name="+g+" start --daemon=true --cpus=2 --memory_mb=4096 --serial_number="+g+
			" --start_webrtc=false --report_anonymous_usage_stats=n"+androidSnapshotStartFlags,
		"cvd --group_name="+g+" snapshot_take --auto_suspend --snapshot_path="+slot+"/snapshot",
		"adb -t 1 root", "adb -t 1 shell 'date' '-u' '@'", "adb -t 1 unroot")
	awake, _ := os.ReadFile(filepath.Join(root, "awake"))
	if !strings.Contains(string(awake), "android.intent.category.HOME") {
		t.Errorf("snapshot taken without waiting for the home screen: %q", awake)
	}
	if _, err := os.Stat(filepath.Join(root, "clock-1")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the clock the take left behind was not set: %v", err)
	}
	made, err := os.ReadFile(filepath.Join(slot, "made-from"))
	if err != nil || !strings.HasPrefix(string(made), "group="+g+" instance=1 build="+a.cfg.Build+" start=") ||
		!strings.Contains(string(made), " image=") {
		t.Fatalf("snapshot record %q, %v", made, err)
	}
	if s, _ := androidSpareRecord(t, a, g); !s.Ready || s.Slot != 1 || s.Parked {
		t.Fatalf("spare record after the snapshot: %+v", s)
	}
	if status := androidPoolStatus(t, a); status.Ready != 1 || status.Filling != 0 {
		t.Fatalf("pool status %+v", status)
	}
}

// A released device stops and comes back from its slot's snapshot instead of being removed: no new group, no create,
// the clock set after the restore, and nothing of the session left. A repeated or late release does not touch it.
func TestAndroidSnapshotReleaseRestoresTheDevice(t *testing.T) {
	events := androidSnapshotLogs(t)
	a, root := androidSnapshotFixture(t)
	ctx := t.Context()
	checkAndroidPool(t, a)
	g := onlyAndroidGroup(t, a)
	d, err := a.Create(ctx, "first", Target{})
	if err != nil || d.ID != g || d.State != "running" {
		t.Fatalf("lease = %+v, %v", d, err)
	}
	src := filepath.Join(root, "a project")
	writeAndroidFile(t, filepath.Join(src, "private.txt"), []byte("session data"), 0o600)
	remote, err := a.Sync(ctx, "first", src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.LiveLink(ctx, d, "session-share", time.Hour, false); err == nil {
		t.Fatal("a live link for a pool device without its session")
	}
	if _, err := a.LiveLink(WithLeaseSession(ctx, "first"), d, "session-share", time.Hour, false); err != nil {
		t.Fatal(err)
	}
	before := len(androidCallLines(t, root))
	if err := a.Release(WithLeaseSession(ctx, "first"), d); err != nil {
		t.Fatal(err)
	}
	calls := androidCallLines(t, root)[before:]
	androidNoCall(t, calls, " create ", " remove", "snapshot_take")
	androidCallsInOrder(t, calls,
		"cvd --group_name="+g+" stop",
		"cvd --group_name="+g+" start --daemon=true --cpus=2 --memory_mb=4096 --serial_number="+g+
			" --start_webrtc=false --report_anonymous_usage_stats=n"+androidSnapshotStartFlags+
			" --snapshot_path="+androidSlotDir(a, 1)+"/snapshot",
		"adb -t 1 root", "adb -t 1 shell 'date' '-u' '@'", "adb -t 1 unroot", "adb -t 1 shell 'getprop' 'ro.serialno'")
	if ids := androidFleetIDs(t, a); len(ids) != 1 || ids[0] != g {
		t.Fatalf("fleet after release: %v", ids)
	}
	if s, _ := androidSpareRecord(t, a, g); s.Session != "" || !s.Ready || s.Slot != 1 || s.Parked {
		t.Fatalf("record after release: %+v", s)
	}
	if status := androidPoolStatus(t, a); status.Ready != 1 || status.Leased != 0 {
		t.Fatalf("pool status %+v", status)
	}
	if _, err := os.Stat(filepath.Dir(remote)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("session workspace survived the reset: %v", err)
	}
	if _, err := os.Stat(a.linksDir(d.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("live links survived the reset: %v", err)
	}
	clock := events("android.snapshot.clock")
	if len(clock) < 2 {
		t.Fatalf("clock log lines %v", clock)
	}
	last := clock[len(clock)-1]
	if offset, _ := last["offset_before_s"].(float64); offset > -29 || offset < -31 || last["offset_after_s"] != float64(0) {
		t.Fatalf("clock log after the restore: %v", last)
	}
	if restored := events("android.snapshot.restore"); len(restored) != 1 || restored[0]["from"] != "release" || restored[0]["slot"] != float64(1) {
		t.Fatalf("restore log %v", restored)
	}

	// a retried release of the same session leaves the pooled device alone
	before = len(androidCallLines(t, root))
	if err := a.Release(WithLeaseSession(ctx, "first"), d); err != nil {
		t.Fatal(err)
	}
	androidNoCall(t, androidCallLines(t, root)[before:], "cvd --group_name="+g)
	// the next session gets the same device, and a late release of the first does not reach it
	next, err := a.Create(ctx, "second", Target{})
	if err != nil || next.ID != g || next.State != "running" {
		t.Fatalf("second lease = %+v, %v", next, err)
	}
	before = len(androidCallLines(t, root))
	if err := a.Release(WithLeaseSession(ctx, "first"), d); err != nil {
		t.Fatal(err)
	}
	androidNoCall(t, androidCallLines(t, root)[before:], "cvd --group_name="+g)
	if s, _ := androidSpareRecord(t, a, g); s.Session != a.group("second") {
		t.Fatalf("a late release changed another session's lease: %+v", s)
	}
}

// A restore that fails removes the device as without snapshot_reset (and its snapshot with it); the pool then boots a
// new group and takes a new snapshot.
func TestAndroidSnapshotFailedRestoreFallsBackToColdBoot(t *testing.T) {
	events := androidSnapshotLogs(t)
	a, root := androidSnapshotFixture(t)
	ctx := t.Context()
	checkAndroidPool(t, a)
	g := onlyAndroidGroup(t, a)
	d, err := a.Create(ctx, "first", Target{})
	if err != nil || d.ID != g {
		t.Fatalf("lease = %+v, %v", d, err)
	}
	fail := filepath.Join(root, "fail-restore")
	writeAndroidFile(t, fail, nil, 0o600)
	before := len(androidCallLines(t, root))
	if err := a.Release(WithLeaseSession(ctx, "first"), d); err != nil {
		t.Fatal(err)
	}
	androidCallsInOrder(t, androidCallLines(t, root)[before:],
		"cvd --group_name="+g+" stop", "--snapshot_path="+androidSlotDir(a, 1)+"/snapshot", "cvd --group_name="+g+" remove")
	if ids := androidFleetIDs(t, a); len(ids) != 0 {
		t.Fatalf("failed restore left groups: %v", ids)
	}
	if _, ok := androidSpareRecord(t, a, g); ok {
		t.Fatal("failed restore kept the spare record")
	}
	if _, err := os.Stat(androidSlotDir(a, 1)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the removed group's snapshot stayed: %v", err)
	}
	fallback := events("android.snapshot.fallback")
	if len(fallback) != 1 || fallback[0]["reason"] != "restore failed" || !strings.Contains(fmt.Sprint(fallback[0]["err"]), "restore failed") {
		t.Fatalf("fallback log %v", fallback)
	}
	if err := os.Remove(fail); err != nil {
		t.Fatal(err)
	}
	before = len(androidCallLines(t, root))
	checkAndroidPool(t, a)
	next := onlyAndroidGroup(t, a)
	if next == g {
		t.Fatal("the pool reused the removed group")
	}
	androidCallsInOrder(t, androidCallLines(t, root)[before:],
		"cvd --group_name="+next+" --instance_name=", "cvd --group_name="+next+" start "+"--daemon=true",
		"cvd --group_name="+next+" snapshot_take --auto_suspend")
	if made, err := os.ReadFile(filepath.Join(androidSlotDir(a, 1), "made-from")); err != nil || !strings.HasPrefix(string(made), "group="+next+" ") {
		t.Fatalf("new snapshot record %q, %v", made, err)
	}
}

// A snapshot whose record no longer matches (here another image build) is not restored: the device is removed and
// the pool takes a new snapshot of a new group.
func TestAndroidSnapshotStaleIsRetaken(t *testing.T) {
	events := androidSnapshotLogs(t)
	a, root := androidSnapshotFixture(t)
	ctx := t.Context()
	checkAndroidPool(t, a)
	g := onlyAndroidGroup(t, a)
	d, err := a.Create(ctx, "first", Target{})
	if err != nil || d.ID != g {
		t.Fatalf("lease = %+v, %v", d, err)
	}
	record := filepath.Join(androidSlotDir(a, 1), "made-from")
	made, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	stale := strings.Replace(string(made), " build="+a.cfg.Build+" ", " build=aosp-android-latest-release/older-build ", 1)
	if stale == string(made) {
		t.Fatalf("record without the build: %q", made)
	}
	writeAndroidFile(t, record, []byte(stale), 0o600)
	before := len(androidCallLines(t, root))
	if err := a.Release(WithLeaseSession(ctx, "first"), d); err != nil {
		t.Fatal(err)
	}
	calls := androidCallLines(t, root)[before:]
	androidNoCall(t, calls, "--snapshot_path")
	androidCallsInOrder(t, calls, "cvd --group_name="+g+" remove")
	if fallback := events("android.snapshot.fallback"); len(fallback) != 1 || !strings.Contains(fmt.Sprint(fallback[0]["err"]), "snapshot is stale") {
		t.Fatalf("fallback log %v", fallback)
	}
	before = len(androidCallLines(t, root))
	checkAndroidPool(t, a)
	next := onlyAndroidGroup(t, a)
	androidCallsInOrder(t, androidCallLines(t, root)[before:], " create ", "cvd --group_name="+next+" snapshot_take --auto_suspend")
	if made, err := os.ReadFile(record); err != nil || !strings.HasPrefix(string(made), "group="+next+" instance=1 build="+a.cfg.Build+" ") {
		t.Fatalf("retaken snapshot record %q, %v", made, err)
	}
}

// After the configured image build changes, a device leased before is removed on release rather than restored to the
// old build, and the pool's next device takes a snapshot that records the new build.
func TestAndroidSnapshotNewImageBuildIsRetaken(t *testing.T) {
	events := androidSnapshotLogs(t)
	a, root := androidSnapshotFixture(t)
	ctx := t.Context()
	checkAndroidPool(t, a)
	g := onlyAndroidGroup(t, a)
	d, err := a.Create(ctx, "first", Target{})
	if err != nil || d.ID != g {
		t.Fatalf("lease = %+v, %v", d, err)
	}
	cfg := a.cfg
	cfg.Build = "aosp-android-latest-release/aosp_cf_x86_64_phone-userdebug"
	updated := NewAndroid(cfg, a.state, false, 4096)
	before := len(androidCallLines(t, root))
	if err := updated.Release(WithLeaseSession(ctx, "first"), d); err != nil {
		t.Fatal(err)
	}
	calls := androidCallLines(t, root)[before:]
	androidNoCall(t, calls, "--snapshot_path")
	androidCallsInOrder(t, calls, "cvd --group_name="+g+" remove")
	if fallback := events("android.snapshot.fallback"); len(fallback) != 1 || fallback[0]["reason"] != "the pool's model or image build changed" {
		t.Fatalf("fallback log %v", fallback)
	}
	checkAndroidPool(t, updated)
	next := onlyAndroidGroup(t, updated)
	made, err := os.ReadFile(filepath.Join(androidSlotDir(a, 1), "made-from"))
	if err != nil || !strings.HasPrefix(string(made), "group="+next+" instance=1 build="+cfg.Build+" ") {
		t.Fatalf("snapshot record after the build change %q, %v", made, err)
	}
	if s, _ := androidSpareRecord(t, updated, next); !s.Ready || s.Slot != 1 || s.Runtime != cfg.Build {
		t.Fatalf("new spare record %+v", s)
	}
}

// With the pool already refilled while the device was leased (pool.size 1, max_instances 2), the released device is
// stopped and kept; the pool's next fill restores it instead of booting a new group.
func TestAndroidSnapshotParksWhenThePoolRefilled(t *testing.T) {
	a, root := androidSnapshotFixture(t)
	ctx := t.Context()
	checkAndroidPool(t, a)
	first := onlyAndroidGroup(t, a)
	d, err := a.Create(ctx, "first", Target{})
	if err != nil || d.ID != first {
		t.Fatalf("lease = %+v, %v", d, err)
	}
	checkAndroidPool(t, a)
	ids := androidFleetIDs(t, a)
	second := ids[slices.IndexFunc(ids, func(id string) bool { return id != first })]
	if s, _ := androidSpareRecord(t, a, second); !s.Ready || s.Slot != 2 {
		t.Fatalf("refill record %+v", s)
	}
	before := len(androidCallLines(t, root))
	if err := a.Release(WithLeaseSession(ctx, "first"), d); err != nil {
		t.Fatal(err)
	}
	calls := androidCallLines(t, root)[before:]
	androidCallsInOrder(t, calls, "cvd --group_name="+first+" stop")
	androidNoCall(t, calls, "--snapshot_path", " remove", " start ")
	if s, _ := androidSpareRecord(t, a, first); !s.Parked || s.Ready || s.Session != "" || s.Slot != 1 {
		t.Fatalf("parked record %+v", s)
	}
	if status := androidPoolStatus(t, a); status.Ready != 1 || status.Filling != 0 || status.Leased != 0 {
		t.Fatalf("pool status with a parked device %+v", status)
	}
	next, err := a.Create(ctx, "second", Target{})
	if err != nil || next.ID != second {
		t.Fatalf("second lease = %+v, %v", next, err)
	}
	before = len(androidCallLines(t, root))
	checkAndroidPool(t, a)
	calls = androidCallLines(t, root)[before:]
	androidNoCall(t, calls, " create ", "snapshot_take")
	androidCallsInOrder(t, calls, "cvd --group_name="+first+" start --daemon=true --cpus=2 --memory_mb=4096 --serial_number="+first+
		" --start_webrtc=false --report_anonymous_usage_stats=n"+androidSnapshotStartFlags+" --snapshot_path="+androidSlotDir(a, 1)+"/snapshot",
		"adb -t 1 unroot")
	if s, _ := androidSpareRecord(t, a, first); s.Parked || !s.Ready || s.Session != "" {
		t.Fatalf("restored record %+v", s)
	}
	if status := androidPoolStatus(t, a); status.Ready != 1 || status.Leased != 1 {
		t.Fatalf("pool status after the restore %+v", status)
	}
}

// An image whose adbd cannot run as root (a user build) cannot have its clock set after a restore: the spare keeps
// running without a snapshot, and its release removes it as before.
func TestAndroidSnapshotWithoutRootKeepsTheSpareWithoutSnapshot(t *testing.T) {
	a, root := androidSnapshotFixture(t)
	ctx := t.Context()
	writeAndroidFile(t, filepath.Join(root, "no-root"), nil, 0o600)
	checkAndroidPool(t, a)
	g := onlyAndroidGroup(t, a)
	if s, _ := androidSpareRecord(t, a, g); !s.Ready || s.Slot != 0 {
		t.Fatalf("spare record %+v", s)
	}
	if _, err := os.Stat(androidSlotDir(a, 1)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an unusable snapshot stayed: %v", err)
	}
	d, err := a.Create(ctx, "first", Target{})
	if err != nil || d.ID != g {
		t.Fatalf("lease = %+v, %v", d, err)
	}
	before := len(androidCallLines(t, root))
	if err := a.Release(WithLeaseSession(ctx, "first"), d); err != nil {
		t.Fatal(err)
	}
	androidCallsInOrder(t, androidCallLines(t, root)[before:], "cvd --group_name="+g+" stop", "cvd --group_name="+g+" remove")
}

// The default workspace is below ~/: the snapshot path is expanded by the engine's shell, not passed to cvd as "~".
func TestAndroidSnapshotPathBelowHome(t *testing.T) {
	a, root := androidSnapshotFixture(t)
	home := filepath.Join(root, "home dir")
	t.Setenv("HOME", home)
	a.cfg.Workspace = "~/.local/state/graftdeck/android"
	checkAndroidPool(t, a)
	g := onlyAndroidGroup(t, a)
	slot := filepath.Join(home, ".local/state/graftdeck/android/.snapshots/slot-1")
	androidCallsInOrder(t, androidCallLines(t, root), "cvd --group_name="+g+" snapshot_take --auto_suspend --snapshot_path="+slot+"/snapshot")
	if _, err := os.Stat(filepath.Join(slot, "made-from")); err != nil {
		t.Fatal(err)
	}
}

// With snapshot_reset off, the pool's cvd and adb calls are exactly those it made before snapshot_reset existed.
func TestAndroidSnapshotResetOffKeepsTodaysCalls(t *testing.T) {
	a, root := androidPoolFixture(t)
	a.cfg.CrosvmSandbox = "on"
	a.cfg.SystemdScope = "off"
	if a.cfg.SnapshotReset != "off" || a.snapshotReset() {
		t.Fatalf("snapshot_reset in the pool fixture %q", a.cfg.SnapshotReset)
	}
	ctx := t.Context()
	checkAndroidPool(t, a)
	first := onlyAndroidGroup(t, a)
	d, err := a.Create(ctx, "first", Target{})
	if err != nil || d.ID != first {
		t.Fatalf("lease = %+v, %v", d, err)
	}
	if err := a.Release(WithLeaseSession(ctx, "first"), d); err != nil {
		t.Fatal(err)
	}
	checkAndroidPool(t, a)
	second := onlyAndroidGroup(t, a)
	image, err := filepath.EvalSymlinks(a.cfg.ImageDir)
	if err != nil {
		t.Fatal(err)
	}
	create := func(g string) string {
		return "cvd --group_name=" + g + " --instance_name=" + androidModelID("Phone") + "n1 create --nostart --num_instances=1 --base_instance_num=1 --host_path=" + image + " --product_path=" + image
	}
	start := func(g string) string {
		return "cvd --group_name=" + g + " start --daemon=true --cpus=2 --memory_mb=4096 --serial_number=" + g + " --start_webrtc=false --report_anonymous_usage_stats=n"
	}
	want := []string{create(first), start(first), "cvd --group_name=" + first + " stop", "cvd --group_name=" + first + " remove", create(second), start(second)}
	var got []string
	for _, c := range androidCallLines(t, root) {
		if strings.HasPrefix(c, "cvd ") && c != "cvd fleet" {
			got = append(got, c)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("cvd calls\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	androidNoCall(t, androidCallLines(t, root), " root", " unroot", "'date'", "'id'", "android.intent.category.HOME")
	if _, err := os.Stat(filepath.Join(a.cfg.Workspace, ".snapshots")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("snapshot directory without snapshot_reset: %v", err)
	}
	// the switch needs Cuttlefish and the pool
	for name, change := range map[string]func(*config.AndroidSettings){
		"emulator": func(c *config.AndroidSettings) { c.Engine = config.AndroidEmulatorEngine },
		"no pool":  func(c *config.AndroidSettings) { c.Pool.Size = 0 },
	} {
		cfg := a.cfg
		cfg.SnapshotReset = "on"
		change(&cfg)
		if NewAndroid(cfg, a.state, false, 4096).snapshotReset() {
			t.Errorf("snapshot_reset on with %s", name)
		}
	}
}

// A clock set that does not take is tried once more (seen once on the test PC: date exited 0, the clock stayed off);
// two that do not take fall back to removing the device, as before.
func TestAndroidSnapshotClockSetIsTriedTwice(t *testing.T) {
	for _, tc := range []struct {
		ignored  string
		restored bool
	}{{"1", true}, {"2", false}} {
		events := androidSnapshotLogs(t)
		a, root := androidSnapshotFixture(t)
		ctx := t.Context()
		checkAndroidPool(t, a)
		g := onlyAndroidGroup(t, a)
		d, err := a.Create(ctx, "first", Target{})
		if err != nil || d.ID != g {
			t.Fatalf("lease = %+v, %v", d, err)
		}
		writeAndroidFile(t, filepath.Join(root, "clock-ignore"), []byte(tc.ignored+"\n"), 0o600)
		if err := a.Release(WithLeaseSession(ctx, "first"), d); err != nil {
			t.Fatal(err)
		}
		retries := events("android.snapshot.clock_retry")
		if len(retries) == 0 || retries[0]["date_said"] != "Sun Dec 13 00:00:00 UTC 2026" {
			t.Fatalf("ignored %s: retry log %v", tc.ignored, retries)
		}
		restored := len(events("android.snapshot.restore")) == 1
		fellBack := len(events("android.snapshot.fallback")) == 1
		if restored != tc.restored || fellBack == tc.restored {
			t.Fatalf("ignored %s: restored %v, fell back %v", tc.ignored, restored, fellBack)
		}
	}
}

// A device released while the pool is still making its next spare is parked: restoring it too left a pool of one with
// two ready devices, and the pool then removed the newly booted one (test PC, 13 Dec 2026).
func TestAndroidSnapshotParksWhileTheNextSpareIsBeingMade(t *testing.T) {
	events := androidSnapshotLogs(t)
	a, _ := androidSnapshotFixture(t)
	ctx := t.Context()
	checkAndroidPool(t, a)
	g := onlyAndroidGroup(t, a)
	d, err := a.Create(ctx, "first", Target{})
	if err != nil || d.ID != g {
		t.Fatalf("lease = %+v, %v", d, err)
	}
	spares, err := a.readSpareRecords()
	if err != nil {
		t.Fatal(err)
	}
	spares[a.groupPrefix+"0000000000000000000a"] = androidSpare{Model: a.cfg.PoolModel(), Runtime: a.runtime()} // booting
	if err := a.writeSpareRecords(spares); err != nil {
		t.Fatal(err)
	}
	if err := a.Release(WithLeaseSession(ctx, "first"), d); err != nil {
		t.Fatal(err)
	}
	if len(events("android.snapshot.park")) != 1 || len(events("android.snapshot.restore")) != 0 {
		t.Fatalf("park %v, restore %v", events("android.snapshot.park"), events("android.snapshot.restore"))
	}
}

// A ready spare beyond the pool's size that has a snapshot is parked, not removed with its snapshot.
func TestAndroidSnapshotParksASpareThePoolDoesNotNeed(t *testing.T) {
	events := androidSnapshotLogs(t)
	a, _ := androidSnapshotFixture(t)
	a.cfg.Pool.Size = 2
	checkAndroidPool(t, a)
	checkAndroidPool(t, a)
	if status := androidPoolStatus(t, a); status.Ready != 2 {
		t.Fatalf("two ready spares expected: %+v", status)
	}
	a.cfg.Pool.Size = 1
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, _ = a.poolTick(ctx)
	parked := events("android.snapshot.park")
	if len(parked) != 1 || parked[0]["from"] != "pool" || len(events("pool.retire")) != 0 {
		t.Fatalf("park %v, retire %v", parked, events("pool.retire"))
	}
	if status := androidPoolStatus(t, a); status.Ready != 1 {
		t.Fatalf("pool after parking: %+v", status)
	}
	if ids := androidFleetIDs(t, a); len(ids) != 2 {
		t.Fatalf("the parked group was removed: %v", ids)
	}
}

// adb unroot that fails once while adbd restarts is tried again instead of throwing the device away.
func TestAndroidSnapshotUnrootIsRetried(t *testing.T) {
	events := androidSnapshotLogs(t)
	a, root := androidSnapshotFixture(t)
	ctx := t.Context()
	checkAndroidPool(t, a)
	g := onlyAndroidGroup(t, a)
	d, err := a.Create(ctx, "first", Target{})
	if err != nil || d.ID != g {
		t.Fatalf("lease = %+v, %v", d, err)
	}
	writeAndroidFile(t, filepath.Join(root, "unroot-fail"), []byte("1\n"), 0o600)
	if err := a.Release(WithLeaseSession(ctx, "first"), d); err != nil {
		t.Fatal(err)
	}
	if len(events("android.snapshot.restore")) != 1 || len(events("android.snapshot.fallback")) != 0 {
		t.Fatalf("restore %v, fallback %v", events("android.snapshot.restore"), events("android.snapshot.fallback"))
	}
}

// A session that finds no ready spare gets a parked device back from its snapshot instead of a cold-booted one; the
// parked device used to be evicted to make room (two sessions in ten waited 43-45 s on the test PC).
func TestAndroidSnapshotSessionGetsAParkedDeviceBack(t *testing.T) {
	events := androidSnapshotLogs(t)
	a, root := androidSnapshotFixture(t)
	ctx := t.Context()
	checkAndroidPool(t, a)
	g := onlyAndroidGroup(t, a)
	d, err := a.Create(ctx, "first", Target{})
	if err != nil || d.ID != g {
		t.Fatalf("lease = %+v, %v", d, err)
	}
	// the pool is making its next device, so the released one is parked
	spares, err := a.readSpareRecords()
	if err != nil {
		t.Fatal(err)
	}
	booting := a.groupPrefix + "0000000000000000000b"
	spares[booting] = androidSpare{Model: a.cfg.PoolModel(), Runtime: a.runtime()}
	if err := a.writeSpareRecords(spares); err != nil {
		t.Fatal(err)
	}
	if err := a.Release(WithLeaseSession(ctx, "first"), d); err != nil {
		t.Fatal(err)
	}
	if len(events("android.snapshot.park")) != 1 {
		t.Fatalf("not parked: %v", events("android.snapshot.park"))
	}
	spares, _ = a.readSpareRecords()
	delete(spares, booting) // that device never came
	if err := a.writeSpareRecords(spares); err != nil {
		t.Fatal(err)
	}
	before := len(androidCallLines(t, root))
	next, err := a.Create(ctx, "second", Target{})
	if err != nil || next.ID != g || next.State != "running" {
		t.Fatalf("second session = %+v, %v", next, err)
	}
	calls := androidCallLines(t, root)[before:]
	androidNoCall(t, calls, " create ", " remove")
	restored := events("android.snapshot.restore")
	if len(restored) != 1 || restored[0]["from"] != "session" {
		t.Fatalf("restore log %v", restored)
	}
	if s, _ := androidSpareRecord(t, a, g); s.Session == "" || s.Parked || !s.Ready {
		t.Fatalf("record after the session's restore: %+v", s)
	}
}

// parkAndroidDevice leases the pool's device to the session "first" and releases it while the pool is making its next
// device, so it is parked; that next device then never comes. It returns the parked device's ID.
func parkAndroidDevice(t *testing.T, a *Android) string {
	t.Helper()
	ctx := t.Context()
	checkAndroidPool(t, a)
	g := onlyAndroidGroup(t, a)
	first := WithLeaseSession(ctx, "first")
	d, err := a.Create(first, "first", Target{})
	if err != nil || d.ID != g {
		t.Fatalf("lease = %+v, %v", d, err)
	}
	spares, err := a.readSpareRecords()
	if err != nil {
		t.Fatal(err)
	}
	booting := a.groupPrefix + "0000000000000000000b"
	spares[booting] = androidSpare{Model: a.cfg.PoolModel(), Runtime: a.runtime()}
	if err := a.writeSpareRecords(spares); err != nil {
		t.Fatal(err)
	}
	if err := a.Release(first, d); err != nil {
		t.Fatal(err)
	}
	spares, _ = a.readSpareRecords()
	delete(spares, booting)
	if err := a.writeSpareRecords(spares); err != nil {
		t.Fatal(err)
	}
	if s, _ := androidSpareRecord(t, a, g); !s.Parked {
		t.Fatalf("not parked: %+v", s)
	}
	return g
}

// With snapshot_reset a released device goes back to the pool, and on to the next session, under the same ID. A call
// made for the session that released it (one that waited for the device lock while the release ran) reaches neither
// the pool's device nor the next session's, and makes no live link for it; a link made before links named their
// session no longer reaches a pool device either. The session that leases the device now is not affected.
func TestAndroidSnapshotEndedLeaseReachesNoDevice(t *testing.T) {
	a, root := androidSnapshotFixture(t)
	ctx := t.Context()
	checkAndroidPool(t, a)
	g := onlyAndroidGroup(t, a)
	first := WithLeaseSession(ctx, "first")
	d, err := a.Create(first, "first", Target{})
	if err != nil || d.ID != g {
		t.Fatalf("lease = %+v, %v", d, err)
	}
	var shot bytes.Buffer
	if err := a.Screenshot(first, d, &shot); err != nil {
		t.Fatalf("the session's own screenshot: %v", err)
	}
	if err := a.Release(first, d); err != nil {
		t.Fatal(err)
	}
	refused := func(when string) {
		t.Helper()
		before := len(androidCallLines(t, root))
		if _, err := a.LiveLink(first, d, "late-link", time.Hour, true); !errors.Is(err, errAndroidLeaseEnded) {
			t.Fatalf("%s: live link for the ended session: %v", when, err)
		}
		if err := a.Screenshot(first, d, &shot); !errors.Is(err, errAndroidLeaseEnded) {
			t.Fatalf("%s: screenshot for the ended session: %v", when, err)
		}
		if _, err := a.CallDeviceTool(first, d, "tap", map[string]any{"x": 1, "y": 1}); !errors.Is(err, errAndroidLeaseEnded) {
			t.Fatalf("%s: tap for the ended session: %v", when, err)
		}
		androidNoCall(t, androidCallLines(t, root)[before:], "screencap", "input")
		entries, _ := os.ReadDir(a.linksDir(g))
		for _, e := range entries {
			if g, err := readAndroidGrant(filepath.Join(a.linksDir(d.ID), e.Name())); err == nil && g.Label == "late-link" {
				t.Fatalf("%s: a grant was written for the ended session", when)
			}
		}
	}
	refused("back in the pool")
	second := WithLeaseSession(ctx, "second")
	next, err := a.Create(second, "second", Target{})
	if err != nil || next.ID != g {
		t.Fatalf("second lease = %+v, %v", next, err)
	}
	refused("leased to the next session")

	link, err := a.LiveLink(second, next, "second-share", time.Hour, true)
	if err != nil {
		t.Fatalf("the leasing session's link: %v", err)
	}
	u, err := url.Parse(link.Path)
	if err != nil {
		t.Fatal(err)
	}
	if grant, err := readAndroidGrant(filepath.Join(a.linksDir(g), u.Query().Get("t"))); err != nil || grant.Session != "second" {
		t.Fatalf("grant %+v, %v: want the session it was made for", grant, err)
	}
	relay := a.LiveRelay(nil)
	screen := func(token string) int {
		t.Helper()
		q := url.Values{"d": {g}, "t": {token}}
		w := httptest.NewRecorder()
		relay.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, androidRelayPath+"screen?"+q.Encode(), nil))
		return w.Code
	}
	if code := screen(u.Query().Get("t")); code != http.StatusOK {
		t.Fatalf("the leasing session's live screen: %d", code)
	}
	old, err := json.Marshal(androidLiveGrant{Label: "older-link", Expires: time.Now().Add(time.Hour), Control: true})
	if err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("A", 26)
	writeAndroidFile(t, filepath.Join(a.linksDir(g), token), old, 0o600)
	before := len(androidCallLines(t, root))
	if code := screen(token); code == http.StatusOK {
		t.Fatal("a link without its session reached a pool device")
	}
	androidNoCall(t, androidCallLines(t, root)[before:], "screencap")
}

// While a session gets a parked device back, the device is reserved as the pool reserves one it restores (no lease, not
// ready), so the record file stays one readSpareRecords accepts (a lease not marked ready made the whole file
// unreadable, for every session and for the pool, while it ran) and a crash leaves no lease no session knows of; the
// lease is written once the device is ready.
func TestAndroidSnapshotSessionRestoreKeepsRecordsReadable(t *testing.T) {
	a, root := androidSnapshotFixture(t)
	g := parkAndroidDevice(t, a)
	writeAndroidFile(t, filepath.Join(root, "spares-at-restore-from"), []byte(a.spareRecordsPath()), 0o600)
	next, err := a.Create(WithLeaseSession(t.Context(), "second"), "second", Target{})
	if err != nil || next.ID != g {
		t.Fatalf("second session = %+v, %v", next, err)
	}
	during, err := os.ReadFile(filepath.Join(root, "spares-at-restore"))
	if err != nil {
		t.Fatalf("the restore did not run: %v", err)
	}
	now, err := os.ReadFile(a.spareRecordsPath())
	if err != nil {
		t.Fatal(err)
	}
	writeAndroidFile(t, a.spareRecordsPath(), during, 0o600)
	spares, readErr := a.readSpareRecords()
	writeAndroidFile(t, a.spareRecordsPath(), now, 0o600)
	if s := spares[g]; readErr != nil || s.Session != "" || s.Ready || s.Parked || s.Slot != 1 {
		t.Fatalf("records while the restore ran: %+v, %v\n%s", s, readErr, during)
	}
	if s, _ := androidSpareRecord(t, a, g); s.Session != a.group("second") || !s.Ready {
		t.Fatalf("record after the restore: %+v", s)
	}
}

// A restore for a session that fails, or runs past the session's deadline, removes the parked device with a deadline
// of its own and leaves records every later session and the pool can read; a failed restore then boots a new device.
func TestAndroidSnapshotFailedSessionRestoreLeavesReadableRecords(t *testing.T) {
	t.Run("restore fails", func(t *testing.T) {
		a, root := androidSnapshotFixture(t)
		g := parkAndroidDevice(t, a)
		writeAndroidFile(t, filepath.Join(root, "fail-restore"), nil, 0o600)
		next, err := a.Create(WithLeaseSession(t.Context(), "second"), "second", Target{})
		if err != nil || next.ID == g || next.ID == "" {
			t.Fatalf("second session = %+v, %v: want a new device", next, err)
		}
		if spares, err := a.readSpareRecords(); err != nil || spares[g] != (androidSpare{}) {
			t.Fatalf("records after the failed restore: %v, %v", spares, err)
		}
		if slices.Contains(androidFleetIDs(t, a), g) {
			t.Fatal("the device whose restore failed was kept")
		}
	})
	t.Run("restore fails with every slot taken", func(t *testing.T) {
		// the removed device's slot is free for the new one: the fleet read before the removal still counted it
		a, root := androidSnapshotFixture(t)
		a.cfg.MaxInstances = 1
		g := parkAndroidDevice(t, a)
		writeAndroidFile(t, filepath.Join(root, "fail-restore"), nil, 0o600)
		next, err := a.Create(WithLeaseSession(t.Context(), "second"), "second", Target{})
		if err != nil || next.ID == g || next.ID == "" {
			t.Fatalf("second session = %+v, %v: want a new device in the freed slot", next, err)
		}
	})
	t.Run("deadline passes", func(t *testing.T) {
		a, root := androidSnapshotFixture(t)
		g := parkAndroidDevice(t, a)
		writeAndroidFile(t, filepath.Join(root, "slow-restore"), []byte("3"), 0o600)
		ctx, cancel := context.WithTimeout(WithLeaseSession(t.Context(), "second"), time.Second)
		defer cancel()
		if _, err := a.Create(ctx, "second", Target{}); err == nil {
			t.Fatal("a session past its deadline got a device")
		}
		if spares, err := a.readSpareRecords(); err != nil || spares[g] != (androidSpare{}) {
			t.Fatalf("records after the restore ran past the deadline: %v, %v", spares, err)
		}
		if slices.Contains(androidFleetIDs(t, a), g) {
			t.Fatal("the device whose restore ran past the deadline was kept")
		}
	})
}

// Release cannot tell whose device it holds when the spare records cannot be read: it fails and keeps the device,
// where it used to remove it (and the device could be another session's by then).
func TestAndroidSnapshotReleaseWithUnreadableRecordsKeepsTheDevice(t *testing.T) {
	a, root := androidSnapshotFixture(t)
	ctx := t.Context()
	checkAndroidPool(t, a)
	g := onlyAndroidGroup(t, a)
	first := WithLeaseSession(ctx, "first")
	d, err := a.Create(first, "first", Target{})
	if err != nil || d.ID != g {
		t.Fatalf("lease = %+v, %v", d, err)
	}
	good, err := os.ReadFile(a.spareRecordsPath())
	if err != nil {
		t.Fatal(err)
	}
	writeAndroidFile(t, a.spareRecordsPath(), []byte(`{"`+g+`":{"model":"Phone"}}`), 0o600)
	before := len(androidCallLines(t, root))
	if err := a.Release(first, d); err == nil {
		t.Fatal("release with unreadable records succeeded")
	}
	androidNoCall(t, androidCallLines(t, root)[before:], "cvd --group_name="+g)
	writeAndroidFile(t, a.spareRecordsPath(), good, 0o600)
	if !slices.Contains(androidFleetIDs(t, a), g) {
		t.Fatal("the device was removed")
	}
}

// A running spare that was not ready when Graftdeck stopped may have stopped inside a snapshot restore (adbd still
// root, the clock at the snapshot's time): the pool does not adopt it but removes it and makes a new one.
func TestAndroidSnapshotInterruptedRestoreIsNotAdopted(t *testing.T) {
	events := androidSnapshotLogs(t)
	a, root := androidSnapshotFixture(t)
	checkAndroidPool(t, a)
	g := onlyAndroidGroup(t, a)
	spares, err := a.readSpareRecords()
	if err != nil {
		t.Fatal(err)
	}
	s := spares[g]
	s.Ready = false
	spares[g] = s
	if err := a.writeSpareRecords(spares); err != nil {
		t.Fatal(err)
	}
	writeAndroidFile(t, filepath.Join(root, fmt.Sprintf("rooted-%d", s.Slot)), nil, 0o600)
	a.addresses.Delete(g) // a new process
	checkAndroidPool(t, a)
	adopt := events("pool.adopt")
	if len(adopt) != 1 || adopt[0]["device"] != g || !strings.Contains(fmt.Sprint(adopt[0]["err"]), "interrupted") {
		t.Fatalf("adopt log %v", adopt)
	}
	ids := androidFleetIDs(t, a)
	if slices.Contains(ids, g) || len(ids) != 1 {
		t.Fatalf("fleet %v: want the interrupted device replaced", ids)
	}
	if status := androidPoolStatus(t, a); status.Ready != 1 {
		t.Fatalf("pool status %+v", status)
	}
}

// A release ends the lease before it stops the device: from then on a call for the releasing session finds no lease
// (the ADB transport it would pick could already be the restored device's), and a copy into the session's workspace,
// which is the next session's once the device is back in the pool, is refused too.
func TestAndroidSnapshotEndingLeaseRefusesCalls(t *testing.T) {
	a, root := androidSnapshotFixture(t)
	ctx := t.Context()
	checkAndroidPool(t, a)
	g := onlyAndroidGroup(t, a)
	first := WithLeaseSession(ctx, "first")
	d, err := a.Create(first, "first", Target{})
	if err != nil || d.ID != g {
		t.Fatalf("lease = %+v, %v", d, err)
	}
	src := filepath.Join(root, "a project")
	writeAndroidFile(t, filepath.Join(src, "app.txt"), []byte("first's code"), 0o600)
	if _, _, err := a.SyncProject(first, "first", "", src); err != nil {
		t.Fatalf("the leasing session's copy: %v", err)
	}
	if err := a.updateSpare(ctx, g, func(s *androidSpare) { s.Ending = true }); err != nil {
		t.Fatal(err)
	}
	var shot bytes.Buffer
	if err := a.Screenshot(first, d, &shot); !errors.Is(err, errAndroidLeaseEnded) {
		t.Fatalf("screenshot while the lease ends: %v", err)
	}
	if _, _, err := a.SyncProject(first, "first", "", src); !errors.Is(err, errAndroidLeaseEnded) {
		t.Fatalf("copy while the lease ends: %v", err)
	}
	if err := a.Boot(first, d); !errors.Is(err, errAndroidLeaseEnded) {
		t.Fatalf("boot while the lease ends: %v", err)
	}
}

// A live screen started for one session is not shared with a viewer of another (or with a link that names no session):
// the device's lease decides who sees it.
func TestAndroidScrcpyScreenIsNotSharedAcrossSessions(t *testing.T) {
	a, _ := androidFixture(t)
	a.cfg.Scrcpy.Enabled = "on"
	d := Device{ID: a.group("first")}
	key := scrcpyDeviceKey{a.state, d.ID}
	life, cancel := context.WithCancel(t.Context())
	defer cancel()
	m := &androidScrcpySessions
	m.Lock()
	m.devices[key] = &androidScrcpySession{ctx: life, cancel: cancel, lease: "first", ready: make(chan struct{}), done: make(chan struct{})}
	m.Unlock()
	t.Cleanup(func() { m.Lock(); delete(m.devices, key); m.Unlock() })
	for _, lease := range []string{"second", androidGrantWithoutSession} {
		// a viewer that joined would wait for the screen: the deadline ends that wait
		ctx, stop := context.WithTimeout(WithLeaseSession(t.Context(), lease), 2*time.Second)
		_, _, err := a.acquireScrcpy(ctx, d, nil)
		stop()
		if !errors.Is(err, errAndroidLeaseEnded) {
			t.Fatalf("a viewer for %q joined another session's screen: %v", lease, err)
		}
	}
}

// With snapshot_reset, a spare that was not ready when Graftdeck stopped is adopted only with its clock set: a first
// snapshot take that stopped before the clock was set back left it at the take's time.
func TestAndroidSnapshotUnreadySpareWithAWrongClockIsNotAdopted(t *testing.T) {
	for _, skewed := range []bool{false, true} {
		t.Run(fmt.Sprintf("clock off %v", skewed), func(t *testing.T) {
			a, root := androidSnapshotFixture(t)
			checkAndroidPool(t, a)
			g := onlyAndroidGroup(t, a)
			spares, err := a.readSpareRecords()
			if err != nil {
				t.Fatal(err)
			}
			s := spares[g]
			num := s.Slot
			s.Ready, s.Slot = false, 0 // the take had not recorded its slot yet
			spares[g] = s
			if err := a.writeSpareRecords(spares); err != nil {
				t.Fatal(err)
			}
			if skewed {
				writeAndroidFile(t, filepath.Join(root, fmt.Sprintf("clock-%d", num)), []byte("8\n"), 0o600)
			}
			a.addresses.Delete(g) // a new process
			checkAndroidPool(t, a)
			if adopted := slices.Contains(androidFleetIDs(t, a), g); adopted == skewed {
				t.Fatalf("clock off %v: adopted %v", skewed, adopted)
			}
		})
	}
}

// A reset drops the device's ADB transport before it stops the device (ADB can keep a TCP endpoint's transport ID
// across a reconnect); a transport ADB still lists afterwards fails the reset, and the device is removed instead.
func TestAndroidSnapshotResetDropsTheADBTransportFirst(t *testing.T) {
	a, root := androidSnapshotFixture(t)
	ctx := t.Context()
	checkAndroidPool(t, a)
	g := onlyAndroidGroup(t, a)
	first := WithLeaseSession(ctx, "first")
	d, err := a.Create(first, "first", Target{})
	if err != nil || d.ID != g {
		t.Fatalf("lease = %+v, %v", d, err)
	}
	before := len(androidCallLines(t, root))
	if err := a.Release(first, d); err != nil {
		t.Fatal(err)
	}
	androidCallsInOrder(t, androidCallLines(t, root)[before:], "adb disconnect localhost:6520", "adb devices -l",
		"cvd --group_name="+g+" stop", "adb connect localhost:6520")

	// an adb that keeps listing the endpoint fails the reset: the device is removed rather than put back
	events := androidSnapshotLogs(t)
	second := WithLeaseSession(ctx, "second")
	if d, err = a.Create(second, "second", Target{}); err != nil || d.ID != g {
		t.Fatalf("second lease = %+v, %v", d, err)
	}
	writeAndroidFile(t, filepath.Join(root, "disconnect-ignored"), nil, 0o600)
	if err := a.Release(second, d); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(androidFleetIDs(t, a), g) {
		t.Fatal("a device whose ADB transport stayed was put back")
	}
	if fb := events("android.snapshot.fallback"); len(fb) != 1 || !strings.Contains(fmt.Sprint(fb[0]["err"]), "still lists") {
		t.Fatalf("fallback log %v", fb)
	}
}

// The session's own group (made when no pool device was free) is removed on release also while the pool's records
// cannot be read: it never came from the pool.
func TestAndroidOnDemandDeviceIsReleasedWithUnreadableRecords(t *testing.T) {
	a, _ := androidSnapshotFixture(t)
	a.cfg.Pool.Size = 0
	ctx := WithLeaseSession(t.Context(), "solo")
	d, err := a.Create(ctx, "solo", Target{})
	if err != nil || d.ID != a.group("solo") {
		t.Fatalf("on-demand device = %+v, %v", d, err)
	}
	writeAndroidFile(t, a.spareRecordsPath(), []byte("not json"), 0o600)
	_ = a.Release(ctx, d) // the records' error may be reported; the device must go
	if slices.Contains(androidFleetIDs(t, a), d.ID) {
		t.Fatal("the session's own device was kept")
	}
}

// A screen left over from a session whose lease has ended is ended when the device's current session asks for one,
// and a viewer whose own lease has ended starts nothing.
func TestAndroidScrcpyEndsTheScreenOfAnEndedLease(t *testing.T) {
	a, _ := androidSnapshotFixture(t)
	a.cfg.Scrcpy.Enabled = "on"
	checkAndroidPool(t, a)
	g := onlyAndroidGroup(t, a)
	d, err := a.Create(WithLeaseSession(t.Context(), "second"), "second", Target{})
	if err != nil || d.ID != g {
		t.Fatalf("lease = %+v, %v", d, err)
	}
	key := scrcpyDeviceKey{a.state, g}
	life, cancel := context.WithCancel(t.Context())
	defer cancel()
	m := &androidScrcpySessions
	m.Lock()
	m.devices[key] = &androidScrcpySession{ctx: life, cancel: cancel, lease: "first", ready: make(chan struct{}), done: make(chan struct{})}
	m.Unlock()
	t.Cleanup(func() { m.Lock(); delete(m.devices, key); m.Unlock() })
	ask := func(lease string) error {
		ctx, stop := context.WithTimeout(WithLeaseSession(t.Context(), lease), 2*time.Second)
		defer stop()
		_, _, err := a.acquireScrcpy(ctx, d, nil)
		return err
	}
	if err := ask("first"); !errors.Is(err, errAndroidLeaseEnded) || life.Err() != nil {
		t.Fatalf("a viewer of the ended lease: %v (screen ended %v)", err, life.Err())
	}
	if err := ask("second"); !errors.Is(err, errAndroidLeaseEnded) || life.Err() == nil {
		t.Fatalf("the current session's viewer: %v; the ended lease's screen was not ended", err)
	}
}

// A launch under way when its session closes ends with "Starting: Intent ..." and no status, because the release drops
// the device's ADB connection: the error says the session's device was released, not that the launch failed. A launch
// cut short while the lease holds still fails as before.
func TestAndroidLaunchCutByTheReleaseSaysSo(t *testing.T) {
	a, root := androidSnapshotFixture(t)
	ctx := t.Context()
	checkAndroidPool(t, a)
	first := WithLeaseSession(ctx, "first")
	d, err := a.Create(first, "first", Target{})
	if err != nil {
		t.Fatal(err)
	}
	writeAndroidFile(t, filepath.Join(root, "launch-cut"), nil, 0o600)
	if err := a.Launch(first, d, testPackage); err == nil || !strings.Contains(err.Error(), "failed: Starting: Intent") {
		t.Fatalf("a launch cut short while leased: %v", err)
	}
	// the release marks the lease ending while am waits
	hook := "sed -i.bak 's/\"ready\":true/\"ready\":true,\"ending\":true/' " + shellQuote(a.spareRecordsPath()) + "\n"
	writeAndroidFile(t, filepath.Join(root, "on-launch-cut"), []byte(hook), 0o600)
	if err := a.Launch(first, d, testPackage); !errors.Is(err, errAndroidLeaseEnded) || !strings.Contains(err.Error(), "launch of "+testPackage+" stopped") {
		t.Fatalf("a launch cut by the release: %v", err)
	}
}

func TestADBTCPAddress(t *testing.T) {
	for serial, want := range map[string]string{
		"0.0.0.0:6520": "127.0.0.1:6520", "localhost:6521": "127.0.0.1:6521", "10.0.0.5:6520": "10.0.0.5:6520",
		"emulator-5554": "127.0.0.1:5555", "emulator-x": "", "nonsense": "", "host:0": "",
	} {
		got, err := adbTCPAddress(serial)
		if got != want || (want == "") != (err != nil) {
			t.Errorf("%q: %q, %v", serial, got, err)
		}
	}
}

// The adb endpoint goes through the session's lease: once the device went back to the pool, the closed session gets
// no tunnel to it.
func TestAndroidADBEndpointFollowsTheLease(t *testing.T) {
	a, _ := androidSnapshotFixture(t)
	ctx := t.Context()
	checkAndroidPool(t, a)
	first := WithLeaseSession(ctx, "first")
	d, err := a.Create(first, "first", Target{})
	if err != nil {
		t.Fatal(err)
	}
	if addr, err := a.ADBEndpoint(first, d); err != nil || addr != "127.0.0.1:6520" {
		t.Fatalf("leased: %q, %v", addr, err)
	}
	if err := a.Release(first, d); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ADBEndpoint(first, d); !errors.Is(err, errAndroidLeaseEnded) {
		t.Fatalf("after release: %v", err)
	}
}

// With an engine reached over ssh the adb address is that machine's loopback, not the panel's: no tunnel.
func TestAndroidADBEndpointRefusesARemoteEngine(t *testing.T) {
	a, _ := androidSnapshotFixture(t)
	a.cfg.Shell = []string{"/usr/bin/ssh", "engine-host", "sh", "-c"}
	if _, err := a.ADBEndpoint(t.Context(), Device{ID: "any"}); err == nil || !strings.Contains(err.Error(), "another machine") {
		t.Fatalf("remote engine: %v", err)
	}
}
