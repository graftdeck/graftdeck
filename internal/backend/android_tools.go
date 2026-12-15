package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
)

// Android device tools carry x86sim's names and arguments (x86sim tools/launcher/core/src/bin/mcp_parts: mod.rs,
// actions.rs, simctl.rs, services.rs, testkit.rs), so one agent script drives an iOS and an Android session alike.
// Coordinates are the device's pixels, as the Android snapshot's bounds are.

// androidStep is one prepared tool call: its arguments are checked (and any secret taken out of the map the session
// logs) before it waits for the device.
type androidStep struct {
	run    func(ctx context.Context, a *Android, d Device) (json.RawMessage, error)
	budget time.Duration // how long it may hold the device; 0: snapshot_timeout
	free   bool          // needs no device (wait)
}

type androidTool struct {
	def     ToolDef
	prepare func(a *Android, args map[string]any) (androidStep, error)
}

// androidHoldMax bounds how long one call (wait_for, scroll_to, a batch) holds the device lock: Release waits at most
// two minutes for the same lock (Release in android.go), and a session's close must not fail behind an agent's wait.
const androidHoldMax = 90 * time.Second

// androidPollEvery is the pause between two UI dumps while a tool waits for the screen (a dump itself takes about a
// second on a device); tests shorten it.
var androidPollEvery = 250 * time.Millisecond

var androidToolOrder []string
var androidTools map[string]androidTool

func init() {
	list := append(androidUITools(), androidSystemTools()...)
	list = append(list, androidEnvironmentTools()...)
	list = append(list, androidNFCTools()...)
	androidTools = make(map[string]androidTool, len(list))
	for _, t := range list {
		androidTools[t.def.Name] = t
		androidToolOrder = append(androidToolOrder, t.def.Name)
	}
}

func (*Android) DeviceTools(context.Context) ([]ToolDef, error) {
	defs := make([]ToolDef, 0, len(androidToolOrder))
	for _, name := range androidToolOrder {
		defs = append(defs, androidTools[name].def)
	}
	return defs, nil
}

func androidToolList() string {
	names := make([]string, len(androidToolOrder))
	for i, n := range androidToolOrder {
		names[i] = "device_" + n
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

func (a *Android) CallDeviceTool(ctx context.Context, d Device, name string, args map[string]any) (json.RawMessage, error) {
	tool, ok := androidTools[name]
	if name == NFCPanelTagTool {
		tool, ok = androidTool{prepare: prepareNFCTag(true)}, true
	}
	// The MCP tool list joins every engine's device tools, so an agent can call an iOS-only one on an Android session.
	// That used to answer "unknown Android input type "app_terminate"" (Emulator, 13 Dec 2026), which names no way on.
	if !ok {
		return nil, fmt.Errorf("device_%s is not available on Android; Android sessions have %s, and session_app, session_apps and session_app_log for apps", name, androidToolList())
	}
	if args == nil {
		args = map[string]any{}
	}
	step, err := tool.prepare(a, args)
	if err != nil {
		return nil, err
	}
	if !a.owns(d.ID) {
		return nil, errors.New("invalid Android session device ID")
	}
	budget := cmpDuration(step.budget, config.Dur(a.cfg.SnapshotWait))
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	if step.free {
		return step.run(ctx, a, d)
	}
	unlock, err := a.lock(ctx, d.ID, true)
	if err != nil {
		return nil, err
	}
	defer unlock()
	// before anything of the device changes (a tap forgets its UI references)
	if err := a.checkLease(ctx, d.ID); err != nil {
		return nil, err
	}
	return step.run(ctx, a, d)
}

func cmpDuration(v, fallback time.Duration) time.Duration {
	if v > 0 {
		return v
	}
	return fallback
}

// Arguments come as JSON values (float64 numbers) from MCP and as Go values from tests and batch steps.

func argString(args map[string]any, key string) (string, bool, error) {
	v, ok := args[key]
	if !ok || v == nil {
		return "", false, nil
	}
	s, isString := v.(string)
	if !isString {
		return "", true, fmt.Errorf("%s must be a string", key)
	}
	return s, true, nil
}

func argNumber(args map[string]any, key string) (float64, bool, error) {
	v, ok := args[key]
	if !ok || v == nil {
		return 0, false, nil
	}
	var f float64
	switch n := v.(type) {
	case float64:
		f = n
	case int:
		f = float64(n)
	case int64:
		f = float64(n)
	case json.Number:
		var err error
		if f, err = n.Float64(); err != nil {
			return 0, true, fmt.Errorf("%s must be a number", key)
		}
	default:
		return 0, true, fmt.Errorf("%s must be a number", key)
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, true, fmt.Errorf("%s must be a number", key)
	}
	return f, true, nil
}

func argInt(args map[string]any, key string, lo, hi int) (int, bool, error) {
	f, ok, err := argNumber(args, key)
	if err != nil || !ok {
		return 0, ok, err
	}
	if f != math.Trunc(f) || f < float64(lo) || f > float64(hi) {
		return 0, true, fmt.Errorf("%s must be a whole number from %d to %d", key, lo, hi)
	}
	return int(f), true, nil
}

func argBool(args map[string]any, key string) (bool, bool, error) {
	v, ok := args[key]
	if !ok || v == nil {
		return false, false, nil
	}
	b, isBool := v.(bool)
	if !isBool {
		return false, true, fmt.Errorf("%s must be true or false", key)
	}
	return b, true, nil
}

// argSeconds reads a timeout in seconds (default def), at most limit.
func argSeconds(args map[string]any, key string, def, limit time.Duration) (time.Duration, error) {
	f, ok, err := argNumber(args, key)
	if err != nil || !ok {
		return def, err
	}
	if f < 0 || f > limit.Seconds() {
		return 0, fmt.Errorf("%s must be from 0 to %g seconds on Android", key, limit.Seconds())
	}
	return time.Duration(f * float64(time.Second)), nil
}

// androidTarget is what tap, wait_for, expect and the other element tools take: a ref from the latest snapshot
// (@e3 or e3), id:<resource-id> (in full, com.example:id/login, or its name, login), or label text (an element's text
// or content description: exact, then prefix, then a part of it), as x86sim's targets are.
type androidTarget struct {
	raw, ref, id, text string
}

var androidRefTarget = regexp.MustCompile(`^@?e[0-9]{1,20}$`)

var errAndroidTarget = errors.New("Android target must be a ref from the latest snapshot (@e3), id:<resource-id> or label text")

func parseAndroidTarget(v any) (androidTarget, error) {
	s, ok := v.(string)
	if !ok || s == "" || len(s) > 1024 {
		return androidTarget{}, errAndroidTarget
	}
	t := androidTarget{raw: s}
	switch {
	case androidRefTarget.MatchString(s):
		t.ref = strings.TrimPrefix(s, "@")
	case strings.HasPrefix(s, "id:"):
		t.id = strings.TrimPrefix(s, "id:")
		if t.id == "" {
			return androidTarget{}, errAndroidTarget
		}
	default:
		t.text = s
	}
	return t, nil
}

func (t androidTarget) idMatches(id string) bool {
	return id != "" && (id == t.id || !strings.Contains(t.id, "/") && strings.HasSuffix(id, ":id/"+t.id))
}

// match lists the screen's elements the target names, in document order. A ref names the element it had in its
// snapshot: in a later dump (wait_for, expect) the element with the same class, text, description and resource ID.
func (t androidTarget) match(nodes []androidUINode, refNode *androidUINode) []androidUINode {
	var out []androidUINode
	switch {
	case t.ref != "":
		for _, n := range nodes {
			if n.ref == t.ref || refNode != nil && n.class == refNode.class && n.text == refNode.text &&
				n.desc == refNode.desc && n.id == refNode.id {
				out = append(out, n)
			}
		}
	case t.id != "":
		for _, n := range nodes {
			if t.idMatches(n.id) {
				out = append(out, n)
			}
		}
	default:
		for _, level := range []func(string) bool{
			func(s string) bool { return s == t.text },
			func(s string) bool { return strings.HasPrefix(s, t.text) },
			func(s string) bool { return strings.Contains(s, t.text) },
		} {
			for _, n := range nodes {
				if level(n.text) || level(n.desc) {
					out = append(out, n)
				}
			}
			if len(out) > 0 {
				break
			}
		}
	}
	return out
}

func onScreen(nodes []androidUINode) []androidUINode {
	var out []androidUINode
	for _, n := range nodes {
		if n.onScreen {
			out = append(out, n)
		}
	}
	return out
}

var errAndroidNoElement = errors.New("no Android element on screen matches the target; take a snapshot to see what is there")

// locate finds the one element an action acts on: a ref as tap always took it (the latest snapshot's), else the first
// match on screen in a new UI dump.
func (a *Android) locate(ctx context.Context, d Device, t androidTarget) (androidUINode, error) {
	if t.ref != "" {
		return a.lookupUIRef(d.ID, t.ref)
	}
	screen, err := a.readUI(ctx, d)
	if err != nil {
		return androidUINode{}, err
	}
	found := onScreen(t.match(screen.nodes, nil))
	if len(found) == 0 {
		return androidUINode{}, errAndroidNoElement
	}
	return found[0], nil
}

// refNode is the element a ref target names in the latest snapshot, for tools that read the screen again.
func (a *Android) refNode(d Device, t androidTarget) (*androidUINode, error) {
	if t.ref == "" {
		return nil, nil
	}
	n, err := a.lookupUIRef(d.ID, t.ref)
	if err != nil {
		return nil, err
	}
	return &n, nil
}

// screenArea is where scroll and swipe move when no target names an element: the window the dump shows.
func screenArea(screen androidUIScreen) image.Rectangle { return screen.area }

func androidResult(failed bool, value string) (json.RawMessage, error) {
	return json.Marshal(map[string]any{"content": []map[string]string{{"type": "text", "text": value}}, "isError": failed})
}

// androidPoll reads the screen until done says so or wait has passed (wait 0: once). Each dump has its own
// snapshot_timeout within ctx. A dump that fails (uiautomator answers "could not get idle state" while the screen
// animates) counts as not done yet; the answer is the last screen read, or the last error when no dump succeeded.
func (a *Android) androidPoll(ctx context.Context, d Device, wait time.Duration, done func(androidUIScreen) bool) (androidUIScreen, bool, error) {
	deadline := time.Now().Add(wait)
	var last androidUIScreen
	var lastErr error
	read := false
	for {
		dumpCtx, cancel := a.uiTimeout(ctx)
		screen, err := a.readUI(dumpCtx, d)
		cancel()
		switch {
		case err == nil:
			last, read, lastErr = screen, true, nil
			if done(screen) {
				return screen, true, nil
			}
		case errors.Is(err, errAndroidLeaseEnded) || ctx.Err() != nil:
			return androidUIScreen{}, false, cmpError(ctx.Err(), err)
		default:
			lastErr = err
		}
		left := time.Until(deadline)
		if left <= 0 {
			if !read {
				return androidUIScreen{}, false, lastErr
			}
			return last, false, nil
		}
		select {
		case <-ctx.Done():
			return androidUIScreen{}, false, ctx.Err()
		case <-time.After(min(left, androidPollEvery)):
		}
	}
}

func cmpError(a, b error) error {
	if a != nil {
		return a
	}
	return b
}

func elementLines(nodes []androidUINode, limit int) string {
	var b strings.Builder
	for i, n := range nodes {
		if i == limit {
			fmt.Fprintf(&b, "… and %d more\n", len(nodes)-limit)
			break
		}
		fmt.Fprintf(&b, "%s %s\n", n.ref, n.line)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func validDirection(s string) bool {
	return slices.Contains([]string{"up", "down", "left", "right"}, s)
}
