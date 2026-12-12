package session

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/store"
)

type appLogBackend struct {
	*fakeBackend
	log func(io.Writer) error
}

func (b *appLogBackend) AppLog(ctx context.Context, d backend.Device, bundle string, lines int, follow bool, w io.Writer) error {
	b.add("app log " + bundle)
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) > 20*time.Second || !strings.HasPrefix(d.ID, "dev-") || lines != 5000 || follow {
		return fmt.Errorf("unexpected app log request: %s, %d lines, follow=%t, deadline=%v", d.ID, lines, follow, deadline)
	}
	return b.log(w)
}

func (*appLogBackend) AppState(context.Context, backend.Device, string) (backend.AppState, error) {
	return backend.AppState{LastExit: &backend.AppExit{How: "SIGABRT"}}, nil
}

func savedAppLog(t *testing.T, m *Manager, id, bundle, why string) string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(m.Store.Dir(id), "logs", "app-"+bundle+"-*.log"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("saved app log for %s: %v, %v", bundle, paths, err)
	}
	data, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	header, _, _ := strings.Cut(string(data), "\n")
	stamp, ok := strings.CutPrefix(header, "== graftdeck app log · "+bundle+" · saved ")
	stamp, hasReason := strings.CutSuffix(stamp, " · "+why)
	if _, err := time.Parse(time.RFC3339, stamp); !ok || !hasReason || err != nil || !strings.HasSuffix(stamp, "Z") {
		t.Fatalf("app log header: %q", header)
	}
	return string(data)
}

func TestDownSavesLogsOfTheAppsTheSessionRan(t *testing.T) {
	b := &appLogBackend{fakeBackend: &fakeBackend{}, log: func(w io.Writer) error {
		_, err := io.WriteString(w, "app output\nlast crash report\n")
		return err
	}}
	m := newTestManager(t, b)
	s := up(t, m)
	if _, err := m.Run(t.Context(), agent, s.ID, "", nil); err != nil {
		t.Fatal(err)
	}
	for i := range 6 {
		if err := m.AppAction(t.Context(), agent, s.ID, "launch", fmt.Sprintf("lab.other%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.Down(t.Context(), agent, s.ID, "test"); err != nil {
		t.Fatal(err)
	}
	for _, bundle := range []string{"lab.x", "lab.other3", "lab.other4", "lab.other5"} {
		if got := savedAppLog(t, m, s.ID, bundle, "session closed"); !strings.HasSuffix(got, "\napp output\nlast crash report\n") {
			t.Fatalf("saved log: %q", got)
		}
	}
	calls := b.got()
	first := slices.Index(calls, "app log lab.x")
	if first < 0 || !slices.Equal(calls[first:], []string{"app log lab.x", "app log lab.other5", "app log lab.other4", "app log lab.other3", "release"}) {
		t.Fatalf("backend calls: %v", calls)
	}
}

func TestRunSavesTheLogWhenTheAppClosesAfterLaunch(t *testing.T) {
	b := &appLogBackend{fakeBackend: &fakeBackend{}, log: func(w io.Writer) error {
		_, err := io.WriteString(w, "dyld: missing framework\n")
		return err
	}}
	m := newTestManager(t, b)
	m.LaunchCheck = time.Millisecond
	s := up(t, m)
	if _, err := m.Run(t.Context(), agent, s.ID, "", nil); err == nil || !strings.Contains(err.Error(), "SIGABRT") {
		t.Fatalf("run: %v", err)
	}
	if got := savedAppLog(t, m, s.ID, "lab.x", "app closed after launch"); !strings.HasSuffix(got, "\ndyld: missing framework\n") {
		t.Fatalf("saved log: %q", got)
	}
}

func TestDownClosesTheSessionWhenAppLogFails(t *testing.T) {
	b := &appLogBackend{fakeBackend: &fakeBackend{}, log: func(w io.Writer) error {
		if _, err := io.WriteString(w, "partial log\n"); err != nil {
			return err
		}
		return errors.New("engine log disconnected")
	}}
	m := newTestManager(t, b)
	s := up(t, m)
	if err := m.SetStat(s.ID, "app", "lab.legacy"); err != nil {
		t.Fatal(err)
	}
	if err := m.Down(t.Context(), agent, s.ID, "test"); err != nil {
		t.Fatal(err)
	}
	closed, err := m.Store.Get(s.ID)
	if err != nil || closed.State != store.Closed || !slices.Contains(b.got(), "release") {
		t.Fatalf("session after log failure: %v, %v", closed, err)
	}
	if got := savedAppLog(t, m, s.ID, "lab.legacy", "session closed"); !strings.Contains(got, "partial log\n") {
		t.Fatalf("partial log: %q", got)
	}
	for _, e := range events(t, m, s.ID) {
		if e.Level == "WARN" && e.Fields["err"] == "engine log disconnected" {
			return
		}
	}
	t.Fatal("app log failure missing from the session events")
}

func TestSavedAppLogKeepsItsSizeBoundAndNewestOutput(t *testing.T) {
	const block = 64 << 10
	b := &appLogBackend{fakeBackend: &fakeBackend{}, log: func(w io.Writer) error {
		line := strings.Repeat("x", block-1) + "\n"
		for range 128 {
			if _, err := io.WriteString(w, line); err != nil {
				return err
			}
		}
		_, err := io.WriteString(w, "last crash report\n")
		return err
	}}
	m := newTestManager(t, b)
	s := up(t, m)
	if err := m.AppAction(t.Context(), agent, s.ID, "launch", "lab.x"); err != nil {
		t.Fatal(err)
	}
	if err := m.Down(t.Context(), agent, s.ID, "test"); err != nil {
		t.Fatal(err)
	}
	got := savedAppLog(t, m, s.ID, "lab.x", "session closed")
	if len(got) > 4<<20 || !strings.HasSuffix(got, "\nlast crash report\n") {
		t.Fatalf("saved log: %d bytes, ends with %q", len(got), got[len(got)-40:])
	}
}
