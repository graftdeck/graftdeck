package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

type androidInput struct {
	Type       string `json:"type"`
	X          *int   `json:"x,omitempty"`
	Y          *int   `json:"y,omitempty"`
	X1         *int   `json:"x1,omitempty"`
	Y1         *int   `json:"y1,omitempty"`
	X2         *int   `json:"x2,omitempty"`
	Y2         *int   `json:"y2,omitempty"`
	DurationMS int    `json:"duration_ms,omitempty"`
	Key        string `json:"key,omitempty"`
	Text       string `json:"text,omitempty"`
	Action     string `json:"action,omitempty"`
	PointerID  uint64 `json:"pointer_id,omitempty"`
	Width      int    `json:"width,omitempty"`
	Height     int    `json:"height,omitempty"`
	Transport  string `json:"transport,omitempty"`
}

var androidKeys = map[string]struct {
	adb  string
	code uint32
}{
	"Enter": {"KEYCODE_ENTER", 66}, "Escape": {"KEYCODE_BACK", 4}, "Back": {"KEYCODE_BACK", 4},
	"Backspace": {"KEYCODE_DEL", 67}, "Delete": {"KEYCODE_FORWARD_DEL", 112}, "Tab": {"KEYCODE_TAB", 61}, "Home": {"KEYCODE_HOME", 3},
	"ArrowUp": {"KEYCODE_DPAD_UP", 19}, "ArrowDown": {"KEYCODE_DPAD_DOWN", 20},
	"ArrowLeft": {"KEYCODE_DPAD_LEFT", 21}, "ArrowRight": {"KEYCODE_DPAD_RIGHT", 22},
	"AppSwitch": {"KEYCODE_APP_SWITCH", 187}, "VolumeUp": {"KEYCODE_VOLUME_UP", 24}, "VolumeDown": {"KEYCODE_VOLUME_DOWN", 25},
}

func (e androidInput) args() ([]string, error) {
	switch e.Type {
	case "tap":
		return androidPointArgs([]string{"tap"}, e.X, e.Y)
	case "swipe":
		d := e.DurationMS
		if d == 0 {
			d = 250
		}
		if d < 1 || d > 5000 {
			return nil, errors.New("Android swipe duration must be 1–5000 ms")
		}
		args, err := androidPointArgs([]string{"swipe"}, e.X1, e.Y1, e.X2, e.Y2)
		return append(args, strconv.Itoa(d)), err
	case "key":
		if key, ok := androidKeys[e.Key]; ok {
			return []string{"keyevent", key.adb}, nil
		}
		code, err := strconv.Atoi(e.Key)
		if err == nil && code > 0 && code < 1000 {
			return []string{"keyevent", strconv.Itoa(code)}, nil
		}
		return nil, fmt.Errorf("unknown Android key %q; use a key name such as Enter or an Android keycode number", e.Key)
	case "type":
		if e.Text == "" || len(e.Text) > 256 || strings.Contains(e.Text, "%s") {
			return nil, errors.New("Android text input needs 1–256 printable ASCII characters without the reserved sequence %s")
		}
		for _, r := range e.Text {
			if r < 32 || r > 126 {
				return nil, errors.New("Android adb input supports printable ASCII text")
			}
		}
		return []string{"text", strings.ReplaceAll(e.Text, " ", "%s")}, nil
	default:
		return nil, fmt.Errorf("unknown Android input type %q", e.Type)
	}
}

func androidPointArgs(args []string, coords ...*int) ([]string, error) {
	for _, c := range coords {
		if c == nil || *c < 0 || *c > 16384 {
			return nil, errors.New("Android input needs integer pixel coordinates between 0 and 16384")
		}
		args = append(args, strconv.Itoa(*c))
	}
	return args, nil
}

func (a *Android) input(ctx context.Context, d Device, event androidInput) error {
	return a.dispatchAndroidInput(ctx, d, event, "", nil, a.startScrcpy)
}

var androidDeviceTools = []string{"snapshot", "tap", "swipe", "key", "type", "open_url"}

func (*Android) DeviceTools(context.Context) ([]ToolDef, error) {
	return []ToolDef{
		{Name: "snapshot", Description: "Read the Android screen as text with element references. Take a snapshot, tap a ref, then take a new snapshot to see the result.", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`)},
		{Name: "tap", Description: "Touch an Android element by ref from the latest snapshot, or touch pixel coordinates x and y. Take another snapshot after tapping.", InputSchema: json.RawMessage(`{"type":"object","properties":{"ref":{"type":"string"},"target":{"type":"string","description":"the same as ref, @e3 or e3"},"x":{"type":"integer"},"y":{"type":"integer"}},"oneOf":[{"required":["ref"],"not":{"anyOf":[{"required":["x"]},{"required":["y"]}]}},{"required":["target"],"not":{"anyOf":[{"required":["x"]},{"required":["y"]}]}},{"required":["x","y"],"not":{"anyOf":[{"required":["ref"]},{"required":["target"]}]}}]}`)},
		{Name: "swipe", Description: "Swipe the Android screen from x1,y1 to x2,y2 in duration_ms.", InputSchema: json.RawMessage(`{"type":"object","properties":{"x1":{"type":"integer"},"y1":{"type":"integer"},"x2":{"type":"integer"},"y2":{"type":"integer"},"duration_ms":{"type":"integer"}},"required":["x1","y1","x2","y2"]}`)},
		{Name: "key", Description: "Send an Android key such as Home, Back or Enter, or an Android keycode as a string.", InputSchema: json.RawMessage(`{"type":"object","properties":{"key":{"type":"string"}},"required":["key"]}`)},
		{Name: "type", Description: "Type printable ASCII text into the focused Android field.", InputSchema: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}},"required":["text"]}`)},
		{Name: "open_url", Description: "Open an HTTP(S) link or app deep link on Android, then take a snapshot to see the result.", InputSchema: json.RawMessage(`{"type":"object","properties":{"url":{"type":"string"}},"required":["url"]}`)},
	}, nil
}

func (a *Android) CallDeviceTool(ctx context.Context, d Device, name string, args map[string]any) (json.RawMessage, error) {
	// The MCP tool list joins every engine's device tools, so an agent can call an iOS-only one on an Android session.
	// That used to answer "unknown Android input type "app_terminate"" (Emulator, 13 Dec 2026), which names no way on.
	if !slices.Contains(androidDeviceTools, name) {
		return nil, fmt.Errorf("device_%s is not available on Android; Android sessions have device_snapshot, device_tap, device_swipe, device_key, device_type and device_open_url, and session_app, session_apps and session_app_log for apps", name)
	}
	var rawURL any
	if name == "open_url" {
		rawURL = androidURLArgument(args)
	}
	if !a.owns(d.ID) {
		return nil, errors.New("invalid Android session device ID")
	}
	ctx, cancel := a.uiTimeout(ctx)
	defer cancel()
	unlock, err := a.lock(ctx, d.ID, true)
	if err != nil {
		return nil, err
	}
	defer unlock()
	// before anything of the device changes (a tap forgets its UI references)
	if err := a.checkLease(ctx, d.ID); err != nil {
		return nil, err
	}
	if name == "snapshot" {
		return a.androidSnapshot(ctx, d)
	}
	if name == "open_url" {
		return a.openAndroidURL(ctx, d, rawURL)
	}
	b, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	var e androidInput
	if err := json.Unmarshal(b, &e); err != nil {
		return nil, err
	}
	e.Type = name
	// Agents tap an element as on iOS, {target: "@e3"} (x86sim's form, what Graftdeck's device_tap passes on): the
	// first real agent run failed here with "needs integer pixel coordinates" (Codex CLI, 12 Dec 2026).
	ref, hasRef := args["ref"]
	if target, present := args["target"]; name == "tap" && present {
		if _, ok := target.(string); !ok || hasRef {
			return nil, errAndroidTapArguments
		}
		ref, hasRef = target, true
	}
	if name == "tap" && hasRef {
		if _, hasX := args["x"]; hasX {
			return nil, errAndroidTapArguments
		}
		if _, hasY := args["y"]; hasY {
			return nil, errAndroidTapArguments
		}
		tap, err := a.lookupUIRef(d.ID, ref)
		if err != nil {
			return nil, err
		}
		e.X, e.Y = &tap.x, &tap.y
	}
	if _, err := e.args(); err != nil {
		return nil, err
	}
	a.forgetUIRefs(d.ID)
	if err := a.input(ctx, d, e); err != nil {
		return nil, err
	}
	return json.RawMessage(`{"content":[{"type":"text","text":"Input sent"}]}`), nil
}

var _ DeviceTools = (*Android)(nil)
