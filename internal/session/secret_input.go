package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/logx"
	"github.com/graftdeck/graftdeck/internal/replay"
	"github.com/graftdeck/graftdeck/internal/store"
	"github.com/graftdeck/graftdeck/internal/vault"
)

// TypeSecret types a stored secret into the session's device through the backend's own `type` device tool, only into
// a field the engine reports as a password field: the focused one, or target (a ref from device_snapshot, id:<id> or
// the field's label). Typed into a readable field, the value would come back to the driver in its next snapshot.
// Unlike CallDeviceTool it never records the arguments: the timeline and Graftdeck's log say "typed secret <name>",
// and the backend's answer is not returned (x86sim's `type` answer names the field "and its value now"). The type
// call's error is returned only when it shows no part of the value (vault.Leaks); otherwise a fixed text stands for it.
// An error from before the value went anywhere (refused) is returned as it is.
//
// The event is tool.type, the same as an ordinary device_type call, so the timeline's merge leaves out the engine's
// own audit entry of this call (Timeline: calls Graftdeck made are not shown twice).
func (m *Manager) TypeSecret(ctx context.Context, actor store.Actor, id, name, value, target string) error {
	s, b, err := m.liveBackend(id)
	if err != nil {
		return err
	}
	dt, ok := b.(backend.DeviceTools)
	if !ok {
		return ErrNotSupported{b.Name(), "typing into the device"}
	}
	l, done := m.logger(s, actor)
	defer done()
	start := time.Now()
	summary := "name=" + name // not secret=…: exports mask the value of a field named secret
	if target != "" {
		summary += " target=" + target
	}
	err = m.typeSecret(backend.WithLeaseSession(ctx, id), l, summary, id, dt, backend.Device{ID: s.Endpoints["device"]}, value, target)
	if err != nil {
		if r := (refused{}); !errors.As(err, &r) && vault.Leaks(err.Error(), value) {
			err = errors.New("the device did not take it; its answer is withheld because it shows part of the value (look with device_snapshot)")
		}
		l.Error("typing a secret failed", "event", "tool.type", "ok", false, "args", summary, logx.Since(start), "err", err.Error())
		return fmt.Errorf("typing secret %s: %w", name, err)
	}
	l.Info("typed secret "+name, "event", "tool.type", "ok", true, "args", summary, logx.Since(start))
	m.touch(id, func(x *store.Session) { x.Stats["tool_calls"] = toInt(x.Stats["tool_calls"]) + 1 })
	return nil
}

// refused is an error from before the value went anywhere, in fixed words (no field's text or label, no target): it
// cannot show the value, so it is returned as it is. Through vault.Leaks a refusal that shares 4 bytes with the value
// ("pass" of "password field") would come back as "withheld", which would tell a driver pieces of the value.
type refused struct{ error }

func refuse(format string, args ...any) error { return refused{fmt.Errorf(format, args...)} }

// errNoPasswordCheck refuses an engine that cannot show a field is a password field, or cannot type by a ref.
var errNoPasswordCheck = refuse("this engine cannot show that the field is a password field, so device_type_secret does not type into it")

// typeSecret reads a new snapshot, picks the field there (passwordField) and types into it by that snapshot's ref, in
// one type call that taps it first: the text goes to the element that was checked, never to one the engines' own
// target matching would choose (x86sim types into the field beside a matching label, axact.rs find_field; Android
// matches a label by prefix or part). x86sim leaves a field that already has the focus untapped (axact.rs tap_focus);
// Android taps it (android_tools_ui.go prepareType). On Android any input or snapshot between the two calls makes the
// ref stale (forgetUIRefs), so the type call fails instead of typing elsewhere.
func (m *Manager) typeSecret(ctx context.Context, l *slog.Logger, summary, id string, dt backend.DeviceTools, d backend.Device, value, target string) error {
	defs, err := dt.DeviceTools(ctx)
	if err != nil {
		return refused{err}
	}
	var typeDef *backend.ToolDef
	snapshot := false
	for i := range defs {
		switch defs[i].Name {
		case "type":
			typeDef = &defs[i]
		case "snapshot":
			snapshot = true
		}
	}
	if typeDef == nil {
		return refuse("this backend has no type tool")
	}
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	_ = json.Unmarshal(typeDef.InputSchema, &schema)
	if _, ok := schema.Properties["target"]; !ok || !snapshot {
		return errNoPasswordCheck
	}
	start := time.Now()
	raw, err := dt.CallDeviceTool(ctx, d, "snapshot", map[string]any{})
	// an event of its own: the engine audits this call too (x86sim), and the timeline leaves out what Graftdeck logged
	// instead of showing it as a call an agent made to the engine directly
	l.Info("read the screen to check the password field", "event", "tool.snapshot", "ok", err == nil && result(raw, nil) == nil, "args", summary, logx.Since(start))
	if err != nil {
		return refused{fmt.Errorf("reading the screen to check the field: %w", err)}
	}
	if result(raw, nil) != nil {
		// its text stays out: an answer can hold what other fields show
		return refuse("reading the screen to check the field failed (look with device_snapshot)")
	}
	field, err := m.passwordField(id, resultText(raw), target)
	if err != nil {
		return err
	}
	return result(dt.CallDeviceTool(ctx, d, "type", map[string]any{"text": value, "target": "@" + normRef(field.Ref)}))
}

// passwordField is the element of a new snapshot's text the secret goes into: target, or with none the focused
// field. It must be a password field there: x86sim's securefield role (tools/launcher/core/src/ax.rs), Android's
// password flag (uiautomator's password="true", internal/backend/android_ui.go androidNode). A snapshot that marks
// neither never passes. Refusals name an element by its role only (refused).
func (m *Manager) passwordField(id, screen, target string) (*replay.Element, error) {
	els, _ := replay.ParseScreen(screen)
	var hits []replay.Element
	switch {
	case target == "":
		for _, e := range els {
			if e.Focused && e.Field {
				hits = append(hits, e)
			}
		}
		if len(hits) == 0 {
			return nil, refuse("no field has the focus: tap the password field first, or pass target")
		}
	case isRef(target):
		for _, e := range els {
			if normRef(e.Ref) == normRef(target) {
				hits = append(hits, e)
			}
		}
		if len(hits) == 0 {
			// Android numbers each snapshot's elements anew (android_ui.go parseAndroidHierarchy): the element the ref
			// named on a screen this session saw is looked for by its id and label, as session_replay does
			x := m.memo(id)
			x.mu.Lock()
			seen, ok := x.els[normRef(target)]
			x.mu.Unlock()
			if ok && seen.Findable() {
				if e := replay.Find(els, seen); e != nil {
					hits = append(hits, *e)
				}
			}
		}
		if len(hits) == 0 {
			return nil, refuse("the ref is not on the screen now: take a new device_snapshot, or tap the password field and call without target")
		}
	default:
		// fields only: a password field's label is often also a text beside it
		idOf, byID := strings.CutPrefix(target, "id:")
		for _, e := range els {
			if e.Field && (byID && e.ID != "" && (e.ID == idOf || !strings.Contains(idOf, "/") && strings.HasSuffix(e.ID, ":id/"+idOf)) ||
				!byID && e.Label == target) {
				hits = append(hits, e)
			}
		}
		if len(hits) == 0 {
			return nil, refuse("no field with that id or label on the screen now: name the password field by its ref from device_snapshot")
		}
	}
	if len(hits) > 1 {
		return nil, refuse("%d fields match: name the password field by its ref from device_snapshot", len(hits))
	}
	e := hits[0]
	if !e.Secure {
		return nil, refuse("device_type_secret types only into a password field, and that %s is not one (the engine does not report it as a secure or password field)", e.Role)
	}
	return &e, nil
}

// result turns a device tool's MCP answer with isError into an error carrying its text.
func result(raw json.RawMessage, err error) error {
	if err != nil {
		return err
	}
	var r struct {
		IsError bool `json:"isError"`
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	if json.Unmarshal(raw, &r) != nil || !r.IsError {
		return nil
	}
	var parts []string
	for _, c := range r.Content {
		parts = append(parts, c.Text)
	}
	return errors.New(strings.Join(parts, " "))
}
