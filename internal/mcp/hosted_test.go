package mcp

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
)

// hostedFake is a backend that hosts a system: it keeps the input it was given and serves a fixed picture.
type hostedFake struct {
	*fake
	got []backend.InputEvent
}

func (h *hostedFake) Name() string { return "mac" }
func (h *hostedFake) HostedInput(_ context.Context, ev []backend.InputEvent) error {
	h.got = append(h.got, ev...)
	return nil
}
func (h *hostedFake) HostedFrame(_ context.Context, w io.Writer, _ int) error {
	_, err := w.Write([]byte("\xff\xd8jpeg"))
	return err
}

func TestHostedScreenAndInputAreAdminToolsAndPassEventsOn(t *testing.T) {
	s, m, _ := newServer(t)
	mac := &hostedFake{fake: &fake{}}
	m.Backends["mac"] = mac

	// a developer's agent neither sees nor reaches them
	dev := agentTok("t_dev", "dev", identity.Developer)
	tools := toolNames(t, s, dev)
	for _, n := range []string{"hosted_screen", "hosted_input"} {
		if _, ok := tools[n]; ok {
			t.Fatalf("a developer sees %s", n)
		}
	}
	events := []map[string]any{{"type": "click", "x": 640, "y": 400}, {"type": "key", "keys": []string{"cmd", "space"}}, {"type": "text", "text": "hi"}}
	if _, isErr := toolText(t, call(t, s, dev, "tools/call", map[string]any{"name": "hosted_input", "arguments": map[string]any{"backend": "mac", "events": events}})); !isErr || len(mac.got) != 0 {
		t.Fatalf("a developer's agent sent input: %+v", mac.got)
	}

	// the installation's own caller: the picture is a JPEG, the events arrive in order and unchanged
	admin := local("panel-owner")
	r := call(t, s, admin, "tools/call", map[string]any{"name": "hosted_screen", "arguments": map[string]any{"backend": "mac"}})
	img := r["result"].(map[string]any)["content"].([]any)[0].(map[string]any)
	if img["type"] != "image" || img["mimeType"] != "image/jpeg" || img["data"] == "" {
		t.Fatalf("screen content %v", img)
	}
	txt, isErr := toolText(t, call(t, s, admin, "tools/call", map[string]any{"name": "hosted_input", "arguments": map[string]any{"backend": "mac", "events": events}}))
	if isErr || !strings.Contains(strings.Join(strings.Fields(txt), ""), `"sent":3`) {
		t.Fatalf("input: %s", txt)
	}
	if len(mac.got) != 3 || mac.got[0].Type != "click" || mac.got[0].X == nil || *mac.got[0].X != 640 || strings.Join(mac.got[1].Keys, "+") != "cmd+space" || mac.got[2].Text != "hi" {
		t.Fatalf("events: %+v", mac.got)
	}

	// a backend that hosts nothing, and an empty batch, say so
	if txt, isErr := toolText(t, call(t, s, admin, "tools/call", map[string]any{"name": "hosted_input", "arguments": map[string]any{"backend": "fake", "events": events}})); !isErr || !strings.Contains(txt, "hosts no system") {
		t.Fatalf("backend without a hosted system: %s", txt)
	}
	if txt, isErr := toolText(t, call(t, s, admin, "tools/call", map[string]any{"name": "hosted_input", "arguments": map[string]any{"backend": "mac", "events": []any{}}})); !isErr {
		t.Fatalf("empty batch: %s", txt)
	}
}
