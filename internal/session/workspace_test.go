package session

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/projects"
	"github.com/graftdeck/graftdeck/internal/store"
)

type workspaceBackend struct {
	fakeBackend
	root    string
	entered chan struct{}
	resume  chan struct{}
}

func (b *workspaceBackend) SyncProject(_ context.Context, id, key, _ string) (string, bool, error) {
	if key == "" {
		key = id
	}
	dir := filepath.Join(b.root, key)
	err := os.Mkdir(dir, 0700)
	if errors.Is(err, os.ErrExist) {
		return dir, true, nil
	}
	return dir, false, err
}

func (b *workspaceBackend) RemoveProjectWorkspace(_ context.Context, key string) error {
	return os.RemoveAll(filepath.Join(b.root, key))
}

func (b *workspaceBackend) Build(ctx context.Context, id string, d backend.Device, dir, scheme string, w io.Writer) (backend.BuildResult, error) {
	if b.entered != nil {
		select {
		case b.entered <- struct{}{}:
			select {
			case <-b.resume:
			case <-ctx.Done():
				return backend.BuildResult{}, ctx.Err()
			}
		default:
		}
	}
	return b.fakeBackend.Build(ctx, id, d, dir, scheme, w)
}

func TestProjectWorkspaceSourceAndOrganization(t *testing.T) {
	for _, source := range []struct {
		name                string
		same, different     projects.Source
		differentLocalPaths bool
	}{
		{name: "server folder", same: projects.Source{Project: "src"}},
		{name: "upload", same: projects.Source{Upload: "upload1"}, different: projects.Source{Upload: "upload2"}, differentLocalPaths: true},
		{name: "git ref", same: projects.Source{Git: "https://example.org/demo", GitRef: "main"}, different: projects.Source{Git: "https://example.org/demo", GitRef: "stable"}, differentLocalPaths: true},
		{name: "git URL", same: projects.Source{Git: "https://example.org/demo", GitRef: "main"}, different: projects.Source{Git: "https://example.org/another", GitRef: "main"}, differentLocalPaths: true},
	} {
		t.Run(source.name, func(t *testing.T) {
			m := newTestManager(t, &workspaceBackend{root: t.TempDir()})
			local := t.TempDir()
			start := func(org, dir string, src projects.Source) *store.Session {
				t.Helper()
				who := store.Actor{Org: org}
				s, _, err := m.PrepareSource(who, "", backend.Target{}, func(func() error) (string, *projects.Unpacked, error) {
					return dir, nil, nil
				}, src)
				if err != nil {
					t.Fatal(err)
				}
				s, err = m.Start(t.Context(), who, s.ID)
				if err != nil {
					t.Fatal(err)
				}
				return s
			}
			first := start("org1", local, source.same)
			res, err := m.Run(t.Context(), first.Actor, first.ID, "Demo", io.Discard)
			if err != nil || res.Incremental {
				t.Fatalf("first run = %+v, %v", res, err)
			}
			if err := m.Down(t.Context(), first.Actor, first.ID, "test"); err != nil {
				t.Fatal(err)
			}
			secondLocal := local
			if source.differentLocalPaths {
				secondLocal = t.TempDir()
			}
			second := start("org1", secondLocal, source.same)
			if second.Endpoints["workspace"] != first.Endpoints["workspace"] {
				t.Fatalf("same source changed workspace: %v vs %v", first.Endpoints, second.Endpoints)
			}
			res, err = m.Run(t.Context(), second.Actor, second.ID, "Demo", io.Discard)
			if err != nil || !res.Incremental {
				t.Fatalf("warm run = %+v, %v", res, err)
			}
			timeline := events(t, m, second.ID)
			found := false
			for _, e := range timeline {
				if e.Event == "build.end" && e.Fields["incremental"] == true {
					found = true
				}
			}
			if !found {
				t.Fatal("warm build missing from timeline")
			}
			otherOrg := start("org2", secondLocal, source.same)
			otherSource := start("org1", t.TempDir(), source.different)
			for _, s := range []*store.Session{otherOrg, otherSource} {
				if s.Endpoints["workspace"] == second.Endpoints["workspace"] || s.Endpoints["workspace"] == filepath.Join(filepath.Dir(second.Endpoints["workspace"]), s.ID) {
					t.Fatalf("different source or org failed to get its own stable workspace: %v", s.Endpoints)
				}
			}
		})
	}
}

func TestProjectWorkspaceFallbackWhileBuildingAndPruning(t *testing.T) {
	b := &workspaceBackend{root: t.TempDir(), entered: make(chan struct{}), resume: make(chan struct{})}
	m := newTestManager(t, b)
	m.ProjectKeep = time.Hour
	who := store.Actor{Org: "org1"}
	src := t.TempDir()
	first, err := m.Up(t.Context(), who, "", backend.Target{}, src)
	if err != nil {
		t.Fatal(err)
	}
	key := filepath.Base(first.Endpoints["workspace"])
	record := filepath.Join(m.projectRecords(b.Name()), key+".build")
	age := func() {
		ago := time.Now().Add(-2 * time.Hour)
		if err := os.Chtimes(record, ago, ago); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	build := make(chan error, 1)
	go func() {
		_, err := m.Run(ctx, who, first.ID, "Demo", io.Discard)
		build <- err
	}()
	select {
	case <-b.entered:
	case <-ctx.Done():
		t.Fatal("build did not enter", ctx.Err())
	}
	// A separate manager models the CLI and panel using the same on-disk locks.
	peer := &Manager{Store: m.Store, Backends: m.Backends, Default: m.Default, ProjectKeep: m.ProjectKeep}
	second, err := peer.Up(ctx, who, "", backend.Target{}, src)
	if err != nil {
		t.Fatal(err)
	}
	if second.Endpoints["workspace"] != filepath.Join(b.root, second.ID) {
		t.Fatalf("busy workspace was shared: %v", second.Endpoints)
	}
	if e := events(t, peer, second.ID); !hasFallback(e, "project_lock_busy") {
		t.Fatalf("missing lock fallback: %+v", e)
	}
	age()
	if _, err := peer.Reap(ctx, time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(first.Endpoints["workspace"]); err != nil {
		t.Fatalf("prune deleted workspace in use: %v", err)
	}
	close(b.resume)
	select {
	case err := <-build:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("build did not finish", ctx.Err())
	}
	if _, err := peer.Run(ctx, who, second.ID, "Demo", io.Discard); err != nil {
		t.Fatal(err)
	}
	if e := events(t, peer, second.ID); !hasFallback(e, "project_session_active") {
		t.Fatalf("missing live-session fallback: %+v", e)
	}
	if _, err := peer.Reap(ctx, time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(first.Endpoints["workspace"]); err != nil {
		t.Fatalf("prune deleted a recently used workspace: %v", err)
	}
	age()
	if _, err := peer.Reap(ctx, time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(first.Endpoints["workspace"]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("idle workspace remains: %v", err)
	}
	res, err := m.Run(ctx, who, first.ID, "Demo", io.Discard)
	if err != nil || res.Incremental {
		t.Fatalf("first run after expiry = %+v, %v", res, err)
	}
}

func hasFallback(entries []Entry, reason string) bool {
	for _, e := range entries {
		if e.Event == "project.workspace_fallback" && e.Fields["reason"] == reason {
			return true
		}
	}
	return false
}
