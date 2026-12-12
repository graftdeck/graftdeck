package session

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/store"
)

// fakeBackend records which lifecycle calls a session made; hooks let a test hold a step open.
type fakeBackend struct {
	mu         sync.Mutex
	calls      []string
	syncErr    error
	buildHold  chan struct{}         // build waits for this to close (nil: no wait)
	launchFn   func(context.Context) // launch runs this (e.g. blocks until the deadline)
	devices    []backend.DeviceState
	audit      []backend.AuditEntry
	bootErr    error
	installErr error
}

func (f *fakeBackend) add(c string) { f.mu.Lock(); f.calls = append(f.calls, c); f.mu.Unlock() }
func (f *fakeBackend) got() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}
func (f *fakeBackend) Name() string { return "fake" }
func (f *fakeBackend) Health(context.Context) (map[string]string, error) {
	return map[string]string{}, nil
}
func (f *fakeBackend) Create(_ context.Context, id string, _ backend.Target) (backend.Device, error) {
	f.add("create")
	return backend.Device{ID: "dev-" + id}, nil
}
func (f *fakeBackend) Boot(context.Context, backend.Device) error { f.add("boot"); return f.bootErr }
func (f *fakeBackend) Release(context.Context, backend.Device) error {
	f.add("release")
	return nil
}
func (f *fakeBackend) Sync(_ context.Context, _ string, dir string) (string, error) {
	f.add("sync")
	return "/remote/" + filepath.Base(dir), f.syncErr
}
func (f *fakeBackend) Build(ctx context.Context, _ string, d backend.Device, _, _ string, _ io.Writer) (backend.BuildResult, error) {
	f.add("build:" + d.ID)
	if f.buildHold != nil {
		select {
		case <-f.buildHold:
		case <-ctx.Done():
			return backend.BuildResult{}, ctx.Err()
		}
	}
	return backend.BuildResult{App: "/remote/X.app", BundleID: "lab.x"}, nil
}
func (f *fakeBackend) Install(context.Context, backend.Device, string) error {
	f.add("install")
	time.Sleep(5 * time.Millisecond)
	return f.installErr
}
func (f *fakeBackend) Launch(ctx context.Context, _ backend.Device, _ string) error {
	f.add("launch")
	if f.launchFn != nil {
		f.launchFn(ctx)
		return ctx.Err()
	}
	return nil
}
func (f *fakeBackend) Screenshot(_ context.Context, _ backend.Device, w io.Writer) error {
	f.add("screenshot")
	_, err := w.Write([]byte("\x89PNG"))
	return err
}
func (f *fakeBackend) Exec(context.Context, string, io.Writer) (int, error) { return 0, nil }
func (f *fakeBackend) Devices(context.Context) ([]backend.DeviceState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]backend.DeviceState(nil), f.devices...), nil
}
func (f *fakeBackend) Audit(context.Context) ([]backend.AuditEntry, error) { return f.audit, nil }

var agent = store.Actor{Kind: "agent", Name: "t"}

func newTestManager(t *testing.T, b backend.Backend) *Manager {
	t.Helper()
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &Manager{Store: st, Backends: map[string]backend.Backend{b.Name(): b}, Default: b.Name(), Versions: map[string]string{}}
}

func up(t *testing.T, m *Manager) *store.Session {
	t.Helper()
	s, err := m.Up(context.Background(), agent, "", backend.Target{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

type schemeBackend struct {
	*fakeBackend
	engine  backend.X86Sim
	schemes []string
}

func (b *schemeBackend) DefaultBuildScheme() string { return b.engine.DefaultBuildScheme() }

func (b *schemeBackend) Build(ctx context.Context, id string, d backend.Device, remoteDir, scheme string, w io.Writer) (backend.BuildResult, error) {
	b.schemes = append(b.schemes, scheme)
	return b.fakeBackend.Build(ctx, id, d, remoteDir, scheme, w)
}

func TestRunPassesOnlyAnExplicitSchemeToX86Sim(t *testing.T) {
	b := &schemeBackend{fakeBackend: &fakeBackend{}}
	m := newTestManager(t, b)
	s := up(t, m)
	if err := m.SetScheme(s.ID, "Detected"); err != nil {
		t.Fatal(err)
	}
	for _, scheme := range []string{"", "Explicit"} {
		if _, err := m.Run(t.Context(), agent, s.ID, scheme, nil); err != nil {
			t.Fatal(err)
		}
	}
	if len(b.schemes) != 2 || b.schemes[0] != "" || b.schemes[1] != "Explicit" {
		t.Fatalf("schemes sent to the engine: %q", b.schemes)
	}
}

func TestRunRefusesABuildSchemeForAPrebuiltApp(t *testing.T) {
	b := &fakeBackend{}
	m := newTestManager(t, b)
	s := up(t, m)
	if err := m.SetPrebuilt(s.ID, "Built.app", "lab.x"); err != nil {
		t.Fatal(err)
	}
	before := len(b.got())
	if _, err := m.Run(t.Context(), agent, s.ID, "Tests", nil); err == nil || !strings.Contains(err.Error(), "prebuilt apps have no build scheme") {
		t.Fatalf("prebuilt app with a scheme: %v", err)
	}
	if len(b.got()) != before {
		t.Fatalf("the engine was called after rejecting the scheme: %v", b.got()[before:])
	}
}

func events(t *testing.T, m *Manager, id string) []Entry {
	t.Helper()
	es, err := m.events(id)
	if err != nil {
		t.Fatal(err)
	}
	return es
}

// A project path that does not exist must fail before any simulator is created or booted (it used to boot one for
// 103 s and then fail in sync).
func TestUpMissingProjectFailsBeforeCreatingADevice(t *testing.T) {
	fb := &fakeBackend{}
	m := newTestManager(t, fb)
	s, err := m.Up(context.Background(), agent, "", backend.Target{Device: "iPhone 17 Pro"}, filepath.Join(t.TempDir(), "missing"))
	if err == nil || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Up with a missing project: err = %v, want a not-exist error", err)
	}
	if s != nil {
		t.Fatalf("Up with a missing project returned a session %q", s.ID)
	}
	if len(fb.got()) != 0 {
		t.Fatalf("backend calls = %v, want none", fb.got())
	}
	if list, _ := m.Store.List(false); len(list) != 0 {
		t.Fatalf("store has %d sessions, want 0", len(list))
	}
}

func TestUpProjectThatIsAFileFails(t *testing.T) {
	fb := &fakeBackend{}
	m := newTestManager(t, fb)
	f := filepath.Join(t.TempDir(), "project.yml")
	if err := os.WriteFile(f, []byte("name: x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := m.Up(context.Background(), agent, "", backend.Target{}, f)
	if err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("Up with a file as project: err = %v", err)
	}
	if len(fb.got()) != 0 {
		t.Fatalf("backend calls = %v, want none", fb.got())
	}
}

func TestUpUnknownBackendFails(t *testing.T) {
	m := newTestManager(t, &fakeBackend{})
	if _, err := m.Up(context.Background(), agent, "xnulinux", backend.Target{}, ""); err == nil || !strings.Contains(err.Error(), "not enabled") {
		t.Fatalf("err = %v", err)
	}
}

func TestUpWithProjectSyncsAfterBoot(t *testing.T) {
	fb := &fakeBackend{}
	m := newTestManager(t, fb)
	dir := t.TempDir()
	s, err := m.Up(context.Background(), agent, "", backend.Target{}, dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(fb.got(), ","); got != "create,boot,sync" {
		t.Fatalf("backend calls = %s, want create,boot,sync", got)
	}
	if s.State != store.Ready || s.Endpoints["workspace"] != "/remote/"+filepath.Base(dir) || s.Backend != "fake" {
		t.Fatalf("session %+v", s)
	}
}

// A session that fails after its device was created must not keep the device: it is released right away.
func TestUpSyncFailureMarksTheSessionFailedAndReleasesTheDevice(t *testing.T) {
	fb := &fakeBackend{syncErr: errors.New("tar /x: exit status 2: tar: /x: Cannot open")}
	m := newTestManager(t, fb)
	s, err := m.Up(context.Background(), agent, "", backend.Target{}, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "Cannot open") {
		t.Fatalf("err = %v, want the sync error with tar's message", err)
	}
	got, gerr := m.Store.Get(s.ID)
	if gerr != nil {
		t.Fatal(gerr)
	}
	if got.State != store.Failed || got.Endpoints["device"] == "" {
		t.Fatalf("stored state %q device %q: want failed with the device recorded", got.State, got.Endpoints["device"])
	}
	if c := fb.got(); c[len(c)-1] != "release" {
		t.Fatalf("backend calls = %v, want a release last", c)
	}
}

// An edit made after `up` must reach the build: every run copies the project before it builds.
func TestRunSyncsTheProjectBeforeEachBuild(t *testing.T) {
	fb := &fakeBackend{}
	m := newTestManager(t, fb)
	s := up(t, m)
	fb.calls = nil
	for i := 0; i < 2; i++ {
		if _, err := m.Run(context.Background(), agent, s.ID, "X", io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	want := "sync,build:dev-" + s.ID + ",install,launch,sync,build:dev-" + s.ID + ",install,launch"
	if got := strings.Join(fb.got(), ","); got != want {
		t.Fatalf("backend calls = %s, want %s", got, want)
	}
}

// Install and launch are two timed events: the panel and the timing report can tell which one is slow.
func TestRunRecordsInstallAndLaunchApart(t *testing.T) {
	m := newTestManager(t, &fakeBackend{})
	s := up(t, m)
	if _, err := m.Run(context.Background(), store.Actor{Kind: "human", Name: "panel"}, s.ID, "", io.Discard); err != nil {
		t.Fatal(err)
	}
	seen := map[string]Entry{}
	for _, e := range events(t, m, s.ID) {
		seen[e.Event] = e
	}
	ins, lau := seen["app.install"], seen["app.launch"]
	if ins.OK == nil || !*ins.OK || ins.MS < 5 || lau.OK == nil || !*lau.OK {
		t.Fatalf("install %+v launch %+v", ins, lau)
	}
	// each event carries who did that step, not only who opened the session
	if ins.Actor != "human:panel" || seen["session.created"].Actor != "agent:t" {
		t.Fatalf("actors: install %q created %q", ins.Actor, seen["session.created"].Actor)
	}
	got, _ := m.Store.Get(s.ID)
	if got.Stats["app"] != "lab.x" || toInt(got.Stats["builds"]) != 1 {
		t.Fatalf("stats %v", got.Stats)
	}
}

// A launch on a dead simulator used to wait for ever (9 min 37 s on 11 Dec); its deadline ends it and names the step.
func TestRunLaunchDeadlineNamesTheStep(t *testing.T) {
	fb := &fakeBackend{launchFn: func(ctx context.Context) { <-ctx.Done() }}
	m := newTestManager(t, fb)
	m.Timeouts.Launch = 50 * time.Millisecond
	s := up(t, m)
	start := time.Now()
	_, err := m.Run(context.Background(), agent, s.ID, "", io.Discard)
	if err == nil || !strings.Contains(err.Error(), "launch did not finish within 50ms (session.timeouts.launch)") {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("took %s", time.Since(start))
	}
}

// One operation per session: a screenshot while a build runs is refused with the running operation's name, and a
// close still goes through (a hung run must never keep a session open).
func TestOneOperationAtATimeButDownAlwaysWorks(t *testing.T) {
	fb := &fakeBackend{buildHold: make(chan struct{})}
	m := newTestManager(t, fb)
	s := up(t, m)
	runErr := make(chan error, 1)
	go func() { _, err := m.Run(context.Background(), agent, s.ID, "", io.Discard); runErr <- err }()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(strings.Join(fb.got(), ","), "build:") {
		if time.Now().After(deadline) {
			t.Fatal("build never started")
		}
		time.Sleep(5 * time.Millisecond)
	}
	_, err := m.Screenshot(context.Background(), agent, s.ID)
	var busy store.ErrBusy
	if !errors.As(err, &busy) || !strings.HasPrefix(busy.Holder, "run ") {
		t.Fatalf("screenshot during a run: err = %v", err)
	}
	if err := m.Down(context.Background(), store.Actor{Kind: "human", Name: "panel"}, s.ID, "closed"); err != nil {
		t.Fatal(err)
	}
	close(fb.buildHold)
	<-runErr
	got, _ := m.Store.Get(s.ID)
	if got.State != store.Closed {
		t.Fatalf("a run that ended after the close set the state back to %q", got.State)
	}
}

func TestCheckDevicesMarksLostAndBack(t *testing.T) {
	fb := &fakeBackend{}
	m := newTestManager(t, fb)
	s := up(t, m)
	dev := s.Endpoints["device"]
	fb.devices = []backend.DeviceState{{ID: dev, State: "running", Running: true}}
	if ch, _ := m.CheckDevices(context.Background()); len(ch) != 0 {
		t.Fatalf("changes with a running device: %v", ch)
	}
	fb.devices = []backend.DeviceState{{ID: dev, State: "off"}}
	ch, _ := m.CheckDevices(context.Background())
	got, _ := m.Store.Get(s.ID)
	if len(ch) != 1 || got.State != store.Lost || !strings.Contains(got.Reason, "off") {
		t.Fatalf("changes %v state %q reason %q", ch, got.State, got.Reason)
	}
	if _, err := m.Run(context.Background(), agent, s.ID, "", io.Discard); err == nil || !strings.Contains(err.Error(), "lost its device") {
		t.Fatalf("run on a lost session: %v", err)
	}
	fb.devices = []backend.DeviceState{{ID: dev, State: "running", Running: true}}
	m.CheckDevices(context.Background())
	got, _ = m.Store.Get(s.ID)
	if got.State != store.Ready {
		t.Fatalf("state %q after the device came back", got.State)
	}
	var lost bool
	for _, e := range events(t, m, s.ID) {
		lost = lost || (e.Event == "device.lost" && e.Actor == "system:device-check")
	}
	if !lost {
		t.Fatal("no device.lost event")
	}
	// a device missing from the backend's list counts as stopped too
	fb.devices = nil
	m.CheckDevices(context.Background())
	if got, _ = m.Store.Get(s.ID); got.State != store.Lost {
		t.Fatalf("missing device: state %q", got.State)
	}
}

func TestCheckDevicesLostClose(t *testing.T) {
	const grace = 10 * time.Minute
	for _, tc := range []struct {
		name     string
		lostFor  time.Duration
		disabled bool
		recover  bool
		legacy   bool
		want     store.State
	}{
		{name: "before deadline", lostFor: 9 * time.Minute, want: store.Lost},
		{name: "at deadline", lostFor: grace, want: store.Lost},
		{name: "past deadline", lostFor: 11 * time.Minute, want: store.Closed},
		{name: "recovers before deadline", lostFor: 11 * time.Minute, recover: true, want: store.Ready},
		{name: "disabled", lostFor: 11 * time.Minute, disabled: true, want: store.Lost},
		{name: "legacy record", lostFor: 11 * time.Minute, legacy: true, want: store.Closed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fb := &fakeBackend{}
				m := newTestManager(t, fb)
				m.MaxConcurrent = 1
				if !tc.disabled {
					m.LostClose = grace
				}
				s := up(t, m)
				dev := s.Endpoints["device"]
				check := func(want store.State) *store.Session {
					t.Helper()
					if _, err := m.CheckDevices(t.Context()); err != nil {
						t.Fatal(err)
					}
					got, err := m.Store.Get(s.ID)
					if err != nil {
						t.Fatal(err)
					}
					if got.State != want {
						t.Fatalf("session state %s, want %s", got.State, want)
					}
					return got
				}
				time.Sleep(time.Hour)
				fb.devices = []backend.DeviceState{{ID: dev, State: "off"}}
				check(store.Lost)
				if _, err := m.Prepare(agent, "", backend.Target{}, ""); err == nil {
					t.Fatal("lost session freed its slot before release")
				} else if _, ok := errors.AsType[store.LimitError](err); !ok {
					t.Fatalf("prepare with lost session: %v", err)
				}
				if tc.legacy {
					if _, err := m.Store.Update(s.ID, func(x *store.Session) error {
						delete(x.Stats, statLostSince)
						return nil
					}); err != nil {
						t.Fatal(err)
					}
					check(store.Lost)
				}
				if tc.recover {
					time.Sleep(time.Minute)
					fb.devices = []backend.DeviceState{{ID: dev, State: "running", Running: true}}
					got := check(store.Ready)
					if _, ok := got.Stats[statLostSince]; ok {
						t.Fatal("recovery kept the previous loss timestamp")
					}
				}
				time.Sleep(tc.lostFor)
				reopened, err := store.New(m.Store.Root)
				if err != nil {
					t.Fatal(err)
				}
				m = &Manager{Store: reopened, Backends: m.Backends, Default: m.Default, MaxConcurrent: 1, LostClose: m.LostClose}
				got := check(tc.want)
				if tc.want != store.Closed {
					if slices.Contains(fb.got(), "release") {
						t.Fatal("released a session that should stay open")
					}
					return
				}
				const reason = "the device was lost for more than 10m0s"
				if got.Reason != reason || got.Closed == nil || got.Stats[StatReleased] != true || !slices.Contains(fb.got(), "release") {
					t.Fatalf("close reason %q, closed %v, released %v, backend calls %v", got.Reason, got.Closed, got.Stats[StatReleased], fb.got())
				}
				if !slices.ContainsFunc(events(t, m, s.ID), func(e Entry) bool {
					return e.Event == "session.closed" && e.Actor == "system:device-check" && e.Fields["reason"] == reason
				}) {
					t.Fatal("missing session.closed event with the loss reason")
				}
				if _, err := m.Prepare(agent, "", backend.Target{}, ""); err != nil {
					t.Fatalf("prepare after release: %v", err)
				}
			})
		})
	}
}

// The timeline shows the agent's MCP calls on this session's device during its life, between Graftdeck's own events.
func TestTimelineMergesTheDevicesAuditedCalls(t *testing.T) {
	fb := &fakeBackend{}
	m := newTestManager(t, fb)
	s := up(t, m)
	ok := true
	now := time.Now().UTC()
	fb.audit = []backend.AuditEntry{
		{Time: now, Tool: "tap", Device: s.Endpoints["device"], Who: "owner token", OK: &ok, MS: 120},
		{Time: now, Tool: "tap", Device: "someone-else"},
		{Time: now.Add(-time.Hour), Tool: "snapshot", Device: s.Endpoints["device"]}, // before the session
		{Time: now, Event: "session started", Device: s.Endpoints["device"]},         // not a call
	}
	// a call Graftdeck made itself is an event already: the backend's audit of it must not show twice
	l, done := m.logger(s, agent)
	l.Info("device tool", "event", "tool.swipe", "ok", true)
	done()
	fb.audit = append(fb.audit, backend.AuditEntry{Time: time.Now().UTC(), Tool: "swipe", Device: s.Endpoints["device"], Who: "owner token"})
	tl, err := m.Timeline(context.Background(), s.ID)
	if err != nil {
		t.Fatal(err)
	}
	var mcp []Entry
	for i, e := range tl {
		if i > 0 && e.Time.Before(tl[i-1].Time) {
			t.Fatal("timeline not in time order")
		}
		if e.Source == "mcp" {
			mcp = append(mcp, e)
		}
	}
	if len(mcp) != 1 || mcp[0].Event != "mcp.tap" || mcp[0].Actor != "agent:owner token" || mcp[0].MS != 120 {
		t.Fatalf("mcp entries %+v", mcp)
	}
}

func TestScreenshotAndAppActionsAreRecorded(t *testing.T) {
	fb := &fakeBackend{}
	m := newTestManager(t, fb)
	s := up(t, m)
	p, err := m.Screenshot(context.Background(), agent, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != "\x89PNG" {
		t.Fatalf("screenshot file %q", b)
	}
	if err := m.AppAction(context.Background(), agent, s.ID, "launch", "lab.x"); err != nil {
		t.Fatal(err)
	}
	// the fake has no AppManager: terminate is refused by capability, not by a crash
	var ns ErrNotSupported
	if err := m.AppAction(context.Background(), agent, s.ID, "terminate", "lab.x"); !errors.As(err, &ns) {
		t.Fatalf("terminate on a backend without app management: %v", err)
	}
	if err := m.AppAction(context.Background(), agent, s.ID, "format", "lab.x"); err == nil {
		t.Fatal("unknown action accepted")
	}
}

// fpBackend has app fingerprints and app management; launchFail makes the next launches fail.
type fpBackend struct {
	fakeBackend
	fp         string
	launchFail int
}

func (f *fpBackend) AppFingerprint(context.Context, string) (string, error) { return f.fp, nil }
func (f *fpBackend) Launch(ctx context.Context, d backend.Device, b string) error {
	f.add("launch")
	if f.launchFail > 0 {
		f.launchFail--
		return errors.New("FBSOpenApplicationErrorDomain: not installed")
	}
	return nil
}
func (f *fpBackend) ListApps(context.Context, backend.Device) ([]backend.App, error) { return nil, nil }
func (f *fpBackend) Terminate(context.Context, backend.Device, string) error {
	f.add("terminate")
	return nil
}
func (f *fpBackend) Uninstall(context.Context, backend.Device, string) error {
	f.add("uninstall")
	return nil
}

func runCalls(t *testing.T, m *Manager, fb *fpBackend, id string) string {
	t.Helper()
	fb.mu.Lock()
	fb.calls = nil
	fb.mu.Unlock()
	res, err := m.Run(t.Context(), agent, id, "", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, c := range fb.got() {
		if !strings.HasPrefix(c, "build:") && c != "sync" {
			out = append(out, c)
		}
	}
	if res.InstallSkipped == strings.Contains(strings.Join(out, ","), "install") {
		t.Fatalf("install_skipped=%t: %v", res.InstallSkipped, out)
	}
	return strings.Join(out, ",")
}

// A build that produced the same app as the last install is relaunched without installing again (a new install
// costs ~30-39 s under translation, a relaunch ~2.5 s: measured 11 Dec); a changed app is installed.
func TestRunSkipsInstallOfAnUnchangedApp(t *testing.T) {
	fb := &fpBackend{fp: "A"}
	m := newTestManager(t, fb)
	s := up(t, m)
	if got := runCalls(t, m, fb, s.ID); got != "install,launch" {
		t.Fatalf("first run: %s", got)
	}
	if got := runCalls(t, m, fb, s.ID); got != "terminate,launch" {
		t.Fatalf("unchanged app: %s, want terminate and launch", got)
	}
	skipped := false
	for _, e := range events(t, m, s.ID) {
		skipped = skipped || (e.Event == "app.install" && e.Fields["skipped"] == true)
	}
	if !skipped {
		t.Fatal("no app.install skipped event")
	}
	fb.fp = "B"
	if got := runCalls(t, m, fb, s.ID); got != "install,launch" {
		t.Fatalf("changed app: %s", got)
	}
	fb.fp, fb.installErr = "C", errors.New("installation interrupted")
	if _, err := m.Run(t.Context(), agent, s.ID, "", io.Discard); !errors.Is(err, fb.installErr) {
		t.Fatalf("partial install: %v", err)
	}
	fb.fp, fb.installErr = "B", nil
	if got := runCalls(t, m, fb, s.ID); got != "install,launch" {
		t.Fatalf("old fingerprint after an interrupted install: %s", got)
	}
	// removed outside Graftdeck: the launch fails, Graftdeck installs and launches again
	fb.launchFail = 1
	if got := runCalls(t, m, fb, s.ID); got != "terminate,launch,install,launch" {
		t.Fatalf("app gone: %s", got)
	}
	other := up(t, m)
	if got := runCalls(t, m, fb, other.ID); got != "install,launch" {
		t.Fatalf("new session with same build: %s", got)
	}
	if _, err := m.Store.Update(s.ID, func(x *store.Session) error {
		x.Endpoints["device"] = "replacement"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := runCalls(t, m, fb, s.ID); got != "install,launch" {
		t.Fatalf("replacement device with same build: %s", got)
	}
	// removed through Graftdeck: the next run installs
	if err := m.AppAction(context.Background(), agent, s.ID, "uninstall", "lab.x"); err != nil {
		t.Fatal(err)
	}
	if got := runCalls(t, m, fb, s.ID); got != "install,launch" {
		t.Fatalf("after uninstall: %s", got)
	}
}

type loadedBackend struct{ *fakeBackend }

func (l loadedBackend) EngineLoad(context.Context) (string, error) {
	return "load 31.51 43.46 36.87 on 6 CPUs", nil
}

// A boot that fails records how busy the engine was, so a slow boot is told apart from a broken engine.
func TestBootFailureRecordsEngineLoad(t *testing.T) {
	fb := &fakeBackend{bootErr: errors.New("x86sim start exited 1")}
	m := newTestManager(t, loadedBackend{fb})
	s, err := m.Up(context.Background(), store.Actor{Kind: "human", Name: "t"}, "", backend.Target{}, "")
	if err == nil {
		t.Fatal("boot error not returned")
	}
	tl, _ := m.Timeline(context.Background(), s.ID)
	found := false
	for _, e := range tl {
		if e.Event == "device.boot_load" && strings.Contains(fmt.Sprint(e.Fields["engine_load"]), "on 6 CPUs") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no device.boot_load in %+v", tl)
	}
}

// A failed session whose device release was cut short (Graftdeck stopped) gets its device released by the reaper,
// once; a released one is left alone.
func TestReaperReleasesWhatAFailedSessionLeftBehind(t *testing.T) {
	fb := &fakeBackend{}
	m := newTestManager(t, fb)
	s, err := m.Prepare(store.Actor{Kind: "human", Name: "t"}, "", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	host, _ := os.Hostname()
	m.Store.Update(s.ID, func(x *store.Session) error {
		x.State, x.Closed, x.Worker = store.Failed, &now, host+":999999"
		x.Endpoints["device"] = "dev-left"
		return nil
	})
	if _, err := m.Reap(context.Background(), time.Hour); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(fb.got(), ","); !strings.Contains(got, "release") {
		t.Fatalf("calls %s", got)
	}
	x, _ := m.Store.Get(s.ID)
	if x.Stats[StatReleased] != true {
		t.Fatalf("not marked: %+v", x.Stats)
	}
	before := len(fb.got())
	m.Reap(context.Background(), time.Hour)
	if len(fb.got()) != before {
		t.Fatal("released twice")
	}
}

// An install cut off while x86sim held its pre-translation lock says so, not only "timed out".
func TestInstallWaitingForPreTranslationSaysSo(t *testing.T) {
	fb := &fakeBackend{installErr: errors.New("x86sim install exited -1: x86sim-aot: waiting for the AOT cache (another build or install holds /x/aot/lock)")}
	m := newTestManager(t, fb)
	s, err := m.Up(context.Background(), store.Actor{Kind: "human", Name: "t"}, "", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.Run(context.Background(), store.Actor{Kind: "human", Name: "t"}, s.ID, "", nil)
	if err == nil || !strings.Contains(err.Error(), "pre-translating") || !strings.Contains(err.Error(), "waiting for the AOT cache") {
		t.Fatalf("error %v", err)
	}
}

func TestX86SimRelaunchTerminatesInOneCLIInvocationWhenConfigured(t *testing.T) {
	for _, terminateOnLaunch := range []bool{true, false} {
		t.Run(fmt.Sprint(terminateOnLaunch), func(t *testing.T) {
			dir := t.TempDir()
			trace := filepath.Join(dir, "trace")
			x := backend.NewX86Sim([]string{"sh", "-c", `printf '%s\n' "$*" >> "$0"`, trace}, nil, dir, time.Minute)
			if terminateOnLaunch {
				x.LaunchArgs = []string{"--terminate-running-process"}
			}
			m := newTestManager(t, x)
			d := backend.Device{ID: "sim"}
			m.terminateBeforeRelaunch(t.Context(), &op{b: x, d: d}, "lab.x")
			if err := x.Launch(t.Context(), d, "lab.x"); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(trace)
			if err != nil {
				t.Fatal(err)
			}
			want := "--phone sim terminate lab.x\n--phone sim launch lab.x\n"
			if terminateOnLaunch {
				want = "--phone sim launch --terminate-running-process lab.x\n"
			}
			if string(data) != want {
				t.Fatalf("simulator calls %q, want %q", data, want)
			}
		})
	}
}
