package replay

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// One script for an iPhone and an Android device. A script holds what one engine's screens named: x86sim's points,
// roles and accessibility identifiers, or Android's pixels, classes and resource-ids. For turns it into the steps the
// other platform can run, or says for every step that cannot why, before anything touches a device.

// Platform is the platform an engine's devices are ("" for an engine this package does not know).
func Platform(backend string) string {
	switch backend {
	case "android":
		return "Android"
	case "x86sim":
		return "iOS"
	}
	return ""
}

// pointArgs are arguments that name a place on one device's screen.
var pointArgs = []string{"x", "y", "x1", "y1", "x2", "y2"}

// For is the script for a device of the named engine that runs app. A script of the same platform (or one that does
// not say where it was recorded) comes back as it is. On the other platform the script's own app is app, an element
// is looked for by the name of its identifier and by its label (FindAcross), and nothing is found by position. The
// error names every step that cannot run there.
func (s Script) For(backend, app string) (Script, error) {
	from, to := Platform(s.Backend), Platform(backend)
	if from == "" || to == "" || from == to {
		return s, nil
	}
	var problems []error
	steps := make([]Step, 0, len(s.Steps))
	for i, st := range s.Steps {
		st, err := st.across(from, to, s.AppID, app)
		if err != nil {
			problems = append(problems, fmt.Errorf("step %d (%s): %w", i+1, st.Action, err))
		}
		steps = append(steps, st)
	}
	s.Backend, s.Steps = backend, steps
	return s, errors.Join(problems...)
}

func (st Step) across(from, to, scriptApp, app string) (Step, error) {
	args := make(map[string]any, len(st.Args))
	for k, v := range st.Args {
		args[k] = v
	}
	st.Args = args
	if st.Action == "launch" || st.Action == "terminate" {
		switch {
		case scriptApp == "" || st.str("bundle_id") != scriptApp:
			return st, fmt.Errorf("%s is an app of the %s device it was recorded on, not the script's own (app_id)", st.str("bundle_id"), from)
		case app == "":
			return st, fmt.Errorf("no app was run on this %s device: open or run yours there first", to)
		}
		args["bundle_id"] = app
		return st, nil
	}
	for _, k := range pointArgs {
		if _, ok := args[k]; ok {
			return st, fmt.Errorf("it touches a point of the %s screen; use an element, or a direction for a swipe", from)
		}
	}
	if v, ok := args["ref"].(string); ok { // Android's tap also takes ref; both take target
		delete(args, "ref")
		args["target"] = v
	}
	if v, ok := args["target"].(string); ok && strings.HasPrefix(v, "id:") {
		args["target"] = "id:" + idName(strings.TrimPrefix(v, "id:"))
	}
	if st.Element == nil {
		return st, nil
	}
	e := *st.Element
	if !e.Findable() {
		return st, fmt.Errorf("it touched an element without an id or a label, which only its place on the %s screen names", from)
	}
	e.Arg, e.ID, e.X, e.Y, e.Across = "target", idName(e.ID), nil, nil, true
	delete(args, "ref")
	st.Element = &e
	switch st.Action {
	case "wait_for", "expect", "scroll_to":
		// These look for the element themselves, and it need not be on the screen yet (or any more).
		if e.ID != "" {
			args["target"] = "id:" + e.ID
		} else {
			args["target"] = e.Label
		}
		st.Element = nil
	}
	return st, nil
}

// idName is an identifier without Android's package: com.example:id/login is login, as an iOS app would name it.
func idName(id string) string {
	if _, name, ok := strings.Cut(id, ":id/"); ok {
		return name
	}
	return id
}

// FindAcross picks the element of a screen that an element of the other platform's screen names: the same identifier
// without its package, else the same label, else the label in other capitals (Android buttons often show OK for Ok);
// of several the one of the same kind (button and Button), then the first.
func FindAcross(screen []Element, want Element) *Element {
	same := func(match func(Element) bool) *Element {
		hits := filter(screen, match)
		if len(hits) == 0 {
			return nil
		}
		if i := slices.IndexFunc(hits, func(e Element) bool { return strings.EqualFold(e.Role, want.Role) }); i > 0 {
			return &hits[i]
		}
		return &hits[0]
	}
	var hit *Element
	if want.ID != "" {
		hit = same(func(e Element) bool { return idName(e.ID) == idName(want.ID) })
	}
	if hit == nil && want.Label != "" {
		hit = cmp.Or(
			same(func(e Element) bool { return e.Label == want.Label }),
			same(func(e Element) bool { return strings.EqualFold(e.Label, want.Label) }),
			same(func(e Element) bool { return want.Truncated && strings.HasPrefix(e.Label, want.Label) }))
	}
	return hit
}

// Describe names a step for a person: what it does and to what, as a row of a result shows it.
func (st Step) Describe() string {
	parts := []string{strings.ReplaceAll(st.Action, "_", " ")}
	if st.Element != nil {
		parts = append(parts, st.Element.Describe())
	}
	for _, k := range actions[st.Action].args {
		v, ok := st.Args[k]
		if !ok || st.Element != nil && k == st.Element.Arg {
			continue
		}
		if text, isText := v.(string); isText {
			if r := []rune(text); len(r) > 80 {
				text = string(r[:80]) + "…"
			}
			v = text
		}
		if k == "target" || k == "text" || k == "url" || k == "bundle_id" || k == "direction" || k == "button" || k == "key" {
			parts = append(parts, fmt.Sprint(v)) // the argument the action is about needs no name
		} else {
			parts = append(parts, fmt.Sprintf("%s=%v", k, v))
		}
	}
	return strings.Join(parts, " ")
}
