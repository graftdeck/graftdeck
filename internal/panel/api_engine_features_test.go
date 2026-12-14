package panel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/logx"
	"github.com/graftdeck/graftdeck/internal/session"
	"github.com/graftdeck/graftdeck/internal/store"
)

// engine is the fake backend with what x86sim has beyond devices and apps.
type engine struct {
	*fake
	mu      sync.Mutex
	pre     backend.Pretranslation
	preErr  error
	probes  int
	actions []string
	thumbs  int
	app     backend.AppState
	// installHold: an install waits until it is closed (nil: no wait)
	installHold chan struct{}
}

func (g *engine) Install(ctx context.Context, d backend.Device, app string) error {
	if g.installHold != nil {
		select {
		case <-g.installHold:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return g.fake.Install(ctx, d, app)
}

func (g *engine) Pretranslation(context.Context) (backend.Pretranslation, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.probes++
	return g.pre, g.preErr
}
func (g *engine) PretranslationAction(_ context.Context, a string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if a != "start" && a != "stop" {
		return errors.New("no action " + a)
	}
	g.actions = append(g.actions, a)
	if a == "stop" {
		g.pre = backend.Pretranslation{State: "idle", Actions: []string{"start"}}
	}
	return nil
}
func (g *engine) set(p backend.Pretranslation) { g.mu.Lock(); g.pre = p; g.mu.Unlock() }
func (g *engine) Thumbnail(_ context.Context, d backend.Device) ([]byte, bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.thumbs++
	return []byte("\xff\xd8 " + d.ID), true, nil
}
func (g *engine) DeviceDetails(context.Context) ([]backend.DeviceDetail, error) {
	return []backend.DeviceDetail{{DeviceState: backend.DeviceState{ID: "sim-1", Model: "iPhone 17 Pro", State: "running", Running: true, CPUPct: 12, MemoryMB: 4000}, Home: true, Build: "24B8117"},
		{DeviceState: backend.DeviceState{ID: "idle-1", State: "off"}}}, nil
}
func (g *engine) Capacity(context.Context) (backend.Capacity, error) {
	n := 3
	return backend.Capacity{CanStart: true, Running: 1, RoomFor: &n, DeviceCostMB: 1500, MemAvailableMB: 8700, MinFreeMB: 3072, Load: 0.7, MaxLoad: 12, CPUs: 6}, nil
}
func (g *engine) Toolchain(context.Context) (backend.ToolchainInfo, error) {
	return backend.ToolchainInfo{Xcode: "Xcode 27.2 (27B52)", Version: "x86sim 0.12.6", Host: backend.Host{OS: "Ubuntu 24.04", CPUs: 6, MemoryMB: 15900, FreeMB: 9700},
		Checks: []backend.Check{{Status: "ok", Name: "kvm"}, {Status: "warn", Name: "GPU", Detail: "no GPU: devices render on the CPU", Fix: "pass a GPU through"}}}, nil
}
func (g *engine) AppState(context.Context, backend.Device, string) (backend.AppState, error) {
	return g.app, nil
}

// withEngine swaps the test environment's backend for one with the engine features.
func withEngine(e *env) *engine {
	g := &engine{fake: e.m.Backends["fake"].(*fake), pre: backend.Pretranslation{State: "idle", Auto: true, Total: 250, UpToDate: 250, Actions: []string{"start"}},
		app: backend.AppState{Installed: true, Running: true}}
	e.m.Backends["fake"] = g
	return g
}

type runtimeOptionsEngine struct {
	*fake
	runtimes []backend.Runtime
}

func (b *runtimeOptionsEngine) Name() string { return "x86sim" }
func (b *runtimeOptionsEngine) Toolchain(context.Context) (backend.ToolchainInfo, error) {
	return backend.ToolchainInfo{Runtimes: b.runtimes}, nil
}

func TestOptionsReportsOnlyUsableIOSRuntimes(t *testing.T) {
	f := fixture(t)
	for _, tc := range []struct {
		name, note string
		runtimes   []backend.Runtime
	}{
		{name: "runtime-options-missing", runtimes: []backend.Runtime{{Name: "tvOS 27.2"}, {Name: "iOS 27.1", Note: "not available"}}},
		{name: "runtime-options-ready", note: "iOS 27.2", runtimes: []backend.Runtime{{Name: "tvOS 27.2"}, {Name: "iOS 27.2", Build: "24B8117"}}},
	} {
		f.Manager.Backends[tc.name] = &runtimeOptionsEngine{fake: &fake{}, runtimes: tc.runtimes}
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		w := f.call("GET", "/api/options", f.cookie, "")
		var response struct {
			Backends []struct {
				Name            string
				RuntimeNote     string `json:"runtime_note"`
				RuntimeChecking bool   `json:"runtime_checking"`
				RuntimeMissing  bool   `json:"runtime_missing"`
				Runtimes        []backend.Runtime
			}
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil {
			t.Fatalf("options: %d %s", w.Code, w.Body)
		}
		ready := 0
		for _, b := range response.Backends {
			if !strings.HasPrefix(b.Name, "runtime-options-") || b.RuntimeChecking {
				continue
			}
			want := ""
			if b.Name == "runtime-options-ready" {
				want = "iOS 27.2"
			}
			if b.RuntimeNote != want || b.RuntimeMissing != (want == "") {
				t.Errorf("%s: runtime note %q, missing %v", b.Name, b.RuntimeNote, b.RuntimeMissing)
			}
			if want == "" && len(b.Runtimes) != 0 || want != "" && (len(b.Runtimes) != 1 || b.Runtimes[0].Build != "24B8117") {
				t.Errorf("%s: invalid choices %+v", b.Name, b.Runtimes)
			}
			ready++
		}
		if ready == 2 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("runtime check did not finish: %s", w.Body)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestX86SimSetupUsesTheEngineListenPort(t *testing.T) {
	f := fixture(t)
	f.Manager.Backends["x86sim"] = backend.NewX86Sim([]string{"false"}, []string{"sh", "-c"}, t.TempDir(), time.Minute)
	f.X86SimListen = "0.0.0.0:8380"
	w := f.call("GET", "/api/engines/x86sim/overview", f.cookie, "")
	var overview map[string]any
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &overview) != nil ||
		overview["setup_url"] != "http://127.0.0.1:8380/" || overview["setup_forward"] != "ssh -L 8380:127.0.0.1:8380 <engine-host>" {
		t.Fatalf("browser address and SSH port should follow the engine's listen setting: %d %s", w.Code, w.Body)
	}
}

// eventually asks path until ok accepts the answer (slow answers are filled in the background).
func (e *env) eventually(t *testing.T, path string, ok func(map[string]any) bool) map[string]any {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		code, b := e.do(t, "GET", path, nil)
		var m map[string]any
		json.Unmarshal(b, &m)
		if code == 200 && ok(m) {
			return m
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s never answered as expected: %d %s", path, code, b)
		}
		time.Sleep(30 * time.Millisecond)
	}
}

// Today's failure: x86sim's own pre-translation stood still for 20 minutes, held its cache, and nobody could see it.
func TestPretranslationShowsAStuckRunAndStopsIt(t *testing.T) {
	e := newEnv(t)
	g := withEngine(e)
	e.s.PretranslationStall = 80 * time.Millisecond
	get := func() pretransView {
		t.Helper()
		code, b := e.do(t, "GET", "/api/engines/fake/pretranslation", nil)
		var v pretransView
		if code != 200 || json.Unmarshal(b, &v) != nil {
			t.Fatalf("%d %s", code, b)
		}
		return v
	}
	if v := get(); !v.Supported || v.State != "idle" || !v.Auto || v.Stalled || v.Total != 250 || len(v.Actions) != 1 || v.Actions[0] != "start" {
		t.Fatalf("idle: %+v", v)
	}
	running := backend.Pretranslation{State: "running", Auto: true, ChunksDone: 6, ChunksTotal: 10, EtaMS: 90000, Workers: 3, Actions: []string{"stop"}, Mark: "6/10/70702/21.0"}
	g.set(running)
	e.m.InvalidatePretranslation("fake")
	if v := get(); v.State != "running" || v.Stalled || v.ChunksDone != 6 || v.ChunksTotal != 10 {
		t.Fatalf("running: %+v", v)
	}
	// its numbers move: not stuck, however long it runs
	time.Sleep(100 * time.Millisecond)
	running.Mark = "6/10/71000/21.4"
	g.set(running)
	e.m.InvalidatePretranslation("fake")
	if v := get(); v.Stalled {
		t.Fatalf("a run that moves is called stuck: %+v", v)
	}
	// the same numbers for longer than panel.pretranslation_stall: stuck, and it says for how long
	time.Sleep(100 * time.Millisecond)
	e.m.InvalidatePretranslation("fake")
	v := get()
	if !v.Stalled || v.StalledForMS < 80 {
		t.Fatalf("a run that stands still is not called stuck: %+v", v)
	}
	// a session installing meanwhile says what it waits for
	sess, err := e.m.Up(context.Background(), store.Actor{Kind: "human", Name: "Owner", Org: e.org, Owner: "user:x"}, "", backend.Target{}, e.projects+"/HelloWorld")
	if err != nil {
		t.Fatal(err)
	}
	e.m.SetStat(sess.ID, session.StatAutoRun, true)
	steps := e.s.sessionProgress(context.Background(), sess)
	if len(steps) != 5 || steps[2].ID != "build" {
		t.Fatalf("steps: %+v", steps)
	}
	// stop it: the engine is told, the answer is fresh, the record names who did it
	code, b := e.do(t, "POST", "/api/engines/fake/pretranslation/stop", nil)
	var after pretransView
	json.Unmarshal(b, &after)
	if code != 200 || after.State != "idle" || after.Stalled || len(g.actions) != 1 || g.actions[0] != "stop" {
		t.Fatalf("stop: %d %s %v", code, b, g.actions)
	}
	if code, b := e.do(t, "POST", "/api/engines/fake/pretranslation/pause", nil); code != 400 || !strings.Contains(string(b), "no action") {
		t.Fatalf("an action the engine does not take: %d %s", code, b)
	}
	_, b = e.do(t, "GET", "/api/audit?all=1&limit=20", nil)
	if !strings.Contains(string(b), `"pretranslation.stop"`) {
		t.Fatalf("audit: %s", b)
	}
	// the engine does not answer: said as such, not as idle and fine
	g.mu.Lock()
	g.preErr = errors.New("x86sim serve GET /api/hub/aot/: connection refused")
	g.mu.Unlock()
	e.m.InvalidatePretranslation("fake")
	if v := get(); !v.Supported || !strings.Contains(v.Error, "connection refused") || v.Stalled {
		t.Fatalf("engine down: %+v", v)
	}
	// only an installation's admin reads or steers it
	dev := e.member(t, "dev@example.com", "developer")
	for _, c := range [][2]string{{"GET", "/api/engines/fake/pretranslation"}, {"POST", "/api/engines/fake/pretranslation/stop"}} {
		if code, _, _ := e.send(t, dev, c[0], c[1], nil); code != 403 {
			t.Fatalf("%s %s as a developer: %d", c[0], c[1], code)
		}
	}
}

func TestMemberPreparationProgress(t *testing.T) {
	logs := t.TempDir()
	if err := logx.Init(logs, "debug", "json"); err != nil {
		t.Fatal(err)
	}
	f := fixture(t)
	g := &engine{fake: &fake{}}
	f.Manager.Backends["fake"] = g
	_, viewer := f.member(t, identity.Viewer)
	actor := store.Actor{Kind: "human", Org: f.org}
	x, err := f.Manager.Up(t.Context(), actor, "fake", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	read := func(cookie, path string) map[string]json.RawMessage {
		t.Helper()
		w := f.call("GET", path, cookie, "")
		var result map[string]json.RawMessage
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &result) != nil {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
		return result
	}
	check := func(want string, probes int) {
		t.Helper()
		for _, cookie := range []string{viewer, f.cookie} {
			result := read(cookie, "/api/options")
			var engines []map[string]json.RawMessage
			if err := json.Unmarshal(result["backends"], &engines); err != nil || len(engines) != 1 {
				t.Fatalf("options: %s", result["backends"])
			}
			if cookie == viewer {
				for key := range engines[0] {
					if key != "name" && key != "preparing" && key != "label" && key != "platform" { // what the New device dialog names, not engine internals
						t.Fatalf("viewer options disclosed %q: %s", key, result["backends"])
					}
				}
				if len(result) != 1 || string(engines[0]["name"]) != `"fake"` {
					t.Fatalf("viewer options: %+v", result)
				}
			}
			if got := string(engines[0]["preparing"]); got != want {
				t.Fatalf("option preparing = %s, want %s", got, want)
			}
			// Devices' ready list carries it too: a viewer's page is not just empty while the engine is prepared
			var ready []map[string]json.RawMessage
			if err := json.Unmarshal(read(cookie, "/api/options?ready=1")["backends"], &ready); err != nil || len(ready) != 1 || string(ready[0]["preparing"]) != want {
				t.Fatalf("ready options preparing = %s, want %s (%v)", ready, want, err)
			}
			if got := string(read(cookie, "/api/sessions/"+x.ID)["preparing"]); got != want {
				t.Fatalf("session preparing = %s, want %s", got, want)
			}
		}
		read(f.cookie, "/api/engines/fake/pretranslation")
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.probes != probes {
			t.Fatalf("engine probes = %d, want %d", g.probes, probes)
		}
	}
	const private = "/engine/cache/another-device"
	g.set(backend.Pretranslation{State: "running", ChunksDone: 330, ChunksTotal: 597, Message: private, Mark: private})
	check(`{"state":"running","chunks_done":330,"chunks_total":597}`, 1)
	// The hub can retain stale inventory counts beside the final progress of a completed run.
	g.set(backend.Pretranslation{State: "idle", ChunksDone: 597, ChunksTotal: 597, UpToDate: 595, Total: 597, Stale: 2})
	f.Manager.InvalidatePretranslation("fake")
	check("", 2)
	// a few stale chunks on an idle engine are x86sim's own refresh after a simulator stopped: no notice (1-6 of 1421
	// stayed stale for minutes on the Windows 11 test PC, 12 Dec 2026)
	g.set(backend.Pretranslation{State: "idle", UpToDate: 1415, Total: 1421, Stale: 6})
	f.Manager.InvalidatePretranslation("fake")
	check("", 3)
	// stale chunks are x86sim refreshing what its running phones grew, also while it updates them: no notice
	// (x86sim 0.13.2 kept 108-109 of 1730 stale with two pool phones up, Windows 11 test PC, 13 Dec 2026)
	g.set(backend.Pretranslation{State: "running", ChunksDone: 40, ChunksTotal: 109, UpToDate: 1621, Total: 1730, Stale: 109})
	f.Manager.InvalidatePretranslation("fake")
	check("", 4)
	g.set(backend.Pretranslation{State: "idle", UpToDate: 596, Total: 597, Missing: 1})
	f.Manager.InvalidatePretranslation("fake")
	check(`{"state":"idle","chunks_done":596,"chunks_total":597}`, 5)
	g.set(backend.Pretranslation{State: "paused", ChunksDone: -1, ChunksTotal: 597})
	f.Manager.InvalidatePretranslation("fake")
	check(`{"state":"paused","chunks_done":0,"chunks_total":0}`, 6)
	g.mu.Lock()
	g.preErr = errors.New(private)
	g.mu.Unlock()
	f.Manager.InvalidatePretranslation("fake")
	check("", 7)
	f.Manager.InvalidatePretranslation("fake")
	check("", 8)
	log, err := os.ReadFile(filepath.Join(logs, "graftdeck.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	// Graftdeck's own log (installation admins) says why, once per outage, so the cause can be found (12 Dec 2026: a
	// warning without the error left an install-time failure unexplained); the answers above never carry it.
	if got := bytes.Count(log, []byte(`"event":"pretranslation.status"`)); got != 1 || !bytes.Contains(log, []byte(private)) {
		t.Fatalf("pre-translation outage log count = %d, error logged = %t", got, bytes.Contains(log, []byte(private)))
	}
}

type pooledEngine struct {
	*fake
	status func(context.Context) (backend.PoolStatus, error)
}

func (*pooledEngine) StartPool(context.Context) {}
func (b *pooledEngine) PoolStatus(ctx context.Context) (backend.PoolStatus, error) {
	return b.status(ctx)
}

func TestEnginePoolOverview(t *testing.T) {
	f := fixture(t)
	_, viewer := f.member(t, identity.Viewer)
	const path = "/api/engines/fake/overview"
	read := func(cookie string) map[string]json.RawMessage {
		t.Helper()
		w := f.call("GET", path, cookie, "")
		var got map[string]json.RawMessage
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil {
			t.Fatalf("overview: %d %s", w.Code, w.Body)
		}
		return got
	}
	if got := read(viewer); len(got) != 1 || got["name"] == nil {
		t.Fatalf("viewer overview of engine without a pool: %s", got)
	}
	var logs bytes.Buffer
	f.log = slog.New(slog.NewJSONHandler(&logs, nil))
	want := backend.PoolStatus{Size: 2, Ready: 1, Leased: 1, Filling: 1, Model: "iPhone 17 Pro", Runtime: "iOS 27.2", Note: "Waiting for memory"}
	var calls int
	var err error
	f.Manager.Backends["fake"] = &pooledEngine{fake: &fake{}, status: func(ctx context.Context) (backend.PoolStatus, error) {
		calls++
		deadline, ok := ctx.Deadline()
		if remaining := time.Until(deadline); !ok || remaining > 3*time.Second || remaining <= 0 {
			t.Errorf("pool deadline: %v, remaining %v", ok, remaining)
		}
		return want, err
	}}
	got := read(viewer)
	var status backend.PoolStatus
	if len(got) != 2 || json.Unmarshal(got["pool"], &status) != nil || status != want {
		t.Fatalf("viewer should see only the pool and engine name: %s", got)
	}
	options := f.call("GET", "/api/options", f.cookie, "")
	if options.Code != http.StatusOK || !strings.Contains(options.Body.String(), `"pool":{"size":2,"ready":1`) {
		t.Fatalf("simulator options: %d %s", options.Code, options.Body)
	}
	if got := read(f.cookie); got["pool"] == nil || got["devices"] == nil || calls != 1 {
		t.Fatalf("admin overview should reuse the options and viewer cache: calls=%d %s", calls, got)
	}
	readExpired := func(cookie string) map[string]json.RawMessage {
		f.PoolStatusTTL = time.Nanosecond
		defer func() { f.PoolStatusTTL = 0 }()
		return read(cookie)
	}
	err = errors.New("engine failed with private command output")
	if got := readExpired(f.cookie); got["pool"] != nil || got["pool_off"] != nil || calls != 2 {
		t.Fatalf("error should hide the expired pool: calls=%d %s", calls, got)
	}
	read(viewer)
	if calls != 2 {
		t.Fatalf("error result was not cached: calls=%d", calls)
	}
	readExpired(viewer)
	if calls != 3 || strings.Count(logs.String(), `"event":"pool.status"`) != 1 || strings.Contains(logs.String(), "private command output") {
		t.Fatalf("repeated error should be logged once without engine output: calls=%d %s", calls, &logs)
	}
	want, err = backend.PoolStatus{}, nil
	if got := readExpired(f.cookie); got["pool"] != nil || string(got["pool_off"]) != "true" {
		t.Fatalf("admin disabled pool: %s", got)
	}
	if got := read(viewer); len(got) != 1 {
		t.Fatalf("viewer disabled pool: %s", got)
	}
}

// An install that waits for the engine's pre-translation says so on the session's steps.
func TestSessionStepsCarryTheEnginesNotes(t *testing.T) {
	e := newEnv(t)
	g := withEngine(e)
	g.set(backend.Pretranslation{State: "running", ChunksDone: 6, ChunksTotal: 10, Mark: "m", Actions: []string{"stop"}})
	// through the real route: a session whose run waits in its install
	hold := make(chan struct{})
	g.installHold = hold
	code, b := e.do(t, "POST", "/api/sessions", map[string]any{"project": "HelloWorld", "run": true})
	var j job
	json.Unmarshal(b, &j)
	if code != 202 {
		t.Fatalf("%d %s", code, b)
	}
	got := e.eventually(t, "/api/sessions/"+j.Session, func(m map[string]any) bool {
		steps, _ := m["progress"].([]any)
		return len(steps) == 5 && steps[3].(map[string]any)["state"] == "now"
	})
	steps := got["progress"].([]any)
	inst := steps[3].(map[string]any)
	if inst["id"] != "install" || !strings.Contains(inst["note"].(string), "pre-translating (6 of 10 parts)") {
		t.Fatalf("install step: %+v", inst)
	}
	if steps[0].(map[string]any)["state"] != "done" || steps[2].(map[string]any)["state"] != "done" || steps[4].(map[string]any)["state"] != "todo" {
		t.Fatalf("steps: %+v", steps)
	}
	close(hold)
	if e.waitJob(t, j.ID).State != "done" {
		t.Fatal("the run did not finish")
	}
	got = e.eventually(t, "/api/sessions/"+j.Session, func(m map[string]any) bool {
		steps, _ := m["progress"].([]any)
		return len(steps) == 5 && steps[4].(map[string]any)["state"] == "done"
	})
	for _, s := range got["progress"].([]any) {
		if s.(map[string]any)["note"] != "" {
			t.Fatalf("a finished step keeps a note: %+v", s)
		}
	}
}

// A launch that worked while the app aborted: the job fails with the reason, and the session says so.
func TestRunReportsAnAppThatClosedRightAway(t *testing.T) {
	e := newEnv(t)
	g := withEngine(e)
	e.m.LaunchCheck = time.Millisecond
	g.app = backend.AppState{Installed: true, LastExit: &backend.AppExit{How: "SIGABRT", Reason: "dyld: Library not loaded: /System/Library/Frameworks/MetalFX.framework/MetalFX"}}
	code, b := e.do(t, "POST", "/api/sessions", map[string]any{"project": "HelloWorld", "run": true})
	var j job
	json.Unmarshal(b, &j)
	if code != 202 {
		t.Fatalf("%d %s", code, b)
	}
	done := e.waitJob(t, j.ID)
	if done.State != "failed" || !strings.HasPrefix(done.Err, "The app closed right after it opened: dyld: Library not loaded") {
		t.Fatalf("job: %+v", done)
	}
	got := e.eventually(t, "/api/sessions/"+j.Session, func(m map[string]any) bool { return m["progress"] != nil })
	last := got["progress"].([]any)[4].(map[string]any)
	if last["id"] != "launch" || last["state"] != "failed" || !strings.Contains(last["note"].(string), "MetalFX") {
		t.Fatalf("launch step: %+v", last)
	}
	if st := got["session"].(map[string]any)["stats"].(map[string]any); !strings.Contains(st["crash"].(string), "MetalFX") {
		t.Fatalf("stats: %+v", st)
	}
}

func TestThumbnailOfASessionsDevice(t *testing.T) {
	e := newEnv(t)
	sess, err := e.m.Up(context.Background(), store.Actor{Kind: "human", Name: "Owner", Org: e.org, Owner: "user:x"}, "", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	// an engine without pictures: 404, not an error page
	if code, _ := e.do(t, "GET", "/api/sessions/"+sess.ID+"/thumb", nil); code != 404 {
		t.Fatalf("no thumbnailer: %d", code)
	}
	g := withEngine(e)
	get := func(c *http.Cookie) (int, string, []byte) {
		req, _ := http.NewRequest("GET", e.srv.URL+"/api/sessions/"+sess.ID+"/thumb", nil)
		if c != nil {
			req.AddCookie(c)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var buf [64]byte
		n, _ := resp.Body.Read(buf[:])
		return resp.StatusCode, resp.Header.Get("Content-Type"), buf[:n]
	}
	code, ct, body := get(e.owner)
	if code != 200 || ct != "image/jpeg" || !strings.HasPrefix(string(body), "\xff\xd8 ") {
		t.Fatalf("thumb: %d %q %q", code, ct, body)
	}
	for i := 0; i < 5; i++ { // a list polled again and again asks the engine once in a few seconds
		get(e.owner)
	}
	if g.thumbs != 1 {
		t.Fatalf("the engine was asked %d times", g.thumbs)
	}
	// a viewer of the organization may look; a visitor may not; a closed session has no picture
	viewer := e.member(t, "viewer@example.com", "viewer")
	if code, _, _ := get(viewer); code != 200 {
		t.Fatalf("viewer: %d", code)
	}
	if code, _, _ := get(nil); code != 401 {
		t.Fatalf("signed out: %d", code)
	}
	if err := e.m.Down(context.Background(), store.Actor{Kind: "human", Name: "Owner"}, sess.ID, "test"); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := get(e.owner); code != 404 {
		t.Fatalf("closed: %d", code)
	}
}

type pooledThumbnailEngine struct {
	*fake
	frame string
}

func (*pooledThumbnailEngine) Create(context.Context, string, backend.Target) (backend.Device, error) {
	return backend.Device{ID: "gdprobe-1"}, nil
}

func (*pooledThumbnailEngine) ReusesDeviceName(string) bool { return true }

func (b *pooledThumbnailEngine) Thumbnail(context.Context, backend.Device) ([]byte, bool, error) {
	return []byte(b.frame), true, nil
}

func TestThumbnailCacheIsolatedAcrossPoolLeases(t *testing.T) {
	f := fixture(t)
	b := &pooledThumbnailEngine{fake: &fake{}, frame: "first tenant's frame"}
	f.Manager.Backends["fake"] = b
	firstUser, firstCookie := f.member(t, identity.Developer)
	firstActor := store.Actor{Kind: "human", Org: f.org, Owner: "user:" + firstUser.ID}
	other, err := f.Identity.CreateUser("other@example.org", "Other", "another good password")
	if err != nil {
		t.Fatal(err)
	}
	org, err := f.Identity.CreateOrg("Other Team", other.ID)
	if err != nil {
		t.Fatal(err)
	}
	otherCookie, err := f.Identity.StartSession(other.ID, org.ID, "", "")
	if err != nil {
		t.Fatal(err)
	}
	open := func(actor store.Actor) string {
		t.Helper()
		x, err := f.Manager.Up(t.Context(), actor, "fake", backend.Target{}, "")
		if err != nil {
			t.Fatal(err)
		}
		return x.ID
	}
	path := func(id string) string { return "/api/sessions/" + id + "/thumb" }
	first := open(firstActor)
	if w := f.call("GET", path(first), firstCookie, ""); w.Code != 200 || w.Body.String() != b.frame {
		t.Fatalf("first lease: %d %q", w.Code, w.Body.String())
	}
	if err := f.Manager.Down(t.Context(), firstActor, first, "test"); err != nil {
		t.Fatal(err)
	}
	b.frame = "second tenant's frame"
	second := open(store.Actor{Kind: "human", Org: org.ID, Owner: "user:" + other.ID})
	if w := f.call("GET", path(second), otherCookie, ""); w.Code != 200 || w.Body.String() != b.frame || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("second lease: %d %q", w.Code, w.Body.String())
	}
	if w := f.call("GET", path(first), firstCookie, ""); w.Code != 404 {
		t.Fatalf("closed lease: %d %q", w.Code, w.Body.String())
	}
	if w := f.call("GET", path(second), firstCookie, ""); w.Code != 404 {
		t.Fatalf("another organization's lease: %d %q", w.Code, w.Body.String())
	}
}

func TestEngineOverviewOnOneScreen(t *testing.T) {
	e := newEnv(t)
	withEngine(e)
	sess, err := e.m.Up(context.Background(), store.Actor{Kind: "human", Name: "Owner", Org: e.org, Owner: "user:x"}, "", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	e.m.Store.Update(sess.ID, func(x *store.Session) error { x.Endpoints["device"] = "sim-1"; return nil })
	slow.forget("health/")
	slow.forget("toolchain/")
	slow.forget("device-details/")
	slow.forget("capacity/")
	m := e.eventually(t, "/api/engines/fake/overview", func(m map[string]any) bool {
		h, _ := m["health"].(map[string]any)
		tc, _ := m["toolchain"].(map[string]any)
		d, _ := m["devices"].(map[string]any)
		c, _ := m["capacity"].(map[string]any)
		l, _ := d["list"].([]any)
		return h["ok"] == true && tc["xcode"] != nil && len(l) == 2 && c["value"] != nil
	})
	if m["name"] != "fake" || m["default"] != true {
		t.Fatalf("head: %+v", m)
	}
	tc := m["toolchain"].(map[string]any)
	probs := tc["problems"].([]any)
	if tc["xcode"] != "Xcode 27.2 (27B52)" || len(probs) != 1 || probs[0].(map[string]any)["fix"] != "pass a GPU through" || len(tc["checks"].([]any)) != 2 {
		t.Fatalf("toolchain: %+v", tc)
	}
	if h := m["host"].(map[string]any); h["cpus"] != float64(6) || h["os"] != "Ubuntu 24.04" {
		t.Fatalf("host: %+v", h)
	}
	devs := m["devices"].(map[string]any)["list"].([]any)
	first := devs[0].(map[string]any)
	if d := first["device"].(map[string]any); d["id"] != "sim-1" || d["home"] != true || d["memory_mb"] != float64(4000) {
		t.Fatalf("device: %+v", d)
	}
	if s := first["session"].(map[string]any); s["id"] != sess.ID {
		t.Fatalf("the device's session: %+v", first)
	}
	if devs[1].(map[string]any)["session"] != nil {
		t.Fatalf("a free device has a session: %+v", devs[1])
	}
	if c := m["capacity"].(map[string]any)["value"].(map[string]any); c["can_start"] != true || c["room_for"] != float64(3) || c["device_cost_mb"] != float64(1500) {
		t.Fatalf("capacity: %+v", c)
	}
	if p := m["pretranslation"].(map[string]any); p["supported"] != true || p["state"] != "idle" {
		t.Fatalf("pretranslation: %+v", p)
	}
	if code, _ := e.do(t, "GET", "/api/engines/nope/overview", nil); code == 200 {
		t.Fatal("an engine that does not exist has an overview")
	}
}

// An engine without these features says so instead of failing (xnulinux has no pre-translation).
func TestEngineWithoutTheFeaturesAnswersUnsupported(t *testing.T) {
	e := newEnv(t)
	code, b := e.do(t, "GET", "/api/engines/fake/pretranslation", nil)
	if code != 200 || strings.TrimSpace(string(b)) != `{"supported":false}` {
		t.Fatalf("%d %s", code, b)
	}
	if code, _ := e.do(t, "POST", "/api/engines/fake/pretranslation/stop", nil); code != 501 {
		t.Fatalf("action on an engine without it: %d", code)
	}
	slow.forget("health/")
	m := e.eventually(t, "/api/engines/fake/overview", func(m map[string]any) bool { h, _ := m["health"].(map[string]any); return h["ok"] == true })
	if p := m["pretranslation"].(map[string]any); p["supported"] != false {
		t.Fatalf("%+v", p)
	}
	if _, has := m["capacity"]; has {
		t.Fatalf("capacity of an engine that reports none: %+v", m["capacity"])
	}
	if l := m["devices"].(map[string]any)["list"]; l == nil {
		t.Fatalf("devices: %+v", m["devices"])
	}
}

type labeledAndroidEngine struct{ *fake }

func (labeledAndroidEngine) Toolchain(context.Context) (backend.ToolchainInfo, error) {
	return backend.ToolchainInfo{Runtimes: []backend.Runtime{{Name: "Android", Build: "aosp-android-latest-release/aosp_cf_x86_64_only_phone-userdebug",
		Label: "Android 17 · security patch 2026-12-05"}}}, nil
}
func (labeledAndroidEngine) ModelNotes() map[string]string {
	return map[string]string{"Phone": "the image's default size"}
}

// New device names the Android release people know, not the image's build path, and says each model's screen size.
func TestOptionsNameTheAndroidReleaseAndModelSizes(t *testing.T) {
	f := fixture(t)
	f.Manager.Backends["droid-options"] = labeledAndroidEngine{&fake{}}
	deadline := time.Now().Add(2 * time.Second)
	for {
		var response struct {
			Backends []struct {
				Name            string
				RuntimeNote     string            `json:"runtime_note"`
				RuntimeChecking bool              `json:"runtime_checking"`
				ModelNotes      map[string]string `json:"model_notes"`
			}
		}
		w := f.call("GET", "/api/options", f.cookie, "")
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil {
			t.Fatalf("options: %d %s", w.Code, w.Body)
		}
		for _, b := range response.Backends {
			if b.Name != "droid-options" || b.RuntimeChecking {
				continue
			}
			if b.RuntimeNote != "Android 17 · security patch 2026-12-05" || b.ModelNotes["Phone"] != "the image's default size" {
				t.Fatalf("android options: %+v", b)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("runtime check did not finish: %s", w.Body)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
