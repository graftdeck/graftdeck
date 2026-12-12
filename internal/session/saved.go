package session

import (
	"context"
	"fmt"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/projects"
	"github.com/graftdeck/graftdeck/internal/store"
)

const statSavedState = "saved_state"

func stateSaver(b backend.Backend) (backend.StateSaver, error) {
	if saver, ok := b.(backend.StateSaver); ok {
		return saver, nil
	}
	return nil, backend.ErrUnsupported{Backend: b.Name(), Op: "use saved device states", Why: "not supported yet"}
}

func (m *Manager) savedBackend(name string) (backend.Backend, error) {
	if _, enabled := m.Backends["x86sim"]; name == "" && enabled {
		name = "x86sim"
	}
	return m.Backend(name)
}

// PrepareSavedSource resolves the org's state before reserving a slot or fetching a project.
func (m *Manager) PrepareSavedSource(actor store.Actor, name string, target backend.Target, id string, resolve func(func() error) (string, *projects.Unpacked, error), source ...projects.Source) (*store.Session, *projects.Unpacked, error) {
	b, err := m.savedBackend(name)
	if err != nil {
		return nil, nil, err
	}
	saver, err := stateSaver(b)
	if err != nil {
		return nil, nil, err
	}
	state, err := saver.FindSavedState(actor.Org, id, target)
	if err != nil {
		return nil, nil, err
	}
	target.Device, target.Runtime = state.Model, state.Runtime
	return m.prepareSource(actor, b.Name(), target, id, resolve, source...)
}

func (m *Manager) ListSavedStates(org string) ([]backend.SavedState, error) {
	b, err := m.savedBackend("")
	if err != nil {
		return nil, err
	}
	saver, err := stateSaver(b)
	if err != nil {
		return nil, err
	}
	return saver.ListSavedStates(org)
}

func (m *Manager) DeleteState(ctx context.Context, org, id string) error {
	b, err := m.savedBackend("")
	if err != nil {
		return err
	}
	saver, err := stateSaver(b)
	if err != nil {
		return err
	}
	return saver.DeleteState(ctx, org, id)
}

func (m *Manager) SaveState(ctx context.Context, who store.Actor, id, title, legacyOrg string) (backend.SavedState, error) {
	o, err := m.begin(id, "save state", who)
	if err != nil {
		return backend.SavedState{}, err
	}
	defer o.done()
	org := o.s.Org
	if org == "" {
		org = legacyOrg
	}
	if who.Org != org {
		return backend.SavedState{}, fmt.Errorf("no session %q in the current organization", id)
	}
	saver, err := stateSaver(o.b)
	if err != nil {
		return backend.SavedState{}, err
	}
	// Down may queue a close, but release and its link revocation must wait
	// for the copy and the source restart to finish.
	unlock, err := m.Store.BeginRelease(id)
	if err != nil {
		return backend.SavedState{}, err
	}
	defer unlock()
	current, err := m.live(id)
	if err != nil {
		return backend.SavedState{}, err
	}
	m.touch(id, nil)
	state, err := saver.SaveState(backend.WithLeaseSession(ctx, id), backend.Device{ID: current.Endpoints["device"]}, org, title, who.Name)
	m.touch(id, nil)
	if state.ID != "" {
		o.l.Info("saved device state", "event", "state.save", "state_id", state.ID, "size_bytes", state.SizeBytes)
	}
	if err != nil {
		o.l.Warn("device state save did not finish normally", "event", "state.save_error", "err", err.Error())
	}
	return state, err
}
