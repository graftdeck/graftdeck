package backend

import (
	"context"
	"errors"
	"fmt"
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
	// An agent's input goes through scrcpy only when a live screen already runs it: starting scrcpy for one tap took
	// 8 s and ran out of time right after an app's first launch on the Windows test PC (14 Dec 2026,
	// android.input_scrcpy ms=8042 ok=false), while adb's input answers in about a second.
	if event.Transport == "" && event.Type != "pointer" && !a.scrcpyRunning(d) {
		event.Transport = "screenrecord"
	}
	return a.dispatchAndroidInput(ctx, d, event, "", nil, a.startScrcpy)
}

// scrcpyRunning: a scrcpy session for the device is up (a live screen started it).
func (a *Android) scrcpyRunning(d Device) bool {
	m := &androidScrcpySessions
	m.Lock()
	s := m.devices[scrcpyDeviceKey{a.state, d.ID}]
	m.Unlock()
	if s == nil {
		return false
	}
	select {
	case <-s.ready:
		return s.startErr == nil && s.ctx.Err() == nil
	default:
		return false
	}
}

var _ DeviceTools = (*Android)(nil)
