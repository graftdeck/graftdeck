package replay

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Maestro writes the script as a Maestro flow. Command names and shapes are Maestro's own (mobile-dev-inc/Maestro at
// 3f258a45, maestro-orchestra/src/main/java/maestro/orchestra/yaml/): YamlFluentCommand.kt lists the commands
// (tapOn, longPressOn, inputText, eraseText, pressKey, back, swipe, scroll, scrollUntilVisible, assertVisible,
// assertNotVisible, extendedWaitUntil, waitForAnimationToEnd, openLink, launchApp, stopApp), YamlElementSelector.kt the
// selector (text and id are regular expressions, matched ignoring case: Orchestra.kt REGEX_OPTIONS; point "x,y"),
// MaestroFlowParser.kt the bare forms ("- scroll", "- launchApp") and the config section before "---" with appId,
// and maestro-test/src/test/resources/*.yaml the shapes (034_press_key: KeyCode descriptions such as "Enter",
// 017_swipe: start/end "x,y" with duration in ms, 042_extended_wait: timeout in ms and ${VAR} values).
//
// Maestro's swipe direction is the finger's: UP goes from 50% to 10% of the height, and "scroll" is that swipe
// (maestro-client/src/main/java/maestro/drivers/AndroidDriver.kt, scrollVertical and swipe). x86sim's scroll direction
// is where more content should come from ("down = content below comes up", its MCP tool description), so scroll down
// is Maestro's scroll and scroll up a swipe DOWN. Points are what the engine recorded: points on iOS (x86sim), pixels
// on Android.
//
// Maestro runs "${...}" in a flow's strings as JavaScript when the flow runs (its inline expressions; 042_extended_wait
// passes ${VAR} that way), and its JavaScript can reach the network (http) and the files of the host that runs it.
// What a session recorded is data, so the only "${" a flow keeps are a step's own variables: ${NAME} with a name
// Validate allows, listed in the step's Vars. Typed text keeps any other "${" by typing it in two inputText commands,
// the "$" ending one and the "{" starting the next, so no string Maestro reads holds the two together; selectors
// already break it, as regexp.QuoteMeta writes "\$\{". A step with any other "${" (a link, an app id) is left out.
// The check reads the YAML a step became: q's escapes add only backslashes, letters and digits, so a "${" is in the
// YAML exactly where it is in the value.
func Maestro(s Script) ([]byte, error) {
	if s.AppID == "" {
		return nil, errors.New("the session never launched an app, and a Maestro flow needs its appId: launch the app (session_run or session_app) in the session, then export")
	}
	if expression(s.AppID, nil) >= 0 {
		return nil, errors.New("the session's app id holds \"${\", which Maestro would run as JavaScript: no flow was written")
	}
	var body strings.Builder
	var notes []string
	lastTap := "" // the tapOn the previous step wrote, when it was a tap
	for i, st := range s.Steps {
		var b strings.Builder
		note, written := (&flow{b: &b}).step(s.AppID, st)
		if written && expression(b.String(), st.Vars) >= 0 {
			note, written = `it holds "${", which Maestro would run as JavaScript`, false
		}
		out := b.String()
		// a type that names the field the previous step tapped (the recorder adds it so a replay waits for the focus)
		// needs no second tapOn in a flow
		if written && st.Action == "type" && lastTap != "" && strings.HasPrefix(out, lastTap) {
			out = strings.TrimPrefix(out, lastTap)
		}
		lastTap = ""
		if written && st.Action == "tap" {
			lastTap = out
		}
		if written {
			body.WriteString(out)
		}
		if note == "" {
			continue
		}
		notes = append(notes, fmt.Sprintf("step %d (%s): %s", i+1, st.Action, note))
		if !written {
			fmt.Fprintf(&body, "# step %d (%s) not exported: %s\n", i+1, st.Action, oneLine(note))
		}
	}
	var out strings.Builder
	out.WriteString("# Maestro flow exported by Graftdeck")
	if s.Session != "" {
		fmt.Fprintf(&out, " from session %s", oneLine(s.Session))
	}
	if s.Backend != "" || s.Device != "" {
		fmt.Fprintf(&out, " (%s)", oneLine(strings.Trim(s.Backend+", "+s.Device, ", ")))
	}
	out.WriteString("\n")
	if len(s.Vars) > 0 {
		var e []string
		for _, v := range s.Vars {
			e = append(e, "-e "+v+"=...")
		}
		fmt.Fprintf(&out, "# Typed secrets and hidden links are variables: maestro test %s <this file>\n", strings.Join(e, " "))
	}
	for _, n := range append(s.Notes, notes...) {
		fmt.Fprintf(&out, "# Note: %s\n", oneLine(n))
	}
	fmt.Fprintf(&out, "appId: %s\n---\n", q(s.AppID))
	out.WriteString(body.String())
	return []byte(out.String()), nil
}

type flow struct{ b *strings.Builder }

func (w *flow) line(format string, args ...any) { fmt.Fprintf(w.b, format+"\n", args...) }

// command writes "- name:" and the selector's fields under it.
func (w *flow) selector(name string, sel [][2]string) {
	w.line("- %s:", name)
	for _, kv := range sel {
		w.line("    %s: %s", kv[0], kv[1])
	}
}

// step writes one step's commands. note says what Maestro cannot say of it; written is false when nothing was written.
func (w *flow) step(app string, st Step) (note string, written bool) {
	a := st.Args
	switch st.Action {
	case "launch", "terminate":
		cmd := map[string]string{"launch": "launchApp", "terminate": "stopApp"}[st.Action]
		if b := st.str("bundle_id"); b != app {
			w.line("- %s: %s", cmd, q(b))
		} else {
			w.line("- %s", cmd)
		}
	case "tap", "long_press":
		sel, why := target(st)
		if why != "" {
			return why, false
		}
		cmd := "tapOn"
		if st.Action == "long_press" || num(a, "hold_ms") >= 500 { // x86sim: hold_ms >= 500 is a long press
			cmd = "longPressOn"
		}
		w.selector(cmd, sel)
	case "type":
		if hasTarget(st) {
			sel, why := target(st)
			if why != "" {
				return why, false
			}
			w.selector("tapOn", sel)
		}
		if b, _ := a["clear"].(bool); b {
			w.line("- eraseText")
		}
		text := st.str("text")
		submit, _ := a["submit"].(bool)
		if t, ok := strings.CutSuffix(text, "\n"); ok { // x86sim: a newline in text presses Return
			text, submit = t, true
		}
		for _, part := range literal(text, st.Vars) {
			w.line("- inputText: %s", q(part))
		}
		if submit {
			w.line("- pressKey: %s", q("Enter"))
		}
	case "key":
		k, ok := maestroKey(st.str("key"))
		if !ok {
			return fmt.Sprintf("Maestro has no key %q (its KeyCode list)", st.str("key")), false
		}
		if k == "back" {
			w.line("- back")
		} else {
			w.line("- pressKey: %s", q(k))
		}
	case "press":
		// ms of 500 or more holds the button (Android: adb input keyevent --longpress); pressKey only presses it
		if num(a, "ms") >= 500 {
			return fmt.Sprintf("Maestro has no long press of the %q button", st.str("button")), false
		}
		// Android's back button is Maestro's own back command, as its Back key is (maestroKey); the other names are
		// KeyCode descriptions maestroKey uses too
		button := strings.ToLower(st.str("button"))
		if button == "back" {
			w.line("- back")
			break
		}
		k, ok := map[string]string{"home": "Home", "lock": "Lock", "side": "Lock", "power": "Power", "enter": "Enter",
			"volup": "Volume Up", "voldown": "Volume Down"}[button]
		if !ok {
			return fmt.Sprintf("Maestro has no button %q", st.str("button")), false
		}
		w.line("- pressKey: %s", q(k))
	case "swipe":
		ms := num(a, "ms")
		if ms == 0 {
			ms = num(a, "duration_ms")
		}
		if _, ok := a["x1"]; ok {
			w.line("- swipe:")
			w.line("    start: %s", q(point(a["x1"], a["y1"])))
			w.line("    end: %s", q(point(a["x2"], a["y2"])))
		} else {
			switch d := strings.ToLower(cmpOr(st.str("direction"), "up")); d {
			case "up", "down", "left", "right":
				w.line("- swipe:")
				w.line("    direction: %s", strings.ToUpper(d))
			case "home":
				w.line("- pressKey: %s", q("Home"))
				return "", true
			case "back":
				w.line("- back")
				return "", true
			default:
				return fmt.Sprintf("Maestro has no %q gesture", d), false
			}
		}
		if ms > 0 {
			w.line("    duration: %d", int(ms))
		}
	case "scroll":
		// where more content should come from → the finger's direction, the other way
		switch strings.ToLower(cmpOr(st.str("direction"), "down")) {
		case "down":
			w.line("- scroll")
		case "up":
			w.line("- swipe:\n    direction: DOWN")
		case "left":
			w.line("- swipe:\n    direction: RIGHT")
		case "right":
			w.line("- swipe:\n    direction: LEFT")
		default:
			return fmt.Sprintf("unknown scroll direction %q", st.str("direction")), false
		}
	case "scroll_to":
		sel, why := target(st)
		if why != "" {
			return why, false
		}
		// the direction is written unquoted (Maestro's ScrollDirection enum), so only one of its four names
		d := strings.ToLower(cmpOr(st.str("direction"), "down"))
		if d != "up" && d != "down" && d != "left" && d != "right" {
			return fmt.Sprintf("unknown scroll direction %q", st.str("direction")), false
		}
		w.line("- scrollUntilVisible:")
		w.line("    element:")
		for _, kv := range sel {
			w.line("      %s: %s", kv[0], kv[1])
		}
		w.line("    direction: %s", strings.ToUpper(d))
	case "wait_for", "expect":
		sel, why := target(st)
		if why != "" {
			return why, false
		}
		sel = append(sel, states(a)...)
		gone, _ := a["gone"].(bool)
		if e, ok := a["exists"].(bool); ok && !e {
			gone = true
		}
		timeout := num(a, "timeout")
		if st.Action == "wait_for" && timeout == 0 {
			timeout = 20 // x86sim wait_for's default, in seconds
		}
		lost := conditionsLost(a)
		if timeout > 0 {
			w.line("- extendedWaitUntil:")
			key := "visible"
			if gone {
				key = "notVisible"
			}
			w.line("    %s:", key)
			for _, kv := range sel {
				w.line("      %s: %s", kv[0], kv[1])
			}
			w.line("    timeout: %d", int(timeout*1000))
		} else if gone {
			w.selector("assertNotVisible", sel)
		} else {
			w.selector("assertVisible", sel)
		}
		if lost != "" {
			return "checked only that the element is there: Maestro's selector has no " + lost, true
		}
	case "wait":
		// Maestro has no fixed pause; waiting for the screen to settle is the nearest command
		w.line("- waitForAnimationToEnd:")
		w.line("    timeout: %d", int(num(a, "seconds")*1000))
	case "open_url":
		w.line("- openLink: %s", q(st.str("url")))
	default:
		return "no Maestro command", false
	}
	return "", true
}

// expression is where s holds a "${" that is not one of vars as ${NAME} (-1: none).
func expression(s string, vars []string) int {
	for i := 0; ; {
		j := strings.Index(s[i:], "${")
		if j < 0 {
			return -1
		}
		j += i
		if m := placeholder.FindStringSubmatchIndex(s[j:]); m != nil && m[0] == 0 && slices.Contains(vars, s[j+m[2]:j+m[3]]) {
			i = j + m[1]
			continue
		}
		return j
	}
}

// literal cuts typed text between the "$" and the "{" of each "${" that is not one of the step's variables.
func literal(s string, vars []string) []string {
	var parts []string
	for {
		i := expression(s, vars)
		if i < 0 {
			return append(parts, s)
		}
		parts, s = append(parts, s[:i+1]), s[i+1:]
	}
}

func hasTarget(st Step) bool {
	_, ok := st.Args["target"]
	_, ref := st.Args["ref"]
	return st.Element != nil || ok || ref
}

// target is the step's element as a Maestro selector: id, else text (both regular expressions), else its point.
func target(st Step) ([][2]string, string) {
	if e := st.Element; e != nil {
		switch {
		case e.ID != "":
			return [][2]string{{"id", q(exact(e.ID, false))}}, ""
		case e.Label != "":
			return [][2]string{{"text", q(exact(e.Label, e.Truncated))}}, ""
		case e.X != nil && e.Y != nil:
			return [][2]string{{"point", q(point(*e.X, *e.Y))}}, ""
		}
		return nil, "the element has no id, label or point"
	}
	if t, ok := st.Args["target"].(string); ok && t != "" {
		if id, ok := strings.CutPrefix(t, "id:"); ok {
			return [][2]string{{"id", q(exact(id, false))}}, ""
		}
		if refLike.MatchString(t) {
			return nil, "the element " + t + " was not in a screen Graftdeck saw, so nothing names it in a new session"
		}
		// x86sim matched the label exactly, else by its start, else by a part; Maestro's text is a whole-string match
		// (maestro-client/src/main/java/maestro/Filters.kt textMatches: regex.matches), so the part is what it looks for
		return [][2]string{{"text", q(".*" + regexp.QuoteMeta(t) + ".*")}}, ""
	}
	if _, ok := st.Args["x"]; ok {
		return [][2]string{{"point", q(point(st.Args["x"], st.Args["y"]))}}, ""
	}
	return nil, "no target"
}

var refLike = regexp.MustCompile(`^@?e\d+$`)

// exact makes a recorded label a regular expression that matches only itself (a cut label: its start).
func exact(s string, prefix bool) string {
	r := regexp.QuoteMeta(s)
	if prefix {
		r += ".*"
	}
	return r
}

// states are the conditions Maestro's selector has (YamlElementSelector: enabled, selected, focused).
func states(a map[string]any) [][2]string {
	var out [][2]string
	for _, k := range []string{"enabled", "selected", "focused"} {
		if b, ok := a[k].(bool); ok {
			out = append(out, [2]string{k, strconv.FormatBool(b)})
		}
	}
	return out
}

// conditionsLost names the expect / wait_for conditions a Maestro selector cannot say.
func conditionsLost(a map[string]any) string {
	var lost []string
	for _, k := range []string{"label", "value", "contains", "count"} {
		if _, ok := a[k]; ok {
			lost = append(lost, k)
		}
	}
	return strings.Join(lost, ", ")
}

// maestroKey maps an x86sim key (return, tab, escape, delete, home, ...) or an Android key (Enter, Back, Backspace,
// Home, ...) to Maestro's KeyCode description (maestro-client/src/main/java/maestro/KeyCode.kt); "back" is its own
// command.
func maestroKey(k string) (string, bool) {
	switch strings.ToLower(k) {
	case "return", "enter", "66":
		return "Enter", true
	case "delete", "backspace", "67":
		return "Backspace", true
	case "tab", "61":
		return "Tab", true
	case "escape":
		return "Escape", true
	case "home", "3":
		return "Home", true
	case "back", "4":
		return "back", true
	case "volumeup", "24":
		return "Volume Up", true
	case "volumedown", "25":
		return "Volume Down", true
	case "power", "26":
		return "Power", true
	}
	return "", false
}

func num(a map[string]any, k string) float64 {
	switch v := a[k].(type) {
	case float64:
		return v
	case int:
		return float64(v)
	}
	return 0
}

// point is "x,y" in whole units, as Maestro's point and swipe start / end take them (014_tap_on_point, 017_swipe).
func point(x, y any) string {
	f := func(v any) string {
		switch n := v.(type) {
		case float64:
			return strconv.Itoa(int(math.Round(n)))
		case int:
			return strconv.Itoa(n)
		}
		return fmt.Sprint(v)
	}
	return f(x) + "," + f(y)
}

func cmpOr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// q is a YAML double-quoted scalar: JSON's string escapes are YAML's, and a quoted value is never read as a number,
// a boolean or a mapping.
func q(s string) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSuffix(b.String(), "\n")
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
