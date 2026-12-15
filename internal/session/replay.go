package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/graftdeck/graftdeck/internal/replay"
)

// A device tool call an agent makes through Graftdeck is recorded as a replay step on its timeline event (the field
// "replay" of tool.<name>), so the session can be exported as a test (TestScript). A ref (@e17) does not survive a new
// session: the element it named is looked up in the last screens this process saw of the session (snapshots and the
// screens actions answer with), and kept by its identifier, label and point. Typed text that goes into a password
// field never reaches the event: the step and the timeline's args hold a ${NAME} placeholder instead.

// screenMemo is what the last screens of one session showed: elements by ref (without "@"), the focused one and the
// element last tapped (the field typed text goes into when type names none).
type screenMemo struct {
	mu      sync.Mutex
	els     map[string]replay.Element
	focused string
	lastTap *replay.Element
}

type screenMemos struct {
	mu sync.Mutex
	m  map[string]*screenMemo
}

// Bounds of the memory: a snapshot has some hundred elements (x86sim: about 130 for a long web page), and a session
// that ended leaves its entry until a new one needs the room.
const (
	maxMemoElements = 4096
	maxMemoSessions = 256
)

func (m *Manager) memo(id string) *screenMemo {
	s := &m.screens
	s.mu.Lock()
	defer s.mu.Unlock()
	if x, ok := s.m[id]; ok {
		return x
	}
	if s.m == nil {
		s.m = map[string]*screenMemo{}
	}
	if len(s.m) >= maxMemoSessions {
		for old := range s.m {
			delete(s.m, old)
			break
		}
	}
	x := &screenMemo{els: map[string]replay.Element{}}
	s.m[id] = x
	return x
}

func normRef(v string) string { return strings.TrimPrefix(v, "@") }

// learn takes in the elements an answer shows.
func (x *screenMemo) learn(answer string) {
	els, removed := replay.ParseScreen(answer)
	if len(x.els)+len(els) > maxMemoElements {
		x.els = map[string]replay.Element{}
	}
	for _, r := range removed {
		delete(x.els, normRef(r))
	}
	for _, e := range els {
		ref := normRef(e.Ref)
		if old, ok := x.els[ref]; ok {
			// an action names the element it acted on without its id ("tapped @e17 button "General" at (201,319)")
			if e.ID == "" {
				e.ID = old.ID
			}
			if e.X == nil {
				e.X, e.Y = old.X, old.Y
			}
			e.Field, e.Secure = old.Field || e.Field, old.Secure || e.Secure
		}
		x.els[ref] = e
		if e.Focused {
			x.focused = ref
		}
	}
}

// element is what a target argument names: a ref seen on a screen, an id:..., or a label (x86sim's own targets).
// A ref no screen showed is nil.
func (x *screenMemo) element(v string, answer string) *replay.Element {
	switch {
	case isRef(v):
		if e, ok := x.els[normRef(v)]; ok {
			return &e
		}
		// the action's own answer names the element it acted on (x86sim: "tapped @e17 button "General" at (201,319)")
		els, _ := replay.ParseScreen(answer)
		for _, e := range els {
			if normRef(e.Ref) == normRef(v) {
				return &e
			}
		}
		return nil
	case strings.HasPrefix(v, "id:"):
		want := replay.Element{ID: strings.TrimPrefix(v, "id:")}
		if e := replay.Find(x.list(), want); e != nil {
			return e
		}
		return &want
	default:
		want := replay.Element{Label: v}
		if e := replay.Find(x.list(), want); e != nil {
			return e
		}
		return &want
	}
}

func (x *screenMemo) list() []replay.Element {
	out := make([]replay.Element, 0, len(x.els))
	for _, e := range x.els {
		out = append(out, e)
	}
	return out
}

// field is the element typed text goes into: its target, else the focused field, else the element last tapped.
func (x *screenMemo) field(target any, answer string) *replay.Element {
	if t, ok := target.(string); ok && t != "" {
		return x.element(t, answer)
	}
	if e, ok := x.els[x.focused]; ok && x.focused != "" {
		return &e
	}
	return x.lastTap
}

// isRef: "@e17" on x86sim, "e17" or "@e17" on Android (internal/backend/android_ui.go lookupUIRef trims the "@").
func isRef(v string) bool {
	r := normRef(v)
	if len(r) < 2 || r[0] != 'e' {
		return false
	}
	for _, c := range r[1:] {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

type replayVarsKey struct{}

// WithReplayVars marks a context whose device tool calls carry these variables' values (session_replay filling a
// script's ${NAME}): the recorder writes ${NAME} again wherever a value appears, so they never reach the timeline.
func WithReplayVars(ctx context.Context, vars map[string]string) context.Context {
	return context.WithValue(ctx, replayVarsKey{}, vars)
}

// hideReplayVars writes an engine's error again with each value of the context's replay variables as its ${NAME}: an
// engine's error can repeat an argument (Android: unknown Android key %q, internal/backend/android_input.go), and a
// replay fills a script's variables into the arguments. The error that comes back is text only: its chain could repeat
// the value again.
func hideReplayVars(ctx context.Context, err error) error {
	vars, _ := ctx.Value(replayVarsKey{}).(map[string]string)
	if err == nil || len(vars) == 0 {
		return err
	}
	if msg := replay.MaskValues(err.Error(), vars); msg != err.Error() {
		return errors.New(msg)
	}
	return err
}

// record returns the replay step of a device tool call (nil: not an action, or it failed) and the arguments the
// timeline shows, with typed secrets masked. It runs after the call: what the answer says decides (x86sim counts the
// characters typed into a secure field instead of repeating them).
func (m *Manager) record(ctx context.Context, id, tool string, args map[string]any, result json.RawMessage, failed bool) (*replay.Step, map[string]any) {
	answer := resultText(result)
	x := m.memo(id)
	x.mu.Lock()
	defer x.mu.Unlock()
	vars, _ := ctx.Value(replayVarsKey{}).(map[string]string)
	shown := maskVars(args, vars).(map[string]any)

	var step *replay.Step
	var typedInto *replay.Element // the field type's text went into, as far as the memory knows it
	act := replay.ActionOf(tool)
	switch tool {
	case "type":
		field := x.field(args["target"], answer)
		typedInto = field
		text, _ := args["text"].(string)
		secure, known := replay.TypedField(answer)
		secret := secure || replay.LooksSecret(field) || replay.SecretText(text)
		// the field a screen showed carries the engine's own password flag; one named only by a target's text, or none
		// (Android's type without a target answers "Input sent"), may have been a password field
		known = known || field != nil && field.Seen && field.Field
		switch {
		case failed:
			// where the text went is unknown, so whether it was a secret is too
			hideText(shown, "text")
		case secret || !known:
			fallback, note := "SECRET", ""
			if !secret {
				fallback, note = "TEXT", "no screen Graftdeck saw showed the field this text went into, so it may have been a password: pass the text in vars"
			}
			name := fallback
			if field != nil {
				name = replay.VarName(field.Label, replay.VarName(field.ID, fallback))
			}
			if v, ok := strings.CutPrefix(fmt.Sprint(shown["text"]), "${"); ok && strings.HasSuffix(v, "}") {
				// a replay typing a script's variable keeps its name; typed text that only looks like one is the secret
				if _, ours := vars[strings.TrimSuffix(v, "}")]; ours {
					name = strings.TrimSuffix(v, "}")
				}
			}
			shown["text"] = replay.Placeholder(name)
			step = &replay.Step{Action: act, Args: replay.KeepArgs(act, shown), Vars: []string{name}, Note: note}
		}
	case "fill":
		maskFields(shown["fields"])
	case "batch":
		// Neither batch nor fill is replayed, and inside a batch a field's focus is not known (a step may tap the
		// password field the next one types into): their text and links show as a length only. shown is maskVars'
		// copy, so its steps and fields can change in place.
		steps, _ := shown["steps"].([]any)
		for _, s := range steps {
			if st, ok := s.(map[string]any); ok {
				hideText(st, "text")
				hideText(st, "url")
				maskFields(st["fields"])
			}
		}
	}
	if !failed && act != "" {
		if step == nil {
			step = &replay.Step{Action: act, Args: replay.KeepArgs(act, shown)}
		}
		// Typed text names its field: replayed right after a launch, a tap can land before the field takes the focus
		// (HelloWorld on x86sim, 14 Dec 2026: "cannot type: no focused text field"); a type with a target taps the
		// field and waits for its focus (x86sim's type_into, Android's type).
		if act == "type" && step.Args["target"] == nil && typedInto != nil && typedInto.ID != "" {
			step.Args["target"] = "id:" + typedInto.ID
		}
		x.resolve(step, answer)
		if act == "open_url" {
			hideURL(step)
			shown["url"] = step.Args["url"]
		}
		if tool == "app_launch" && (args["args"] != nil || args["env"] != nil) {
			step.Note = "launch arguments and environment are not replayed"
		}
		for name := range vars {
			if strings.Contains(fmt.Sprint(step.Args), replay.Placeholder(name)) && !slices.Contains(step.Vars, name) {
				step.Vars = append(step.Vars, name)
			}
		}
		slices.Sort(step.Vars)
	}
	if !failed {
		if act != "" || notReplayed[tool] || tool == "snapshot" {
			// the screen changed or was read again: only a screen as new as this answer says what has the focus
			// (Android's input answers "Input sent", so a focus seen before a tap must not outlive it)
			x.focused = ""
		}
		x.learn(answer)
		// the element last tapped stands for the focused field only while nothing can have moved the focus: text
		// typed without Return stays in its field; a key (Tab), a button, a gesture, a link or an app can move it
		switch {
		case act == "type":
			x.lastTap = nil
			submit, _ := args["submit"].(bool)
			if text, _ := args["text"].(string); !submit && !strings.HasSuffix(text, "\n") && typedInto != nil {
				e := *typedInto
				x.lastTap = &e
			}
		case act == "wait" || act == "wait_for" || act == "expect":
		case act != "" || notReplayed[tool]:
			x.lastTap = nil
		}
		if step != nil && (act == "tap" || act == "long_press") {
			x.lastTap = nil
			if step.Element != nil {
				e := *step.Element
				x.lastTap = &e
			} else if t, ok := args["target"].(string); ok {
				x.lastTap = x.element(t, answer)
			}
		}
	}
	return step, shown
}

// resolve replaces a ref in the step's target with the element it named. An element nothing names but its point is
// tapped there (the last resort); a ref no screen showed stays as it was, and the export leaves the step out.
func (x *screenMemo) resolve(st *replay.Step, answer string) {
	for _, k := range []string{"target", "ref"} {
		v, ok := st.Args[k].(string)
		if !ok || !isRef(v) {
			continue
		}
		e := x.element(v, answer)
		if e == nil {
			continue
		}
		delete(st.Args, k)
		if !e.Findable() && (st.Action == "tap" || st.Action == "long_press") && e.X != nil && e.Y != nil {
			st.Args["x"], st.Args["y"] = *e.X, *e.Y
			continue
		}
		el := *e
		el.Arg, el.Ref, el.Focused = k, "", false
		st.Element = &el
	}
}

// hideURL keeps an opened link out of the step when it carries credentials: Android's engine hides every link from
// the log (internal/backend/android_ui.go androidURLArgument), and a link the export's masking changes holds a secret.
func hideURL(st *replay.Step) {
	u, _ := st.Args["url"].(string)
	if strings.HasPrefix(u, "${") {
		return
	}
	if u == "[redacted]" {
		st.Args["url"], st.Vars, st.Note = replay.Placeholder("URL"), []string{"URL"}, "the engine keeps links out of the log: pass the link in vars.URL"
		return
	}
	if masked, changed := replay.MaskURL(u); changed {
		st.Args["url"], st.Vars, st.Note = replay.Placeholder("URL"), []string{"URL"}, "the link held credentials: "+masked
	}
}

// maskFields shows the text of x86sim fill's fields (in place) as its length.
func maskFields(v any) {
	fields, _ := v.([]any)
	for _, f := range fields {
		if fm, ok := f.(map[string]any); ok {
			hideText(fm, "text")
		}
	}
}

func hideText(m map[string]any, k string) {
	if s, ok := m[k].(string); ok && !strings.HasPrefix(s, "${") {
		m[k] = fmt.Sprintf("[%d characters]", len([]rune(s)))
	}
}

// maskVars copies v with every value of vars written as its ${NAME}.
func maskVars(v any, vars map[string]string) any {
	switch x := v.(type) {
	case map[string]any:
		c := make(map[string]any, len(x))
		for k, val := range x {
			c[k] = maskVars(val, vars)
		}
		return c
	case []any:
		c := make([]any, len(x))
		for i, val := range x {
			c[i] = maskVars(val, vars)
		}
		return c
	case string:
		return replay.MaskValues(x, vars)
	}
	return v
}

// resultText is the text of an MCP tool result.
func resultText(r json.RawMessage) string {
	var res struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if json.Unmarshal(r, &res) != nil {
		return ""
	}
	var b strings.Builder
	for _, c := range res.Content {
		if c.Type == "text" {
			b.WriteString(c.Text)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// notReplayed are device tools that change the device but have no replay step yet: the export says they were left out.
var notReplayed = map[string]bool{"fill": true, "batch": true, "drag": true, "set_value": true, "pinch": true,
	"sim_button": true, "sim_orientation": true, "sim_location": true, "sim_privacy": true, "sim_push": true,
	"sim_pasteboard": true, "sim_keyboard": true, "sim_biometric": true, "sim_shake": true, "sim_crown": true,
	"sim_pointer": true, "app_install": true, "app_uninstall": true}

// TestScript turns the session's recorded steps into a replay script: device actions as they were recorded, and the
// session's own app launches and stops (session_run, session_app). Calls that failed are left out; actions that
// cannot be replayed yet are named in Notes. It reads the session's own events only (never the engine's audit,
// whose calls carry no arguments).
func (m *Manager) TestScript(id string) (replay.Script, error) {
	return m.testScript(id, false)
}

func (m *Manager) testScript(id string, appium bool) (replay.Script, error) {
	s, err := m.Store.Get(id)
	if err != nil {
		return replay.Script{}, err
	}
	events, err := m.events(id)
	if err != nil {
		return replay.Script{}, err
	}
	sc := replay.Script{Schema: replay.Schema, Backend: s.Backend, Device: s.Device, Session: s.ID, Steps: []replay.Step{}}
	var firstLaunch string
	note := func(e Entry, format string, a ...any) {
		sc.Notes = append(sc.Notes, e.Time.UTC().Format("15:04:05")+" "+fmt.Sprintf(format, a...))
	}
	for _, e := range events {
		if e.OK == nil || !*e.OK {
			continue
		}
		switch {
		case appium && (e.Event == "screenshot" || e.Event == "tool.screenshot"):
			sc.Steps = append(sc.Steps, replay.Step{Action: "screenshot"})
		case appium && e.Event == "tool.sim_biometric":
			// The timeline already records these short enum arguments as key="value".
			// Recover them for Appium, including recordings made before this exporter.
			args := map[string]any{}
			summary, _ := e.Fields["args"].(string)
			for _, field := range strings.Fields(summary) {
				key, raw, _ := strings.Cut(field, "=")
				if key == "action" || key == "kind" {
					var value string
					if json.Unmarshal([]byte(raw), &value) == nil {
						args[key] = value
					}
				}
			}
			sc.Steps = append(sc.Steps, replay.Step{Action: "sim_biometric", Args: args})
		case e.Event == "app.launch" || e.Event == "app.terminate":
			bundle, _ := e.Fields["bundle_id"].(string)
			if bundle == "" {
				continue
			}
			act := strings.TrimPrefix(e.Event, "app.")
			if act == "launch" && firstLaunch == "" {
				firstLaunch = bundle
			}
			sc.Steps = append(sc.Steps, replay.Step{Action: act, Args: map[string]any{"bundle_id": bundle}})
		case strings.HasPrefix(e.Event, "tool."):
			tool := strings.TrimPrefix(e.Event, "tool.")
			raw, ok := e.Fields["replay"]
			if !ok {
				switch {
				case replay.ActionOf(tool) != "":
					note(e, "device_%s was recorded before Graftdeck kept what replays it: left out", tool)
				case notReplayed[tool]:
					note(e, "device_%s cannot be replayed yet: left out", tool)
				}
				continue
			}
			b, _ := json.Marshal(raw)
			var st replay.Step
			if err := json.Unmarshal(b, &st); err != nil || replay.Tool(st.Action) == "" {
				note(e, "device_%s: its recorded step could not be read: left out", tool)
				continue
			}
			if ref := staleRef(st); ref != "" {
				note(e, "device_%s on %s: the element was not in a screen Graftdeck saw, so nothing names it in a new session: left out", tool, ref)
				continue
			}
			if st.Action == "launch" && firstLaunch == "" {
				firstLaunch, _ = st.Args["bundle_id"].(string)
			}
			sc.Steps = append(sc.Steps, st)
		}
	}
	// the app session_run built and launched, else the first one launched
	sc.AppID, _ = s.Stats["app"].(string)
	if sc.AppID == "" {
		sc.AppID = firstLaunch
	}
	sc.RenameVars()
	return sc, nil
}

// ExportTest returns a session's recorded actions as a Graftdeck replay script, Maestro flow or Appium test.
func (m *Manager) ExportTest(id, format string) (body []byte, name string, err error) {
	if format != "" && format != "graftdeck" && format != "maestro" && format != "appium" {
		return nil, "", fmt.Errorf("format %q: graftdeck, maestro or appium", format)
	}
	sc, err := m.testScript(id, format == "appium")
	if err != nil {
		return nil, "", err
	}
	switch format {
	case "maestro":
		b, err := replay.Maestro(sc)
		return b, id + ".maestro.yaml", err
	case "appium":
		b, err := replay.Appium(sc)
		return b, id + ".appium.py", err
	}
	b, err := json.MarshalIndent(sc, "", "  ")
	return append(b, '\n'), id + ".replay.json", err
}

func staleRef(st replay.Step) string {
	for _, k := range []string{"target", "ref"} {
		if v, ok := st.Args[k].(string); ok && isRef(v) {
			return v
		}
	}
	return ""
}
