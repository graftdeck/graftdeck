package session

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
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
	cfg.CVD = []string{"sh", cvd, root}
	cfg.ADB = []string{"sh", adb, root}
	m := newTestManager(t, backend.NewAndroid(cfg, filepath.Join(root, "backend"), false, 4096))
	m.MaxConcurrent, m.RoomWait = 8, 6*time.Second
	return m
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
