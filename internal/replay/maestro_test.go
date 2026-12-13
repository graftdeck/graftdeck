package replay

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func f(v float64) *float64 { return &v }

// goldenScript has every action the export writes, a label with regular expression characters and quotes, a cut
// label, a typed secret and steps Maestro cannot say.
func goldenScript() Script {
	return Script{Schema: Schema, AppID: "com.example.shop", Backend: "x86sim", Device: "iPhone 17 Pro", Session: "20261214-101500-abc123",
		Notes: []string{"10:15:09 device_fill cannot be replayed yet: left out"},
		Vars:  []string{"PASSWORD", "URL"},
		Steps: []Step{
			{Action: "launch", Args: map[string]any{"bundle_id": "com.example.shop"}},
			{Action: "tap", Element: &Element{Arg: "target", Role: "button", Label: "Sign in", ID: "login.button", X: f(201), Y: f(319)}},
			{Action: "type", Args: map[string]any{"text": "me@example.com", "clear": true}, Element: &Element{Arg: "target", Role: "textfield", Label: "Email"}},
			{Action: "type", Args: map[string]any{"text": "${PASSWORD}", "submit": true}, Vars: []string{"PASSWORD"}},
			{Action: "tap", Element: &Element{Arg: "target", Role: "button", Label: `Pay $5.00 (1 item) "now"?`}},
			{Action: "tap", Element: &Element{Arg: "target", Label: strings.Repeat("Long ", 32), Truncated: true}},
			{Action: "tap", Args: map[string]any{"x": 120.0, "y": 640.5}},
			{Action: "tap", Args: map[string]any{"target": "id:com.example.cart", "hold_ms": 800.0}},
			{Action: "long_press", Args: map[string]any{"target": "Item 1"}},
			{Action: "key", Args: map[string]any{"key": "return"}},
			{Action: "key", Args: map[string]any{"key": "Back"}},
			{Action: "key", Args: map[string]any{"key": "cmd+a"}},
			{Action: "press", Args: map[string]any{"button": "home"}},
			{Action: "swipe", Args: map[string]any{"direction": "left"}},
			{Action: "swipe", Args: map[string]any{"x1": 10.0, "y1": 500.0, "x2": 10.0, "y2": 100.0, "ms": 300.0}},
			{Action: "swipe", Args: map[string]any{"direction": "controlcenter"}},
			{Action: "scroll", Args: map[string]any{"direction": "down", "amount": 0.5}},
			{Action: "scroll", Args: map[string]any{"direction": "up"}},
			{Action: "scroll_to", Args: map[string]any{"target": "Privacy & Security"}},
			{Action: "wait_for", Args: map[string]any{"target": "Welcome"}},
			{Action: "wait_for", Args: map[string]any{"target": "Loading", "gone": true, "timeout": 3.0}},
			{Action: "expect", Args: map[string]any{"target": "id:total", "enabled": true}},
			{Action: "expect", Args: map[string]any{"target": "Error", "exists": false}},
			{Action: "expect", Args: map[string]any{"target": "Total", "contains": "$42"}},
			{Action: "wait", Args: map[string]any{"seconds": 1.5}},
			{Action: "open_url", Args: map[string]any{"url": "${URL}"}, Vars: []string{"URL"}},
			{Action: "open_url", Args: map[string]any{"url": "shop://cart?item=3"}},
			{Action: "terminate", Args: map[string]any{"bundle_id": "com.example.shop"}},
			{Action: "terminate", Args: map[string]any{"bundle_id": "com.apple.mobilesafari"}},
		}}
}

func TestMaestroFlowMatchesTheGoldenFile(t *testing.T) {
	got, err := Maestro(goldenScript())
	if err != nil {
		t.Fatal(err)
	}
	golden := filepath.Join("testdata", "flow.maestro.yaml")
	if os.Getenv("GRAFTDECK_UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(golden, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("Maestro flow differs from %s:\n%s", golden, got)
	}
}

func TestMaestroNeedsTheAppID(t *testing.T) {
	s := goldenScript()
	s.AppID = ""
	if _, err := Maestro(s); err == nil || !strings.Contains(err.Error(), "appId") {
		t.Fatalf("a flow without appId: %v", err)
	}
}
