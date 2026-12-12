package session

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/projects"
	"github.com/graftdeck/graftdeck/internal/store"
)

type namedBackend struct {
	backend.Backend
	kind string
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
