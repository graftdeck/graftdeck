package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/store"
)

// ErrHeld refuses an agent's call while a person has the session's device (TakeOver).
type ErrHeld struct{ Control store.Control }

func (e ErrHeld) Error() string {
	return fmt.Sprintf("%s has taken this device over until %s at the latest: you can look (snapshots, screenshots, logs) but not act. session_wait returns once they hand it back",
		e.Control.Name, e.Control.Until.UTC().Format("15:04 UTC"))
}

// ErrPersonOnly: a token never takes a device over or hands one back, whoever's it is, so an agent cannot end the
// hold a person put on it.
var ErrPersonOnly = errors.New("only a person signed in to the panel can take a device over or hand it back")

// bound says whether a person's hold stops this actor: everyone but people in the browser and Graftdeck itself.
func bound(a store.Actor) bool { return a.Kind != "human" && a.Kind != "system" }

// TakeOver gives the session's device to the person who asks, for HoldTTL: agents' calls that act on it are refused
// (heldFrom) and those under way stop. Asking again extends it; someone else's hold has to be handed back first.
func (m *Manager) TakeOver(ctx context.Context, actor store.Actor, id string) (*store.Session, error) {
	if actor.Kind != "human" {
		return nil, ErrPersonOnly
	}
	ttl := m.HoldTTL
	if ttl <= 0 {
		ttl = config.Dur(config.DefaultTakeOver)
	}
	s, err := m.Store.UpdateContext(ctx, id, func(x *store.Session) error {
		if x.State != store.Ready {
			return fmt.Errorf("session %s is %s; only a ready device can be taken over", id, x.State)
		}
		now := time.Now().UTC()
		c := store.Control{By: actor.Owner, Name: actor.Name, Since: now, Until: now.Add(ttl)}
		if h := x.Held(now); h != nil {
			if h.By != actor.Owner {
				return ErrHeld{*h}
			}
			c.Since = h.Since
		}
		x.Control, x.LastActive = &c, now
		return nil
	})
	if err != nil {
		return nil, err
	}
	// The record is written first: a call that registered before this stops here, a later one finds the hold.
	stopped := m.stopAgentCalls(id, ErrHeld{*s.Control})
	l, done := m.logger(s, actor)
	defer done()
	l.Info("took the device over", "event", "control.take", "ok", true, "until", s.Control.Until, "agent_calls_stopped", stopped)
	return s, nil
}

// HandBack ends a hold. Anyone who may drive the session can (the caller checks that), so a device is not left with
// someone who went away.
func (m *Manager) HandBack(ctx context.Context, actor store.Actor, id string) (*store.Session, error) {
	if actor.Kind != "human" {
		return nil, ErrPersonOnly
	}
	var was *store.Control
	s, err := m.Store.UpdateContext(ctx, id, func(x *store.Session) error {
		was, x.Control = x.Held(time.Now()), nil
		x.LastActive = time.Now().UTC()
		return nil
	})
	if err != nil || was == nil {
		return s, err
	}
	l, done := m.logger(s, actor)
	defer done()
	l.Info("handed the device back", "event", "control.return", "ok", true, "held_ms", time.Since(was.Since).Milliseconds())
	return s, nil
}

// heldFrom is the error for an actor whose call would act on a device a person holds (nil: go ahead). The refusal is
// in the session's timeline, so the person sees what the agent tried.
func (m *Manager) heldFrom(s *store.Session, actor store.Actor, what string) error {
	h := s.Held(time.Now())
	if h == nil || !bound(actor) {
		return nil
	}
	l, done := m.logger(s, actor)
	defer done()
	l.Info("refused: "+h.Name+" has the device", "event", "control.refused", "ok", false, "call", what)
	return ErrHeld{*h}
}

// StillFree is ErrHeld when a person has the session's device and actor is an agent. Operations check when they begin;
// this is for a later step that reaches the device: a build takes minutes, and a person may have taken it meanwhile.
func (m *Manager) StillFree(id string, actor store.Actor, what string) error {
	s, err := m.live(id)
	if err != nil {
		return err
	}
	return m.heldFrom(s, actor, what)
}

// stoppable registers an agent's call that acts on the device so that TakeOver can end it; the func ends its tracking.
func (m *Manager) stoppable(ctx context.Context, id string) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	key := &cancel
	m.ops.mu.Lock()
	if m.ops.agents == nil {
		m.ops.agents = map[string]map[*context.CancelCauseFunc]struct{}{}
	}
	if m.ops.agents[id] == nil {
		m.ops.agents[id] = map[*context.CancelCauseFunc]struct{}{}
	}
	m.ops.agents[id][key] = struct{}{}
	m.ops.mu.Unlock()
	return ctx, func() {
		m.ops.mu.Lock()
		if delete(m.ops.agents[id], key); len(m.ops.agents[id]) == 0 {
			delete(m.ops.agents, id)
		}
		m.ops.mu.Unlock()
		cancel(nil)
	}
}

func (m *Manager) stopAgentCalls(id string, why error) int {
	m.ops.mu.Lock()
	defer m.ops.mu.Unlock()
	for cancel := range m.ops.agents[id] {
		(*cancel)(why)
	}
	return len(m.ops.agents[id])
}

// readsOnly says whether a device tool call only looks at the device: on x86sim the configured watch tools, on
// Android the tools that say so themselves.
func (m *Manager) readsOnly(ctx context.Context, b backend.Backend, dt backend.DeviceTools, tool string, args map[string]any) bool {
	if ToolWrites(tool, args) {
		return false
	}
	if b.Name() != "android" {
		return slices.Contains(m.WatchTools, tool)
	}
	tools, err := dt.DeviceTools(ctx)
	if err != nil {
		return false
	}
	for _, t := range tools {
		if t.Name == tool {
			var hint struct {
				ReadOnly bool `json:"readOnlyHint"`
			}
			_ = json.Unmarshal(t.Annotations, &hint)
			return hint.ReadOnly
		}
	}
	return false
}

// ToolWrites: these optional arguments turn a read into a change on the device or engine.
func ToolWrites(tool string, args map[string]any) bool {
	var key string
	switch tool {
	case "screenshot", "sim_screenshot":
		key = "path"
	case "app_logs":
		key = "relaunch"
	case "ax_audit":
		key = "dynamic_type"
	case "net_log":
		key = "clear"
	case "web_console", "web_network":
		key = "reload"
	default:
		return false
	}
	v, ok := args[key]
	if !ok {
		return false
	}
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x != ""
	}
	return true
}

// refuseHeldLink refuses an agent a new link with touch and keys while a person has the device.
func (m *Manager) refuseHeldLink(id string, actor store.Actor, control bool) error {
	if !control || !bound(actor) {
		return nil
	}
	s, err := m.live(id)
	if err != nil {
		return err
	}
	return m.heldFrom(s, actor, "live link")
}
