package session

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/store"
)

// stateBackend can tell whether a launched app still runs.
type stateBackend struct {
	*fakeBackend
	state backend.AppState
	err   error
	asked int
}

func (b *stateBackend) AppState(context.Context, backend.Device, string) (backend.AppState, error) {
	b.asked++
	return b.state, b.err
}

func launchEvent(t *testing.T, m *Manager, id string) Entry {
	t.Helper()
	var last Entry
	for _, e := range events(t, m, id) {
		if e.Event == "app.launch" {
			last = e
		}
	}
	return last
}

// WUW TV's device build on 11 Dec 2026: the launch worked, the app aborted while loading a framework no simulator
// has, and the timeline said "app running".
func TestAnAppThatClosesRightAfterLaunchIsACrash(t *testing.T) {
	b := &stateBackend{fakeBackend: &fakeBackend{}, state: backend.AppState{Installed: true, LastExit: &backend.AppExit{How: "SIGABRT",
		Reason: "dyld: Library not loaded: /System/Library/Frameworks/MetalFX.framework/MetalFX\n  Referenced from: WUWPlaybackKit"}}}
	m := newTestManager(t, b)
	m.LaunchCheck = 10 * time.Millisecond
	s := up(t, m)
	_, err := m.Run(context.Background(), agent, s.ID, "", io.Discard)
	const want = "The app closed right after it opened: dyld: Library not loaded: /System/Library/Frameworks/MetalFX.framework/MetalFX"
	if err == nil || err.Error() != want { // a built project: no word about device builds
		t.Fatalf("run: %v", err)
	}
	e := launchEvent(t, m, s.ID)
	if e.OK == nil || *e.OK || e.Fields["crashed"] != true || !strings.HasPrefix(e.Fields["reason"].(string), "dyld: Library not loaded") || strings.Contains(e.Fields["reason"].(string), "Referenced") {
		t.Fatalf("timeline: %+v", e)
	}
	got, _ := m.Store.Get(s.ID)
	if got.Stats[StatCrash] != "dyld: Library not loaded: /System/Library/Frameworks/MetalFX.framework/MetalFX" || got.Stats["app"] != "lab.x" || got.Stats["app_launched"] == true {
		t.Fatalf("stats: %v", got.Stats)
	}
	// the next run stays up: it is running, and the crash is forgotten
	b.state = backend.AppState{Installed: true, Running: true}
	if _, err := m.Run(context.Background(), agent, s.ID, "", io.Discard); err != nil {
		t.Fatal(err)
	}
	if e := launchEvent(t, m, s.ID); e.OK == nil || !*e.OK || e.Msg != "app running" {
		t.Fatalf("second launch: %+v", e)
	}
	if got, _ := m.Store.Get(s.ID); got.Stats[StatCrash] != nil || got.Stats["app_launched"] != true {
		t.Fatalf("successful launch was not recorded: %v", got.Stats)
	}
	// an app that is gone without a crash report still did not stay
	b.state = backend.AppState{Installed: true}
	if _, err := m.Run(context.Background(), agent, s.ID, "", io.Discard); err == nil || !strings.HasPrefix(err.Error(), "The app closed right after it opened: it is not running any more") {
		t.Fatalf("no reason: %v", err)
	}
	b.state = backend.AppState{Installed: true, LastExit: &backend.AppExit{How: "SIGKILL"}}
	if _, err := m.Run(context.Background(), agent, s.ID, "", io.Discard); err == nil || !strings.HasSuffix(err.Error(), "it ended with SIGKILL") {
		t.Fatalf("signal only: %v", err)
	}
	if got, _ := m.Store.Get(s.ID); got.Stats["app_launched"] != true {
		t.Fatalf("a later crash erased the first launch: %v", got.Stats)
	}
}

func TestLaunchCheckOffOrUnableLeavesTheLaunchAsReported(t *testing.T) {
	// off: the backend is not asked
	b := &stateBackend{fakeBackend: &fakeBackend{}}
	m := newTestManager(t, b)
	s := up(t, m)
	if _, err := m.Run(context.Background(), agent, s.ID, "", io.Discard); err != nil || b.asked != 0 {
		t.Fatalf("check off: %v asked %d", err, b.asked)
	}
	// the check itself fails: the launch stands, and the timeline says the check failed
	b.err = errors.New("x86sim app-state: the phone does not answer")
	m.LaunchCheck = time.Millisecond
	if _, err := m.Run(context.Background(), agent, s.ID, "", io.Discard); err != nil || b.asked != 1 {
		t.Fatalf("failing check: %v asked %d", err, b.asked)
	}
	var warned bool
	for _, e := range events(t, m, s.ID) {
		warned = warned || e.Event == "app.launch_check"
	}
	if e := launchEvent(t, m, s.ID); !warned || e.OK == nil || !*e.OK {
		t.Fatalf("warned %v, launch %+v", warned, e)
	}
	// a backend that cannot tell: nothing changes
	m2 := newTestManager(t, &fakeBackend{})
	m2.LaunchCheck = time.Millisecond
	if _, err := m2.Run(context.Background(), agent, up(t, m2).ID, "", io.Discard); err != nil {
		t.Fatal(err)
	}
}

// deviceBuilds is an engine that converts builds for a real iPhone at install, as x86sim does.
type deviceBuilds struct{ *stateBackend }

func (deviceBuilds) RunsDeviceBuilds() bool { return true }

// An uploaded build for a real iPhone that cannot load a framework: the error says what to do about it.
func TestCrashOfADeviceBuildSaysWhatToUpload(t *testing.T) {
	sb := &stateBackend{fakeBackend: &fakeBackend{}, state: backend.AppState{Installed: true,
		LastExit: &backend.AppExit{How: "SIGABRT", Reason: "dyld: Library not loaded: /System/Library/Frameworks/MetalFX.framework/MetalFX"}}}
	m := newTestManager(t, deviceBuilds{sb})
	m.LaunchCheck = time.Millisecond
	proj := t.TempDir()
	app := filepath.Join(proj, "Payload", "Hello.app")
	os.MkdirAll(app, 0o755)
	plist, err := os.ReadFile(filepath.Join("..", "projects", "testdata", "Info.device.bin.plist"))
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(app, "Info.plist"), plist, 0o644)
	s, err := m.Up(context.Background(), agent, "", backend.Target{}, proj)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetPrebuilt(s.ID, "Payload/Hello.app", "dev.graftdeck.hello"); err != nil {
		t.Fatal(err)
	}
	_, err = m.Run(context.Background(), agent, s.ID, "", io.Discard)
	if err == nil || !strings.HasPrefix(err.Error(), "The app closed right after it opened: dyld: Library not loaded") ||
		!strings.Contains(err.Error(), "build for a real iPhone") || !strings.Contains(err.Error(), "upload the project") {
		t.Fatalf("run: %v", err)
	}
	if got, _ := m.Store.Get(s.ID); got.Stats[StatAppPlatform] != "device" {
		t.Fatalf("platform not recorded: %v", got.Stats)
	}
	// a crash that is not about a missing library gets no such advice
	sb.state.LastExit.Reason = "Fatal error: unexpectedly found nil"
	if _, err := m.Run(context.Background(), agent, s.ID, "", io.Discard); err == nil || strings.Contains(err.Error(), "real iPhone") {
		t.Fatalf("other crash: %v", err)
	}
}

func states(steps []Step) string {
	var out []string
	for _, s := range steps {
		out = append(out, s.ID+"="+s.State)
	}
	return strings.Join(out, " ")
}

func yes() *bool { b := true; return &b }
func no() *bool  { b := false; return &b }

func TestProgressFollowsTheEvents(t *testing.T) {
	t0 := time.Date(2026, 12, 11, 17, 0, 0, 0, time.UTC)
	at := func(sec int) time.Time { return t0.Add(time.Duration(sec) * time.Second) }
	empty := &store.Session{State: store.Preparing, Created: t0, Stats: map[string]any{}}
	app := &store.Session{State: store.Preparing, Created: t0, Project: "/p", Stats: map[string]any{StatAutoRun: true}}
	ev := []Entry{}
	check := func(name string, s *store.Session, busy bool, since time.Time, now time.Time, want string) []Step {
		t.Helper()
		got := progress(s, ev, busy, since, now)
		if states(got) != want {
			t.Fatalf("%s: %s, want %s", name, states(got), want)
		}
		return got
	}
	// an empty simulator has one step; opening it, the device is what goes on, and for how long
	if got := check("just created", empty, true, time.Time{}, at(40), "device=now"); got[0].MS != 40000 {
		t.Fatalf("elapsed: %+v", got)
	}
	check("nobody working on it", empty, false, time.Time{}, at(40), "device=todo")
	// an app opened with "run": every step is listed from the start
	check("app, just created", app, true, time.Time{}, at(1), "device=now copy=todo build=todo install=todo launch=todo")
	ev = append(ev, Entry{Event: "device.created", Time: at(2)})
	if got := check("booting", app, true, time.Time{}, at(62), "device=now copy=todo build=todo install=todo launch=todo"); got[0].MS != 60000 {
		t.Fatalf("booting for: %+v", got[0])
	}
	ev = append(ev, Entry{Event: "device.booted", Time: at(360), MS: 358000})
	if got := check("booted", app, true, time.Time{}, at(361), "device=done copy=now build=todo install=todo launch=todo"); got[0].MS != 358000 {
		t.Fatalf("boot took: %+v", got[0])
	}
	app.State = store.Ready
	ev = append(ev, Entry{Event: "project.synced", Time: at(362), MS: 2000}, Entry{Event: "session.ready", Time: at(362)},
		Entry{Event: "project.synced", Time: at(364), MS: 1500})
	check("copied", app, true, time.Time{}, at(365), "device=done copy=done build=now install=todo launch=todo")
	ev = append(ev, Entry{Event: "build.end", Time: at(365), OK: yes(), Fields: map[string]any{"prebuilt": true}})
	if got := check("a built app: no build, installing", app, true, time.Time{}, at(465), "device=done copy=done build=skipped install=now launch=todo"); got[3].MS != 100000 {
		t.Fatalf("installing for: %+v", got[3])
	}
	ev = append(ev, Entry{Event: "app.install", Time: at(515), OK: yes(), MS: 150000})
	check("installed", app, true, time.Time{}, at(516), "device=done copy=done build=skipped install=done launch=now")
	crash := Entry{Event: "app.launch", Time: at(535), OK: no(), MS: 15000, Fields: map[string]any{"crashed": true, "reason": "dyld: Library not loaded: MetalFX"}}
	ev = append(ev, crash)
	got := check("crashed at launch", app, false, time.Time{}, at(536), "device=done copy=done build=skipped install=done launch=failed")
	if got[4].Note != "The app closed right after it opened: dyld: Library not loaded: MetalFX" {
		t.Fatalf("note: %q", got[4].Note)
	}
	// run again: until the new run writes its first event, the old run's steps are not its progress
	check("a new run began", app, true, at(600), at(601), "device=done copy=now build=todo install=todo launch=todo")
	ev = append(ev, Entry{Event: "project.synced", Time: at(602), MS: 1000}, Entry{Event: "build.start", Time: at(602)})
	check("the new run builds", app, true, at(600), at(650), "device=done copy=done build=now install=todo launch=todo")
	ev = append(ev, Entry{Event: "build.end", Time: at(660), OK: no(), MS: 58000, Fields: map[string]any{"err": "build: exit 65\nsee the log"}})
	got = check("the build failed", app, true, at(600), at(661), "device=done copy=done build=failed install=todo launch=todo")
	if got[2].Note != "build: exit 65" || got[2].MS != 58000 {
		t.Fatalf("failed build: %+v", got[2])
	}
	// the device stopped under a session that was ready
	app.State = store.Lost
	check("device lost", app, false, time.Time{}, at(700), "device=failed copy=done build=failed install=todo launch=todo")

	// a project opened without "run" lists build, install and launch only once a run begins
	later := &store.Session{State: store.Ready, Created: t0, Project: "/p", Stats: map[string]any{}}
	ev = []Entry{{Event: "device.created", Time: at(1)}, {Event: "device.booted", Time: at(300), MS: 299000}, {Event: "project.synced", Time: at(302), MS: 2000}}
	check("opened, not run", later, false, time.Time{}, at(400), "device=done copy=done")
	check("a first run began", later, true, at(500), at(501), "device=done copy=now build=todo install=todo launch=todo")

	// opening failed at boot: the device step says why, and nothing else is in progress
	failed := &store.Session{State: store.Failed, Created: t0, Project: "/p", Stats: map[string]any{StatAutoRun: true}}
	ev = []Entry{{Event: "device.created", Time: at(1)}, {Event: "session.failed", Time: at(900), Fields: map[string]any{"step": "boot", "err": "x86sim start exited 1: no room"}}}
	got = check("boot failed", failed, false, time.Time{}, at(901), "device=failed copy=todo build=todo install=todo launch=todo")
	if got[0].Note != "x86sim start exited 1: no room" {
		t.Fatalf("boot note: %q", got[0].Note)
	}
}

// Through the manager: a real open and run leaves steps that read as done, and a run in progress shows where it is.
func TestProgressOfARealRun(t *testing.T) {
	hold := make(chan struct{})
	b := &stateBackend{fakeBackend: &fakeBackend{buildHold: hold}, state: backend.AppState{Running: true}}
	m := newTestManager(t, b)
	m.LaunchCheck = time.Millisecond
	s := up(t, m)
	steps, err := m.Progress(s.ID)
	if err != nil || states(steps) != "device=done copy=done" {
		t.Fatalf("opened: %s %v", states(steps), err)
	}
	done := make(chan error, 1)
	go func() { _, err := m.Run(context.Background(), agent, s.ID, "", io.Discard); done <- err }()
	// the run holds the session's lock and waits in its build: that is the step in progress
	deadline := time.Now().Add(5 * time.Second)
	for {
		steps, _ = m.Progress(s.ID)
		if states(steps) == "device=done copy=done build=now install=todo launch=todo" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("while building: %s", states(steps))
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(hold)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	steps, _ = m.Progress(s.ID)
	if states(steps) != "device=done copy=done build=done install=done launch=done" {
		t.Fatalf("ran: %s", states(steps))
	}
	// a note left by a process that died is not a run in progress
	os.WriteFile(filepath.Join(m.Store.Dir(s.ID), ".op.lock.info"), []byte("run (pid 999999999) since 2026-12-11T17:00:00Z"), 0o644)
	if op, _ := m.runningOp(s.ID); op != "" {
		t.Fatalf("a dead process counts as running %q", op)
	}
	if _, err := m.Progress("nope"); err == nil {
		t.Fatal("a session that does not exist has progress")
	}
}

// An engine that installs simulator builds only refuses an app built for a real iPhone before installing it (an agent
// reaches Run without the panel's check), and says what to do instead.
func TestRunRefusesADeviceBuildWhereTheEngineCannotInstallIt(t *testing.T) {
	fb := &fakeBackend{}
	m := newTestManager(t, fb)
	proj := t.TempDir()
	app := filepath.Join(proj, "Payload", "Hello.app")
	os.MkdirAll(app, 0o755)
	plist, err := os.ReadFile(filepath.Join("..", "projects", "testdata", "Info.device.bin.plist"))
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(app, "Info.plist"), plist, 0o644)
	s, err := m.Up(context.Background(), agent, "", backend.Target{}, proj)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetPrebuilt(s.ID, "Payload/Hello.app", "dev.graftdeck.hello"); err != nil {
		t.Fatal(err)
	}
	_, err = m.Run(context.Background(), agent, s.ID, "", io.Discard)
	if err == nil || !strings.Contains(err.Error(), "Hello.app is built for a real iPhone") || !strings.Contains(err.Error(), "installs only apps built for the simulator") {
		t.Fatalf("run: %v", err)
	}
	for _, c := range fb.got() {
		if c == "install" || c == "launch" {
			t.Fatalf("the engine was asked to %s an app it cannot run", c)
		}
	}
}
