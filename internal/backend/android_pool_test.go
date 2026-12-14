package backend

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func androidPoolFixture(t *testing.T) (*Android, string) {
	t.Helper()
	a, root := androidFixture(t)
	a.cfg.Pool.Size = 1
	a.cfg.SnapshotReset = "off" // the pool without snapshots; androidSnapshotFixture turns them on
	a.cfg.Pool.MeminfoPath = filepath.Join(root, "engine meminfo ' test")
	setAndroidMemAvailable(t, a, 16<<20)
	return a, root
}

func setAndroidMemAvailable(t *testing.T, a *Android, kb int) {
	t.Helper()
	writeAndroidFile(t, a.cfg.Pool.MeminfoPath, fmt.Appendf(nil, "MemFree: 99999999 kB\nMemAvailable: %d kB\n", kb), 0o600)
}

func checkAndroidPool(t *testing.T, a *Android) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if note, err := a.poolTick(ctx); note != "" || err != nil {
		t.Fatalf("pool tick: %q: %v", note, err)
	}
}

func waitAndroid(t *testing.T, msg string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", msg)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func androidPoolStatus(t *testing.T, a *Android) PoolStatus {
	t.Helper()
	status, err := a.PoolStatus(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return status
}

func androidFleetIDs(t *testing.T, a *Android) []string {
	t.Helper()
	groups, err := a.fleet(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(groups))
	for _, g := range groups {
		ids = append(ids, g.Name)
	}
	return ids
}

func TestAndroidPoolLeasesOnceAndCleansWorkspace(t *testing.T) {
	a, root := androidPoolFixture(t)
	a.cfg.MaxInstances = 2
	checkAndroidPool(t, a)
	status := androidPoolStatus(t, a)
	ids := androidFleetIDs(t, a)
	if status.Size != 1 || status.Ready != 1 || status.Filling != 0 || status.Leased != 0 ||
		status.Model != "Phone" || status.Runtime != a.cfg.Build || status.Note != "" || len(ids) != 1 || !a.owns(ids[0]) {
		t.Fatalf("ready pool status %+v, fleet %v", status, ids)
	}
	awake, err := os.ReadFile(filepath.Join(root, "awake"))
	if err != nil || !strings.Contains(string(awake), "svc power stayon true") {
		t.Fatalf("spare was not kept awake: %q, %v", awake, err)
	}
	other := NewAndroid(a.cfg, a.state, false, 4096)
	type result struct {
		session string
		d       Device
		err     error
	}
	results := make(chan result, 2)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	for session, engine := range map[string]*Android{"first": a, "second": other} {
		go func() {
			d, err := engine.Create(ctx, session, Target{})
			results <- result{session, d, err}
		}()
	}
	var warm, cold result
	for range 2 {
		select {
		case r := <-results:
			if r.err != nil {
				t.Fatal(r.err)
			}
			switch r.d.State {
			case "running":
				warm = r
			case "stopped":
				cold = r
			default:
				t.Fatalf("unexpected device state: %+v", r)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if warm.d.ID != ids[0] || warm.d.ID == a.group(warm.session) || cold.d.ID == "" || cold.d.ID != a.group(cold.session) {
		t.Fatalf("want one warm lease and one cold: warm=%+v cold=%+v", warm, cold)
	}
	if status := androidPoolStatus(t, other); status.Ready != 0 || status.Leased != 1 {
		t.Fatalf("cross-process lease count: %+v", status)
	}
	if _, err := other.Create(ctx, "blocked", Target{Device: "Tablet"}); err == nil || !strings.Contains(err.Error(), "instance limit") {
		t.Fatalf("a leased spare was treated as an eviction target: %v", err)
	}
	// Boot through a fresh backend to verify that taking a spare does not bypass ADB bookkeeping.
	restarted := NewAndroid(a.cfg, a.state, false, 4096)
	before, err := os.ReadFile(filepath.Join(root, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	if err := restarted.Boot(ctx, warm.d); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(filepath.Join(root, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	bootCalls := string(after[len(before):])
	if _, ok := restarted.addresses.Load(warm.d.ID); !ok || strings.Contains(bootCalls, " start") ||
		!strings.Contains(bootCalls, "adb connect") || !strings.Contains(bootCalls, "ro.serialno") || !strings.Contains(bootCalls, "sys.boot_completed") {
		t.Fatalf("warm Boot commands: %s", bootCalls)
	}
	src := filepath.Join(root, "a project")
	data := []byte("private project data")
	writeAndroidFile(t, filepath.Join(src, "private.txt"), data, 0o600)
	remote, err := restarted.Sync(ctx, warm.session, src)
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := filepath.EvalSymlinks(a.cfg.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(workspace, warm.d.ID, filepath.Base(src)); remote != want {
		t.Fatalf("session synced to %q, want %q", remote, want)
	}
	if got, err := os.ReadFile(filepath.Join(remote, "private.txt")); string(got) != string(data) || err != nil {
		t.Fatalf("sync payload %q, %v", got, err)
	}
	if err := other.Release(ctx, warm.d); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(remote)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("session workspace survived Release: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "group-"+warm.d.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("leased CVD group survived Release: %v", err)
	}
	checkAndroidPool(t, a)
	next, err := other.Create(ctx, "new-org", Target{})
	if err != nil || next.State != "running" || next.ID == warm.d.ID {
		t.Fatalf("expected a fresh ready group: %+v, %v", next, err)
	}
	if _, err := os.Stat(filepath.Join(a.cfg.Workspace, next.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("replacement inherited a session workspace: %v", err)
	}
}

func TestAndroidPoolSchedulerRespectsMemoryAndRefills(t *testing.T) {
	a, _ := androidPoolFixture(t)
	needKB := (a.cfg.Pool.ReserveMB + a.cfg.MemoryMB) * 1024
	setAndroidMemAvailable(t, a, needKB-1)
	a.cfg.Pool.CheckEvery = "25ms"
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	done := make(chan struct{})
	go func() { defer close(done); a.StartPool(ctx) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("pool did not exit after cancellation")
		}
	}()
	waitAndroid(t, "memory reserve notice", func() bool { return strings.Contains(androidPoolStatus(t, a).Note, "memory") })
	if ids := androidFleetIDs(t, a); len(ids) != 0 {
		t.Fatalf("pool exceeded its reserve: %v", ids)
	}
	meminfo := a.cfg.Pool.MeminfoPath
	writeAndroidFile(t, meminfo+".new", fmt.Appendf(nil, "MemAvailable: %d kB\n", needKB), 0o600)
	if err := os.Rename(meminfo+".new", meminfo); err != nil {
		t.Fatal(err)
	}
	waitAndroid(t, "a ready spare at the memory boundary", func() bool { return androidPoolStatus(t, a).Ready == 1 })
	d, err := a.Create(ctx, "take", Target{})
	if err != nil || d.State != "running" {
		t.Fatalf("take: %+v, %v", d, err)
	}
	waitAndroid(t, "background refill", func() bool {
		s := androidPoolStatus(t, a)
		return s.Ready == 1 && s.Leased == 1
	})
}

func TestAndroidPoolAdoptsShrinksAndRemovesMissingOrBroken(t *testing.T) {
	a, root := androidPoolFixture(t)
	a.cfg.Pool.Size = 2
	checkAndroidPool(t, a)
	checkAndroidPool(t, a)
	ids := androidFleetIDs(t, a)
	if len(ids) != 2 {
		t.Fatalf("want two spares: %v", ids)
	}
	cfg := a.cfg
	cfg.Pool.Size = 1
	again := NewAndroid(cfg, a.state, false, 4096)
	checkAndroidPool(t, again)
	surviving := androidFleetIDs(t, again)
	if len(surviving) != 1 || surviving[0] != ids[0] || androidPoolStatus(t, again).Ready != 1 {
		t.Fatalf("restart and shrink did not adopt the survivor: %v", surviving)
	}
	if _, ok := again.addresses.Load(surviving[0]); !ok {
		t.Fatal("restart did not verify the survivor over ADB")
	}
	// A stale record with no CVD group must leave room for a replacement.
	if err := os.Remove(filepath.Join(root, "group-"+surviving[0])); err != nil {
		t.Fatal(err)
	}
	checkAndroidPool(t, again)
	ids = androidFleetIDs(t, again)
	if len(ids) != 1 || ids[0] == surviving[0] {
		t.Fatalf("missing group was not replaced: %v", ids)
	}
	writeAndroidFile(t, filepath.Join(root, "never-boot"), nil, 0o600)
	setAndroidMemAvailable(t, again, 0)
	after := NewAndroid(cfg, a.state, false, 4096)
	if note, err := after.poolTick(t.Context()); err != nil || !strings.Contains(note, "memory") {
		t.Fatalf("broken spare reconciliation: %q, %v", note, err)
	}
	if ids := androidFleetIDs(t, after); len(ids) != 0 || androidPoolStatus(t, after).Ready != 0 {
		t.Fatalf("kept a running spare whose boot check failed: %v", ids)
	}
}

func TestAndroidPoolEvictsSpareForAnotherModel(t *testing.T) {
	for _, filling := range []bool{false, true} {
		t.Run(fmt.Sprintf("filling=%t", filling), func(t *testing.T) {
			a, root := androidPoolFixture(t)
			a.cfg.MaxInstances = 1
			a.cfg.BootTimeout = "12s"
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			var result chan error
			if filling {
				writeAndroidFile(t, filepath.Join(root, "never-boot"), nil, 0o600)
				result = make(chan error, 1)
				go func() { _, err := a.poolTick(ctx); result <- err }()
				waitAndroid(t, "an in-flight boot probe", func() bool {
					calls, _ := os.ReadFile(filepath.Join(root, "calls"))
					return strings.Contains(string(calls), "sys.boot_completed") && androidPoolStatus(t, a).Filling == 1
				})
			} else {
				checkAndroidPool(t, a)
			}
			other := NewAndroid(a.cfg, a.state, false, 4096)
			if filling {
				if note, err := other.poolTick(ctx); err != nil || !strings.Contains(note, "another process") {
					t.Fatalf("a second filler interfered with the active boot: %q, %v", note, err)
				}
			}
			old := androidFleetIDs(t, a)
			d, err := other.Create(ctx, "tablet", Target{Device: "Tablet"})
			if err != nil || d.State != "stopped" || d.ID != other.group("tablet") {
				t.Fatalf("wrong-model session could not evict spare %v: %+v, %v", old, d, err)
			}
			if current := androidFleetIDs(t, a); len(old) != 1 || len(current) != 1 || current[0] != d.ID || current[0] == old[0] {
				t.Fatalf("old fleet %v, current fleet %v", old, current)
			}
			if result != nil {
				select {
				case err := <-result:
					if err != nil {
						t.Fatalf("eviction was reported as a failed fill: %v", err)
					}
				case <-ctx.Done():
					t.Fatal("evicted fill did not exit")
				}
			}
			if s := androidPoolStatus(t, a); s.Ready != 0 || s.Filling != 0 || s.Leased != 0 {
				t.Fatalf("evicted spare is still recorded: %+v", s)
			}
		})
	}
}

func TestAndroidMemoryPressureEvictsOnlyUnleasedBootingSpare(t *testing.T) {
	for _, leased := range []bool{false, true} {
		t.Run(fmt.Sprintf("leased=%t", leased), func(t *testing.T) {
			a, root := androidAutoFixture(t)
			a.cfg.Pool.Size = 1
			a.cfg.SnapshotReset = "off"
			a.cfg.BootTimeout = "8s"
			setAndroidMemAvailable(t, a, 16<<20)
			probe := filepath.Join(root, "engine.sh")
			writeAndroidFile(t, probe, []byte(`case "$1" in
'nproc && exec cat /proc/loadavg') printf '4\n'; exec cat "$2" ;;
`+shellQuote(a.meminfoCommand())+`)
    if [ -f "${2%/*}/pressure-group" ] && [ -f "${2%/*}/group-$(cat "${2%/*}/pressure-group")" ]; then
        printf 'MemAvailable: 1 kB\n'
    else
        exec sh -c "$1"
    fi ;;
*) exec sh -c "$1" ;;
esac
`), 0o600)
			ctx, cancel := context.WithTimeout(t.Context(), 9*time.Second)
			defer cancel()
			var result chan error
			if leased {
				checkAndroidPool(t, a)
				if d, err := a.Create(ctx, "owner", Target{}); err != nil || d.State != "running" {
					t.Fatalf("leasing the ready spare: %+v, %v", d, err)
				}
			} else {
				writeAndroidFile(t, filepath.Join(root, "never-boot"), nil, 0o600)
				result = make(chan error, 1)
				go func() { _, err := a.poolTick(ctx); result <- err }()
				waitAndroid(t, "unleased spare using memory before Android is ready", func() bool {
					calls, _ := os.ReadFile(filepath.Join(root, "calls"))
					return strings.Contains(string(calls), "sys.boot_completed") && androidPoolStatus(t, a).Filling == 1
				})
			}
			old := androidFleetIDs(t, a)
			if len(old) != 1 {
				t.Fatalf("expected one spare, got %v", old)
			}
			writeAndroidFile(t, filepath.Join(root, "pressure-group"), []byte(old[0]), 0o600)
			d, err := a.Create(ctx, "tablet", Target{Device: "Tablet"})
			if leased {
				var room RoomError
				if d.ID != "" || !errors.As(err, &room) {
					t.Fatalf("expected memory refusal while the spare is leased: %+v, %v", d, err)
				}
				if ids := androidFleetIDs(t, a); len(ids) != 1 || ids[0] != old[0] || androidPoolStatus(t, a).Leased != 1 {
					t.Fatalf("memory eviction touched the existing lease: %v", ids)
				}
				return
			}
			if err != nil || d.ID != a.group("tablet") {
				t.Fatalf("memory eviction did not make room for the session: %+v, %v", d, err)
			}
			if ids := androidFleetIDs(t, a); len(ids) != 1 || ids[0] != d.ID {
				t.Fatalf("evicted spare remained in the fleet: %v", ids)
			}
			select {
			case err := <-result:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal("evicted filler kept booting")
			}
		})
	}
}

func TestAndroidPoolBacksOffAfterPartialCreate(t *testing.T) {
	a, root := androidPoolFixture(t)
	a.cfg.Pool.CheckEvery = "300ms"
	fail := filepath.Join(root, "partial-create")
	writeAndroidFile(t, fail, nil, 0o600)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	done := make(chan struct{})
	go func() { defer close(done); a.StartPool(ctx) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("pool did not exit after cancellation")
		}
	}()
	waitAndroid(t, "the failed create outcome", func() bool {
		return strings.Contains(androidPoolStatus(t, a).Note, "cannot create")
	})
	failedAt := time.Now()
	if ids := androidFleetIDs(t, a); len(ids) != 0 {
		t.Fatalf("partial Cuttlefish group was not removed: %v", ids)
	}
	if err := os.Remove(fail); err != nil {
		t.Fatal(err)
	}
	waitAndroid(t, "a ready spare after backoff", func() bool { return androidPoolStatus(t, a).Ready == 1 })
	if elapsed := time.Since(failedAt); elapsed < 550*time.Millisecond {
		t.Fatalf("retry skipped the backoff: ready after %s", elapsed)
	}
}

func TestAndroidPoolYieldsToSessionWaitingOnEngine(t *testing.T) {
	a, root := androidPoolFixture(t)
	shell := filepath.Join(root, "pause-memory")
	writeAndroidFile(t, shell, []byte(`#!/bin/sh
set -eu
root=$1
line=$2
case "$line" in
  "exec 'cat' "*)
    touch "$root/probing"
    while [ ! -e "$root/continue" ]; do sleep .02; done;;
esac
exec sh -c "$line"
`), 0o700)
	a.cfg.Shell = []string{"sh", shell, root}
	other := NewAndroid(a.cfg, a.state, false, 4096)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	poolResult := make(chan string, 1)
	go func() {
		note, err := a.poolTick(ctx)
		if err != nil {
			note = err.Error()
		}
		poolResult <- note
	}()
	waitAndroid(t, "paused memory probe", func() bool {
		_, err := os.Stat(filepath.Join(root, "probing"))
		return err == nil
	})
	created := make(chan error, 1)
	go func() { _, err := other.Create(ctx, "waiting", Target{}); created <- err }()
	waitAndroid(t, "session's create reservation", func() bool {
		unlock, busy, err := a.tryLock(ctx, "session-create")
		if err != nil {
			t.Fatal(err)
		}
		if !busy {
			unlock()
		}
		return busy
	})
	writeAndroidFile(t, filepath.Join(root, "continue"), nil, 0o600)
	select {
	case note := <-poolResult:
		if !strings.Contains(note, "session is waiting") {
			t.Fatalf("background fill did not yield: %q", note)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case err := <-created:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if ids := androidFleetIDs(t, a); len(ids) != 1 || ids[0] != other.group("waiting") {
		t.Fatalf("unexpected fleet after serving the waiting session: %v", ids)
	}
}

// A running spare that was not ready yet when Graftdeck stopped is adopted after a restart only with adbd under its
// own user, as a cold boot leaves it: one that stopped inside a snapshot take can have adbd still root.
func TestAndroidPoolAdoptsAnUnreadySpareOnlyWithoutRoot(t *testing.T) {
	for _, rooted := range []bool{false, true} {
		t.Run(fmt.Sprintf("root %v", rooted), func(t *testing.T) {
			a, root := androidPoolFixture(t)
			checkAndroidPool(t, a)
			ids := androidFleetIDs(t, a)
			if len(ids) != 1 {
				t.Fatalf("fleet %v", ids)
			}
			g := ids[0]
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
			line, err := os.ReadFile(filepath.Join(root, "group-"+g))
			if err != nil {
				t.Fatal(err)
			}
			fields := strings.Fields(string(line))
			if rooted {
				writeAndroidFile(t, filepath.Join(root, "rooted-"+fields[len(fields)-1]), nil, 0o600)
			}
			a.addresses.Delete(g) // a new process
			checkAndroidPool(t, a)
			ids = androidFleetIDs(t, a)
			spares, err = a.readSpareRecords()
			if err != nil || len(ids) != 1 || !spares[ids[0]].Ready {
				t.Fatalf("fleet %v, records %v, %v", ids, spares, err)
			}
			if adopted := ids[0] == g; adopted == rooted {
				t.Fatalf("root adbd %v: adopted %v", rooted, adopted)
			}
		})
	}
}
