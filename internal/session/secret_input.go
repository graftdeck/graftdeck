package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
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
// The timeline and Graftdeck's log say "typed secret <name>". TypeSecret keeps successful backend replies private
// because they can report the field's current value.
// Unconfirmed x86sim replies get a fixed refusal. Other type errors are screened for secret fragments (vault.Leaks).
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
	if err := m.heldFrom(s, actor, "type a secret"); err != nil {
		return err
	}
	l, done := m.logger(s, actor)
	defer done()
	start := time.Now()
	summary := "name=" + name // not secret=…: exports mask the value of a field named secret
	if target != "" {
		summary += " target=" + target
	}
	ctx = backend.WithLeaseSession(ctx, id)
	if b.Name() == "android" {
		ctx = backend.WithAndroidPasswordCheck(ctx)
	}
	err = m.typeSecret(ctx, l, summary, id, dt, backend.Device{ID: s.Endpoints["device"]}, value, target, b.Name() == "x86sim")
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

// refused carries an error from before the secret is sent, or a fixed message that doesn't use the type answer.
// Through vault.Leaks a refusal that shares 4 bytes with the value ("pass" of "password field") would come back as
// "withheld", which would tell a driver pieces of the value.
type refused struct{ error }

func refuse(format string, args ...any) error { return refused{fmt.Errorf(format, args...)} }

// errNoPasswordCheck refuses an engine that cannot show a field is a password field, or cannot type by a ref.
var errNoPasswordCheck = refuse("this engine cannot show that the field is a password field, so device_type_secret does not type into it")

// x86sim reports a character count for secure input and quotes the text for ordinary input.
var secureTypeReply = regexp.MustCompile(`^typed (0|[1-9][0-9]*) characters into \S`)

// x86simTypedCount returns the count from a successful secure type reply. An empty result means no confirmation.
func x86simTypedCount(raw json.RawMessage, err error) string {
	var reply struct {
		IsError bool `json:"isError"`
	}
	if err != nil || json.Unmarshal(raw, &reply) != nil || reply.IsError {
		return ""
	}
	if count := secureTypeReply.FindStringSubmatch(resultText(raw)); count != nil {
		return count[1]
	}
	return ""
}

const secretProbeEvent = "tool.type.probe"

// typeSecret reads a new snapshot, picks the field there and types into it by that snapshot's ref. This bypasses the
// engines' own matching by label (axact.rs find_field, Android's prefix and substring matches). On Android any input
// or snapshot between the snapshot and type calls makes the ref stale (forgetUIRefs), so the type call fails.
func (m *Manager) typeSecret(ctx context.Context, l *slog.Logger, summary, id string, dt backend.DeviceTools, d backend.Device, value, target string, x86sim bool) error {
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
	field, err := m.resolveSecretField(id, resultText(raw), target)
	if err != nil {
		return err
	}
	ref := "@" + normRef(field.Ref)
	if !field.Secure {
		if !x86sim || !field.Field {
			return notPasswordField(field.Role)
		}
		// On 14 Dec 2026, x86sim v0.13.3 showed SwiftUI SecureField as textfield in its snapshot. In
		// tools/launcher/core/src/axact.rs, type_into focuses the target and shown reports a character count
		// for a secure first responder (host/simax/simax_actions.m checks UITextField.secureTextEntry).
		// Empty input tells us which format applies. Focus or security can still change between calls, so
		// verify the real reply too, after the secret may already have reached the field.
		start := time.Now()
		probe, err := dt.CallDeviceTool(ctx, d, "type", map[string]any{"text": "", "target": ref})
		secure := x86simTypedCount(probe, err) == "0"
		l.Info("checked whether the field is secure", "event", secretProbeEvent, "ok", secure, logx.Since(start))
		if !secure {
			return notPasswordField(field.Role)
		}
	}
	raw, err = dt.CallDeviceTool(ctx, d, "type", map[string]any{"text": value, "target": ref})
	if !x86sim {
		if errors.Is(err, backend.ErrAndroidPasswordFieldUnconfirmed) {
			return errNoPasswordCheck
		}
		return result(raw, err)
	}
	if x86simTypedCount(raw, err) == "" {
		l.Warn("secret may have reached a non-secure field")
		return notPasswordField(field.Role)
	}
	return nil
}

func notPasswordField(role string) error {
	return refuse("device_type_secret types only into a password field, and that %s is not one (the engine does not report it as a secure or password field)", role)
}

// resolveSecretField resolves the target in a new snapshot, or picks the focused field when target is empty.
func (m *Manager) resolveSecretField(id, screen, target string) (*replay.Element, error) {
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
	return &hits[0], nil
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
