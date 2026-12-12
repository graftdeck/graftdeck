package backend

import (
	"context"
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

	"graftdeck/internal/config"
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
	dir := t.TempDir()
	bin := filepath.Join(dir, "x86sim")
	writePoolFile(t, bin, `#!/bin/bash
cd "${0%/*}" || exit 88
{ printf '%s' "$1"; shift_args=("$@"); for arg in "${shift_args[@]:1}"; do printf '|%s' "$arg"; done; printf '\n'; } >> calls
case "$1 $2" in
  "pool status") cat status ;;
  "pool take")
    if test -f take_error; then cat take_error >&2; exit 1; fi
    cat take_name
    if test -f after_take; then cp after_take status; fi ;;
  "pool renew") echo 'pool: gdprobe-1 held until 1797060757 (unix time)' ;;
  "pool release")
    if test -f release_error; then cat release_error >&2; exit 1; fi
    echo 'pool: gdprobe-1 released (reset: erase)'
    cp resetting status ;;
  "pool up")
    cat up_output
    if test -f slow_up; then exec sleep 3; fi
    if test -f up_error; then cat up_error >&2; exit 1; fi
    cp free status ;;
  "pool down") cp empty status ;;
  "device create"|"device delete"|"--phone gdprobe-1") exit 0 ;;
  *) exit 89 ;;
esac
`, 0o700)
	x := NewX86Sim([]string{bin}, []string{"bash", "-c"}, dir, time.Minute)
	c := config.Default()
	c.Paths.Sessions = dir
	c.Backend.X86Sim.Pool.Name = "gdprobe"
	c.Backend.X86Sim.Pool.Size = 1
	c.Backend.X86Sim.Pool.OS = "27.2"
	x.ConfigurePool(c)
	f := &poolFixture{X86Sim: x, dir: dir, cfg: c}
	for name, value := range map[string]string{
		"status": emptyProbePool, "empty": emptyProbePool, "free": freeProbePool, "resetting": resettingProbePool,
		"take_name": "gdprobe-1\n", "up_output": probeUpOutput,
	} {
		f.write(t, name, value)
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
	writePoolFile(t, f.poolOwnershipPath(), f.pool.OS, 0o600)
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
	calls := slices.DeleteFunc(f.calls(t), func(s string) bool { return strings.HasPrefix(s, "pool|status|") })
	want := []string{
		"pool|up|1|--pool|gdprobe|--model|iPhone 17 Pro|--os|27.2",
		"pool|take|--pool|gdprobe|--ttl|900|--reset|erase|--holder|graftdeck probe",
		"--phone|gdprobe-1|wait|home|5",
		"pool|renew|gdprobe-1|--pool|gdprobe|--ttl|900",
		"pool|release|gdprobe-1|--pool|gdprobe|--reset|erase",
		"device|delete|scold|--stop",
	}
	if !slices.Equal(calls, want) {
		t.Fatalf("calls = %q, want %q", calls, want)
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
	if f.ownsPool() || len(f.calls(t)) != 1 {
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
	if !slices.Equal(down, []string{"pool|down|--pool|gdprobe|--delete"}) || f.ownsPool() {
		t.Fatalf("down %v, still owned %v", down, f.ownsPool())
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
		if call != "pool|status|--pool|gdprobe|--json" {
			t.Fatalf("stale session touched the reused phone: %q", call)
		}
	}
	f.write(t, "release_error", "x86sim pool: gdprobe-1 is not taken (resetting: released; reset erase)")
	current := WithLeaseSession(t.Context(), "second")
	_, finish, err := f.poolDeviceContext(current, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Release(current, d); err == nil {
		t.Error("release ran while a current request could still access the phone")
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
