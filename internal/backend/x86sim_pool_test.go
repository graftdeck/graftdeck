package backend

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/store"
)

const (
	emptyProbePool = `{"schema":1,"pool":"gdprobe","model":"","template":null,"watch_model":"","members":[],"free":0,"limits":{"waiting":[]}}`
	freeProbePool  = `{"schema":1,"pool":"gdprobe","model":"iPhone 17 Pro","template":"gdprobe-template","watch_model":"",
"members":[{"phone":"gdprobe-1","id":"device-a64-gdprobe-1","state":"free","ready":true,"hung":false,"phase":"running",
"memory_mb":3439.0,"holder":null,"holder_pid":null,"expires_in_ms":null,"parked":false,"reset":null,"note":""}],
"free_pairs":0,"free":1,"cost_mb":4067.5,"mem_available_mb":12269.0,"room_for":2,"limits":{"waiting":[]},"ksm":{},"reflink":false}`
	resettingProbePool = `{"schema":1,"pool":"gdprobe","model":"iPhone 17 Pro","template":"gdprobe-template","watch_model":"",
"members":[{"phone":"gdprobe-1","id":"device-a64-gdprobe-1","state":"resetting","ready":false,"phase":"starting",
"note":"released; reset erase"}],"free":0,"limits":{"waiting":[]}}`
	probeUpOutput = `pool: creating gdprobe-template (iPhone 17 Pro)
pool: preparing gdprobe-template: first boot (once; its clones skip it)
pool: gdprobe-1: cloned from gdprobe-template in 5.8 s (full copy: this file system has no reflinks)
pool: booting gdprobe-1 (14785 MB available, ~1500 MB per device)
pool: gdprobe-1: at its home screen
1 of 1 devices of pool gdprobe at their home screen`
)

func leasedProbePool(holder string) string {
	return strings.NewReplacer(
		`"state":"free"`, `"state":"leased"`, `"holder":null`, `"holder":"graftdeck `+holder+`"`,
		`"expires_in_ms":null`, `"expires_in_ms":299000`, `"reset":null`, `"reset":"erase"`, `"free":1`, `"free":0`,
	).Replace(freeProbePool)
}

type poolFixture struct {
	*X86Sim
	dir string
	cfg config.Config
}

func fakeX86SimPool(t *testing.T) *poolFixture {
	t.Helper()
	return fakeX86SimPoolNamed(t, "gdprobe")
}

func fakeX86SimPoolNamed(t *testing.T, name string) *poolFixture {
	t.Helper()
	dir := t.TempDir()
	c := config.Default()
	c.Paths.Home, c.Paths.Sessions = dir, dir
	c.Backend.X86Sim.Pool.Name = name
	c.Backend.X86Sim.Pool.Size = 1
	c.Backend.X86Sim.Pool.OS = "27.2"
	p, _ := c.ResolvedX86SimPool()
	fixtureName := strings.NewReplacer("gdprobe", p.Name)
	bin := filepath.Join(dir, "x86sim")
	writePoolFile(t, bin, fixtureName.Replace(`#!/bin/bash
cd "${0%/*}" || exit 88
{ printf '%s' "$1"; shift_args=("$@"); for arg in "${shift_args[@]:1}"; do printf '|%s' "$arg"; done; printf '\n'; } >> calls
case "$1 $2" in
  "device path") test "$3" = gdprobe-template && printf '%s/device-a64-gdprobe-template\n' "$PWD" ;;
  "device runtimes") cat runtimes ;;
  "gpu list") echo '0 cpu llvmpipe [auto]' ;;
  "--phone gdprobe-template")
    if test "$3" = listapps; then
      # The template is off between refills, and x86sim's listapps needs a running device.
      echo 'x86sim listapps: no answer in 60 s (is the device booted?)' >&2; exit 1
    fi
    test "$3" = fidelity || exit 89
    if test -n "$4"; then
      if test -f fidelity_error; then exit 1; fi
      printf '%s\n' "$4" > fidelity
    fi
    mode=high
    if test -f fidelity; then mode=$(cat fidelity); fi
    printf '%s (screen 1206x2622 at 3x)\n' "$mode" ;;
  "pool status")
    if test -f killed_status; then kill -TERM $$; fi
    if test -f slow_recovery_status && test -f take_committed; then exec sleep 30; fi
    cat status ;;
  "pool take")
    if test -f take_error; then cat take_error >&2; exit 1; fi
    if test -f after_take; then cp after_take status; fi
    if test -f pause_take; then
      touch take_committed
      exec sleep 30
    fi
    cat take_name ;;
  "limits --json") cat limits_status ;;
  "limits cancel")
    test "$3" = native-probe-ticket || exit 89
    if test -f cancel_ticket_error; then exit 1; fi
    if test -f grant_on_cancel; then cp grant_on_cancel status; fi
    printf '{"waiting":[]}\n' > limits_status ;;
  "pool renew") echo 'pool: gdprobe-1 held until 1797060757 (unix time)' ;;
  "pool release")
    cp status "$3-before-release"
    if test -f release_error; then cat release_error >&2; exit 1; fi
    echo 'pool: gdprobe-1 released (reset: erase)'
    if test -f "$3-after-release"; then cp "$3-after-release" status; else cp resetting status; fi ;;
  "pool up")
    cat up_output
    if test -f slow_up; then exec sleep 3; fi
    if test -f needs_down && ! test -f recovered; then echo 'stale pool record' >&2; exit 1; fi
    if test -f up_error; then
      if test -f after_failed_up; then cp after_failed_up status; fi
      cat up_error >&2; exit 1
    fi
    if test -f require_runtime && test "${!#}" != "$(cat require_runtime)"; then
      echo "x86sim pool: no iOS ${!#} runtime for iPhone 17 Pro" >&2; exit 1
    fi
    cp free status ;;
  "pool down") touch recovered; cp empty status ;;
  "device create")
    if test "${!#}" = gdprobe-template; then
      if test -f require_runtime && test "$6" != "$(cat require_runtime)"; then
        echo 'x86sim: device create: --ios one of: 27.3' >&2; exit 1
      fi
      cat template_only > status
    fi ;;
  "device delete"|"--phone gdprobe-1"|"--phone device-a64-gdprobe-1")
    if test "$3" = logs; then echo following; sleep 10; fi
    if test "$3" = listapps; then
      if test -f listapps_slow; then exec sleep 30; fi
      if test -f listapps_new_holder; then cp listapps_new_holder status; fi
      if test -f apps; then cat apps; else echo '{"apps":{}}'; fi
    fi
    if test "$3" = uninstall && test -f uninstall_error; then exit 1; fi
    exit 0 ;;
  *) exit 89 ;;
esac
`), 0o700)
	if err := os.Mkdir(filepath.Join(dir, "device-a64-"+p.Name+"-template"), 0700); err != nil {
		t.Fatal(err)
	}
	x := NewX86Sim([]string{bin}, []string{"bash", "-c"}, dir, time.Minute)
	x.ConfigurePool(c)
	f := &poolFixture{X86Sim: x, dir: dir, cfg: c}
	for name, value := range map[string]string{
		"status": emptyProbePool, "empty": emptyProbePool, "free": freeProbePool, "resetting": resettingProbePool,
		"take_name": "gdprobe-1\n", "up_output": probeUpOutput,
		"template_only": strings.Replace(emptyProbePool, `"template":null`, `"template":"gdprobe-template"`, 1),
		"limits_status": `{"waiting":[]}`,
	} {
		f.write(t, name, fixtureName.Replace(value))
	}
	return f
}

func writePoolFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func (f *poolFixture) write(t *testing.T, name, content string) {
	t.Helper()
	writePoolFile(t, filepath.Join(f.dir, name), content, 0o600)
}

func (f *poolFixture) markOwned(t *testing.T) {
	t.Helper()
	if _, err := f.recordTemplate(t.Context(), "gdprobe-template", f.pool.OS, ""); err != nil {
		t.Fatal(err)
	}
}

func (f *poolFixture) calls(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(f.dir, "calls"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func TestX86SimPoolLifecycle(t *testing.T) {
	f := fakeX86SimPool(t)
	if err := (&store.Store{Root: f.dir}).Create(&store.Session{ID: "probe", State: store.Ready}); err != nil {
		t.Fatal(err)
	}
	ctx := WithLeaseSession(t.Context(), "probe")
	state, diagnostic, _ := f.refillPool(ctx)
	if state != "refill completed" || diagnostic != "" {
		t.Fatalf("up: %s %s", state, diagnostic)
	}
	if p, err := f.PoolStatus(ctx); err != nil || p.Size != 1 || p.Ready != 1 || p.Model != "iPhone 17 Pro" || p.Runtime != "27.2" {
		t.Fatalf("free status %+v, %v", p, err)
	}
	f.write(t, "after_take", leasedProbePool("probe"))
	d, err := f.Create(ctx, "probe", Target{Device: "iPhone 17 Pro", Runtime: "27.2"})
	if err != nil || d.ID != "gdprobe-1" {
		t.Fatalf("create: %+v, %v", d, err)
	}
	if err := f.Boot(ctx, d); err != nil {
		t.Fatal(err)
	}
	if err := f.RenewLease(ctx, d); err != nil {
		t.Fatal(err)
	}
	if p, err := f.PoolStatus(ctx); err != nil || p.Leased != 1 || p.Ready != 0 {
		t.Fatalf("leased status %+v, %v", p, err)
	}
	if state, _, _ := f.refillPool(ctx); state != "at configured size" {
		t.Fatalf("refill tried to grow a fully leased pool: %s", state)
	}
	if err := f.Release(t.Context(), Device{ID: "device-a64-gdprobe-1"}); err != nil {
		t.Fatal(err)
	}
	if p, err := f.PoolStatus(ctx); err != nil || p.Filling != 1 || p.Ready != 0 {
		t.Fatalf("reset status %+v, %v", p, err)
	}
	for _, d := range []Device{{ID: "gdprobe-1"}, {ID: "gdprobe-template"}, {ID: "other-1"}} {
		if err := f.Release(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Release(ctx, Device{ID: "scold"}); err != nil {
		t.Fatal(err)
	}
	calls := slices.DeleteFunc(f.calls(t), func(s string) bool {
		return strings.HasPrefix(s, "pool|status|") || s == "device|path|gdprobe-template" || s == "--phone|gdprobe-template|fidelity"
	})
	want := []string{
		"device|create|--model|iPhone 17 Pro|--ios|27.2|gdprobe-template", // the template is Graftdeck's before members boot
		"pool|up|1|--pool|gdprobe|--model|iPhone 17 Pro|--os|27.2",
		"pool|take|--pool|gdprobe|--ttl|900|--reset|erase|--holder|graftdeck probe",
		"--phone|gdprobe-1|wait|home|5",
		"pool|renew|gdprobe-1|--pool|gdprobe|--ttl|900",
		"--phone|device-a64-gdprobe-1|terminate|com.facebook.WebDriverAgentRunner.xctrunner", // a leftover WDA runner stops before release
		"pool|release|gdprobe-1|--pool|gdprobe|--reset|erase",
		"device|delete|scold|--stop",
	}
	if !slices.Equal(calls, want) {
		t.Fatalf("calls = %q, want %q", calls, want)
	}
}

func TestX86SimPoolSetsFidelityBeforeFirstUp(t *testing.T) {
	for _, setting := range []string{"fast", "auto", "high"} {
		t.Run(setting, func(t *testing.T) {
			f := fakeX86SimPool(t)
			f.Fidelity = setting
			if state, diagnostic, _ := f.refillPool(t.Context()); state != "refill completed" {
				t.Fatalf("refill: %s %s", state, diagnostic)
			}
			calls := f.calls(t)
			create := slices.Index(calls, "device|create|--model|iPhone 17 Pro|--ios|27.2|gdprobe-template")
			set := slices.Index(calls, "--phone|gdprobe-template|fidelity|fast")
			up := slices.Index(calls, "pool|up|1|--pool|gdprobe|--model|iPhone 17 Pro|--os|27.2")
			// every new pool's template is made (and recorded) before pool up; only another fidelity is set on it
			if setting == "high" && !(0 <= create && create < up && set < 0) || setting != "high" && !(0 <= create && create < set && set < up) {
				t.Fatalf("pool creation order for %s: %q", setting, calls)
			}
		})
	}
}

func TestX86SimPoolReportsExistingTemplateFidelity(t *testing.T) {
	f := fakeX86SimPool(t)
	f.Fidelity = "high"
	f.write(t, "fidelity", "fast\n")
	f.write(t, "status", freeProbePool)
	for _, owned := range []bool{false, true} {
		if owned {
			f.markOwned(t)
		}
		p, err := f.PoolStatus(t.Context())
		if err != nil || !strings.Contains(p.Note, "fidelity fast") || !strings.Contains(p.Note, "configured high") ||
			(owned && p.Ready != 1) || (!owned && (p.Ready != 0 || !strings.Contains(p.Note, "ownership"))) {
			t.Fatalf("pool status (owned=%v): %+v, %v", owned, p, err)
		}
		f.refillPool(t.Context())
	}
	for _, call := range f.calls(t) {
		if strings.HasPrefix(call, "device|create|") || strings.HasPrefix(call, "device|delete|") || strings.HasPrefix(call, "--phone|gdprobe-template|fidelity|") {
			t.Fatalf("altered existing template: %s", call)
		}
	}
}

func TestX86SimPoolRetriesFidelityBeforeUp(t *testing.T) {
	f := fakeX86SimPool(t)
	f.Fidelity = "fast"
	f.write(t, "fidelity_error", "offline")
	if state, _, _ := f.refillPool(t.Context()); state != "setting pool template fidelity failed" {
		t.Fatalf("refill after a failed setter: %s", state)
	}
	if slices.ContainsFunc(f.calls(t), func(call string) bool { return strings.HasPrefix(call, "pool|up|") }) {
		t.Fatal("pool up ran before fidelity was set")
	}
	if err := os.Remove(filepath.Join(f.dir, "fidelity_error")); err != nil {
		t.Fatal(err)
	}
	f.write(t, "up_error", "boot failed")
	if state, _, _ := f.refillPool(t.Context()); state != "up exited 1" {
		t.Fatalf("refill after a failed up: %s", state)
	}
	if err := os.Remove(filepath.Join(f.dir, "up_error")); err != nil {
		t.Fatal(err)
	}
	f.write(t, "calls", "")
	if state, diagnostic, _ := f.refillPool(t.Context()); state != "refill completed" {
		t.Fatalf("refill retry: %s %s", state, diagnostic)
	}
	for _, call := range f.calls(t) {
		if strings.HasPrefix(call, "device|create|") || strings.HasSuffix(call, "|fidelity|fast") {
			t.Fatalf("altered the prepared template on retry: %s", call)
		}
	}
}

func TestX86SimPoolMissFallsBackToCold(t *testing.T) {
	for _, tt := range []struct {
		name, model, runtime, takeOutput, takeError string
		wantTake                                    bool
	}{
		{"leased", "iPhone 17 Pro", "", "", "x86sim pool: no free device in pool gdprobe (1 members: 1 leased, 0 resetting, 0 not booted); held: gdprobe-1 by graftdeck probe (in use). The pool does not grow by itself; the host has room for 2 more devices: grow it (...)", true},
		{"resetting", "iPhone 17 Pro", "", "", "x86sim pool: no free device in pool gdprobe (1 members: 0 leased, 1 resetting, 0 not booted)", true},
		{"unexpected error", "iPhone 17 Pro", "", "", "x86sim pool: unsupported option", true},
		{"template", "iPhone 17 Pro", "", "gdprobe-template", "", true},
		{"injected name", "iPhone 17 Pro", "", "gdprobe-1; touch wrong", "", true},
		{"other model", "iPhone 17", "", "", "", false},
		{"different version", "iPhone 17 Pro", "27.1", "", "", false},
		{"unverified build", "iPhone 17 Pro", "24B8117", "", "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := fakeX86SimPool(t)
			f.markOwned(t)
			f.write(t, "status", freeProbePool)
			if tt.takeOutput != "" {
				f.write(t, "take_name", tt.takeOutput)
			}
			if tt.takeError != "" {
				f.write(t, "take_error", tt.takeError)
			}
			d, err := f.Create(t.Context(), "session-1", Target{Device: tt.model, Runtime: tt.runtime})
			if err != nil || d.ID != "ssession1" {
				t.Fatalf("cold device %+v, %v", d, err)
			}
			calls := f.calls(t)
			took := slices.ContainsFunc(calls, func(s string) bool { return strings.HasPrefix(s, "pool|take|") })
			last := calls[len(calls)-1]
			if took != tt.wantTake || !strings.HasPrefix(last, "device|create|--model|"+tt.model) ||
				(tt.runtime != "" && !strings.Contains(last, "|--ios|"+tt.runtime+"|")) {
				t.Fatalf("calls %q", calls)
			}
		})
	}
}

func TestX86SimPoolMaintenance(t *testing.T) {
	f := fakeX86SimPool(t)
	ctx := t.Context()
	f.write(t, "status", freeProbePool)
	if state, _, _ := f.refillPool(ctx); state != "configured pool name is in use" {
		t.Fatalf("existing user pool was adopted: %s", state)
	}
	if _, owned := f.poolOwner(); owned || len(f.calls(t)) != 1 {
		t.Fatalf("unowned pool was changed: %v", f.calls(t))
	}
	f.write(t, "status", strings.Replace(emptyProbePool, `"waiting":[]`, `"waiting":[{"phone":"other-1"}]`, 1))
	if state, _, _ := f.refillPool(ctx); state != "waiting for other device starts" {
		t.Fatalf("refilled in front of the wait queue: %s", state)
	}
	f.markOwned(t)
	f.write(t, "status", resettingProbePool)
	if state, _, _ := f.refillPool(ctx); state != "at configured size" {
		t.Fatalf("refilled during reset: %s", state)
	}
	f.cfg.Backend.X86Sim.Pool.Size = 0
	f.ConfigurePool(f.cfg)
	if err := (&store.Store{Root: f.dir}).Create(&store.Session{ID: "probe", State: store.Preparing}); err != nil {
		t.Fatal(err)
	}
	f.write(t, "status", leasedProbePool("probe"))
	if state, _, done := f.refillPool(ctx); state != "waiting to remove pool" || done {
		t.Fatalf("down while leased: %s", state)
	}
	f.write(t, "status", resettingProbePool)
	if state, _, done := f.refillPool(ctx); state != "waiting to remove pool" || done {
		t.Fatalf("down while resetting: %s", state)
	}
	f.write(t, "status", freeProbePool)
	f.StartPool(ctx) // removes the disabled pool once and returns
	f.StartPool(ctx)
	var down []string
	for _, call := range f.calls(t) {
		if strings.HasPrefix(call, "pool|down") {
			down = append(down, call)
		}
		if strings.HasPrefix(call, "pool|up") {
			t.Fatalf("unexpected grow: %q", call)
		}
	}
	if _, owned := f.poolOwner(); !slices.Equal(down, []string{"pool|down|--pool|gdprobe|--delete"}) || owned {
		t.Fatalf("down %v, still owned %v", down, owned)
	}
}

func TestX86SimPoolUpTimeoutReportsOutput(t *testing.T) {
	f := fakeX86SimPool(t)
	f.cfg.Backend.X86Sim.Pool.UpTimeout = "150ms"
	f.ConfigurePool(f.cfg)
	f.write(t, "slow_up", "")
	state, diagnostic, done := f.refillPool(t.Context())
	if state != "up failed" || done || !strings.Contains(diagnostic, "context deadline exceeded") ||
		!strings.Contains(diagnostic, "first boot (once; its clones skip it)") {
		t.Fatalf("timed out refill: %s: %q, done=%v", state, diagnostic, done)
	}
}

func TestX86SimPoolExpiredSessionCannotUseOrReleaseReusedPhone(t *testing.T) {
	f := fakeX86SimPool(t)
	f.markOwned(t)
	f.write(t, "status", leasedProbePool("second"))
	d := Device{ID: "gdprobe-1"}
	old := WithLeaseSession(t.Context(), "first")
	if err := f.RenewLease(old, d); !errors.Is(err, ErrDeviceLeaseLost) {
		t.Fatalf("renewed the second session's lease: %v", err)
	}
	if err := f.Install(old, d, "first.app"); !errors.Is(err, ErrDeviceLeaseLost) {
		t.Fatalf("stale session installed its app: %v", err)
	}
	if _, err := f.LiveLink(old, d, "graftdeck-first", time.Hour, false); !errors.Is(err, ErrDeviceLeaseLost) {
		t.Fatalf("stale session opened a link: %v", err)
	}
	if err := f.Release(old, d); err != nil {
		t.Fatalf("stale release should already be done: %v", err)
	}
	for _, call := range f.calls(t) {
		if call != "pool|status|--pool|gdprobe|--json" && call != "device|path|gdprobe-template" {
			t.Fatalf("stale session touched the reused phone: %q", call)
		}
	}
	f.write(t, "release_error", "x86sim pool: gdprobe-1 is not taken (resetting: released; reset erase)")
	current := WithLeaseSession(t.Context(), "second")
	_, finish, err := f.poolDeviceContext(current, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	bounded, cancel := context.WithTimeout(current, 150*time.Millisecond)
	defer cancel()
	if err := f.Release(bounded, d); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("release with a current request should wait until its deadline: %v", err)
	}
	finish()
	if calls := f.calls(t); slices.ContainsFunc(calls, func(c string) bool { return strings.HasPrefix(c, "pool|release") }) {
		t.Fatalf("released with a request in progress: %v", calls)
	}
	if err := f.Release(current, d); err != nil {
		t.Fatalf("raced release wasn't idempotent: %v", err)
	}
}

func TestX86SimPoolChangingOSDoesNotRetargetExistingTemplate(t *testing.T) {
	f := fakeX86SimPool(t)
	f.markOwned(t)
	f.write(t, "status", freeProbePool)
	f.cfg.Backend.X86Sim.Pool.OS = "27.3"
	f.ConfigurePool(f.cfg)
	got, err := f.Create(t.Context(), "probe", Target{Device: "iPhone 17 Pro", Runtime: "27.3"})
	if err != nil || got.ID != "sprobe" {
		t.Fatalf("requested 27.3, got %+v, %v", got, err)
	}
	if calls := f.calls(t); slices.ContainsFunc(calls, func(c string) bool { return strings.HasPrefix(c, "pool|take") }) {
		t.Fatalf("tried to take from an older template: %v", calls)
	}
}

func TestX86SimPoolLinkCleanupAndBuildMatch(t *testing.T) {
	f := fakeX86SimPool(t)
	f.markOwned(t)
	f.write(t, "status", freeProbePool)
	f.write(t, "after_take", leasedProbePool("probe"))
	var failRevoke atomic.Bool
	var issuedTTL atomic.Int64
	var revocations atomic.Int32
	handler := http.NewServeMux()
	handler.HandleFunc("GET /api/phones", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"phones":[{"name":"gdprobe-1","build":"24B8117","os":"27.2"},{"name":"gdprobe-template","build":"24B99","os":"27.2"}]}`)
	})
	jpeg := "\xff\xd8 leased picture"
	var captures atomic.Int32
	handler.HandleFunc("GET /api/phones/gdprobe-1/thumb.jpg", func(w http.ResponseWriter, r *http.Request) {
		t.Error("used x86sim's device-wide thumbnail cache for a lease")
	})
	handler.HandleFunc("POST /mcp", func(w http.ResponseWriter, r *http.Request) {
		var msg struct {
			Method string
			ID     int
			Params struct {
				Name      string
				Arguments struct {
					Phone, Format string
					Settle        *bool
				}
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
			t.Error(err)
			return
		}
		switch msg.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "test")
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{}}`, msg.ID)
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/call":
			a := msg.Params.Arguments
			if msg.Params.Name != "screenshot" || a.Phone != "gdprobe-1" || a.Format != "jpeg" || a.Settle == nil || *a.Settle {
				t.Errorf("bad capture request: %+v", msg)
			}
			captures.Add(1)
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"content":[{"type":"image","mimeType":"image/jpeg","data":%q}]}}`, msg.ID, base64.StdEncoding.EncodeToString([]byte(jpeg)))
		default:
			t.Errorf("unexpected MCP call: %s", msg.Method)
		}
	})
	handler.HandleFunc("GET /api/links", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `[{"id":"old","phone":"device-a64-gdprobe-1","label":"link:graftdeck-old-frame-a"},
{"id":"foreign","phone":"gdprobe-1","label":"link:user-share"},{"id":"other","phone":"gdprobe-2","label":"link:graftdeck-other"}]`)
	})
	handler.HandleFunc("POST /api/links/revoke", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["id"] != "old" {
			t.Errorf("unexpected revoke %v (%v)", body, err)
		}
		if failRevoke.Load() {
			http.Error(w, "offline", http.StatusBadGateway)
			return
		}
		revocations.Add(1)
	})
	handler.HandleFunc("POST /api/links", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			TTL int64 `json:"ttl_s"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		issuedTTL.Store(body.TTL)
		fmt.Fprint(w, `{"expires":1797060757,"urls":[{"kind":"local","url":"/?t=example"}]}`)
	})
	previous := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previous })
	http.DefaultTransport = engineTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Result(), nil
	})
	f.write(t, "tokens", `[{"token":"test","role":"control","phone":null}]`)
	f.Serve = &X86SimServe{URL: "http://engine.test", TokensFile: filepath.Join(f.dir, "tokens")}
	ctx := WithLeaseSession(t.Context(), "probe")
	cold, err := f.Create(ctx, "other", Target{Device: "iPhone 17 Pro", Runtime: "24B99"})
	if err != nil || cold.ID != "sother" {
		t.Fatalf("used the template or a build with the same version: %+v, %v", cold, err)
	}
	d, err := f.Create(ctx, "probe", Target{Device: "iPhone 17 Pro", Runtime: "24B8117"})
	if err != nil || d.ID != "gdprobe-1" || revocations.Load() != 1 {
		t.Fatalf("matching build or link cleanup failed: %+v, %v, revocations %d", d, err, revocations.Load())
	}
	if ds, err := f.Devices(ctx); err != nil || len(ds) != 1 || ds[0].ID != d.ID {
		t.Fatalf("devices include template: %v, %v", ds, err)
	}
	if img, ok, err := f.Thumbnail(t.Context(), d); err != nil || ok || len(img) != 0 {
		t.Fatalf("unscoped thumbnail: %v (%t, %v)", img, ok, err)
	}
	if img, ok, err := f.Thumbnail(WithLeaseSession(t.Context(), "previous"), d); !errors.Is(err, ErrDeviceLeaseLost) || ok || len(img) != 0 {
		t.Fatalf("previous lease thumbnail: %v (%t, %v)", img, ok, err)
	}
	if img, ok, err := f.Thumbnail(ctx, d); err != nil || !ok || string(img) != jpeg || captures.Load() != 1 {
		t.Fatalf("current lease thumbnail: %v (%t, %v), captures %d", img, ok, err, captures.Load())
	}
	if _, err := f.LiveLink(ctx, d, "graftdeck-probe", time.Hour, false); err != nil || issuedTTL.Load() <= 0 || issuedTTL.Load() >= 299 {
		t.Fatalf("link lifetime %ds, error %v", issuedTTL.Load(), err)
	}
	failRevoke.Store(true)
	if err := f.Release(ctx, d); err == nil {
		t.Fatal("released the phone after revoking links failed")
	}
	if slices.ContainsFunc(f.calls(t), func(s string) bool { return strings.HasPrefix(s, "pool|release") }) {
		t.Fatal("release command was run with links outstanding")
	}
	failRevoke.Store(false)
	if err := f.Release(ctx, d); err != nil || revocations.Load() != 2 {
		t.Fatalf("release after revocation: %v, revocations %d", err, revocations.Load())
	}
}

func TestX86SimPoolToolsStayPrivateWithCustomDenyList(t *testing.T) {
	var raw []map[string]any
	for _, name := range []string{"tap", "phone_take", "phone_release", "phone_park", "pool_status"} {
		raw = append(raw, map[string]any{"name": name, "inputSchema": map[string]any{"properties": map[string]any{"phone": map[string]string{"type": "string"}}}})
	}
	data, err := json.Marshal(map[string]any{"tools": raw})
	if err != nil {
		t.Fatal(err)
	}
	tools, err := deviceToolsFrom(data, nil)
	if err != nil || len(tools) != 1 || tools[0].Name != "tap" {
		t.Fatalf("tools %+v, %v", tools, err)
	}
}

func TestX86SimPoolRefillsOnNextTick(t *testing.T) {
	f := fakeX86SimPool(t)
	f.cfg.Backend.X86Sim.Pool.RefillEvery = "20ms"
	f.ConfigurePool(f.cfg)
	f.write(t, "status", strings.Replace(emptyProbePool, `"waiting":[]`, `"waiting":[{"phone":"other-1"}]`, 1))
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.StartPool(ctx)
	}()
	await := func(want string) {
		t.Helper()
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for {
			if slices.Contains(f.calls(t), want) {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatalf("never ran %q", want)
			case <-tick.C:
			}
		}
	}
	await("pool|status|--pool|gdprobe|--json")
	// Replace the fixture atomically while the background loop can read it.
	f.write(t, "next_status", emptyProbePool)
	if err := os.Rename(filepath.Join(f.dir, "next_status"), filepath.Join(f.dir, "status")); err != nil {
		t.Fatal(err)
	}
	await("pool|up|1|--pool|gdprobe|--model|iPhone 17 Pro|--os|27.2")
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("refill loop ignored cancellation")
	}
}

func TestX86SimPoolResetWithoutOrganizationCallback(t *testing.T) {
	f := fakeX86SimPool(t)
	f.pool.Reset = "apps"
	f.markOwned(t)
	f.write(t, "status", freeProbePool)
	f.write(t, "after_take", leasedProbePool("probe"))
	ctx := WithLeaseSession(t.Context(), "probe")
	d, ok := f.tryPool(ctx, "probe", Target{Device: f.pool.Model}, nil)
	if !ok {
		t.Fatal("expected a pooled lease")
	}
	if err := f.Release(ctx, d); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"take", "release"} {
		if !slices.ContainsFunc(f.calls(t), func(call string) bool {
			return strings.HasPrefix(call, "pool|"+command+"|") && strings.Contains(call+"|", "|--reset|erase|")
		}) {
			t.Errorf("%s did not request erase", command)
		}
	}
}

// A new pool's template is made and recorded before pool up boots members, so a failed or timed-out up leaves a pool
// that is still Graftdeck's: the status says why, and the next refill boots the members without a second template. A
// fresh install (Windows test PC, 15 Dec 2026) showed "Cannot verify x86sim template ownership" for the minutes its
// first up took, since ownership was recorded only after up returned.
func TestX86SimPoolFailedUpKeepsItsTemplate(t *testing.T) {
	f := fakeX86SimPool(t)
	f.write(t, "up_error", "fixture startup failed")
	if state, _, _ := f.refillPool(t.Context()); state != "up exited 1" {
		t.Fatalf("unexpected startup result: %s", state)
	}
	owner, ok := f.poolOwner()
	if !ok || owner.Template != "gdprobe-template" {
		t.Fatalf("the template made for the pool is not recorded as Graftdeck's: %+v %v", owner, ok)
	}
	if p, err := f.PoolStatus(t.Context()); err != nil || !strings.Contains(p.Note, "fixture startup failed") || strings.Contains(p.Note, "ownership") {
		t.Fatalf("pool status did not expose the startup failure: %+v, %v", p, err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.Remove(filepath.Join(f.dir, "up_error")))
	before := len(f.calls(t))
	if state, diagnostic, _ := f.refillPool(t.Context()); state != "refill completed" {
		t.Fatalf("retry: %s %s", state, diagnostic)
	}
	for _, call := range f.calls(t)[before:] {
		if strings.HasPrefix(call, "device|create|") {
			t.Fatalf("the retry made a second template: %q", f.calls(t)[before:])
		}
	}
}

func TestX86SimPoolSelectsNewestCompatibleInstalledRuntime(t *testing.T) {
	for _, tc := range []struct{ name, fidelity, runtimes, selected string }{
		{"only iOS 27.3", "high", "iOS 27.3 24C64 ios-27.3-24C64-arm64\n", "24C64"},
		{"newest supported build", "high", `iOS 27.2 24B8117 ios-27.2-24B8117-arm64
iOS 27.3 24C64 ios-27.3-24C64-arm64
iOS 27.10 24K15 ios-27.10-24K15-arm64
watchOS 27.10 24K20 watchos-27.10-24K20-arm64
`, "24C64"},
		{"fast fidelity uses selected build for both commands", "fast", `iOS 27.2 24B8117 ios-27.2-24B8117-arm64
iOS 27.3 24C64 ios-27.3-24C64-arm64
iOS 27.10 24K15 ios-27.10-24K15-arm64
`, "24C64"},
		{"model-specific build in the same version wins", "high", `iOS 27.3 24C64 ios-27.3-24C64-arm64
iOS 27.3 24C61 ios-27.3-24C61-arm64
`, "24C61"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fakeX86SimPool(t)
			f.Fidelity = tc.fidelity
			f.pool.OS = ""
			f.write(t, "runtimes", tc.runtimes)
			f.write(t, "require_runtime", tc.selected)
			if state, output, _ := f.refillPool(t.Context()); state != "refill completed" {
				t.Fatalf("refill: %s %s, calls: %q", state, output, f.calls(t))
			}
			calls := f.calls(t)
			up := "pool|up|1|--pool|gdprobe|--model|iPhone 17 Pro|--os|" + tc.selected
			if !slices.Contains(calls, up) {
				t.Fatalf("missing %q in %q", up, calls)
			}
			if tc.fidelity == "fast" && !slices.Contains(calls, "device|create|--model|iPhone 17 Pro|--ios|"+tc.selected+"|gdprobe-template") {
				t.Fatalf("template used another runtime: %q", calls)
			}
			if p, err := f.PoolStatus(t.Context()); err != nil || p.Ready != 1 || p.Runtime != tc.selected {
				t.Fatalf("new pool: %+v, %v", p, err)
			}
			f.write(t, "runtimes", "iOS 28.0 25A81 ios-28.0-25A81-arm64\n")
			f.pool.Size = 2
			if state, output, _ := f.refillPool(t.Context()); state != "refill completed" {
				t.Fatalf("refill pinned pool: %s %s", state, output)
			}
			if !slices.Contains(f.calls(t), strings.Replace(up, "|up|1|", "|up|2|", 1)) {
				t.Fatalf("pool switched runtime after another runtime was installed: %q", f.calls(t))
			}
		})
	}
}

func TestX86SimPoolRecoversEmptyGeneratedPoolAfterFailedUp(t *testing.T) {
	for _, model := range []string{"", "iPhone 17 Pro"} {
		t.Run("model="+model, func(t *testing.T) {
			f := fakeX86SimPoolNamed(t, "")
			name := f.pool.Name
			empty := strings.ReplaceAll(emptyProbePool, "gdprobe", name)
			f.write(t, "up_error", "x86sim pool: no iOS 27.2 runtime for iPhone 17 Pro")
			f.write(t, "after_failed_up", strings.Replace(empty, `"model":""`, `"model":"`+model+`"`, 1))
			if state, _, _ := f.refillPool(t.Context()); state != "up exited 1" {
				t.Fatalf("first up: %s", state)
			}
			if err := os.Remove(filepath.Join(f.dir, "up_error")); err != nil {
				t.Fatal(err)
			}
			f.write(t, "needs_down", "")
			if err := os.Remove(filepath.Join(f.dir, "recovered")); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			f.pool.OS = ""
			f.write(t, "runtimes", "iOS 27.3 24C64 ios-27.3-24C64-arm64\n")
			f.write(t, "require_runtime", "24C64")
			if state, output, _ := f.refillPool(t.Context()); state != "refill completed" {
				t.Fatalf("recovery: %s %s, calls: %q", state, output, f.calls(t))
			}
			if p, err := f.PoolStatus(t.Context()); err != nil || p.Ready != 1 || p.Note != "" {
				t.Fatalf("recovered pool: %+v, %v", p, err)
			}
			if owner, ok := f.poolOwner(); !ok || owner.Template != name+"-template" || owner.Inode == 0 {
				t.Fatalf("no ownership for the replacement: %+v", owner)
			}
		})
	}
	for _, status := range []string{
		strings.Replace(emptyProbePool, `"template":null`, `"template":"gdprobe-template"`, 1),
		strings.Replace(freeProbePool, `"template":"gdprobe-template"`, `"template":null`, 1),
		strings.Replace(emptyProbePool, `"watch_model":""`, `"watch_model":"Apple Watch"`, 1),
	} {
		f := fakeX86SimPoolNamed(t, "")
		f.write(t, "status", strings.ReplaceAll(status, "gdprobe", f.pool.Name))
		if state, _, _ := f.refillPool(t.Context()); state != "configured pool name is in use" || len(f.calls(t)) != 1 {
			t.Fatalf("changed a pool that was not empty: %s %q", state, f.calls(t))
		}
	}
}

type poolFollowStarted chan struct{}

func (started poolFollowStarted) Write(p []byte) (int, error) {
	select {
	case started <- struct{}{}:
	default:
	}
	return len(p), nil
}

func TestX86SimPoolReleaseCancelsFollow(t *testing.T) {
	f := fakeX86SimPool(t)
	f.ShellBin = f.Command[0]
	f.markOwned(t)
	f.write(t, "status", leasedProbePool("probe"))
	ctx, cancel := context.WithTimeout(WithLeaseSession(t.Context(), "probe"), 4*time.Second)
	defer cancel()
	started := make(poolFollowStarted, 1)
	followed := make(chan error, 1)
	d := Device{ID: "device-a64-gdprobe-1"}
	go func() { followed <- f.AppLog(ctx, d, "com.example.app", 10, true, started) }()
	select {
	case <-started:
	case err := <-followed:
		t.Fatalf("log follow ended before release: %v, calls %v", err, f.calls(t))
	case <-ctx.Done():
		t.Fatal("log follow did not start")
	}
	release, stop := context.WithTimeout(ctx, time.Second)
	defer stop()
	// The CLI can release a phone while serve is following a log.
	releaser := NewX86Sim(f.Command, f.Shell, f.Workspace, f.BootWait)
	releaser.ConfigurePool(f.cfg)
	if err := releaser.Release(release, d); err != nil {
		t.Fatalf("release with a followed log: %v", err)
	}
	select {
	case err := <-followed:
		if err != nil {
			t.Fatal(err)
		}
	case <-release.Done():
		t.Fatal("log follow did not finish")
	}
}

func TestX86SimPoolRequiresRecordedTemplate(t *testing.T) {
	f := fakeX86SimPool(t)
	writePoolFile(t, f.poolOwnershipPath(), `{"template":"another-template","os":"27.2"}`, 0o600)
	f.write(t, "status", freeProbePool)
	f.write(t, "after_take", leasedProbePool("probe"))
	_, _ = f.tryPool(t.Context(), "probe", Target{Device: f.pool.Model}, nil)
	f.write(t, "status", freeProbePool)
	f.pool.Size = 2
	f.refillPool(t.Context())
	f.pool.Size = 0
	f.refillPool(t.Context())
	for _, call := range f.calls(t) {
		if !strings.HasPrefix(call, "pool|status|") {
			t.Errorf("pool operation without a matching template: %s", call)
		}
	}
}

func TestX86SimPoolResetTracksTheOrganizationAtBothEnds(t *testing.T) {
	for _, tc := range []struct {
		name, atTake, atRelease, takeReset, releaseReset string
	}{
		{"same organization", "first", "first", "restart", "restart"},
		{"organization added", "first", "", "restart", "erase"},
		{"sole organization changed", "first", "second", "restart", "erase"},
		{"became single organization", "", "first", "erase", "erase"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fakeX86SimPool(t)
			f.pool.Reset = "restart"
			org := tc.atTake
			f.SetPoolSingleOrganization(func() string { return org })
			f.markOwned(t)
			f.write(t, "status", freeProbePool)
			f.write(t, "after_take", strings.Replace(leasedProbePool("probe"), `"reset":"erase"`, `"reset":"`+tc.takeReset+`"`, 1))
			ctx := WithLeaseSession(t.Context(), "probe")
			d, ok := f.tryPool(ctx, "probe", Target{Device: f.pool.Model}, nil)
			if !ok {
				t.Fatal("expected a pooled lease")
			}
			org = tc.atRelease
			if err := f.Release(ctx, d); err != nil {
				t.Fatal(err)
			}
			calls := f.calls(t)
			for command, reset := range map[string]string{"take": tc.takeReset, "release": tc.releaseReset} {
				if !slices.ContainsFunc(calls, func(call string) bool {
					return strings.HasPrefix(call, "pool|"+command+"|") && strings.Contains(call+"|", "|--reset|"+reset+"|")
				}) {
					t.Errorf("%s did not request %s: %v", command, reset, calls)
				}
			}
		})
	}
}

func TestX86SimPoolErasesPreviousWeakResetBeforeReuse(t *testing.T) {
	f := fakeX86SimPool(t)
	f.pool.Reset = "apps"
	org := "first"
	f.SetPoolSingleOrganization(func() string { return org })
	f.markOwned(t)
	f.write(t, "status", freeProbePool)
	f.write(t, "after_take", strings.Replace(leasedProbePool("first"), `"reset":"erase"`, `"reset":"apps"`, 1))
	target := Target{Device: f.pool.Model}
	if _, ok := f.tryPool(t.Context(), "first", target, nil); !ok {
		t.Fatal("expected the first pooled lease")
	}

	// The engine can free a lease on expiry while Graftdeck is down.
	f.write(t, "status", freeProbePool)
	f.write(t, "after_take", leasedProbePool("second"))
	org = ""
	if d, ok := f.tryPool(t.Context(), "second", target, nil); ok {
		t.Fatalf("reused a member before it was erased: %+v", d)
	}
	if !slices.Contains(f.calls(t), "pool|release|gdprobe-1|--pool|gdprobe|--reset|erase") {
		t.Fatal("the previous weak lease was never erased")
	}

	f.write(t, "status", freeProbePool)
	f.write(t, "after_take", leasedProbePool("third"))
	if _, ok := f.tryPool(t.Context(), "third", target, nil); !ok {
		t.Fatal("erased member did not rejoin the pool")
	}
}

// x86sim's apps reset removes only the apps installed during the lease it ends, so an app left behind once stayed on
// every later lease (a Windows 11 test PC, 15 Dec 2026). A take after a weak reset removes every user app, and erases
// the member when one cannot be removed.
func TestX86SimPoolRemovesLeftoverAppsBeforeReuse(t *testing.T) {
	for _, tc := range []struct {
		name           string
		uninstallFails bool
	}{{"removed", false}, {"erased when removal fails", true}} {
		t.Run(tc.name, func(t *testing.T) {
			f := fakeX86SimPool(t)
			f.pool.Reset = "apps"
			f.SetPoolSingleOrganization(func() string { return "first" })
			f.markOwned(t)
			f.write(t, "status", freeProbePool)
			f.write(t, "after_take", strings.Replace(leasedProbePool("first"), `"reset":"erase"`, `"reset":"apps"`, 1))
			target := Target{Device: f.pool.Model}
			if _, ok := f.tryPool(t.Context(), "first", target, nil); !ok {
				t.Fatal("expected the first pooled lease")
			}
			if slices.ContainsFunc(f.calls(t), func(c string) bool { return strings.Contains(c, "|listapps|") }) {
				t.Fatal("a member fresh from the template was searched for leftover apps")
			}

			f.write(t, "apps", `{"apps":{"org.left":{"ApplicationType":"User","CFBundleIdentifier":"org.left"},`+
				`"com.apple.Preferences":{"ApplicationType":"System","CFBundleIdentifier":"com.apple.Preferences"}}}`)
			if tc.uninstallFails {
				f.write(t, "uninstall_error", "x")
			}
			f.write(t, "status", freeProbePool)
			f.write(t, "after_take", strings.Replace(leasedProbePool("second"), `"reset":"erase"`, `"reset":"apps"`, 1))
			_, ok := f.tryPool(t.Context(), "second", target, nil)
			calls := f.calls(t)
			uninstalled := slices.Contains(calls, "--phone|gdprobe-1|uninstall|org.left")
			erased := slices.Contains(calls, "pool|release|gdprobe-1|--pool|gdprobe|--reset|erase")
			if slices.Contains(calls, "--phone|gdprobe-1|uninstall|com.apple.Preferences") {
				t.Fatal("a system app was uninstalled")
			}
			if !uninstalled || ok == tc.uninstallFails || erased != tc.uninstallFails {
				t.Fatalf("lease %v, uninstalled %v, erased %v; calls %q", ok, uninstalled, erased, calls)
			}
		})
	}
}

// Starting x86sim takes about 60 ms on the Windows test PC, and one open asked it for the template's folder four times.
func TestX86SimPoolAsksForTheTemplatesFolderOnce(t *testing.T) {
	f := fakeX86SimPool(t)
	f.pool.Reset = "apps"
	f.SetPoolSingleOrganization(func() string { return "first" })
	f.markOwned(t)
	f.pool.templatePath.Store(nil) // as after a restart of Graftdeck
	f.write(t, "calls", "")
	asked := func() (n int) {
		for _, c := range f.calls(t) {
			if strings.HasPrefix(c, "device|path|") {
				n++
			}
		}
		return n
	}
	for _, id := range []string{"first", "second"} { // the second lease also looks for left-over apps
		f.write(t, "status", freeProbePool)
		f.write(t, "after_take", strings.Replace(leasedProbePool(id), `"reset":"erase"`, `"reset":"apps"`, 1))
		d, ok := f.tryPool(t.Context(), id, Target{Device: f.pool.Model}, nil)
		if !ok {
			t.Fatalf("no lease for %s; calls %q", id, f.calls(t))
		}
		if err := f.Boot(WithLeaseSession(t.Context(), id), d); err != nil {
			t.Fatal(err)
		}
	}
	if n := asked(); n != 1 {
		t.Fatalf("asked for the template's folder %d times; calls %q", n, f.calls(t))
	}

	// A remembered folder that is gone is asked for again, and the marker decides.
	owner, _ := f.poolOwner()
	gone := filepath.Join(f.dir, "moved", "device-a64-gdprobe-template")
	f.pool.templatePath.Store(&gone)
	if inode, err := f.templateInode(t.Context(), owner, false); err != nil || inode != owner.Inode || asked() != 2 {
		t.Fatalf("inode %d (want %d), %v, asked %d times", inode, owner.Inode, err, asked())
	}
	f.pool.templatePath.Store(&gone)
	if apps, err := f.templateUserApps(t.Context(), owner.Template); err == nil {
		t.Fatalf("a missing template folder was read as one without apps: %v", apps)
	}
}

// The take's own record of the apps already there is made before Graftdeck removes them, so x86sim's apps reset at
// the end of that lease keeps them: the release removes the lease's user apps itself, and erases if it cannot.
func TestX86SimPoolReleaseRemovesTheLeasesApps(t *testing.T) {
	for _, tc := range []struct {
		name           string
		uninstallFails bool
		reset          string
	}{{"removed", false, "apps"}, {"erased when removal fails", true, "erase"}} {
		t.Run(tc.name, func(t *testing.T) {
			f := fakeX86SimPool(t)
			f.pool.Reset = "apps"
			f.SetPoolSingleOrganization(func() string { return "first" })
			f.markOwned(t)
			f.write(t, "status", freeProbePool)
			f.write(t, "after_take", strings.Replace(leasedProbePool("first"), `"reset":"erase"`, `"reset":"apps"`, 1))
			ctx := WithLeaseSession(t.Context(), "first")
			d, ok := f.tryPool(ctx, "first", Target{Device: f.pool.Model}, nil)
			if !ok {
				t.Fatal("expected a pooled lease")
			}
			f.write(t, "apps", `{"apps":{"org.mine":{"ApplicationType":"User","CFBundleIdentifier":"org.mine"}}}`)
			if tc.uninstallFails {
				f.write(t, "uninstall_error", "x")
			}
			if err := f.Release(ctx, d); err != nil {
				t.Fatal(err)
			}
			calls := f.calls(t)
			uninstall := slices.Index(calls, "--phone|gdprobe-1|uninstall|org.mine")
			release := slices.Index(calls, "pool|release|gdprobe-1|--pool|gdprobe|--reset|"+tc.reset)
			if uninstall < 0 || release < uninstall {
				t.Fatalf("want the uninstall before a release with reset %s; calls %q", tc.reset, calls)
			}
		})
	}
}

func TestX86SimPoolCleanupReservesTimeAndRechecksHolder(t *testing.T) {
	for _, tc := range []string{"slow app listing", "changed holder"} {
		t.Run(tc, func(t *testing.T) {
			f := fakeX86SimPool(t)
			f.pool.Reset = "apps"
			f.SetPoolSingleOrganization(func() string { return "first" })
			f.markOwned(t)
			f.write(t, "status", strings.Replace(leasedProbePool("first"), `"reset":"erase"`, `"reset":"apps"`, 1))
			if err := f.markPoolWeak("gdprobe-1", "first"); err != nil {
				t.Fatal(err)
			}
			wantErase := tc == "slow app listing"
			if wantErase {
				f.write(t, "listapps_slow", "")
			} else {
				f.write(t, "listapps_new_holder", leasedProbePool("second"))
			}
			ctx, cancel := context.WithTimeout(WithLeaseSession(t.Context(), "first"), 3*time.Second)
			defer cancel()
			err := f.releaseOwnedPoolDevice(ctx, "gdprobe-1")
			calls := f.calls(t)
			if !slices.Contains(calls, "--phone|gdprobe-1|listapps|--json") {
				t.Fatalf("weak cleanup never listed member apps: %q", calls)
			}
			if wantErase {
				if err != nil || !slices.Contains(calls, "pool|release|gdprobe-1|--pool|gdprobe|--reset|erase") {
					t.Fatalf("erase after app listing timed out: %v, calls %q", err, calls)
				}
			} else if !errors.Is(err, ErrDeviceLeaseLost) || slices.ContainsFunc(calls, func(call string) bool {
				return strings.HasPrefix(call, "pool|release|")
			}) {
				t.Fatalf("release after holder changed: %v, calls %q", err, calls)
			}
		})
	}
}

func TestX86SimPoolWeakCleanupPreservesTemplateUserApps(t *testing.T) {
	f := fakeX86SimPool(t)
	f.pool.Reset = "apps"
	f.SetPoolSingleOrganization(func() string { return "first" })
	f.markOwned(t)
	// The operator added the fixture after adoption, without replacing the template; the template is off, so its apps
	// are read from its bundle folder.
	bundle := filepath.Join(f.dir, "device-a64-gdprobe-template", "data", "Containers", "Bundle", "Application", "6F1C", "Fixture.app")
	if err := os.MkdirAll(bundle, 0o700); err != nil {
		t.Fatal(err)
	}
	plist := `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>CFBundleIdentifier</key><string>org.fixture</string></dict></plist>`
	if err := os.WriteFile(filepath.Join(bundle, "Info.plist"), []byte(plist), 0o600); err != nil {
		t.Fatal(err)
	}
	fixture := `"org.fixture":{"ApplicationType":"User","CFBundleIdentifier":"org.fixture"}`
	f.write(t, "apps", `{"apps":{`+fixture+`,"org.lease":{"ApplicationType":"User","CFBundleIdentifier":"org.lease"}}}`)
	f.write(t, "status", strings.Replace(leasedProbePool("first"), `"reset":"erase"`, `"reset":"apps"`, 1))
	if err := f.markPoolWeak("gdprobe-1", "first"); err != nil {
		t.Fatal(err)
	}
	if err := f.Release(WithLeaseSession(t.Context(), "first"), Device{ID: "gdprobe-1"}); err != nil {
		t.Fatal(err)
	}
	calls := f.calls(t)
	if slices.Contains(calls, "--phone|gdprobe-1|uninstall|org.fixture") ||
		!slices.Contains(calls, "--phone|gdprobe-1|uninstall|org.lease") ||
		!slices.Contains(calls, "pool|release|gdprobe-1|--pool|gdprobe|--reset|apps") {
		t.Fatalf("weak cleanup did not preserve template fixture: %q", calls)
	}
}

func TestX86SimPoolSameNameReplacement(t *testing.T) {
	f := fakeX86SimPool(t)
	ctx := t.Context()
	if state, msg, _ := f.refillPool(ctx); state != "refill completed" {
		t.Fatal(state, msg)
	}
	template := filepath.Join(f.dir, "device-a64-gdprobe-template")
	owner, ok := f.poolOwner()
	if !ok {
		t.Fatal("missing pool ownership record")
	}
	if err := os.Rename(template, template+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(template, 0700); err != nil {
		t.Fatal(err)
	}
	// Even a copy of the marker in a restored directory is insufficient.
	if err := os.Mkdir(filepath.Join(template, ".graftdeck-"+owner.Marker), 0700); err != nil {
		t.Fatal(err)
	}
	f.write(t, "calls", "")
	f.write(t, "after_take", leasedProbePool("probe"))
	if status, err := f.PoolStatus(ctx); err != nil || status.Ready != 0 || !strings.Contains(status.Note, "adopt") {
		t.Errorf("panel: %+v %v", status, err)
	}
	info, err := f.Toolchain(ctx)
	if err != nil || !slices.ContainsFunc(info.Checks, func(c Check) bool { return c.Name == "Pool ownership" && strings.Contains(c.Detail, "adopt") }) {
		t.Error("missing ownership check")
	}
	if _, ok := f.tryPool(ctx, "probe", Target{Device: f.pool.Model}, nil); ok {
		t.Error("replacement leased")
	}
	f.write(t, "status", freeProbePool)
	for _, size := range []int{2, 0} {
		f.pool.Size = size
		if _, msg, _ := f.refillPool(ctx); !strings.Contains(msg, "adopt") {
			t.Errorf("missing operator warning for size %d", size)
		}
	}
	for _, call := range f.calls(t) {
		if strings.HasPrefix(call, "pool|") && !strings.HasPrefix(call, "pool|status|") {
			t.Errorf("mutated replacement: %s", call)
		}
	}
}

func TestX86SimPoolWrongEffectiveReset(t *testing.T) {
	f := fakeX86SimPool(t)
	f.markOwned(t)
	f.write(t, "status", freeProbePool)
	f.write(t, "after_take", strings.Replace(leasedProbePool("probe"), "erase", "apps", 1))
	f.write(t, "release_error", "failed")
	if _, ok := f.tryPool(t.Context(), "probe", Target{Device: f.pool.Model}, nil); ok {
		t.Error("accepted weaker reset")
	}
	if !slices.Contains(f.calls(t), "pool|release|gdprobe-1|--pool|gdprobe|--reset|erase") {
		t.Error("no erase requested")
	}
	if err := os.Remove(filepath.Join(f.dir, "release_error")); err != nil {
		t.Fatal(err)
	}
	f.write(t, "status", freeProbePool)
	f.write(t, "after_take", leasedProbePool("retry"))
	if _, ok := f.tryPool(t.Context(), "retry", Target{Device: f.pool.Model}, nil); ok {
		t.Error("reused after failed erase")
	}
	if got, err := os.ReadFile(filepath.Join(f.dir, "status")); err != nil || string(got) != resettingProbePool {
		t.Error("did not retry erase")
	}
}

type blockedPoolLog struct{ started, interrupted chan struct{} }

func (w *blockedPoolLog) Interrupt() { close(w.interrupted) }
func (w *blockedPoolLog) Write(p []byte) (int, error) {
	close(w.started)
	select {
	case <-w.interrupted:
		return 0, os.ErrDeadlineExceeded
	case <-time.After(3 * time.Second):
		return 0, errors.New("writer still blocked")
	}
}

func TestX86SimPoolReleaseBlockedLog(t *testing.T) {
	f := fakeX86SimPool(t)
	f.ShellBin = f.Command[0]
	f.markOwned(t)
	f.write(t, "status", leasedProbePool("probe"))
	ctx, cancel := context.WithTimeout(WithLeaseSession(t.Context(), "probe"), 5*time.Second)
	defer cancel()
	d := Device{ID: "gdprobe-1"}
	w := &blockedPoolLog{make(chan struct{}), make(chan struct{})}
	done := make(chan error, 1)
	go func() { done <- f.AppLog(ctx, d, "com.example.app", 10, true, w) }()
	select {
	case <-w.started:
	case err := <-done:
		t.Fatalf("log ended early: %v", err)
	case <-ctx.Done():
		t.Fatal("log never started")
	}
	release, stop := context.WithTimeout(ctx, time.Second)
	defer stop()
	if err := f.Release(release, d); err != nil {
		t.Errorf("release blocked: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-ctx.Done():
		t.Fatal("log follower stuck")
	}
}

// A take waits only when a member is being reset and none is free (an apps reset takes ~3 s; a cold iPhone 110-200 s).
func TestPoolTakeWaitsOnlyForAResettingMember(t *testing.T) {
	m := func(state string, ready bool) x86simPoolMember { return x86simPoolMember{State: state, Ready: ready} }
	for _, tc := range []struct {
		name    string
		members []x86simPoolMember
		want    time.Duration
	}{
		{"one resetting", []x86simPoolMember{m("leased", true), m("resetting", false)}, 20 * time.Second},
		{"free after reset, still booting", []x86simPoolMember{m("free", false)}, 20 * time.Second},
		{"one free", []x86simPoolMember{m("resetting", false), m("free", true)}, 0},
		{"all leased", []x86simPoolMember{m("leased", true), m("leased", true)}, 0},
		{"empty pool", nil, 0},
	} {
		if got := takeWait(x86simPoolStatus{Members: tc.members}, 20*time.Second); got != tc.want {
			t.Errorf("%s: wait %v, want %v", tc.name, got, tc.want)
		}
	}
	if got := takeWait(x86simPoolStatus{Members: []x86simPoolMember{m("resetting", false)}}, 0); got != 0 {
		t.Errorf("take_wait 0 waited %v", got)
	}
}

func TestOpenRoomBudgetCapsX86SimPoolTake(t *testing.T) {
	f := fakeX86SimPool(t)
	if state, diagnostic, _ := f.refillPool(t.Context()); state != "refill completed" {
		t.Fatalf("pool refill: %s %s", state, diagnostic)
	}
	writePoolFile(t, filepath.Join(f.dir, "status"), resettingProbePool, 0o600)
	writePoolFile(t, filepath.Join(f.dir, "take_error"), "no free device", 0o600)
	for _, budget := range []time.Duration{0, 1500 * time.Millisecond} {
		id := fmt.Sprintf("test-%d", budget)
		d, remaining, err := f.CreateWithRoom(t.Context(), id, Target{Device: f.pool.Model}, budget, func(*store.RoomWaiting) {})
		if err != nil || d.ID == "" || budget > 0 && remaining >= budget {
			t.Fatalf("create with %s: %+v, remaining %v, error %v", budget, d, remaining, err)
		}
		data, err := os.ReadFile(filepath.Join(f.dir, "calls"))
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, "pool|take|") && strings.Contains(line, "graftdeck "+id) {
				if budget == 0 && strings.Contains(line, "|--wait|") || budget > 0 && !strings.HasSuffix(line, "|--wait|1") {
					t.Fatalf("pool take with %s: %s", budget, line)
				}
				break
			}
			if line == "" {
				t.Fatalf("missing pool take with %s", budget)
			}
		}
	}
}

// A session that asks for a device of its own (pool=false, to save a state from it) creates one and leaves the ready
// iPhone in the pool.
func TestX86SimNoPoolTargetLeavesThePoolAlone(t *testing.T) {
	f := fakeX86SimPool(t)
	ctx := WithLeaseSession(t.Context(), "own-device")
	if state, diagnostic, _ := f.refillPool(ctx); state != "refill completed" || diagnostic != "" {
		t.Fatalf("up: %s %s", state, diagnostic)
	}
	own, err := f.Create(ctx, "own-device", Target{Device: "iPhone 17 Pro", Runtime: "27.2", NoPool: true})
	if err != nil || own.ID == "gdprobe-1" || !strings.HasPrefix(own.ID, "s") {
		t.Fatalf("pool=false create: %+v, %v", own, err)
	}
	if p, err := f.PoolStatus(ctx); err != nil || p.Ready != 1 || p.Leased != 0 {
		t.Fatalf("pool=false touched the pool: %+v, %v", p, err)
	}
}

// A pool that is entirely gone from the engine (no template, no member) is made again even though Graftdeck still has
// its old ownership record: nothing of anyone's can be taken then. On the Windows test PC a pool deleted after a failed
// save stayed "template ownership lost" and every session booted cold.
func TestX86SimPoolIsMadeAgainWhenTheEngineLostIt(t *testing.T) {
	f := fakeX86SimPool(t)
	ctx := t.Context()
	if state, diagnostic, _ := f.refillPool(ctx); state != "refill completed" || diagnostic != "" {
		t.Fatalf("first up: %s %s", state, diagnostic)
	}
	if _, recorded := f.poolOwner(); !recorded {
		t.Fatal("no ownership record after the first up")
	}
	f.write(t, "status", emptyProbePool) // deleted on the engine side (pool down --delete --force)
	if state, diagnostic, _ := f.refillPool(ctx); state != "refill completed" || diagnostic != "" {
		t.Fatalf("after the engine lost the pool: %s %s", state, diagnostic)
	}
	if p, err := f.PoolStatus(ctx); err != nil || p.Ready != 1 {
		t.Fatalf("pool not back: %+v, %v", p, err)
	}
}

// A member whose device folder is gone is listed by x86sim under its folder id with phase "missing" (seen on the
// Windows test PC after a failed save). The pool stays readable, the member is never handed out.
func TestX86SimPoolReadsAMissingMemberListedByItsID(t *testing.T) {
	f := fakeX86SimPool(t)
	ctx := t.Context()
	if state, diagnostic, _ := f.refillPool(ctx); state != "refill completed" || diagnostic != "" {
		t.Fatalf("up: %s %s", state, diagnostic)
	}
	missing := strings.Replace(freeProbePool, `"phone":"gdprobe-1"`, `"phone":"device-a64-gdprobe-1"`, 1)
	missing = strings.Replace(missing, `"ready":true,"hung":false,"phase":"running"`, `"ready":false,"hung":false,"phase":"missing"`, 1)
	missing = strings.Replace(missing, `"free":1,`, `"free":0,`, 1)
	if missing == freeProbePool {
		t.Fatal("fixture did not change; update the replacement strings")
	}
	f.write(t, "status", missing)
	p, err := f.PoolStatus(ctx)
	if err != nil || p.Ready != 0 {
		t.Fatalf("status with a missing member: %+v, %v", p, err)
	}
	if d, err := f.Create(WithLeaseSession(ctx, "s-miss"), "s-miss", Target{Device: "iPhone 17 Pro", Runtime: "27.2"}); err != nil || d.ID == "gdprobe-1" {
		t.Fatalf("a missing member was handed out: %+v, %v", d, err)
	}
}

// A member whose re-clone failed is "broken" in x86sim until `pool up` makes it again: the pool stays readable and the
// member is never handed out, whatever its row says.
func TestX86SimPoolReadsABrokenMember(t *testing.T) {
	f := fakeX86SimPool(t)
	ctx := t.Context()
	if state, diagnostic, _ := f.refillPool(ctx); state != "refill completed" || diagnostic != "" {
		t.Fatalf("up: %s %s", state, diagnostic)
	}
	broken := strings.Replace(freeProbePool, `"state":"free"`, `"state":"broken"`, 1)
	if broken == freeProbePool {
		t.Fatal("fixture did not change; update the replacement string")
	}
	f.write(t, "status", broken)
	if p, err := f.PoolStatus(ctx); err != nil || p.Ready != 0 {
		t.Fatalf("status with a broken member: %+v, %v", p, err)
	}
	if s, err := f.readPool(ctx); err != nil || s.Members[0].Ready {
		t.Fatalf("a broken member reads as ready: %+v, %v", s.Members, err)
	}
}

// A pool status killed by a signal (seen 12 Dec when a service restart stopped the unit during a lease renewal) says
// so instead of a puzzling "exited -1".
func TestX86SimPoolStatusKilledBySignal(t *testing.T) {
	f := fakeX86SimPool(t)
	f.write(t, "killed_status", "")
	_, err := f.readPool(t.Context())
	if err == nil || !strings.Contains(err.Error(), "stopped by a signal") || strings.Contains(err.Error(), "-1") {
		t.Fatalf("killed pool status: %v", err)
	}
}
