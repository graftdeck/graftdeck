package mcp

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/replay"
	"github.com/graftdeck/graftdeck/internal/session"
	"github.com/graftdeck/graftdeck/internal/store"
)

// replayPoll is how often session_replay looks at the screen again while it waits for a step's element.
var replayPoll = 500 * time.Millisecond

// replayWait bounds how long session_replay waits for one step's element (wait_s).
const (
	replayWaitDefault = 5
	replayWaitMax     = 60
)

// replayBefore bounds, in bytes, what a failure repeats of the answer of the step before it.
const replayBefore = 1000

var replayVarName = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

// registerReplay adds session_export_test (a Graftdeck replay script, Maestro flow or Appium Python test)
// and session_replay (a Graftdeck script run through the device tools, so the
// session's lease, the caller's rights and the timeline apply to every step).
func registerReplay(s *Server, d Deps) {
	m := d.Manager

	s.Add(Tool{Name: "session_export_test", ReadOnly: true,
		Description: "A session's recorded device actions as a runnable test. Formats are graftdeck (a replay script for session_replay), maestro (a Maestro flow for maestro test), and appium (a Python test for Graftdeck's WebDriver gateway using Appium-Python-Client 5). Refs are replaced by the element's id or label. Password fields use ${NAME} variables, and the export includes notes for skipped actions.",
		Schema: Object(map[string]any{"session": sessionArg(),
			"format": map[string]any{"type": "string", "enum": []string{"graftdeck", "maestro", "appium"}, "description": "graftdeck (default), maestro or appium"}}, "session"),
		Run: func(ctx context.Context, c Caller, a map[string]any) ([]Content, error) {
			x, err := replaySession(m, c, a, false)
			if err != nil {
				return nil, err
			}
			out, _, err := m.ExportTest(x.ID, Str(a, "format"))
			if err != nil {
				return nil, err
			}
			return []Content{Text(string(out))}, nil
		}})

	s.Add(Tool{Name: "session_replay",
		Description: "Run a replay script (session_export_test format graftdeck) on a session's device, step by step, through the device tools. A step's element is looked for again by its id or label, for up to wait_s seconds, before the step fails. vars gives the values of the script's ${NAME} variables (typed secrets); they never reach the timeline. Stops at the first failing step and answers every step's result, the failure and a screenshot of it.",
		Schema: Object(map[string]any{"session": sessionArg(),
			"script": map[string]any{"type": "object", "description": "the replay script (schema " + replay.Schema + ")"},
			"vars":   map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}, "description": "values of the script's variables, by name"},
			"wait_s": P("number", fmt.Sprintf("how long to wait for a step's element (default %d, at most %d)", replayWaitDefault, replayWaitMax))},
			"session", "script"),
		Run: func(ctx context.Context, c Caller, a map[string]any) ([]Content, error) {
			x, err := replaySession(m, c, a, true)
			if err != nil {
				return nil, err
			}
			script, err := replay.Parse(a["script"])
			if err != nil {
				return nil, err
			}
			vars, err := replayVars(a["vars"])
			if err != nil {
				return nil, err
			}
			wait, err := replayWaitArg(a)
			if err != nil {
				return nil, err
			}
			var results []map[string]any
			r := newReplayRun(ctx, s, m, c, x, vars, wait)
			failed := r.run(ctx, script, cmp.Or(c.PanelURL, d.PanelURL), func(res map[string]any) { results = append(results, res) })
			out := map[string]any{"session": x.ID, "steps": len(script.Steps), "passed": failed == nil, "results": results}
			if failed != nil {
				out["failed"] = failed
			}
			return []Content{JSON(out)}, nil
		}})
	registerReplayTogether(s, d)
}

func replayWaitArg(a map[string]any) (time.Duration, error) {
	v, ok := a["wait_s"].(float64)
	if !ok {
		return replayWaitDefault * time.Second, nil
	}
	if v < 0 || v > replayWaitMax {
		return 0, fmt.Errorf("wait_s: 0 to %d seconds", replayWaitMax)
	}
	return time.Duration(v * float64(time.Second)), nil
}

func newReplayRun(ctx context.Context, s *Server, m *session.Manager, c Caller, x *store.Session, vars map[string]string, wait time.Duration) *replayRun {
	r := &replayRun{s: s, m: m, c: c, id: x.ID, vars: vars, wait: wait, tools: map[string]Tool{}}
	// the tools this caller may call, once: device tools come from the engines, and a script runs only those
	for _, t := range s.all(ctx, c) {
		r.tools[t.Name] = t
	}
	if defs, err := m.DeviceTools(ctx, x.Backend); err == nil {
		r.native = slices.ContainsFunc(defs, func(t backend.ToolDef) bool { return t.Name == "wait_for" })
	}
	return r
}

// run runs the script's steps in order up to the first that fails, telling did about each, and returns what failed with
// a screenshot of it (nil: every step passed).
func (r *replayRun) run(ctx context.Context, script replay.Script, panelURL string, did func(map[string]any)) map[string]any {
	for i, st := range script.Steps {
		res := r.step(ctx, st)
		res["step"], res["action"] = i+1, st.Action
		did(res)
		if res["ok"] == true {
			continue
		}
		failed := map[string]any{"step": i + 1, "action": st.Action, "error": res["error"]}
		if r.before != "" { // an engine's tap answers with the screen it left: whether the tap did anything shows there
			failed["before"] = r.before
		}
		if st.Element != nil {
			failed["element"] = st.Element.Describe()
		}
		// what the screen showed: a busy or missing screenshot says so and never hides the step's error
		if p, err := r.m.Screenshot(ctx, r.c.actor(), r.id); err != nil {
			failed["screenshot_error"] = err.Error()
		} else {
			name := filepath.Base(p)
			failed["screenshot"] = map[string]string{"file": name,
				"url": panelURL + "/api/sessions/" + url.PathEscape(r.id) + "/files/screenshots/" + url.PathEscape(name)}
		}
		return failed
	}
	return nil
}

// replaySession reads the "session" argument and checks the caller may see it (control=false) or drive it, as
// Register's own does: another organization's session gets the answer of one that does not exist.
func replaySession(m *session.Manager, c Caller, a map[string]any, control bool) (*store.Session, error) {
	id, err := Need(a, "session")
	if err != nil {
		return nil, err
	}
	x, err := m.Store.Get(id)
	if err != nil {
		return nil, err
	}
	if !c.Sees(x.Org, x.Owner) {
		return nil, fmt.Errorf("no session %q", id)
	}
	if control && !c.Drives(x.Org, x.Owner) {
		return nil, fmt.Errorf("session %s is not yours to drive (opened by %s:%s)", id, x.Actor.Kind, x.Actor.Name)
	}
	return x, nil
}

func replayVars(v any) (map[string]string, error) {
	out := map[string]string{}
	if v == nil {
		return out, nil
	}
	m, ok := v.(map[string]any)
	if !ok || len(m) > 64 {
		return nil, errors.New("vars: an object of at most 64 names and their text")
	}
	for k, val := range m {
		s, ok := val.(string)
		if !replayVarName.MatchString(k) || !ok || len(s) > 4096 {
			return nil, fmt.Errorf("vars.%s: a name in capital letters, digits and _, and text of at most 4096 bytes", k)
		}
		out[k] = s
	}
	return out, nil
}

type replayRun struct {
	s      *Server
	m      *session.Manager
	c      Caller
	id     string
	vars   map[string]string
	wait   time.Duration
	tools  map[string]Tool
	native bool   // the engine finds a target by id: and label itself (x86sim); else refs from a snapshot (Android)
	before string // what the last step that passed answered, masked and cut
	fresh  bool   // a launch stops the app first, so that it starts from the beginning
}

// step runs one step: its element looked for until the wait ends, a step on an element tried again meanwhile.
func (r *replayRun) step(ctx context.Context, st replay.Step) map[string]any {
	start := time.Now()
	res := map[string]any{"ok": false}
	defer func() { res["ms"] = time.Since(start).Milliseconds() }()
	args, err := st.Fill(r.vars)
	if err != nil {
		res["error"] = err.Error()
		return res
	}
	tool := replay.Tool(st.Action)
	if st.Action == "launch" || st.Action == "terminate" {
		// session_app is no device tool: its bundle id reaches the timeline as it is, so no variable fills it
		if len(st.Vars) > 0 {
			res["error"] = "an app's launch or terminate takes no variables (vars " + strings.Join(st.Vars, ", ") + "): the timeline names the app"
			return res
		}
		args["action"] = st.Action
	}
	t, ok := r.tools[tool]
	if !ok {
		res["error"] = tool + " is not a tool this caller has on this Graftdeck (its engine or its role)"
		return res
	}
	args["session"] = r.id
	used := map[string]string{}
	for _, v := range st.Vars {
		if val, ok := r.vars[v]; ok {
			used[v] = val
		}
	}
	ctx = session.WithReplayVars(ctx, used)
	if st.Action == "launch" && r.fresh {
		stop := maps.Clone(args)
		stop["action"] = "terminate"
		_, _ = r.answer(ctx, t, stop) // an app that does not run cannot be stopped; what matters is the launch's own answer
	}
	deadline := time.Now().Add(r.wait)
	retry := st.Element != nil || st.Action == "expect" || (st.Action == "tap" || st.Action == "long_press" || st.Action == "type") && (args["target"] != nil || args["ref"] != nil)
	for attempt := 1; ; attempt++ {
		res["attempts"] = attempt
		var said string
		err := r.locate(ctx, st, args, deadline)
		if err == nil {
			// its checks, the session's lease and timeline are those of its own tools/call, and it is logged the same way
			said, err = r.answer(ctx, t, args)
		}
		if err == nil {
			res["ok"] = true
			if r.before = strings.TrimSpace(mask(said, r.vars)); len(r.before) > replayBefore {
				r.before = strings.ToValidUTF8(r.before[:replayBefore], "") + "…"
			}
			delete(res, "error")
			return res
		}
		res["error"] = mask(err.Error(), r.vars)
		if !retry || ctx.Err() != nil || time.Now().Add(replayPoll).After(deadline) {
			return res
		}
		if sleep(ctx, replayPoll) != nil {
			return res
		}
	}
}

// locate puts the element into the step's arguments: as a target the engine finds itself (id:, else the label: a
// cut label as its start, which x86sim matches as a prefix), or as a ref from a new snapshot (Android, whose tap takes
// only refs and points); an element nothing names but its point is tapped there.
func (r *replayRun) locate(ctx context.Context, st replay.Step, args map[string]any, deadline time.Time) error {
	e := st.Element
	if e == nil {
		return nil
	}
	if !e.Findable() {
		if e.X == nil || e.Y == nil || st.Action != "tap" && st.Action != "long_press" {
			return errors.New("the element has no id or label to find it by")
		}
		delete(args, e.Arg)
		args["x"], args["y"] = *e.X, *e.Y
		return nil
	}
	if r.native && !e.Across {
		if e.ID != "" {
			args[e.Arg] = "id:" + e.ID
		} else {
			args[e.Arg] = e.Label
		}
		return nil
	}
	snap, ok := r.tools["device_snapshot"]
	if !ok {
		return errors.New("device_snapshot is not a tool this caller has: the element cannot be looked for")
	}
	for {
		text, err := r.answer(ctx, snap, map[string]any{"session": r.id})
		if err != nil {
			return err
		}
		els, _ := replay.ParseScreen(text)
		find := replay.Find
		if e.Across {
			find = replay.FindAcross
		}
		if hit := find(els, *e); hit != nil {
			args[e.Arg] = "@" + strings.TrimPrefix(hit.Ref, "@")
			return nil
		}
		if time.Now().Add(replayPoll).After(deadline) {
			return fmt.Errorf("%s is not on the screen (waited %s)", e.Describe(), r.wait)
		}
		if err := sleep(ctx, replayPoll); err != nil {
			return err
		}
	}
}

// answer runs a tool as its own tools/call would, and gives the text it answered.
func (r *replayRun) answer(ctx context.Context, t Tool, args map[string]any) (string, error) {
	start := time.Now()
	a := make(map[string]any, len(args))
	for k, v := range args {
		a[k] = v
	}
	var text string
	var err error
	if t.Raw != nil {
		var raw json.RawMessage
		raw, err = t.Raw(ctx, r.c, a)
		// as Server.call: an answer the engine marks isError is not Graftdeck's failure, and its text stays out of
		// Graftdeck's log (it can repeat what was typed); an error the call returns is logged, so without the values
		err = maskErr(err, r.vars)
		r.s.logCall(r.c, t.Name, start, err)
		if err == nil {
			var res struct {
				IsError bool `json:"isError"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			}
			_ = json.Unmarshal(raw, &res)
			var b strings.Builder
			for _, c := range res.Content {
				if c.Type == "text" {
					b.WriteString(c.Text + "\n")
				}
			}
			text = b.String()
			if res.IsError {
				err = errors.New(tail(strings.TrimSpace(mask(text, r.vars)), 2000))
			}
		}
	} else {
		var content []Content
		content, err = t.Run(ctx, r.c, a)
		err = maskErr(err, r.vars)
		r.s.logCall(r.c, t.Name, start, err)
		for _, c := range content {
			text += c.Text
		}
	}
	return text, err
}

func mask(s string, vars map[string]string) string { return replay.MaskValues(s, vars) }

// maskErr is err with the variables' values masked, as text only: its chain could repeat them.
func maskErr(err error, vars map[string]string) error {
	if err == nil {
		return nil
	}
	if msg := mask(err.Error(), vars); msg != err.Error() {
		return errors.New(msg)
	}
	return err
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
