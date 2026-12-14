package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
)

func schema(s string) json.RawMessage { return json.RawMessage(s) }

// androidReads marks a tool that only reads the device (it may replace the session's refs): the MCP server lets a
// viewer use a tool of that name on an iOS session when x86sim's is a watch tool.
var androidReads = json.RawMessage(`{"readOnlyHint":true}`)

const (
	androidTargetSchema = `{"type":"string","description":"a ref from the latest snapshot (@e3), id:<resource-id> (com.example:id/login or login), or label text (text or content description: exact, then prefix, then a part)"}`
	androidAfterSchema  = `{"type":"string","enum":["full","diff","none"],"description":"accepted for iOS scripts; Android actions answer briefly, take a snapshot to see the screen"}`
)

func androidUITools() []androidTool {
	return []androidTool{
		{ToolDef{Name: "snapshot", Description: "Read the Android screen as text with element references. With json=true, also return the full UI tree as structuredContent. Take a snapshot, tap a ref, then take a new snapshot to see the result.",
			InputSchema: schema(`{"type":"object","properties":{"json":{"type":"boolean"}}}`), Annotations: androidReads}, prepareSnapshot},
		{ToolDef{Name: "tap", Description: "Touch an Android element by ref from the latest snapshot, or touch pixel coordinates x and y. target also takes id:<resource-id> or label text (found in a new UI dump). hold_ms of 500 or more is a long press. Take another snapshot after tapping.",
			InputSchema: schema(`{"type":"object","properties":{"ref":{"type":"string"},"target":` + androidTargetSchema + `,"x":{"type":"integer"},"y":{"type":"integer"},"hold_ms":{"type":"integer","minimum":0,"maximum":5000},"after":` + androidAfterSchema + `},"oneOf":[{"required":["ref"],"not":{"anyOf":[{"required":["x"]},{"required":["y"]}]}},{"required":["target"],"not":{"anyOf":[{"required":["x"]},{"required":["y"]}]}},{"required":["x","y"],"not":{"anyOf":[{"required":["ref"]},{"required":["target"]}]}}]}`)}, prepareTap},
		{ToolDef{Name: "long_press", Description: "Touch and hold an Android element (target as tap) or pixel x, y for ms (default 800, at most 5000): context menus, drag handles.",
			InputSchema: schema(`{"type":"object","properties":{"target":` + androidTargetSchema + `,"x":{"type":"integer"},"y":{"type":"integer"},"ms":{"type":"integer","minimum":1,"maximum":5000},"after":` + androidAfterSchema + `}}`)}, prepareLongPress},
		{ToolDef{Name: "swipe", Description: "Swipe the Android screen from x1,y1 to x2,y2 in duration_ms (or ms), or a quick swipe in direction up/down/left/right from the middle of the screen.",
			InputSchema: schema(`{"type":"object","properties":{"x1":{"type":"integer"},"y1":{"type":"integer"},"x2":{"type":"integer"},"y2":{"type":"integer"},"duration_ms":{"type":"integer"},"ms":{"type":"integer"},"direction":{"type":"string","enum":["up","down","left","right"]},"after":` + androidAfterSchema + `}}`)}, prepareSwipe},
		{ToolDef{Name: "scroll", Description: "Scroll Android content with a slow swipe: direction is where you want to see more (down = content below comes up), amount in screens (default 0.5, at most 5), optionally inside an element (target as tap).",
			InputSchema: schema(`{"type":"object","properties":{"direction":{"type":"string","enum":["up","down","left","right"]},"amount":{"type":"number","exclusiveMinimum":0,"maximum":5},"target":` + androidTargetSchema + `,"after":` + androidAfterSchema + `},"required":["direction"]}`)}, prepareScroll},
		{ToolDef{Name: "scroll_to", Description: "Scroll the largest scrollable Android view in direction (default down) until an element (target as tap) is on screen, up to max_steps scrolls (default 10, at most 30); fails when it does not show or the content stops moving. Answers with the screen.",
			InputSchema: schema(`{"type":"object","properties":{"target":` + androidTargetSchema + `,"direction":{"type":"string","enum":["up","down","left","right"]},"max_steps":{"type":"integer","minimum":1,"maximum":30},"after":` + androidAfterSchema + `},"required":["target"]}`)}, prepareScrollTo},
		{ToolDef{Name: "wait_for", Description: "Wait until an Android element (target as tap; a ref names the element its snapshot showed) is on screen, or with gone=true until it is not; timeout seconds (default 20, at most 60). Reads the screen again about every quarter second. Answers with the screen.",
			InputSchema: schema(`{"type":"object","properties":{"target":` + androidTargetSchema + `,"gone":{"type":"boolean"},"timeout":{"type":"number","minimum":0,"maximum":60}},"required":["target"]}`), Annotations: androidReads}, prepareWaitFor},
		{ToolDef{Name: "expect", Description: "Check the Android screen: an element matching target is there (exists, default true; false: none is) and meets every condition given: label (equals its text or content description), value (equals its text), contains (in text or content description), enabled, selected (selected or checked), focused, count (exactly that many match). Answers PASS with the element, FAIL (an error) with what is there instead. timeout (seconds, default 0, at most 60) waits for it to become true.",
			InputSchema: schema(`{"type":"object","properties":{"target":` + androidTargetSchema + `,"exists":{"type":"boolean"},"label":{"type":"string"},"value":{"type":"string"},"contains":{"type":"string"},"enabled":{"type":"boolean"},"selected":{"type":"boolean"},"focused":{"type":"boolean"},"count":{"type":"integer","minimum":0},"timeout":{"type":"number","minimum":0,"maximum":60}},"required":["target"]}`), Annotations: androidReads}, prepareExpect},
		{ToolDef{Name: "wait", Description: "Let time pass on Android: wait seconds (0 to 600) and do nothing else, e.g. between batch steps. To wait for something to show, use wait_for or expect.",
			InputSchema: schema(`{"type":"object","properties":{"seconds":{"type":"number","minimum":0,"maximum":600}},"required":["seconds"]}`)}, prepareWait},
		{ToolDef{Name: "key", Description: "Send an Android key such as Home, Back or Enter, or an Android keycode as a string. No hold_ms or action down/up on Android: device_press with ms is a long press.",
			InputSchema: schema(`{"type":"object","properties":{"key":{"type":"string"}},"required":["key"]}`)}, prepareKey},
		{ToolDef{Name: "press", Description: "Press an Android hardware or system button: home, back, recents (app_switch), power (lock, side), volup, voldown, mute, enter, menu, playpause, select. ms of 500 or more is a long press (adb input keyevent --longpress).",
			InputSchema: schema(`{"type":"object","properties":{"button":{"type":"string","enum":["home","back","recents","app_switch","power","lock","side","volup","voldown","mute","enter","menu","playpause","select"]},"ms":{"type":"integer","minimum":0,"maximum":10000},"after":` + androidAfterSchema + `},"required":["button"]}`)}, preparePress},
		{ToolDef{Name: "type", Description: "Type printable ASCII text into the focused Android field, or tap target (as tap) first and type there; submit presses Enter after. No clear or keys on Android.",
			InputSchema: schema(`{"type":"object","properties":{"text":{"type":"string"},"target":` + androidTargetSchema + `,"submit":{"type":"boolean"},"after":` + androidAfterSchema + `},"required":["text"]}`)}, prepareType},
		{ToolDef{Name: "open_url", Description: "Open an HTTP(S) link or app deep link on Android, then take a snapshot to see the result.",
			InputSchema: schema(`{"type":"object","properties":{"url":{"type":"string"}},"required":["url"]}`)}, prepareOpenURL},
		{ToolDef{Name: "batch", Description: "Run several Android device tools in one call, in order, holding the device: steps=[{\"tool\": \"tap\", \"target\": \"Log In\"}, {\"tool\": \"wait_for\", \"target\": \"Welcome\"}, ...]. Any tool but batch. Every step's tool and arguments are checked before the first runs: a bad one fails the call with nothing run. stop_on_error (default true): stop at the first step that fails (expect's FAIL too) and fail the batch. Answers one line per step; a batch holds the device for at most 90 s.",
			InputSchema: schema(`{"type":"object","properties":{"steps":{"type":"array","minItems":1,"maxItems":50,"items":{"type":"object","properties":{"tool":{"type":"string"}},"required":["tool"]}},"stop_on_error":{"type":"boolean"},"after":` + androidAfterSchema + `},"required":["steps"]}`)}, prepareBatch},
	}
}

func inputSent() (json.RawMessage, error) {
	return json.RawMessage(`{"content":[{"type":"text","text":"Input sent"}]}`), nil
}

// typedInto is type's answer for text sent into the element its target found: it says whether that is a password
// field (uiautomator's password attribute), which a session's replay recording reads (internal/replay, TypedField) to
// keep the text out of the timeline. An element that takes no text says nothing: the text went to whatever has focus.
func typedInto(n androidUINode) (json.RawMessage, error) {
	switch {
	case n.password:
		return androidResult(false, "Input sent into a password field")
	case n.editable:
		return androidResult(false, "Input sent into a text field")
	}
	return inputSent()
}

// sendInput forgets the device's refs (the screen is about to change) and sends one input event.
func (a *Android) sendInput(ctx context.Context, d Device, e androidInput) error {
	if _, err := e.args(); err != nil {
		return err
	}
	a.forgetUIRefs(d.ID)
	return a.input(ctx, d, e)
}

func prepareSnapshot(_ *Android, args map[string]any) (androidStep, error) {
	includeTree, _, err := argBool(args, "json")
	if err != nil {
		return androidStep{}, err
	}
	return androidStep{run: func(ctx context.Context, a *Android, d Device) (json.RawMessage, error) {
		return a.androidSnapshot(ctx, d, includeTree)
	}}, nil
}

func decodeAndroidInput(name string, args map[string]any) (androidInput, error) {
	b, err := json.Marshal(args)
	if err != nil {
		return androidInput{}, err
	}
	var e androidInput
	if err := json.Unmarshal(b, &e); err != nil {
		return androidInput{}, err
	}
	e.Type = name
	return e, nil
}

func prepareInput(name string) func(*Android, map[string]any) (androidStep, error) {
	return func(_ *Android, args map[string]any) (androidStep, error) {
		e, err := decodeAndroidInput(name, args)
		if err != nil {
			return androidStep{}, err
		}
		if _, err := e.args(); err != nil {
			return androidStep{}, err
		}
		return androidStep{run: func(ctx context.Context, a *Android, d Device) (json.RawMessage, error) {
			if err := a.sendInput(ctx, d, e); err != nil {
				return nil, err
			}
			return inputSent()
		}}, nil
	}
}

// refuseArguments names the iOS arguments a tool has no Android meaning for, instead of dropping them unread.
func refuseArguments(tool string, args map[string]any, names ...string) error {
	for _, name := range names {
		if v, ok := args[name]; ok && v != nil && v != false && v != "" && v != 0.0 && v != 0 {
			return fmt.Errorf("Android %s has no %s", tool, name)
		}
	}
	return nil
}

func prepareKey(a *Android, args map[string]any) (androidStep, error) {
	if action, _, err := argString(args, "action"); err != nil || action != "" && action != "press" {
		return androidStep{}, errors.New("Android key has no action down or up: device_press with ms is a long press")
	}
	if err := refuseArguments("key", args, "hold_ms"); err != nil {
		return androidStep{}, fmt.Errorf("%w: device_press with ms is a long press", err)
	}
	return prepareInput("key")(a, args)
}

type androidPasswordCheckKey struct{}

// WithAndroidPasswordCheck makes Android's type tool require the targeted password field to take focus.
func WithAndroidPasswordCheck(ctx context.Context) context.Context {
	return context.WithValue(ctx, androidPasswordCheckKey{}, true)
}

// ErrAndroidPasswordFieldUnconfirmed means typing was refused before any text was sent.
var ErrAndroidPasswordFieldUnconfirmed = errors.New("could not confirm focus on the Android password field")

func prepareType(_ *Android, args map[string]any) (androidStep, error) {
	if err := refuseArguments("type", args, "clear", "keys"); err != nil {
		return androidStep{}, err
	}
	e, err := decodeAndroidInput("type", args)
	if err != nil {
		return androidStep{}, err
	}
	if _, err := e.args(); err != nil {
		return androidStep{}, err
	}
	submit, _, err := argBool(args, "submit")
	if err != nil {
		return androidStep{}, err
	}
	var t androidTarget
	raw, hasTarget := args["target"]
	if hasTarget {
		if t, err = parseAndroidTarget(raw); err != nil {
			return androidStep{}, err
		}
	}
	return androidStep{run: func(ctx context.Context, a *Android, d Device) (json.RawMessage, error) {
		requirePassword, _ := ctx.Value(androidPasswordCheckKey{}).(bool)
		if requirePassword && t.ref == "" {
			return nil, ErrAndroidPasswordFieldUnconfirmed
		}
		var field *androidUINode
		if hasTarget {
			n, err := a.locate(ctx, d, t)
			if err != nil {
				return nil, err
			}
			if requirePassword && (n.disabled || !n.password) {
				return nil, ErrAndroidPasswordFieldUnconfirmed
			}
			x, y := n.center()
			if err := a.sendInput(ctx, d, androidInput{Type: "tap", X: &x, Y: &y}); err != nil {
				return nil, err
			}
			if requirePassword {
				// The input command succeeding only confirms the tap was sent.
				screen, err := a.readUI(ctx, d)
				if err != nil {
					return nil, ErrAndroidPasswordFieldUnconfirmed
				}
				if !slices.ContainsFunc(screen.nodes, func(current androidUINode) bool {
					return current.onScreen && current.id == n.id && current.bounds == n.bounds &&
						current.focused && current.password && !current.disabled
				}) {
					return nil, ErrAndroidPasswordFieldUnconfirmed
				}
			}
			field = &n
		}
		if err := a.sendInput(ctx, d, e); err != nil {
			return nil, err
		}
		if submit {
			if err := a.sendInput(ctx, d, androidInput{Type: "key", Key: "Enter"}); err != nil {
				return nil, err
			}
		}
		if field != nil {
			return typedInto(*field)
		}
		return inputSent()
	}}, nil
}

func prepareTap(_ *Android, args map[string]any) (androidStep, error) {
	e, err := decodeAndroidInput("tap", args)
	if err != nil {
		return androidStep{}, err
	}
	// Agents tap an element as on iOS, {target: "@e3"} (x86sim's form, what Graftdeck's device_tap passes on): the
	// first real agent run failed here with "needs integer pixel coordinates" (Codex CLI, 12 Dec 2026).
	ref, hasRef := args["ref"]
	if target, present := args["target"]; present {
		if _, ok := target.(string); !ok || hasRef {
			return androidStep{}, errAndroidTapArguments
		}
		ref, hasRef = target, true
	}
	var t androidTarget
	if hasRef {
		if _, hasX := args["x"]; hasX {
			return androidStep{}, errAndroidTapArguments
		}
		if _, hasY := args["y"]; hasY {
			return androidStep{}, errAndroidTapArguments
		}
		if t, err = parseAndroidTarget(ref); err != nil {
			return androidStep{}, err
		}
	} else if _, err := e.args(); err != nil {
		return androidStep{}, err
	}
	hold, _, err := argInt(args, "hold_ms", 0, 5000)
	if err != nil {
		return androidStep{}, err
	}
	return androidStep{run: func(ctx context.Context, a *Android, d Device) (json.RawMessage, error) {
		if hasRef {
			n, err := a.locate(ctx, d, t)
			if err != nil {
				return nil, err
			}
			x, y := n.center()
			e.X, e.Y = &x, &y
		}
		if hold >= 500 { // x86sim: "hold_ms >= 500 is a long press"
			e = androidInput{Type: "swipe", X1: e.X, Y1: e.Y, X2: e.X, Y2: e.Y, DurationMS: hold}
		}
		if err := a.sendInput(ctx, d, e); err != nil {
			return nil, err
		}
		return inputSent()
	}}, nil
}

// androidPoint reads an element target or pixel x and y (one of the two).
func androidPoint(args map[string]any) (androidTarget, *image.Point, error) {
	raw, hasTarget := args["target"]
	x, hasX, errX := argInt(args, "x", 0, 16384)
	y, hasY, errY := argInt(args, "y", 0, 16384)
	if err := errors.Join(errX, errY); err != nil {
		return androidTarget{}, nil, err
	}
	switch {
	case hasTarget && !hasX && !hasY:
		t, err := parseAndroidTarget(raw)
		return t, nil, err
	case !hasTarget && hasX && hasY:
		return androidTarget{}, &image.Point{X: x, Y: y}, nil
	}
	return androidTarget{}, nil, errors.New("Android needs either target or x and y")
}

func (a *Android) pointOf(ctx context.Context, d Device, t androidTarget, p *image.Point) (int, int, error) {
	if p != nil {
		return p.X, p.Y, nil
	}
	n, err := a.locate(ctx, d, t)
	if err != nil {
		return 0, 0, err
	}
	x, y := n.center()
	return x, y, nil
}

func prepareLongPress(_ *Android, args map[string]any) (androidStep, error) {
	t, p, err := androidPoint(args)
	if err != nil {
		return androidStep{}, err
	}
	ms, ok, err := argInt(args, "ms", 1, 5000)
	if err != nil {
		return androidStep{}, err
	}
	if !ok {
		ms = 800 // x86sim's default
	}
	return androidStep{run: func(ctx context.Context, a *Android, d Device) (json.RawMessage, error) {
		x, y, err := a.pointOf(ctx, d, t, p)
		if err != nil {
			return nil, err
		}
		// A swipe that does not move is a long press for adb's input and for scrcpy's touch events alike.
		if err := a.sendInput(ctx, d, androidInput{Type: "swipe", X1: &x, Y1: &y, X2: &x, Y2: &y, DurationMS: ms}); err != nil {
			return nil, err
		}
		return inputSent()
	}}, nil
}

func prepareSwipe(_ *Android, args map[string]any) (androidStep, error) {
	direction, hasDirection, err := argString(args, "direction")
	if err != nil {
		return androidStep{}, err
	}
	ms, hasMS, err := argInt(args, "ms", 1, 5000)
	if err != nil {
		return androidStep{}, err
	}
	if !hasDirection {
		e, err := decodeAndroidInput("swipe", args)
		if err != nil {
			return androidStep{}, err
		}
		if hasMS && e.DurationMS == 0 {
			e.DurationMS = ms
		}
		if _, err := e.args(); err != nil {
			return androidStep{}, err
		}
		return androidStep{run: func(ctx context.Context, a *Android, d Device) (json.RawMessage, error) {
			if err := a.sendInput(ctx, d, e); err != nil {
				return nil, err
			}
			return inputSent()
		}}, nil
	}
	if !validDirection(direction) {
		return androidStep{}, errors.New("Android swipe direction must be up, down, left or right; use press for home and back")
	}
	if !hasMS {
		ms = 150 // a quick swipe, as x86sim's (with momentum)
	}
	return androidStep{run: func(ctx context.Context, a *Android, d Device) (json.RawMessage, error) {
		screen, err := a.readUI(ctx, d)
		if err != nil {
			return nil, err
		}
		// a swipe up moves the finger up: the reverse of scrolling up
		if err := a.swipeIn(ctx, d, screenArea(screen), opposite(direction), 0.4, ms); err != nil {
			return nil, err
		}
		return inputSent()
	}}, nil
}

func opposite(direction string) string {
	return map[string]string{"up": "down", "down": "up", "left": "right", "right": "left"}[direction]
}

// swipeIn scrolls r's content so that more of direction shows: the finger moves the other way, across share of r
// through its middle, in ms.
func (a *Android) swipeIn(ctx context.Context, d Device, r image.Rectangle, direction string, share float64, ms int) error {
	if r.Dx() < 2 || r.Dy() < 2 {
		return errors.New("Android screen area is unknown; take a snapshot")
	}
	cx, cy := (r.Min.X+r.Max.X)/2, (r.Min.Y+r.Max.Y)/2
	dx, dy := 0, 0
	switch direction {
	case "down":
		dy = int(share * float64(r.Dy()) / 2)
	case "up":
		dy = -int(share * float64(r.Dy()) / 2)
	case "right":
		dx = int(share * float64(r.Dx()) / 2)
	case "left":
		dx = -int(share * float64(r.Dx()) / 2)
	}
	x1, y1, x2, y2 := cx+dx, cy+dy, cx-dx, cy-dy
	return a.sendInput(ctx, d, androidInput{Type: "swipe", X1: &x1, Y1: &y1, X2: &x2, Y2: &y2, DurationMS: ms})
}

// androidScrollMS is a scroll's swipe time: slow, so a list moves about as far as the finger does instead of
// flinging on (input swipe ends on a moving finger, so Android may still carry it on a little).
const androidScrollMS = 600

// androidSettle is how long scroll_to tries a UI dump again after a scroll while it fails.
const androidSettle = 2 * time.Second

func prepareScroll(_ *Android, args map[string]any) (androidStep, error) {
	direction, _, err := argString(args, "direction")
	if err != nil || !validDirection(direction) {
		return androidStep{}, errors.New("Android scroll needs direction up, down, left or right")
	}
	amount, ok, err := argNumber(args, "amount")
	if err != nil || ok && (amount <= 0 || amount > 5) {
		return androidStep{}, errors.New("Android scroll amount must be more than 0 and at most 5 screens")
	}
	if !ok {
		amount = 0.5 // x86sim's default
	}
	var t androidTarget
	raw, hasTarget := args["target"]
	if hasTarget {
		if t, err = parseAndroidTarget(raw); err != nil {
			return androidStep{}, err
		}
	}
	// one swipe covers at most 0.8 of the area, so a larger amount is several
	swipes := int(math.Ceil(amount / 0.8))
	return androidStep{run: func(ctx context.Context, a *Android, d Device) (json.RawMessage, error) {
		var area image.Rectangle
		if hasTarget {
			n, err := a.locate(ctx, d, t)
			if err != nil {
				return nil, err
			}
			area = n.bounds
		} else {
			screen, err := a.readUI(ctx, d)
			if err != nil {
				return nil, err
			}
			area = screenArea(screen)
		}
		for range swipes {
			if err := a.swipeIn(ctx, d, area, direction, amount/float64(swipes), androidScrollMS); err != nil {
				return nil, err
			}
		}
		return inputSent()
	}}, nil
}

// largestScrollable is the scrollable element with the largest area on screen, or the screen when there is none.
func largestScrollable(screen androidUIScreen) image.Rectangle {
	var best image.Rectangle
	for _, n := range screen.nodes {
		size := n.bounds.Size()
		if n.scrollable && n.onScreen && size.X*size.Y > best.Dx()*best.Dy() {
			best = n.bounds
		}
	}
	if best.Empty() {
		return screenArea(screen)
	}
	return best
}

// screenLines is a screen without its refs, to tell whether a scroll moved anything.
func screenLines(screen androidUIScreen) string {
	var b strings.Builder
	for _, n := range screen.nodes {
		b.WriteString(n.line)
		b.WriteByte('\n')
	}
	return b.String()
}

func prepareScrollTo(_ *Android, args map[string]any) (androidStep, error) {
	t, err := parseAndroidTarget(args["target"])
	if err != nil {
		return androidStep{}, err
	}
	direction, ok, err := argString(args, "direction")
	if err != nil || ok && !validDirection(direction) {
		return androidStep{}, errors.New("Android scroll_to direction must be up, down, left or right")
	}
	if !ok {
		direction = "down"
	}
	steps, ok, err := argInt(args, "max_steps", 1, 30)
	if err != nil {
		return androidStep{}, err
	}
	if !ok {
		steps = 10
	}
	return androidStep{budget: androidHoldMax, run: func(ctx context.Context, a *Android, d Device) (json.RawMessage, error) {
		ref, err := a.refNode(d, t)
		if err != nil {
			return nil, err
		}
		var before string
		for scrolled := 0; ; scrolled++ {
			// uiautomator answers "could not get idle state" while the list still moves: try again for a moment
			screen, _, err := a.androidPoll(ctx, d, androidSettle, func(androidUIScreen) bool { return true })
			if err != nil {
				return nil, err
			}
			if found := onScreen(t.match(screen.nodes, ref)); len(found) > 0 {
				return androidResult(false, fmt.Sprintf("%s is on screen after %d scrolls: %s %s\n\n%s", t.raw, scrolled, found[0].ref, found[0].line, screen.text))
			}
			now := screenLines(screen)
			switch {
			case scrolled > 0 && now == before:
				return androidResult(true, fmt.Sprintf("%s not found: the content stopped moving after %d scrolls %s\n\n%s", t.raw, scrolled, direction, screen.text))
			case scrolled == steps:
				return androidResult(true, fmt.Sprintf("%s not found after %d scrolls %s\n\n%s", t.raw, scrolled, direction, screen.text))
			}
			before = now
			if err := a.swipeIn(ctx, d, largestScrollable(screen), direction, 0.6, androidScrollMS); err != nil {
				return nil, err
			}
		}
	}}, nil
}

func prepareWaitFor(a *Android, args map[string]any) (androidStep, error) {
	t, err := parseAndroidTarget(args["target"])
	if err != nil {
		return androidStep{}, err
	}
	gone, _, err := argBool(args, "gone")
	if err != nil {
		return androidStep{}, err
	}
	wait, err := argSeconds(args, "timeout", 20*time.Second, 60*time.Second) // x86sim's default; a cap below androidHoldMax
	if err != nil {
		return androidStep{}, err
	}
	return androidStep{budget: a.pollBudget(wait), run: func(ctx context.Context, a *Android, d Device) (json.RawMessage, error) {
		ref, err := a.refNode(d, t)
		if err != nil {
			return nil, err
		}
		var found []androidUINode
		screen, ok, err := a.androidPoll(ctx, d, wait, func(s androidUIScreen) bool {
			found = onScreen(t.match(s.nodes, ref))
			return len(found) > 0 != gone
		})
		switch {
		case err != nil:
			return nil, err
		case ok && gone:
			return androidResult(false, fmt.Sprintf("%s is gone\n\n%s", t.raw, screen.text))
		case ok:
			return androidResult(false, fmt.Sprintf("%s is on screen: %s %s\n\n%s", t.raw, found[0].ref, found[0].line, screen.text))
		case gone:
			return androidResult(true, fmt.Sprintf("%s is still on screen after %s\n\n%s", t.raw, wait, screen.text))
		}
		return androidResult(true, fmt.Sprintf("%s did not appear within %s\n\n%s", t.raw, wait, screen.text))
	}}, nil
}

// pollBudget is how long a call that waits for the screen may hold the device: the wait and one more dump.
func (a *Android) pollBudget(wait time.Duration) time.Duration {
	return min(androidHoldMax, wait+a.uiWait())
}

type androidExpectation struct {
	exists                     bool
	label, value, contains     *string
	enabled, selected, focused *bool
	count                      *int
}

func (x androidExpectation) misses(n androidUINode) []string {
	var out []string
	if x.label != nil && n.text != *x.label && n.desc != *x.label {
		out = append(out, "label is not "+strconv.Quote(*x.label))
	}
	if x.value != nil && n.text != *x.value {
		out = append(out, "value is not "+strconv.Quote(*x.value))
	}
	if x.contains != nil && !strings.Contains(n.text, *x.contains) && !strings.Contains(n.desc, *x.contains) {
		out = append(out, "does not contain "+strconv.Quote(*x.contains))
	}
	for _, c := range []struct {
		name string
		want *bool
		has  bool
	}{{"enabled", x.enabled, !n.disabled}, {"selected", x.selected, n.selected || n.checked}, {"focused", x.focused, n.focused}} {
		if c.want != nil && *c.want != c.has {
			out = append(out, fmt.Sprintf("%s is %t", c.name, c.has))
		}
	}
	return out
}

// check answers whether the screen meets the expectation, and the answer's text.
func (x androidExpectation) check(t androidTarget, screen androidUIScreen, ref *androidUINode) (bool, string) {
	matches := t.match(screen.nodes, ref)
	var meet []androidUINode
	var why []string
	for _, n := range matches {
		if m := x.misses(n); len(m) == 0 {
			meet = append(meet, n)
		} else if len(why) < 5 {
			why = append(why, fmt.Sprintf("%s %s: %s", n.ref, n.line, strings.Join(m, ", ")))
		}
	}
	switch {
	case !x.exists && len(meet) == 0:
		return true, fmt.Sprintf("PASS: no element matches %s", t.raw)
	case !x.exists:
		return false, fmt.Sprintf("FAIL: %s is there:\n%s", t.raw, elementLines(meet, 5))
	case x.count != nil && len(meet) == *x.count:
		return true, fmt.Sprintf("PASS: %d elements match %s", len(meet), t.raw)
	case x.count != nil:
		return false, fmt.Sprintf("FAIL: %d elements match %s, not %d\n%s", len(meet), t.raw, *x.count, elementLines(meet, 5))
	case len(meet) > 0:
		return true, fmt.Sprintf("PASS: %s %s", meet[0].ref, meet[0].line)
	case len(matches) > 0:
		return false, fmt.Sprintf("FAIL: %s matches, but:\n%s", t.raw, strings.Join(why, "\n"))
	}
	return false, fmt.Sprintf("FAIL: no element matches %s; the screen has:\n%s", t.raw, elementLines(screen.nodes, 20))
}

func prepareExpect(a *Android, args map[string]any) (androidStep, error) {
	t, err := parseAndroidTarget(args["target"])
	if err != nil {
		return androidStep{}, err
	}
	x := androidExpectation{exists: true}
	if v, ok, err := argBool(args, "exists"); err != nil {
		return androidStep{}, err
	} else if ok {
		x.exists = v
	}
	for key, dst := range map[string]**string{"label": &x.label, "value": &x.value, "contains": &x.contains} {
		v, ok, err := argString(args, key)
		if err != nil {
			return androidStep{}, err
		}
		if ok {
			*dst = &v
		}
	}
	for key, dst := range map[string]**bool{"enabled": &x.enabled, "selected": &x.selected, "focused": &x.focused} {
		v, ok, err := argBool(args, key)
		if err != nil {
			return androidStep{}, err
		}
		if ok {
			*dst = &v
		}
	}
	if v, ok, err := argInt(args, "count", 0, 100000); err != nil {
		return androidStep{}, err
	} else if ok {
		x.count = &v
	}
	wait, err := argSeconds(args, "timeout", 0, 60*time.Second)
	if err != nil {
		return androidStep{}, err
	}
	return androidStep{budget: a.pollBudget(wait), run: func(ctx context.Context, a *Android, d Device) (json.RawMessage, error) {
		ref, err := a.refNode(d, t)
		if err != nil {
			return nil, err
		}
		var pass bool
		var answer string
		_, _, err = a.androidPoll(ctx, d, wait, func(s androidUIScreen) bool {
			pass, answer = x.check(t, s, ref)
			return pass
		})
		if err != nil {
			return nil, err
		}
		return androidResult(!pass, answer)
	}}, nil
}

func prepareWait(_ *Android, args map[string]any) (androidStep, error) {
	if _, ok := args["seconds"]; !ok {
		return androidStep{}, errors.New("Android wait needs seconds")
	}
	wait, err := argSeconds(args, "seconds", 0, 600*time.Second)
	if err != nil {
		return androidStep{}, err
	}
	return androidStep{free: true, budget: wait + time.Second, run: func(ctx context.Context, _ *Android, _ Device) (json.RawMessage, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
		return androidResult(false, "waited "+wait.String())
	}}, nil
}

// androidButtons are press's buttons: x86sim's names where Android has the same button, and Android's own (back,
// recents). Key codes: android.view.KeyEvent.
var androidButtons = map[string]int{
	"home": 3, "back": 4, "recents": 187, "app_switch": 187, "power": 26, "lock": 26, "side": 26,
	"volup": 24, "voldown": 25, "mute": 164, "enter": 66, "menu": 82, "playpause": 85, "select": 23,
}

func preparePress(_ *Android, args map[string]any) (androidStep, error) {
	button, _, err := argString(args, "button")
	if err != nil {
		return androidStep{}, err
	}
	code, ok := androidButtons[button]
	if !ok {
		names := make([]string, 0, len(androidButtons))
		for name := range androidButtons {
			names = append(names, name)
		}
		slices.Sort(names)
		return androidStep{}, fmt.Errorf("Android has no button %q; press takes %s", button, strings.Join(names, ", "))
	}
	ms, _, err := argInt(args, "ms", 0, 10000)
	if err != nil {
		return androidStep{}, err
	}
	return androidStep{run: func(ctx context.Context, a *Android, d Device) (json.RawMessage, error) {
		if ms < 500 {
			if err := a.sendInput(ctx, d, androidInput{Type: "key", Key: strconv.Itoa(code)}); err != nil {
				return nil, err
			}
			return inputSent()
		}
		// scrcpy's key event has no hold, and `input keyevent --duration` only came with newer Android versions
		// (frameworks/base InputShellCommand.java), so a long press is the --longpress every version has.
		t, err := a.transport(ctx, d)
		if err != nil {
			return nil, err
		}
		a.forgetUIRefs(d.ID)
		if _, err := a.output(ctx, "Android input", a.inputCommand(t, []string{"keyevent", "--longpress", strconv.Itoa(code)})); err != nil {
			return nil, err
		}
		return inputSent()
	}}, nil
}

func prepareOpenURL(_ *Android, args map[string]any) (androidStep, error) {
	raw, err := androidURL(androidURLArgument(args))
	if err != nil {
		return androidStep{}, err
	}
	return androidStep{run: func(ctx context.Context, a *Android, d Device) (json.RawMessage, error) {
		return a.openAndroidURL(ctx, d, raw)
	}}, nil
}

const androidBatchSteps = 50

func prepareBatch(a *Android, args map[string]any) (androidStep, error) {
	list, ok := args["steps"].([]any)
	if !ok || len(list) == 0 || len(list) > androidBatchSteps {
		return androidStep{}, fmt.Errorf("Android batch needs steps: a list of 1 to %d tool calls", androidBatchSteps)
	}
	stop := true
	if v, ok, err := argBool(args, "stop_on_error"); err != nil {
		return androidStep{}, err
	} else if ok {
		stop = v
	}
	names := make([]string, len(list))
	steps := make([]androidStep, len(list))
	var budget time.Duration
	for i, raw := range list {
		m, ok := raw.(map[string]any)
		name, _ := m["tool"].(string)
		tool, known := androidTools[name]
		var err error
		switch {
		case !ok:
			err = errors.New("not an object")
		case name == "batch":
			err = errors.New("a batch cannot run a batch")
		case !known:
			err = errors.New("no such Android tool")
		default:
			// a step's own map: open_url takes its link out of it, as the session's log records the steps
			steps[i], err = tool.prepare(a, m)
		}
		if err != nil {
			return androidStep{}, fmt.Errorf("Android batch step %d (%s): %w; nothing ran (every step is checked before the first one runs)", i+1, name, err)
		}
		if steps[i].budget > androidHoldMax {
			return androidStep{}, fmt.Errorf("Android batch step %d (%s) waits longer than a batch may hold the device (%s); nothing ran", i+1, name, androidHoldMax)
		}
		names[i] = name
		budget += cmpDuration(steps[i].budget, a.uiWait())
	}
	return androidStep{budget: min(budget, androidHoldMax), run: func(ctx context.Context, a *Android, d Device) (json.RawMessage, error) {
		var lines []string
		var images []map[string]string
		failed, stop := false, stop
		for i, step := range steps {
			if failed && stop {
				lines = append(lines, fmt.Sprintf("%d %s: not run", i+1, names[i]))
				continue
			}
			stepCtx, cancel := context.WithTimeout(ctx, cmpDuration(step.budget, a.uiWait()))
			res, err := step.run(stepCtx, a, d)
			cancel()
			if errors.Is(err, errAndroidLeaseEnded) {
				return nil, err
			}
			text, imgs, isErr := androidResultParts(res)
			images = append(images, imgs...)
			switch {
			case err != nil:
				failed = true
				lines = append(lines, fmt.Sprintf("%d %s FAILED: %v", i+1, names[i], err))
			case isErr:
				failed = true
				lines = append(lines, fmt.Sprintf("%d %s FAILED: %s", i+1, names[i], text))
			default:
				lines = append(lines, fmt.Sprintf("%d %s: %s", i+1, names[i], text))
			}
			if ctx.Err() != nil && i < len(steps)-1 {
				failed = true
				lines = append(lines, fmt.Sprintf("the batch ran out of its %s on the device", androidHoldMax))
				stop = true
			}
		}
		content := []map[string]string{{"type": "text", "text": strings.Join(lines, "\n")}}
		return json.Marshal(map[string]any{"content": append(content, images...), "isError": failed})
	}}, nil
}

// androidResultParts splits a tool result into its text, its images and whether it is an error.
func androidResultParts(r json.RawMessage) (string, []map[string]string, bool) {
	var res struct {
		Content []map[string]string `json:"content"`
		IsError bool                `json:"isError"`
	}
	if json.Unmarshal(r, &res) != nil {
		return "", nil, false
	}
	var texts []string
	var images []map[string]string
	for _, c := range res.Content {
		if c["type"] == "text" {
			texts = append(texts, c["text"])
		} else {
			images = append(images, c)
		}
	}
	return strings.Join(texts, "\n"), images, res.IsError
}

func (a *Android) uiWait() time.Duration { return config.Dur(a.cfg.SnapshotWait) }
