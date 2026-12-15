package backend

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// hubBackend is an x86sim backend whose serve is the given handler and whose CLI is a script printing cli.
func hubBackend(t *testing.T, h http.Handler, cli string) *X86Sim {
	t.Helper()
	dir := t.TempDir()
	tokens := filepath.Join(dir, "serve-tokens.json")
	os.WriteFile(tokens, []byte(`[{"token":"A","role":"control","phone":null}]`), 0o600)
	prev := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = prev })
	url := "http://" + filepath.Base(dir) + ".test"
	http.DefaultTransport = engineTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != strings.TrimPrefix(url, "http://") {
			return prev.RoundTrip(r)
		}
		w := httptest.NewRecorder()
		if r.Header.Get("Authorization") != "Bearer A" {
			http.Error(w, `{"error":"unauthorized"}`, 401)
		} else {
			h.ServeHTTP(w, r)
		}
		return w.Result(), nil
	})
	script := filepath.Join(dir, "x86sim")
	os.WriteFile(script, []byte("#!/bin/bash\n"+cli+"\n"), 0o755)
	x := NewX86Sim([]string{script}, []string{"bash", "-c"}, filepath.Join(dir, "ws"), time.Minute)
	x.ShellBin = script
	x.Serve = &X86SimServe{URL: url, TokensFile: tokens}
	return x
}

// what x86sim 0.12.6 printed for WUW TV's device build on 11 Dec 2026 (it aborted at launch)
const appStateCrashed = `{"schema":1,"phone":"s1","apps":[{"bundle_id":"com.wuwtv.dev","name":"WUW TV DEV","installed":true,"running":false,
 "last_exit":{"when":"2026-12-11 17:17:19.462457","how":"SIGABRT","line":"… exited due to SIGABRT, ran for 12561ms",
 "reason":"dyld: Library not loaded: /System/Library/Frameworks/MetalFX.framework/MetalFX"}}],"locked":false}`

func TestAppStateTellsACrashFromARunningApp(t *testing.T) {
	st, err := parseAppState([]byte(appStateCrashed), "com.wuwtv.dev")
	if err != nil || st.Running || !st.Installed || st.LastExit == nil || st.LastExit.How != "SIGABRT" ||
		st.LastExit.Reason != "dyld: Library not loaded: /System/Library/Frameworks/MetalFX.framework/MetalFX" {
		t.Fatalf("crashed: %+v %v", st, err)
	}
	st, err = parseAppState([]byte(`warming up
{"schema":1,"apps":[{"bundle_id":"a.b","installed":true,"running":true,"pid":7}]}`), "a.b")
	if err != nil || !st.Running || st.LastExit != nil {
		t.Fatalf("running: %+v %v", st, err)
	}
	// an app x86sim does not know: neither installed nor running
	if st, err := parseAppState([]byte(`{"schema":1,"apps":[]}`), "a.b"); err != nil || st.Installed || st.Running {
		t.Fatalf("unknown app: %+v %v", st, err)
	}
	if _, err := parseAppState([]byte("x86sim: no such phone"), "a.b"); err == nil {
		t.Fatal("no JSON was read as a state")
	}
	// through the CLI: the phone and the bundle id reach x86sim, shell syntax in either is refused before it runs
	x := hubBackend(t, http.NotFoundHandler(), `[ "$1 $2 $3 $4 $5" = "--phone s1 app-state com.wuwtv.dev --json" ] || { echo "bad args: $*"; exit 2; }
cat <<'JSON'
`+appStateCrashed+`
JSON`)
	st, err = x.AppState(context.Background(), Device{ID: "s1"}, "com.wuwtv.dev")
	if err != nil || st.Running || st.LastExit == nil {
		t.Fatalf("cli: %+v %v", st, err)
	}
	for _, bad := range [][2]string{{"s1", "a.b; rm -rf /"}, {"s1 $(id)", "a.b"}} {
		if _, err := x.AppState(context.Background(), Device{ID: bad[0]}, bad[1]); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

// x86sim 0.13.3 lists SpringBoard as foreground beside the app a person opened (Windows test PC, 14 Dec 2026).
const appStateFront = `{"schema":1,"phone":"s1","apps":[
 {"bundle_id":"com.apple.springboard","installed":true,"running":true,"processes":[{"pid":76,"host_pid":1076,"state":"foreground","cpu_pct":1,"memory_mb":80,"uptime_ms":1}]},
 {"bundle_id":"com.apple.mobilesafari","name":"Safari","installed":true,"running":true,"processes":[{"pid":120,"host_pid":1120,"state":"suspended","cpu_pct":0,"memory_mb":40,"uptime_ms":1}]},
 {"bundle_id":"com.wuwtv.dev","name":"WUW TV DEV","installed":true,"running":true,"processes":[{"pid":9160,"host_pid":19160,"state":"foreground (inactive)","cpu_pct":3,"memory_mb":300,"uptime_ms":1}]}],"locked":false}`

func TestForegroundAppIsTheAppInFrontNotSpringBoard(t *testing.T) {
	app, err := parseForegroundApp([]byte(appStateFront))
	if err != nil || app != (ForegroundApp{ID: "com.wuwtv.dev", PID: 9160, Name: "WUW TV DEV"}) {
		t.Fatalf("front app: %+v %v", app, err)
	}
	// only SpringBoard in front (and an app in the background): the home screen, no app
	home := `{"schema":1,"apps":[{"bundle_id":"com.apple.springboard","running":true,"processes":[{"pid":76,"state":"foreground"}]},
 {"bundle_id":"lab.x","running":true,"processes":[{"pid":7,"state":"background"}]}]}`
	if app, err := parseForegroundApp([]byte(home)); err != nil || app != (ForegroundApp{}) {
		t.Fatalf("home screen: %+v %v", app, err)
	}
	// a system process x86sim marks as such is never the app in front
	sys := `{"schema":1,"apps":[{"bundle_id":"com.apple.backboardd","system":true,"running":true,"processes":[{"pid":5,"state":"foreground"}]}]}`
	if app, err := parseForegroundApp([]byte(sys)); err != nil || app.ID != "" {
		t.Fatalf("system process: %+v %v", app, err)
	}
	if _, err := parseForegroundApp([]byte("x86sim: no such phone")); err == nil {
		t.Fatal("no JSON was read as a front app")
	}
	// through the CLI: every running app is asked for (no bundle id), on the session's phone
	x := hubBackend(t, http.NotFoundHandler(), `[ "$*" = "--phone s1 app-state --json" ] || { echo "bad args: $*"; exit 2; }
cat <<'JSON'
`+appStateFront+`
JSON`)
	if app, err := x.ForegroundApp(context.Background(), Device{ID: "s1"}); err != nil || app.ID != "com.wuwtv.dev" || app.PID != 9160 {
		t.Fatalf("cli: %+v %v", app, err)
	}
	if _, err := x.ForegroundApp(context.Background(), Device{ID: "s1 $(id)"}); err == nil {
		t.Error("accepted a device id with shell syntax")
	}
}

func TestThumbnailOfARunningDeviceOnly(t *testing.T) {
	jpeg := []byte("\xff\xd8\xff\xe0 picture")
	x := hubBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/phones/on/thumb.jpg":
			w.Header().Set("Content-Type", "image/jpeg")
			w.Write(jpeg)
		case "/api/phones/off/thumb.jpg": // what x86sim answers for a device that is off
			w.Header().Set("Content-Type", "image/jpeg")
			w.WriteHeader(204)
		case "/api/phones/broken/thumb.jpg":
			http.Error(w, `{"error":"boom"}`, 500)
		default:
			http.NotFound(w, r)
		}
	}), "")
	ctx := context.Background()
	if b, ok, err := x.Thumbnail(ctx, Device{ID: "on"}); err != nil || !ok || string(b) != string(jpeg) {
		t.Fatalf("on: %q %v %v", b, ok, err)
	}
	for _, id := range []string{"off", "gone"} {
		if b, ok, err := x.Thumbnail(ctx, Device{ID: id}); err != nil || ok || b != nil {
			t.Fatalf("%s: %q %v %v", id, b, ok, err)
		}
	}
	if _, _, err := x.Thumbnail(ctx, Device{ID: "broken"}); err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("broken: %v", err)
	}
	if _, _, err := x.Thumbnail(ctx, Device{ID: "../../api/hub/aot"}); err == nil {
		t.Fatal("a path as a device")
	}
}

// /api/hub/aot/ as the lab engine answered it (the 250-entry chunk list left out); idle after a run of 21 chunks
const aotIdle = `{"auto":true,"building":false,"built":true,"checking":false,"cores":3,"max_cores":6,"message":"","paused":false,"external":null,"scope":"hot",
 "progress":{"blocks":2451853,"chunks_done":21,"chunks_skipped":238,"chunks_total":21,"current":[],"elapsed_ms":43069,"eta_ms":0,"failed":[],
  "mb_written":645.8511590957642,"message":"image c54a.aot (1512 MB code, 18 chunks)","pid":164034,"schema":1,"state":"done","updated":1797009422,"workers":2},
 "status":{"total":250,"up_to_date":248,"stale":1,"missing":1,"failed":0}}`

func aotRunning(pid string) string {
	return `{"auto":true,"building":true,"cores":3,"max_cores":6,"paused":false,"external":null,
 "progress":{"blocks":70702,"chunks_done":6,"chunks_total":10,"elapsed_ms":25000,"eta_ms":90000,"mb_written":21.0,"pid":` + pid + `,"state":"translating","updated":1797007500,"workers":3},
 "status":{"total":250,"up_to_date":240,"stale":10,"missing":0}}`
}

const standaloneAOTPhone = `{"phones":[{"name":"standalone","model":"iPhone 17 Pro","os":"27.3","state":"off"}]}`

func TestPretranslationStatus(t *testing.T) {
	var body atomic.Value
	body.Store(aotIdle)
	x := hubBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/phones":
			w.Write([]byte(standaloneAOTPhone))
		case "/api/hub/aot/":
			w.Write([]byte(body.Load().(string)))
		default:
			http.NotFound(w, r)
		}
	}), "")
	ctx := context.Background()
	p, err := x.Pretranslation(ctx)
	if err != nil || p.State != "idle" || !p.Auto || p.Total != 250 || p.UpToDate != 248 || p.Stale != 1 || p.Missing != 1 ||
		p.ChunksDone != 21 || p.ChunksTotal != 21 || p.ElapsedMS != 43069 || p.Cores != 3 || p.MaxCores != 6 ||
		p.Updated.Unix() != 1797009422 || len(p.Actions) != 1 || p.Actions[0] != "start" || p.Workers != 0 {
		t.Fatalf("idle: %+v %v", p, err)
	}
	body.Store(aotRunning("4242"))
	r, err := x.Pretranslation(ctx)
	if err != nil || r.State != "running" || r.ChunksDone != 6 || r.ChunksTotal != 10 || r.EtaMS != 90000 || r.Workers != 3 ||
		len(r.Actions) != 1 || r.Actions[0] != "stop" || r.Mark == "" || r.Mark == p.Mark {
		t.Fatalf("running: %+v %v", r, err)
	}
	// the same numbers give the same mark (a stuck run), more blocks a new one
	again, _ := x.Pretranslation(ctx)
	body.Store(strings.Replace(aotRunning("4242"), `"blocks":70702`, `"blocks":70999`, 1))
	moved, _ := x.Pretranslation(ctx)
	if again.Mark != r.Mark || moved.Mark == r.Mark {
		t.Fatalf("marks: %q %q %q", r.Mark, again.Mark, moved.Mark)
	}
	// a run started outside the hub counts as running; a paused one offers nothing
	body.Store(`{"building":false,"external":{"pid":9},"progress":{"pid":9,"chunks_done":1,"chunks_total":4}}`)
	if e, _ := x.Pretranslation(ctx); e.State != "running" {
		t.Fatalf("external: %+v", e)
	}
	body.Store(`{"building":true,"paused":true,"progress":{"pid":9}}`)
	if e, _ := x.Pretranslation(ctx); e.State != "paused" || len(e.Actions) != 0 {
		t.Fatalf("paused: %+v", e)
	}
}

func TestPretranslationStopKillsOnlyThePretranslation(t *testing.T) {
	// a process that looks like x86sim's run, and one that does not
	run := exec.Command("bash", "-c", `exec -a "x86sim aot --jc /cache update" sleep 60`)
	other := exec.Command("sleep", "60")
	for _, c := range []*exec.Cmd{run, other} {
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		c := c
		t.Cleanup(func() { c.Process.Kill(); c.Wait() })
	}
	var body atomic.Value
	x := hubBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(body.Load().(string))) }), "")
	// Stub process inspection and keep the real processes so the test still verifies which one receives TERM.
	bin := filepath.Dir(x.ShellBin)
	writePoolFile(t, filepath.Join(bin, "ps"), `#!/bin/sh
test "$1 $2 $3" = '-o args= -p' && kill -0 "$4" 2>/dev/null || exit 1
case "$4" in
  `+strconv.Itoa(run.Process.Pid)+`) echo 'x86sim aot --jc /cache update' ;;
  `+strconv.Itoa(other.Process.Pid)+`) echo 'sleep 60' ;;
esac
`, 0o700)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx := context.Background()
	body.Store(aotIdle)
	if err := x.PretranslationAction(ctx, "stop"); err == nil || !strings.Contains(err.Error(), "no pre-translation is running") {
		t.Fatalf("stop while idle: %v", err)
	}
	body.Store(aotRunning(strconv.Itoa(other.Process.Pid)))
	if err := x.PretranslationAction(ctx, "stop"); err == nil || !strings.Contains(err.Error(), "is not a pre-translation") {
		t.Fatalf("a pid that is something else: %v", err)
	}
	if other.ProcessState != nil || exec.Command("kill", "-0", strconv.Itoa(other.Process.Pid)).Run() != nil {
		t.Fatal("the other process was touched")
	}
	body.Store(aotRunning(strconv.Itoa(run.Process.Pid)))
	if err := x.PretranslationAction(ctx, "stop"); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { run.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the run was not stopped")
	}
	// already gone: nothing to do, no error
	if err := x.PretranslationAction(ctx, "stop"); err != nil {
		t.Fatalf("a run that ended meanwhile: %v", err)
	}
	if err := x.PretranslationAction(ctx, "pause"); err == nil {
		t.Fatal("an action x86sim was never seen to take")
	}
}

func TestPretranslationStartRunsTheUpdateAndReportsOneThatFails(t *testing.T) {
	var body atomic.Value
	body.Store(aotIdle)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/phones" {
			w.Write([]byte(standaloneAOTPhone))
			return
		}
		w.Write([]byte(body.Load().(string)))
	})
	// the fake x86sim records its arguments; "aot update" ends at once (nothing to do)
	x := hubBackend(t, h, `echo "$*" >> "$(dirname "$0")/calls"; echo "Nothing to do"`)
	ctx := context.Background()
	if err := x.PretranslationAction(ctx, "start"); err != nil {
		t.Fatal(err)
	}
	calls, _ := os.ReadFile(filepath.Join(filepath.Dir(x.ShellBin), "calls"))
	if strings.TrimSpace(string(calls)) != "aot update --device standalone" {
		t.Fatalf("x86sim was called with %q", calls)
	}
	if out, _ := os.ReadFile(filepath.Join(x.Workspace, ".pretranslation.log")); !strings.Contains(string(out), "Nothing to do") {
		t.Fatalf("the run's output was not kept: %q", out)
	}
	// one that fails at once says why
	bad := hubBackend(t, h, `echo "x86sim-aot: the translator is not installed"; exit 4`)
	if err := bad.PretranslationAction(ctx, "start"); err == nil || !strings.Contains(err.Error(), "translator is not installed") {
		t.Fatalf("a failing start: %v", err)
	}
	body.Store(aotRunning("1"))
	if err := x.PretranslationAction(ctx, "start"); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("a second run: %v", err)
	}
}

func TestPretranslationWaitsForPoolThenUsesItsTemplate(t *testing.T) {
	x := hubBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/hub/aot/" {
			t.Errorf("unexpected request for %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(aotIdle))
	}), `printf '%s\n' "$*" >> "$(dirname "$0")/calls"
[ "$*" = 'aot update --device gdprobe-template' ] || exit 4`)
	f := fakeX86SimPool(t)
	f.Serve, f.ShellBin = x.Serve, x.ShellBin
	ctx := t.Context()
	if p, err := f.Pretranslation(ctx); err != nil || p.Message != "waiting for the iPhone pool" || len(p.Actions) != 0 || p.Device != "" {
		t.Fatalf("empty pool: %+v, %v", p, err)
	}
	if err := f.PretranslationAction(ctx, "start"); err == nil || err.Error() != "waiting for the iPhone pool" {
		t.Fatalf("start with no device: %v", err)
	}
	callFile := filepath.Join(filepath.Dir(x.ShellBin), "calls")
	if _, err := os.Stat(callFile); !os.IsNotExist(err) {
		t.Fatalf("called AOT before any device existed: %v", err)
	}
	f.write(t, "status", strings.Replace(emptyProbePool, `"template":null`, `"template":"gdprobe-template"`, 1))
	if p, err := f.Pretranslation(ctx); err != nil || p.Device != "gdprobe-template" || len(p.Actions) != 1 || p.Actions[0] != "start" {
		t.Fatalf("template created: %+v, %v", p, err)
	}
	if err := f.PretranslationAction(ctx, "start"); err != nil {
		t.Fatal(err)
	}
	if calls, err := os.ReadFile(callFile); err != nil || string(calls) != "aot update --device gdprobe-template\n" {
		t.Fatalf("AOT calls: %q, %v", calls, err)
	}
}

func TestDeviceDetailsAndCapacity(t *testing.T) {
	x := hubBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/phones":
			w.Write([]byte(`{"phones":[{"name":"g1","model":"iPhone 17 Pro","os":"iOS 27.2","build":"24B8117","state":"off","home":false,"hold":null,"cpu_pct":0,"memory_mb":0},
 {"name":"s1","model":"iPhone 18 Pro Max","os":"iOS 27.2","build":"24B8117","state":"running","home":true,"hold":null,"cpu_pct":15,"memory_mb":4800.5,"gpu":{"name":"CPU (llvmpipe)"},"needs_restart":true},
 {"name":"s2","model":"iPhone 17","os":"iOS 27.2","state":"starting","home":false,"hold":{"reason":"waiting for 3072 MB free"}}]}`))
		case "/api/limits":
			w.Write([]byte(`{"owner":true,"status":{"can_boot":false,"held":[],"reasons":["load 13.2 is over 12"],"waiting":["s2"],"limits":{"max_devices":0,"max_load":12.0,"min_free_mb":3072},
 "usage":{"devices":1,"load1":13.2,"mem_available_mb":8706,"nproc":6,"running":["s1"],"starting":["s2"]}}}`))
		case "/api/hub/pools":
			w.Write([]byte(`[{"busy":false,"cost_mb":1500.0,"free":0,"room_for":3,"members":[]}]`))
		default:
			http.NotFound(w, r)
		}
	}), "")
	ctx := context.Background()
	ds, err := x.DeviceDetails(ctx)
	if err != nil || len(ds) != 3 {
		t.Fatalf("%+v %v", ds, err)
	}
	if ds[0].Running || ds[0].Home || ds[0].Build != "24B8117" {
		t.Fatalf("off: %+v", ds[0])
	}
	if !ds[1].Running || !ds[1].Home || !ds[1].NeedsRestart || ds[1].MemoryMB != 4800.5 || ds[1].GPU != "CPU (llvmpipe)" {
		t.Fatalf("running: %+v", ds[1])
	}
	if ds[2].Home || ds[2].Waiting != "waiting for 3072 MB free" {
		t.Fatalf("held: %+v", ds[2])
	}
	c, err := x.Capacity(ctx)
	if err != nil || c.CanStart || len(c.Reasons) != 1 || c.Reasons[0] != "load 13.2 is over 12" || c.Running != 1 || c.Starting != 1 || c.Waiting != 1 ||
		c.RoomFor == nil || *c.RoomFor != 3 || c.DeviceCostMB != 1500 || c.MemAvailableMB != 8706 || c.MinFreeMB != 3072 || c.Load != 13.2 || c.MaxLoad != 12 || c.CPUs != 6 {
		t.Fatalf("capacity: %+v %v", c, err)
	}
}
