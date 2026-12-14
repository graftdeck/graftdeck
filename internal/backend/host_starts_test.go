package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/store"
)

func writeHostStart(t *testing.T, l hostStarts, key string, entry hostStart) string {
	t.Helper()
	p := filepath.Join(string(l), hostStartPrefix(key)+"test.start")
	if entry.Engine == "" {
		entry.Engine = hostStartEngine(key)
	}
	data, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	writeAndroidFile(t, p, data, 0o600)
	return p
}

func TestHostStartsPrunesDeadAndExpiredWorkers(t *testing.T) {
	l := coldStartsAt(t.TempDir())
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	host, _, _ := strings.Cut(store.ThisWorker(), ":")
	now := time.Now()
	dead := writeHostStart(t, l, "dead", hostStart{MiB: 128, Worker: fmt.Sprintf("%s:%d", host, cmd.Process.Pid), Expires: now.Add(time.Minute)})
	expired := writeHostStart(t, l, "expired", hostStart{MiB: 128, Worker: store.ThisWorker(), Expires: now.Add(-time.Second)})
	live := writeHostStart(t, l, "live", hostStart{MiB: 256, Worker: store.ThisWorker(), Expires: now.Add(time.Minute)})
	release, err := l.reserve(t.Context(), "new", now.Add(time.Minute), true, func(pending uint64) (uint64, error) {
		if pending != 256 {
			t.Errorf("pending memory = %d MiB, want only the live worker's 256 MiB", pending)
		}
		return 128, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	for _, p := range []string{dead, expired} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("stale reservation %s: %v", p, err)
		}
	}
	if _, err := os.Stat(live); err != nil {
		t.Fatal(err)
	}
}

func TestHostStartsExcludesConcurrentMemorySamples(t *testing.T) {
	defer func(wait time.Duration) { hostStartLockWait = wait }(hostStartLockWait)
	hostStartLockWait = 200 * time.Millisecond
	l := coldStartsAt(t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	entered, admit := make(chan struct{}), make(chan struct{})
	result := make(chan error, 1)
	go func() {
		_, err := l.reserve(ctx, "android:a", time.Now().Add(time.Minute), true, func(uint64) (uint64, error) {
			close(entered)
			select {
			case <-admit:
				return 3584, nil
			case <-ctx.Done():
				return 0, ctx.Err()
			}
		})
		result <- err
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("first controller did not enter admission")
	}
	var room RoomError
	expires := time.Now().Add(time.Minute)
	if _, err := l.reserve(ctx, "iphone:b", expires, false, func(uint64) (uint64, error) {
		t.Error("second controller sampled memory during the first admission")
		return 3200, nil
	}); !errors.As(err, &room) {
		t.Fatalf("concurrent admission should return RoomError: %v", err)
	}
	close(admit)
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("first controller did not finish admission")
	}
	if _, err := l.reserve(ctx, "iphone:b", expires, false, func(pending uint64) (uint64, error) {
		if pending != 3584 {
			t.Errorf("second admission saw %d MiB pending, want the first controller's 3584 MiB", pending)
		}
		return 3200, nil
	}); err != nil {
		t.Fatal(err)
	}
}

func coldStartIOSFixture(t *testing.T, root string) (*X86Sim, config.Config) {
	t.Helper()
	bin := filepath.Join(root, "x86sim")
	writeAndroidFile(t, bin, []byte(`#!/bin/sh
set -eu
root=`+shellQuote(root)+`
case "$1" in
    limits) cat "$root/ios-limits";;
    start)
        : > "$root/ios-started"
        [ ! -f "$root/ios-fails" ];;
    --phone)
        if [ "$3" = snapshot ]; then printf '%s\n' `+shellQuote(usableHomeSnapshot)+`; exit; fi
        : > "$root/ios-at-home-wait"
        while [ -f "$root/ios-hold" ]; do sleep 0.02; done;;
    *) exit 2;;
esac
`), 0o700)
	cfg := config.Default()
	cfg.Paths.Home, cfg.Paths.Sessions = root, filepath.Join(root, "sessions")
	cfg.Panel.PoolMemory.IOSMiB = 2400
	x := NewX86Sim([]string{bin}, []string{"sh", "-c"}, root, 4*time.Second)
	x.ShellBin = bin
	x.ConfigurePool(cfg)
	return x, cfg
}

func TestAndroidColdStartWaitsForIPhoneReservation(t *testing.T) {
	a, root := androidAutoFixture(t)
	setAndroidMemAvailable(t, a, (a.deviceMiB+a.cfg.ReserveMiB)*1024)
	x, _ := coldStartIOSFixture(t, root)
	writeAndroidFile(t, filepath.Join(root, "ios-limits"), []byte(`{"limits":{"min_free_mb":3200},"usage":{"mem_available_mb":5632}}`), 0o600)
	hold := filepath.Join(root, "ios-hold")
	writeAndroidFile(t, hold, nil, 0o600)
	defer os.Remove(hold)
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- x.boot(ctx, Device{ID: "s1"}, false) }()
	waitAndroid(t, "x86sim home wait", func() bool {
		_, err := os.Stat(filepath.Join(root, "ios-at-home-wait"))
		return err == nil
	})
	d, err := a.Create(ctx, "blocked", Target{})
	var room RoomError
	if d.ID != "" || !errors.As(err, &room) || !strings.Contains(room.Error(), "needs 8832 MiB") {
		t.Fatalf("Android admitted while x86sim held 3200 MiB: %+v, %v", d, err)
	}
	if err := os.Remove(hold); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("x86sim did not finish boot")
	}
	if d, err := a.Create(ctx, "admitted", Target{}); d.ID == "" || err != nil {
		t.Fatalf("Android did not admit after x86sim finished: %+v, %v", d, err)
	}
}

func TestIPhoneColdStartRetriesAfterAndroidReservationExpires(t *testing.T) {
	a, root := androidAutoFixture(t)
	setAndroidMemAvailable(t, a, 5632*1024)
	x, cfg := coldStartIOSFixture(t, root)
	cfg.Paths.Sessions = filepath.Join(t.TempDir(), "other-location")
	x.ConfigurePool(cfg)
	x.ConfigureColdStarts(cfg)
	writeAndroidFile(t, filepath.Join(root, "ios-limits"), []byte(`{"limits":{"min_free_mb":0},"usage":{"mem_available_mb":5632}}`), 0o600)
	d, err := a.Create(t.Context(), "android-first", Target{})
	if err != nil {
		t.Fatal(err)
	}
	var room RoomError
	boot := func() error {
		return x.BootWithRoom(t.Context(), Device{ID: "s1"}, time.Now().Add(3*time.Second), func(*store.RoomWaiting) {})
	}
	if err := boot(); !errors.As(err, &room) || !strings.Contains(room.Error(), "needs 2400 MiB") {
		t.Fatalf("x86sim did not defer to the pending Android start and use configured cost: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "ios-started")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("x86sim was called to start before admission: %v", err)
	}
	a.hostStarts().forget("android:" + d.ID)
	expired := writeHostStart(t, a.hostStarts(), "android:"+d.ID, hostStart{MiB: uint64(a.deviceMiB), Worker: store.ThisWorker(), Expires: time.Now().Add(-time.Second)})
	if err := boot(); err != nil {
		t.Fatalf("x86sim did not start after expiry: %v", err)
	}
	for _, name := range []string{"ios-started", "ios-at-home-wait"} {
		if _, err := os.Stat(filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(expired); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expired Android start still in ledger: %v", err)
	}
}

func TestIPhoneColdStartReleasesReservationOnFailure(t *testing.T) {
	a, root := androidAutoFixture(t)
	setAndroidMemAvailable(t, a, 5632*1024)
	x, _ := coldStartIOSFixture(t, root)
	writeAndroidFile(t, filepath.Join(root, "ios-fails"), nil, 0o600)
	writeAndroidFile(t, filepath.Join(root, "ios-limits"), []byte(`{"limits":{"min_free_mb":3200},"usage":{"mem_available_mb":5632}}`), 0o600)
	if err := x.BootWithRoom(t.Context(), Device{ID: "s1"}, time.Now().Add(3*time.Second), func(*store.RoomWaiting) {}); err == nil {
		t.Fatal("fake start should fail")
	}
	if d, err := a.Create(t.Context(), "after-failure", Target{}); d.ID == "" || err != nil {
		t.Fatalf("failed iPhone start still occupied host memory: %+v, %v", d, err)
	}
}

func TestAndroidColdStartDoesNotCountAStaleStoppedFleetEntry(t *testing.T) {
	a, root := androidAutoFixture(t)
	setAndroidMemAvailable(t, a, (2*a.deviceMiB+a.cfg.ReserveMiB)*1024)
	d, err := a.Create(t.Context(), "first", Target{})
	if err != nil {
		t.Fatal(err)
	}
	unlock, busy, err := store.TryLockFile(filepath.Join(string(a.hostStarts()), "ledger.lock"))
	if err != nil || busy {
		t.Fatalf("could not hold the admission lock during boot: %v, %v", busy, err)
	}
	releaseLock := false
	defer func() {
		if !releaseLock {
			unlock()
		}
	}()
	hold := filepath.Join(root, "never-boot")
	writeAndroidFile(t, hold, nil, 0o600)
	defer os.Remove(hold)
	result := make(chan error, 1)
	go func() { result <- a.Boot(t.Context(), d) }()
	waitAndroid(t, "Android boot poll", func() bool {
		calls, _ := os.ReadFile(filepath.Join(root, "calls"))
		return strings.Contains(string(calls), "sys.boot_completed")
	})
	entries, err := filepath.Glob(filepath.Join(string(a.hostStarts()), "*.start"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("one Android boot had %d reservations: %v", len(entries), err)
	}
	if err := os.Remove(hold); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	unlock()
	releaseLock = true
	// A stale CVD report still calls the first VM stopped after the host has
	// accounted for its allocation and Android has confirmed boot.
	groupFile := filepath.Join(root, "group-"+d.ID)
	body, err := os.ReadFile(groupFile)
	if err != nil {
		t.Fatal(err)
	}
	writeAndroidFile(t, groupFile, []byte(strings.Replace(string(body), "Running", "Stopped", 1)), 0o600)
	setAndroidMemAvailable(t, a, (a.deviceMiB+a.cfg.ReserveMiB)*1024)
	if d, err := a.Create(t.Context(), "second", Target{}); d.ID == "" || err != nil {
		t.Fatalf("stale fleet status double-counted memory: %+v, %v", d, err)
	}
}

// A start that arrives while another samples memory waits for that check instead of being refused at once (opens
// that arrive together are the normal case when several agents start), then sees the first start's reservation.
func TestHostStartsWaitsForAnotherMemorySample(t *testing.T) {
	l := coldStartsAt(t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	entered, admit := make(chan struct{}), make(chan struct{})
	first := make(chan error, 1)
	go func() {
		_, err := l.reserve(ctx, "android:a", time.Now().Add(time.Minute), true, func(uint64) (uint64, error) {
			close(entered)
			<-admit
			return 3584, nil
		})
		first <- err
	}()
	<-entered
	time.AfterFunc(300*time.Millisecond, func() { close(admit) })
	var seen uint64
	release, err := l.reserve(ctx, "iphone:b", time.Now().Add(time.Minute), false, func(pending uint64) (uint64, error) {
		seen = pending
		return 3200, nil
	})
	if err != nil || seen != 3584 {
		t.Fatalf("second start = %v, saw %d MiB pending, want the first start's 3584", err, seen)
	}
	release()
	if err := <-first; err != nil {
		t.Fatal(err)
	}
}

// x86sim admits its own concurrent starts, so an iPhone counts only other engines' pending starts; Android, which no
// one else admits, counts every pending start (an iPhone waited for another iPhone for 408 s on the test PC).
func TestHostStartsIPhoneIgnoresOtherIPhonesButCountsAndroid(t *testing.T) {
	l := coldStartsAt(t.TempDir())
	later := time.Now().Add(time.Minute)
	writeHostStart(t, l, "iphone:first", hostStart{MiB: 3072, Worker: store.ThisWorker(), Expires: later})
	writeHostStart(t, l, "android:first", hostStart{MiB: 3584, Worker: store.ThisWorker(), Expires: later})
	var seen uint64
	release, err := l.reserve(t.Context(), "iphone:second", later, false, func(pending uint64) (uint64, error) {
		seen = pending
		return 3072, nil
	})
	if err != nil || seen != 3584 {
		t.Fatalf("iPhone saw %d MiB pending (%v), want only the Android start's 3584", seen, err)
	}
	defer release()
	if _, err := l.reserve(t.Context(), "android:second", later, true, func(pending uint64) (uint64, error) {
		seen = pending
		return 3584, nil
	}); err != nil || seen != 3072+3584+3072 {
		t.Fatalf("Android saw %d MiB pending (%v), want both iPhones and the Android start", seen, err)
	}
}

// With session.room_wait "0" there is no room budget: iOS keeps x86sim's own wait for memory, so a pending Android
// start does not refuse it here; the iPhone's start is still recorded for Android to see.
func TestIPhoneColdStartWithoutRoomBudgetIsRecordedNotRefused(t *testing.T) {
	a, root := androidAutoFixture(t)
	setAndroidMemAvailable(t, a, 5632*1024)
	x, cfg := coldStartIOSFixture(t, root)
	x.ConfigureColdStarts(cfg)
	writeAndroidFile(t, filepath.Join(root, "ios-limits"), []byte(`{"limits":{"min_free_mb":0},"usage":{"mem_available_mb":5632}}`), 0o600)
	if _, err := a.Create(t.Context(), "android-first", Target{}); err != nil {
		t.Fatal(err)
	}
	if err := x.boot(t.Context(), Device{ID: "s1"}, false); err != nil {
		t.Fatalf("an iPhone without a room budget was refused: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "ios-started")); err != nil {
		t.Fatalf("x86sim was not asked to start: %v", err)
	}
}

// Another iPhone's pending start does not hold an iPhone back: x86sim admits its own starts.
func TestIPhoneColdStartDoesNotWaitForAnotherIPhone(t *testing.T) {
	a, root := androidAutoFixture(t)
	x, cfg := coldStartIOSFixture(t, root)
	x.ConfigureColdStarts(cfg)
	writeHostStart(t, a.hostStarts(), "iphone:other", hostStart{MiB: 3200, Worker: store.ThisWorker(), Expires: time.Now().Add(time.Minute)})
	writeAndroidFile(t, filepath.Join(root, "ios-limits"), []byte(`{"limits":{"min_free_mb":3200},"usage":{"mem_available_mb":5632}}`), 0o600)
	if err := x.BootWithRoom(t.Context(), Device{ID: "s1"}, time.Now().Add(3*time.Second), func(*store.RoomWaiting) {}); err != nil {
		t.Fatalf("an iPhone waited for another iPhone's start: %v", err)
	}
}
