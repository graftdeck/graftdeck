package session

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/projects"
	"github.com/graftdeck/graftdeck/internal/store"
)

type savedCatalogBackend struct {
	fakeBackend
	backend.StateSaver
	catalog map[string]backend.SavedState
	wipeErr error
}

func (*savedCatalogBackend) Name() string { return "x86sim" }

func (b *savedCatalogBackend) SaveState(_ context.Context, d backend.Device, org, title, who string) (backend.SavedState, error) {
	state := backend.SavedState{ID: "copy-of-" + d.ID, Model: "iPhone 17 Pro", Runtime: "24B8117", Title: title, SavedBy: who}
	b.catalog[org] = state
	return state, nil
}

func (b *savedCatalogBackend) ListSavedStates(org string) ([]backend.SavedState, error) {
	if state, ok := b.catalog[org]; ok {
		return []backend.SavedState{state}, nil
	}
	return nil, nil
}

func (b *savedCatalogBackend) FindSavedState(org, id string, target backend.Target) (backend.SavedState, error) {
	state, ok := b.catalog[org]
	if !ok || state.ID != id {
		return backend.SavedState{}, backend.ErrSavedStateNotFound
	}
	if target.Device != "" && target.Device != state.Model || target.Runtime != "" && target.Runtime != state.Runtime {
		return backend.SavedState{}, errors.New("saved state requires the original model and runtime")
	}
	return state, nil
}

func (b *savedCatalogBackend) RestoreState(_ context.Context, org, id, session string, target backend.Target) (backend.Device, error) {
	state, err := b.FindSavedState(org, id, target)
	if err != nil {
		return backend.Device{}, err
	}
	if target.Device != state.Model || target.Runtime != state.Runtime {
		return backend.Device{}, errors.New("restore needs a model and runtime")
	}
	b.add("restore")
	return backend.Device{ID: "restored-" + session}, nil
}

func (b *savedCatalogBackend) ClearRestoredClipboard(context.Context, backend.Device) error {
	b.add("clear clipboard")
	return b.wipeErr
}

func (b *savedCatalogBackend) DeleteState(_ context.Context, org, id string) error {
	if _, err := b.FindSavedState(org, id, backend.Target{}); err != nil {
		return err
	}
	delete(b.catalog, org)
	return nil
}

func TestSavedStateCatalogIsScopedToItsOrganization(t *testing.T) {
	b := &savedCatalogBackend{catalog: make(map[string]backend.SavedState)}
	m := newTestManager(t, b)
	m.Default = "other"
	m.Backends["other"] = &fakeBackend{}
	owner := store.Actor{Name: "Dev", Org: "team"}
	other := store.Actor{Name: "Other", Org: "other"}
	s, err := m.Up(t.Context(), owner, "x86sim", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.SaveState(t.Context(), other, s.ID, "Private", ""); err == nil || !strings.Contains(err.Error(), "current organization") {
		t.Fatalf("cross-org save: %v", err)
	}
	if got, err := m.ListSavedStates(owner.Org); err != nil || len(got) != 0 {
		t.Fatalf("refused save added a copy: %+v, %v", got, err)
	}
	state, err := m.SaveState(t.Context(), owner, s.ID, "Signed in", "")
	if err != nil || state.ID == "" {
		t.Fatalf("save: %+v, %v", state, err)
	}
	if got, err := m.ListSavedStates(owner.Org); err != nil || len(got) != 1 || got[0].ID != state.ID ||
		got[0].Title != "Signed in" || got[0].SavedBy != owner.Name {
		t.Fatalf("saved catalog: %+v, %v", got, err)
	}
	if got, err := m.ListSavedStates(other.Org); err != nil || len(got) != 0 {
		t.Fatalf("another organization can see the copy: %+v, %v", got, err)
	}
	if err := m.DeleteState(t.Context(), other.Org, state.ID); !errors.Is(err, backend.ErrSavedStateNotFound) {
		t.Fatalf("cross-org delete: %v", err)
	}
	if err := m.DeleteState(t.Context(), owner.Org, state.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := m.ListSavedStates(owner.Org); err != nil || len(got) != 0 {
		t.Fatalf("deleted copy still listed: %+v, %v", got, err)
	}
	if got, err := m.Store.Get(s.ID); err != nil || got.State != store.Ready {
		t.Fatalf("deleting the copy affected its source session: %+v, %v", got, err)
	}
}

func TestRestoreRejectsUnavailableStateBeforeResolvingProject(t *testing.T) {
	b := &savedCatalogBackend{catalog: map[string]backend.SavedState{
		"team": {ID: "saved", Model: "iPhone 17 Pro", Runtime: "24B8117"},
	}}
	m := newTestManager(t, b)
	m.MaxConcurrent = 1
	resolve := func(func() error) (string, *projects.Unpacked, error) {
		t.Error("project resolution ran for an unavailable state")
		return "", nil, nil
	}
	if _, _, err := m.PrepareSavedSource(store.Actor{Org: "other"}, "", backend.Target{}, "saved", resolve); !errors.Is(err, backend.ErrSavedStateNotFound) {
		t.Fatalf("cross-org restore: %v", err)
	}
	if _, _, err := m.PrepareSavedSource(store.Actor{Org: "team"}, "", backend.Target{Device: "iPad"}, "saved", resolve); err == nil || !strings.Contains(err.Error(), "original model") {
		t.Fatalf("incompatible restore: %v", err)
	}
	if got, err := m.Store.List(false); err != nil || len(got) != 0 || len(b.got()) != 0 {
		t.Fatalf("rejected restore left a session or touched a device: %+v, %v, %v", got, b.got(), err)
	}
}

func TestRestoreClearsClipboardBeforeADeviceCanBeReady(t *testing.T) {
	wipeErr := errors.New("clipboard reset failed")
	for _, tc := range []struct {
		name string
		err  error
		want store.State
	}{
		{"clear succeeds", nil, store.Ready},
		{"clear fails", wipeErr, store.Failed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := backend.SavedState{ID: "saved", Model: "iPhone 17 Pro", Runtime: "24B8117"}
			b := &savedCatalogBackend{catalog: map[string]backend.SavedState{"team": state}, wipeErr: tc.err}
			m := newTestManager(t, b)
			actor := store.Actor{Org: "team"}
			resolve := func(func() error) (string, *projects.Unpacked, error) { return "", nil, nil }
			s, _, err := m.PrepareSavedSource(actor, "", backend.Target{}, state.ID, resolve)
			if err != nil || s.Device != state.Model || s.Runtime != state.Runtime {
				t.Fatalf("restored target: %+v, %v", s, err)
			}
			if _, err := m.Start(t.Context(), actor, s.ID); !errors.Is(err, tc.err) {
				t.Fatalf("restore error = %v, want %v", err, tc.err)
			}
			got, err := m.Store.Get(s.ID)
			if err != nil || got.State != tc.want || got.Endpoints["device"] != "restored-"+s.ID {
				t.Fatalf("restored session: %+v, %v", got, err)
			}
			want := []string{"restore", "boot", "clear clipboard"}
			if tc.err != nil {
				want = append(want, "release")
				if got.Closed == nil || !strings.Contains(got.Reason, "clear restored clipboard") {
					t.Fatalf("failed restore lost its reason: %+v", got)
				}
			}
			if calls := b.got(); !slices.Equal(want, calls) {
				t.Fatalf("restore operations = %v, want %v", calls, want)
			}
		})
	}
}
