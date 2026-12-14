package session

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/projects"
	"github.com/graftdeck/graftdeck/internal/store"
)

type namedBackend struct {
	backend.Backend
	kind string
}

func androidRoomManager(t *testing.T) *Manager {
	t.Helper()
	m, _ := androidRoomFixture(t)
	return m
}

func androidRoomFixture(t *testing.T, cvdWrapper ...string) (*Manager, string) {
	t.Helper()
	root := t.TempDir()
	cfg := config.Default().Backend.Android
	cfg.Capacity, cfg.MaxInstances = "fixed", 1
	cfg.BootTimeout = "3s"
	cfg.ImageDir, cfg.Workspace = filepath.Join(root, "image"), filepath.Join(root, "work")
	for _, name := range []string{"bin/launch_cvd", "boot.img"} {
		p := filepath.Join(cfg.ImageDir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("fake"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cvd, err := filepath.Abs("../backend/testdata/android/cvd.sh")
	if err != nil {
		t.Fatal(err)
	}
	adb := filepath.Join(filepath.Dir(cvd), "adb.sh")
	cfg.CVD = append(cvdWrapper, "sh", cvd, root)
	cfg.ADB = []string{"sh", adb, root}
	m := newTestManager(t, backend.NewAndroid(cfg, filepath.Join(root, "backend"), false, 4096))
	m.MaxConcurrent, m.RoomWait = 8, 6*time.Second
	return m, root
}

func occupyAndroidRoom(t *testing.T, m *Manager) *store.Session {
	t.Helper()
	x, err := m.Up(t.Context(), agent, "", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	return x
}

func startQueuedAndroid(t *testing.T, ctx context.Context, m *Manager) (*store.Session, <-chan error) {
	t.Helper()
	x, err := m.Prepare(agent, "", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := m.Start(ctx, agent, x.ID); done <- err }()
	return x, done
}

func waitForAndroidPosition(t *testing.T, m *Manager, x *store.Session, ahead int) {
	t.Helper()
	until := time.Now().Add(4 * time.Second)
	for time.Now().Before(until) {
		latest, err := m.Store.Get(x.ID)
		if err != nil || latest.State != store.Preparing {
			t.Fatalf("session stopped preparing: %+v, %v", latest, err)
		}
		p := m.SessionPreparing(t.Context(), latest)
		if p != nil && p.Waiting != nil && p.Waiting.For == "android device" && p.Waiting.Ahead != nil && *p.Waiting.Ahead == ahead && !p.Waiting.Since.IsZero() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("session %s never had %d ahead", x.ID, ahead)
}

func queuedAndroidResult(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("open did not return")
		return nil
	}
}

func TestAndroidSessionRoomIsFIFOAndClosingFreesIt(t *testing.T) {
	m := androidRoomManager(t)
	current := occupyAndroidRoom(t, m)
	first, doneFirst := startQueuedAndroid(t, t.Context(), m)
	waitForAndroidPosition(t, m, first, 0)
	second, doneSecond := startQueuedAndroid(t, t.Context(), m)
	waitForAndroidPosition(t, m, second, 1)
	if err := m.Down(t.Context(), agent, current.ID, "free first slot"); err != nil {
		t.Fatal(err)
	}
	if err := queuedAndroidResult(t, doneFirst); err != nil {
		t.Fatal(err)
	}
	waitForAndroidPosition(t, m, second, 0)
	if err := m.Down(t.Context(), agent, first.ID, "free second slot"); err != nil {
		t.Fatal(err)
	}
	if err := queuedAndroidResult(t, doneSecond); err != nil {
		t.Fatal(err)
	}
	ready, err := m.Store.Get(second.ID)
	if err != nil || ready.State != store.Ready || ready.Waiting != nil || ready.Endpoints["device"] == "" {
		t.Fatalf("second session: %+v, %v", ready, err)
	}
}

func TestAndroidSessionRoomKeepsArrivalOrderAcrossPromotion(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		name := "earlier session promotes first"
		if reverse {
			name = "earlier organization frees a slot last"
		}
		t.Run(name, func(t *testing.T) {
			m := androidRoomManager(t)
			m.MaxConcurrent = 2
			firstActor, secondActor := agent, agent
			firstActor.Org, secondActor.Org = "first", "second"
			if reverse {
				m.Admit = func(a store.Actor) error {
					if a.Org == firstActor.Org {
						return store.LimitError("organization limit")
					}
					return nil
				}
			}
			for _, id := range []string{"occupied-1", "occupied-2"} {
				if err := m.Store.Create(&store.Session{ID: id, State: store.Ready}); err != nil {
					t.Fatal(err)
				}
			}
			prepare := func(a store.Actor) *store.Session {
				t.Helper()
				x, err := m.Prepare(a, "", backend.Target{}, "")
				if err != nil || !x.AdmissionPending {
					t.Fatalf("session did not enter admission queue: %+v, %v", x, err)
				}
				return x
			}
			first, second := prepare(firstActor), prepare(secondActor)
			for _, id := range []string{"occupied-1", "occupied-2"} {
				if _, err := m.Store.Update(id, func(x *store.Session) error { x.State = store.Closed; return nil }); err != nil {
					t.Fatal(err)
				}
			}
			promote := func(x *store.Session) {
				t.Helper()
				if err := m.waitForAdmission(t.Context(), x, x.Waiting.Since.Add(x.RoomWait)); err != nil {
					t.Fatal(err)
				}
			}
			if reverse {
				promote(second)
				m.Admit = nil
				promote(first)
			} else {
				promote(first)
				promote(second)
			}
			// Open B while A is paused between promotion and its first engine attempt.
			done := make(chan error, 1)
			go func() { _, err := m.Start(t.Context(), secondActor, second.ID); done <- err }()
			waitForAndroidPosition(t, m, second, 1)
			ready, err := m.Start(t.Context(), firstActor, first.ID)
			if err != nil || ready.State != store.Ready || ready.Endpoints["device"] == "" {
				t.Fatalf("first session did not get the device: %+v, %v", ready, err)
			}
			if err := m.Down(t.Context(), firstActor, first.ID, "free device for second session"); err != nil {
				t.Fatal(err)
			}
			if err := queuedAndroidResult(t, done); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAndroidSessionRoomSkipsBlockedAdmissionFromAnotherOrg(t *testing.T) {
	m := androidRoomManager(t)
	m.Admit = func(a store.Actor) error {
		if a.Org == "full" {
			return store.LimitError("organization limit")
		}
		return nil
	}
	first, err := m.Prepare(store.Actor{Org: "full"}, "", backend.Target{}, "")
	if err != nil || !first.AdmissionPending {
		t.Fatalf("first session did not enter admission queue: %+v, %v", first, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	ready, err := m.Up(ctx, store.Actor{Org: "other"}, "", backend.Target{}, "")
	if err != nil || ready.State != store.Ready || ready.Endpoints["device"] == "" {
		t.Fatalf("other organization did not get the free device: %+v, %v", ready, err)
	}
	first, err = m.Store.Get(first.ID)
	if err != nil || !first.AdmissionPending || first.State != store.Preparing || first.Endpoints["device"] != "" {
		t.Fatalf("blocked session changed: %+v, %v", first, err)
	}
}

func TestAndroidFirstCreateLockWaitHonorsRoomDeadline(t *testing.T) {
	for _, check := range []struct {
		name, lock string
		reserve    bool
	}{
		{"engine", "engine", false},
		{"session-create", "session-create", false},
		{"after reservation waits", "engine", true},
	} {
		t.Run(check.name, func(t *testing.T) {
			m, root := androidRoomFixture(t)
			state := filepath.Join(root, "backend")
			if err := os.MkdirAll(state, 0o700); err != nil {
				t.Fatal(err)
			}
			unlock, busy, err := store.TryLockFile(filepath.Join(state, check.lock+".lock"))
			if err != nil || busy {
				t.Fatalf("could not hold %s lock: %v, busy=%v", check.lock, err, busy)
			}
			defer unlock()
			maxElapsed := 2 * time.Second
			if check.reserve {
				release, busy, err := store.TryLockFile(filepath.Join(m.Store.Root, ".record.lock"))
				if err != nil || busy {
					t.Fatalf("could not hold reservation lock: %v, busy=%v", err, busy)
				}
				release = sync.OnceFunc(release)
				defer release()
				timer := time.AfterFunc(450*time.Millisecond, release)
				defer timer.Stop()
				maxElapsed = 1400 * time.Millisecond
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			budget := time.Second
			start := time.Now()
			x, err := m.Up(ctx, agent, "", backend.Target{RoomWait: &budget}, "")
			elapsed := time.Since(start)
			if err == nil || !strings.Contains(err.Error(), "for android device: Android engine is reserving") || elapsed < budget || elapsed > maxElapsed {
				t.Fatalf("open with %s held took %s and returned %v, want room timeout near %s", check.lock, elapsed, err, budget)
			}
			failed, err := m.Store.Get(x.ID)
			if err != nil || failed.State != store.Failed || failed.Endpoints["device"] != "" || failed.DeviceQueued != nil {
				t.Fatalf("timed-out open did not leave the device queue: %+v, %v", failed, err)
			}
		})
	}
}

func TestAndroidColdCreateAndBootCanOutlastRoomDeadline(t *testing.T) {
	m, root := androidRoomFixture(t, "sh", "-c", `
		for arg do
			case "$arg" in create|start) sleep 1.25; break;; esac
		done
		exec "$@"
	`, "slow-cvd")
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	budget := time.Second
	start := time.Now()
	ready, err := m.Up(ctx, agent, "", backend.Target{RoomWait: &budget}, "")
	if err != nil || ready.State != store.Ready || ready.Endpoints["device"] == "" || time.Since(start) < 2*budget {
		t.Fatalf("cold open took %s and returned %+v, %v", time.Since(start), ready, err)
	}
	calls, err := os.ReadFile(filepath.Join(root, "calls"))
	if err != nil || !strings.Contains(string(calls), " create ") || !strings.Contains(string(calls), " start ") {
		t.Fatalf("cold engine calls: %s, %v", calls, err)
	}
}

func TestAdmissionRoomDeadlineWhileRecordLockHeld(t *testing.T) {
	b := &fakeBackend{}
	m := newTestManager(t, b)
	m.RoomWait, m.MaxConcurrent = 400*time.Millisecond, 1
	current := up(t, m)
	x, err := m.Prepare(agent, "", backend.Target{}, "")
	if err != nil || !x.AdmissionPending {
		t.Fatalf("session did not enter admission queue: %+v, %v", x, err)
	}
	if err := m.Down(t.Context(), agent, current.ID, "free admission"); err != nil {
		t.Fatal(err)
	}
	before := len(b.got())
	unlock, busy, err := store.TryLockFile(filepath.Join(m.Store.Root, ".record.lock"))
	if err != nil || busy {
		t.Fatalf("could not hold record lock: %v, busy=%v", err, busy)
	}
	unlock = sync.OnceFunc(unlock)
	defer unlock()
	done := make(chan error, 1)
	go func() { _, err := m.Start(t.Context(), agent, x.ID); done <- err }()
	select {
	case err = <-done:
	case <-time.After(2 * time.Second):
		unlock()
		_ = queuedAndroidResult(t, done)
		t.Fatal("admission waited for the lock after the room deadline")
	}
	if err == nil || !strings.Contains(err.Error(), "for organization limit") || !strings.Contains(err.Error(), "timed out waiting") {
		t.Fatalf("expected admission room timeout, got %v", err)
	}
	x, err = m.Store.Get(x.ID)
	if err != nil || x.State != store.Failed || x.Endpoints["device"] != "" || len(b.got()) != before {
		t.Fatalf("timed-out session was admitted: %+v, %v", x, err)
	}
}

func TestAndroidSessionRoomDeadlineReportsWhatWasFull(t *testing.T) {
	m := androidRoomManager(t)
	m.RoomWait = 120 * time.Millisecond
	occupyAndroidRoom(t, m)
	x, err := m.Up(t.Context(), agent, "", backend.Target{}, "")
	if err == nil || !strings.Contains(err.Error(), "timed out waiting") || !strings.Contains(err.Error(), "android instance limit reached (1 slots)") {
		t.Fatalf("wait timeout: %v", err)
	}
	failed, err := m.Store.Get(x.ID)
	if err != nil || failed.State != store.Failed || !strings.Contains(failed.Reason, "ms for android device") || failed.Waiting != nil {
		t.Fatalf("failed session: %+v, %v", failed, err)
	}
}

func TestAndroidSessionRoomLeavesOnCloseOrCallerCancellation(t *testing.T) {
	for _, closeSession := range []bool{true, false} {
		name := "caller cancellation"
		if closeSession {
			name = "session close"
		}
		t.Run(name, func(t *testing.T) {
			m := androidRoomManager(t)
			current := occupyAndroidRoom(t, m)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			first, done := startQueuedAndroid(t, ctx, m)
			waitForAndroidPosition(t, m, first, 0)
			second, doneSecond := startQueuedAndroid(t, t.Context(), m)
			waitForAndroidPosition(t, m, second, 1)
			want := store.Failed
			if closeSession {
				want = store.Closed
				if err := m.Down(t.Context(), agent, first.ID, "cancel waiting session"); err != nil {
					t.Fatal(err)
				}
			} else {
				cancel()
			}
			if err := queuedAndroidResult(t, done); !errors.Is(err, context.Canceled) {
				t.Fatalf("withdrawn session returned %v", err)
			}
			record, err := m.Store.Get(first.ID)
			if err != nil || record.State != want || record.Waiting != nil || record.Endpoints["device"] != "" {
				t.Fatalf("withdrawn session: %+v, %v", record, err)
			}
			waitForAndroidPosition(t, m, second, 0)
			if err := m.Down(t.Context(), agent, current.ID, "free slot"); err != nil {
				t.Fatal(err)
			}
			if err := queuedAndroidResult(t, doneSecond); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func (b namedBackend) Name() string { return b.kind }

func TestAndroidPrebuiltCompatibility(t *testing.T) {
	m := &Manager{Backends: map[string]backend.Backend{}}
	for _, name := range []string{"android", "xnulinux", "x86sim"} {
		m.Backends[name] = namedBackend{kind: name}
	}
	for _, c := range []struct{ engine, app, platform, want string }{
		{"android", "My.app", "simulator", "requires an .apk"},
		{"android", "Device.app", "device", "requires an .apk"},
		{"android", "Legacy.app", "", "requires an .apk"},
		{"xnulinux", "My.apk", "android", "Android APK"},
		{"x86sim", "My.APK", "", "Android APK"},
	} {
		t.Run(c.engine+"/"+c.app, func(t *testing.T) {
			_, _, err := m.PrepareSource(store.Actor{}, c.engine, backend.Target{}, func(func() error) (string, *projects.Unpacked, error) {
				return "/source", &projects.Unpacked{Kind: "app", App: c.app, Platform: c.platform}, nil
			})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("incompatible upload: %v", err)
			}
		})
	}
}

type partialAndroid struct {
	backend.Backend
	released string
}

func (*partialAndroid) Name() string { return "android" }
func (*partialAndroid) Create(context.Context, string, backend.Target) (backend.Device, error) {
	return backend.Device{ID: "partly-created"}, errors.New("create interrupted after allocating instance")
}
func (b *partialAndroid) Release(_ context.Context, d backend.Device) error {
	b.released = d.ID
	return nil
}

func TestAndroidPartialCreateIsReleasedThroughSession(t *testing.T) {
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	b := &partialAndroid{}
	m := &Manager{Store: st, Default: "android", Backends: map[string]backend.Backend{"android": b}}
	x, err := m.Up(t.Context(), store.Actor{Kind: "human", Name: "operator"}, "android", backend.Target{}, "")
	if err == nil || !strings.Contains(err.Error(), "create interrupted") || b.released != "partly-created" || x == nil {
		t.Fatalf("create result = %+v %v; released %q", x, err, b.released)
	}
	x, err = st.Get(x.ID)
	if err != nil || x.State != store.Failed || x.PendingDevice != "" {
		t.Fatalf("failed session did not finish releasing: %+v %v", x, err)
	}
}

func TestIOSProjectCompatibilityIsReportedBeforeAndroidBuild(t *testing.T) {
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m := &Manager{Store: st, Backends: map[string]backend.Backend{"android": namedBackend{kind: "android"}}}
	_, _, err = m.PrepareSource(store.Actor{}, "android", backend.Target{}, func(func() error) (string, *projects.Unpacked, error) {
		return "", &projects.Unpacked{Kind: "project", Platform: "ios"}, nil
	})
	if err == nil || !strings.Contains(err.Error(), "iOS projects require an iOS engine") {
		t.Fatalf("iOS source on Android: %v", err)
	}
}

// roomBootBackend refuses its first boots for lack of shared host memory, as x86sim does while an Android cold start
// still holds its reservation.
type roomBootBackend struct {
	*fakeBackend
	refusals int
	waits    []string
}

func (r *roomBootBackend) BootWithRoom(_ context.Context, _ backend.Device, _ time.Time, report func(*store.RoomWaiting)) error {
	r.add("boot-with-room")
	if r.refusals > 0 {
		r.refusals--
		return backend.RoomError("x86sim host has 1000 MiB available; an iPhone needs 3200 MiB with 3584 MiB reserved for pending starts")
	}
	return nil
}

// An iPhone that is refused for shared memory waits within its room budget, shows why, and boots once there is room;
// past the budget it fails with what was full.
func TestIOSBootWaitsForSharedMemoryWithinTheRoomBudget(t *testing.T) {
	b := &roomBootBackend{fakeBackend: &fakeBackend{}, refusals: 2}
	m := newTestManager(t, b)
	m.RoomWait = 10 * time.Second
	budget := 5 * time.Second
	s, err := m.Up(t.Context(), agent, "", backend.Target{RoomWait: &budget}, "")
	if err != nil || s.State != store.Ready {
		t.Fatalf("open after two refusals = %+v, %v", s, err)
	}
	if n := strings.Count(strings.Join(b.got(), ","), "boot-with-room"); n != 3 {
		t.Fatalf("boot attempts = %d (%v), want 3", n, b.got())
	}
	b.refusals = 1000
	short := 600 * time.Millisecond
	_, err = m.Up(t.Context(), agent, "", backend.Target{RoomWait: &short}, "")
	if err == nil || !strings.Contains(err.Error(), "iPhone needs 3200 MiB") {
		t.Fatalf("open past the budget = %v", err)
	}
}
