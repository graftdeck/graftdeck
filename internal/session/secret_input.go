package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/logx"
	"github.com/graftdeck/graftdeck/internal/store"
	"github.com/graftdeck/graftdeck/internal/vault"
)

// TypeSecret types a stored secret into the session's device through the backend's own `type` device tool (into the
// focused field, or into target: an element ref that is tapped first). Unlike CallDeviceTool it never records the
// arguments: the timeline and Graftdeck's log say "typed secret <name>", and the backend's answer is not returned
// (x86sim's `type` answer names the field "and its value now"). A backend error is returned only when it shows no part
// of the value (vault.Leaks); otherwise a fixed text stands for it.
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
	err = typeSecret(backend.WithLeaseSession(ctx, id), dt, backend.Device{ID: s.Endpoints["device"]}, value, target)
	if err != nil {
		if vault.Leaks(err.Error(), value) {
			err = errors.New("the device did not take it; its answer is withheld because it shows part of the value (look with device_snapshot)")
		}
		l.Error("typing a secret failed", "event", "tool.type", "ok", false, "args", summary, logx.Since(start), "err", err.Error())
		return fmt.Errorf("typing secret %s: %w", name, err)
	}
	l.Info("typed secret "+name, "event", "tool.type", "ok", true, "args", summary, logx.Since(start))
	m.touch(id, func(x *store.Session) { x.Stats["tool_calls"] = toInt(x.Stats["tool_calls"]) + 1 })
	return nil
}

func typeSecret(ctx context.Context, dt backend.DeviceTools, d backend.Device, value, target string) error {
	defs, err := dt.DeviceTools(ctx)
	if err != nil {
		return err
	}
	var typeDef *backend.ToolDef
	for i := range defs {
		if defs[i].Name == "type" {
			typeDef = &defs[i]
		}
	}
	if typeDef == nil {
		return errors.New("this backend has no type tool")
	}
	args := map[string]any{"text": value}
	if target != "" {
		// x86sim's type takes target itself (it taps it and waits for its focus); Android's takes only text, so the
		// target is tapped first through its tap tool, which takes the same @e3 refs.
		var schema struct {
			Properties map[string]json.RawMessage `json:"properties"`
		}
		_ = json.Unmarshal(typeDef.InputSchema, &schema)
		if _, ok := schema.Properties["target"]; ok {
			args["target"] = target
		} else if err := result(dt.CallDeviceTool(ctx, d, "tap", map[string]any{"target": target})); err != nil {
			return fmt.Errorf("tapping %s: %w", target, err)
		}
	}
	return result(dt.CallDeviceTool(ctx, d, "type", args))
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
