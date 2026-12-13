package session

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime/pprof"
	"strings"
	"sync/atomic"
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
	held    atomic.Bool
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
	// The first build waits until the test takes its signal, then until the test resumes it; later builds go through.
	// The signal used to be sent without waiting: a build that got there before the test's receive went straight
	// through, and the test then waited 30 s for a signal that never came (Security run of 6ebb2ce, 13 Dec 2026: only
	// the test's goroutines were left; reproduced by delaying the receive 200 ms).
	if b.entered != nil && b.held.CompareAndSwap(false, true) {
		select {
		case b.entered <- struct{}{}:
		case <-ctx.Done():
			return backend.BuildResult{}, ctx.Err()
		}
		select {
		case <-b.resume:
		case <-ctx.Done():
			return backend.BuildResult{}, ctx.Err()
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
	// A hang guard, not a timing check: under the race detector a CI runner once took more than the 5 s this had
	// (Security run of 73eb1d8, 13 Dec 2026; 25 local -race runs took about 0.1 s each). If it ever expires, the
	// goroutines show where the build was held.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	build := make(chan error, 1)
	go func() {
		_, err := m.Run(ctx, who, first.ID, "Demo", io.Discard)
		build <- err
	}()
	select {
	case <-b.entered:
	case err := <-build:
		t.Fatalf("the build ended before it was held: %v", err)
	case <-ctx.Done():
		var stacks strings.Builder
		_ = pprof.Lookup("goroutine").WriteTo(&stacks, 1)
		t.Fatalf("build did not enter: %v\n%s", ctx.Err(), stacks.String())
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

// Uploads of one project by one owner share a workspace (and so its DerivedData): a new upload of changed code builds
// incrementally instead of from scratch (12 Dec 2026: every upload of one app built cold, about 4.5 minutes, and left
// its own DerivedData, 49 GB after five). Another owner or another project gets its own.
func TestUploadsOfOneProjectShareAWorkspace(t *testing.T) {
	m := newTestManager(t, &workspaceBackend{root: t.TempDir()})
	start := func(owner, upload, title string) *store.Session {
		t.Helper()
		who := store.Actor{Org: "org1", Owner: owner}
		s, _, err := m.PrepareSource(who, "", backend.Target{}, func(func() error) (string, *projects.Unpacked, error) {
			return t.TempDir(), &projects.Unpacked{Kind: "project", Title: title, Scheme: title}, nil
		}, projects.Source{Upload: upload})
		if err != nil {
			t.Fatal(err)
		}
		if s, err = m.Start(t.Context(), who, s.ID); err != nil {
			t.Fatal(err)
		}
		return s
	}
	first := start("user:u1", "upload1", "Demo")
	if res, err := m.Run(t.Context(), first.Actor, first.ID, "Demo", io.Discard); err != nil || res.Incremental {
		t.Fatalf("first run = %+v, %v", res, err)
	}
	if err := m.Down(t.Context(), first.Actor, first.ID, "test"); err != nil {
		t.Fatal(err)
	}
	second := start("user:u1", "upload2", "Demo")
	if second.Endpoints["workspace"] != first.Endpoints["workspace"] {
		t.Fatalf("a new upload of the same project got another workspace: %v vs %v", second.Endpoints, first.Endpoints)
	}
	if res, err := m.Run(t.Context(), second.Actor, second.ID, "Demo", io.Discard); err != nil || !res.Incremental {
		t.Fatalf("new upload of the same project did not build incrementally: %+v, %v", res, err)
	}
	for _, s := range []*store.Session{start("user:u2", "upload3", "Demo"), start("user:u1", "upload4", "Other")} {
		if s.Endpoints["workspace"] == second.Endpoints["workspace"] {
			t.Fatalf("another owner or project shares the workspace: %v", s.Endpoints)
		}
	}
}

// session_run with an upload takes new code in the same session: the same device (a new session took another one and
// a person watching lost the screen, 12 Dec 2026) and the same workspace, so it builds incrementally.
func TestRunSourceTakesNewCodeInTheSameSession(t *testing.T) {
	m := newTestManager(t, &workspaceBackend{root: t.TempDir()})
	who := store.Actor{Org: "org1", Owner: "user:u1"}
	upload := func(platform string) (string, func(func() error) (string, *projects.Unpacked, error)) {
		dir := t.TempDir()
		return dir, func(func() error) (string, *projects.Unpacked, error) {
			return dir, &projects.Unpacked{Kind: "project", Title: "Demo", Scheme: "Demo", Platform: platform}, nil
		}
	}
	_, firstCode := upload("ios")
	s, _, err := m.PrepareSource(who, "", backend.Target{}, firstCode, projects.Source{Upload: "upload1"})
	if err != nil {
		t.Fatal(err)
	}
	if s, err = m.Start(t.Context(), who, s.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Run(t.Context(), who, s.ID, "", io.Discard); err != nil {
		t.Fatal(err)
	}
	newDir, newCode := upload("ios")
	res, err := m.RunSource(t.Context(), who, s.ID, "", newCode, projects.Source{Upload: "upload2"}, io.Discard)
	if err != nil || !res.Incremental {
		t.Fatalf("new code in the same session: %+v, %v", res, err)
	}
	after, err := m.Store.Get(s.ID)
	if err != nil || after.Project != newDir || after.Endpoints["device"] != s.Endpoints["device"] || after.Endpoints["workspace"] != s.Endpoints["workspace"] {
		t.Fatalf("session after new code: %+v (before %+v), %v", after, s, err)
	}
	// what the engine cannot build is refused and the session keeps its code; so is a source other than an upload
	_, android := upload("android")
	if _, err := m.RunSource(t.Context(), who, s.ID, "", android, projects.Source{Upload: "upload3"}, io.Discard); err == nil {
		t.Fatal("an Android project replaced an iOS session's code")
	}
	if _, err := m.RunSource(t.Context(), who, s.ID, "", newCode, projects.Source{Git: "https://example.org/demo"}, io.Discard); err == nil {
		t.Fatal("a git repository replaced a running session's code")
	}
	if kept, _ := m.Store.Get(s.ID); kept.Project != newDir {
		t.Fatalf("a refused source changed the project: %s", kept.Project)
	}
	if err := m.Down(t.Context(), who, s.ID, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.RunSource(t.Context(), who, s.ID, "", newCode, projects.Source{Upload: "upload4"}, io.Discard); err == nil {
		t.Fatal("a closed session took new code")
	}
}
