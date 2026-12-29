// Package replay turns what an agent did on a device into a test that runs again with no model: a Graftdeck replay
// script (JSON, versioned) whose steps map one to one to Graftdeck's device tools, with Maestro and Appium exports.
//
// A step never holds a snapshot ref (@e17): refs do not survive a new session. The element a ref named is kept by what
// a new session can find again (its accessibility identifier or resource-id, its label), with the point that was
// touched as the last resort. Text typed into a password field is never kept: the step holds a ${NAME} placeholder,
// Maestro's own environment syntax, whose value the person passes when the test runs.
package replay

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/graftdeck/graftdeck/internal/redact"
)

// Schema names the script's layout; a script with another one is refused (a later layout gets a new name).
const Schema = "graftdeck.replay/v1"

// Limits of a script a caller sends: it runs on a device, so its size, its strings and its waits are bounded.
const (
	MaxSteps     = 500
	maxString    = 4096
	maxNumber    = 100000
	maxElement   = 1024
	maxVars      = 64
	maxNoteBytes = 1024
)

// Script is a recorded session as a test.
type Script struct {
	Schema  string `json:"schema"`
	AppID   string `json:"app_id,omitempty"`  // the session's app (Maestro's appId)
	Backend string `json:"backend,omitempty"` // the engine it was recorded on
	Device  string `json:"device,omitempty"`
	Session string `json:"session,omitempty"` // the session it was recorded in
	// Vars are the placeholders the steps use (typed secrets, hidden URLs): session_replay's vars, Maestro's -e.
	Vars  []string `json:"vars,omitempty"`
	Notes []string `json:"notes,omitempty"` // what the export left out, and why
	Steps []Step   `json:"steps"`
}

// Step is one call of a Graftdeck tool: Action names it (Tool), Args are its arguments without the session.
type Step struct {
	Action  string         `json:"action"`
	Args    map[string]any `json:"args,omitempty"`
	Element *Element       `json:"element,omitempty"` // the element a ref named; replay finds it again and fills Element.Arg
	Vars    []string       `json:"vars,omitempty"`    // ${NAME} placeholders in Args
	Note    string         `json:"note,omitempty"`
}

// Element is an element as a snapshot showed it. X and Y are its centre: points on iOS (x86sim), pixels on Android.
type Element struct {
	Arg       string   `json:"arg"` // the argument the ref was in (target or ref)
	Role      string   `json:"role,omitempty"`
	Label     string   `json:"label,omitempty"`
	ID        string   `json:"id,omitempty"`
	XPath     string   `json:"xpath,omitempty"` // an Appium locator, when supplied
	X         *float64 `json:"x,omitempty"`
	Y         *float64 `json:"y,omitempty"`
	Truncated bool     `json:"truncated,omitempty"` // the snapshot cut the label (x86sim: 160 characters, then "…")
	Secure    bool     `json:"secure,omitempty"`    // a password field
	Field     bool     `json:"field,omitempty"`     // it takes typed text
	Focused   bool     `json:"focused,omitempty"`
	Ref       string   `json:"-"` // the ref in the snapshot it came from (never stored: a new session has others)
	// Across: it was recorded on the other platform, so only its identifier's name and its label can find it (FindAcross)
	Across bool `json:"-"`
	// Seen: a screen showed it, so Secure and Field are what the engine said (an element made from a target's text
	// alone is not seen: whether it is a password field is unknown)
	Seen bool `json:"-"`
}

// Findable says whether a new session can find the element by something other than its position.
func (e Element) Findable() bool { return e.ID != "" || e.Label != "" }

// Describe names an element for a person: role, label, id.
func (e Element) Describe() string {
	var parts []string
	if e.Role != "" {
		parts = append(parts, e.Role)
	}
	if e.Label != "" {
		parts = append(parts, strconv.Quote(e.Label))
	}
	if e.ID != "" {
		parts = append(parts, "id="+e.ID)
	}
	if len(parts) == 0 && e.X != nil && e.Y != nil {
		parts = append(parts, fmt.Sprintf("at (%.0f,%.0f)", *e.X, *e.Y))
	}
	return strings.Join(parts, " ")
}

// action is what a step may do: the Graftdeck tool it runs and the arguments it may pass (the union of x86sim's and
// Android's arguments of that tool: x86sim tools/launcher/core/src/bin/mcp_parts/mod.rs and actions.rs,
// internal/backend/android_input.go).
type action struct {
	tool string
	args []string
}

var actions = map[string]action{
	"tap":        {"device_tap", []string{"target", "ref", "x", "y", "hold_ms"}},
	"long_press": {"device_long_press", []string{"target", "x", "y", "ms"}},
	"type":       {"device_type", []string{"text", "target", "clear", "submit", "keys"}},
	"key":        {"device_key", []string{"key", "action", "hold_ms"}},
	"press":      {"device_press", []string{"button", "ms"}},
	"swipe":      {"device_swipe", []string{"direction", "x1", "y1", "x2", "y2", "ms", "duration_ms"}},
	"scroll":     {"device_scroll", []string{"direction", "amount", "target"}},
	"scroll_to":  {"device_scroll_to", []string{"target", "direction", "max_steps"}},
	"open_url":   {"device_open_url", []string{"url"}},
	"wait_for":   {"device_wait_for", []string{"target", "gone", "timeout", "value", "label", "contains", "enabled", "selected", "focused", "count"}},
	"expect":     {"device_expect", []string{"target", "exists", "label", "value", "contains", "enabled", "selected", "focused", "count", "timeout"}},
	"wait":       {"device_wait", []string{"seconds"}},
	// the session's app, through Graftdeck's session_app (the same path as session_run's launch)
	"launch":    {"session_app", []string{"bundle_id"}},
	"terminate": {"session_app", []string{"bundle_id"}},
}

// Tool is the Graftdeck MCP tool a step's action runs ("" for an unknown action).
func Tool(act string) string { return actions[act].tool }

// ActionOf is the action a device tool (its engine name: tap, type, ...) records as, or "" when it records none.
// x86sim's own app_launch and app_terminate replay as Graftdeck's launch and terminate.
func ActionOf(tool string) string {
	switch tool {
	case "app_launch":
		return "launch"
	case "app_terminate":
		return "terminate"
	}
	if a, ok := actions[tool]; ok && strings.HasPrefix(a.tool, "device_") {
		return tool
	}
	return ""
}

// KeepArgs returns the arguments a step of this action keeps (the allowed ones), copied.
func KeepArgs(act string, args map[string]any) map[string]any {
	out := map[string]any{}
	for _, k := range actions[act].args {
		if v, ok := args[k]; ok {
			out[k] = v
		}
	}
	return out
}

var (
	varName     = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
	placeholder = regexp.MustCompile(`\$\{([A-Z][A-Z0-9_]{0,63})\}`)
)

// Placeholder is how a step's argument names a variable.
func Placeholder(name string) string { return "${" + name + "}" }

// VarName makes a variable's name from what the field is called ("Password" → PASSWORD); fallback when it says nothing.
func VarName(label, fallback string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(label) {
		switch {
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9' && b.Len() > 0:
			b.WriteRune(r)
		case b.Len() > 0 && !strings.HasSuffix(b.String(), "_"):
			b.WriteByte('_')
		}
		if b.Len() >= 24 {
			break
		}
	}
	name := strings.Trim(b.String(), "_")
	if name == "" {
		return fallback
	}
	return name
}

// Validate checks a script a caller sends before any step runs: its layout, every action and argument, every string
// and number within bounds, every variable named.
func (s Script) Validate() error {
	if s.Schema != Schema {
		return fmt.Errorf("script schema %q is not %q", s.Schema, Schema)
	}
	if len(s.Steps) == 0 || len(s.Steps) > MaxSteps {
		return fmt.Errorf("a script has 1 to %d steps, this one %d", MaxSteps, len(s.Steps))
	}
	for i, st := range s.Steps {
		if err := st.validate(); err != nil {
			return fmt.Errorf("step %d (%s): %w", i+1, st.Action, err)
		}
	}
	return nil
}

func (st Step) validate() error {
	a, ok := actions[st.Action]
	if !ok {
		names := make([]string, 0, len(actions))
		for n := range actions {
			names = append(names, n)
		}
		slices.Sort(names)
		return fmt.Errorf("unknown action (one of %s)", strings.Join(names, ", "))
	}
	for k, v := range st.Args {
		if !slices.Contains(a.args, k) {
			return fmt.Errorf("argument %q is not one %s takes (%s)", k, st.Action, strings.Join(a.args, ", "))
		}
		switch x := v.(type) {
		case string:
			if len(x) > maxString || !utf8.ValidString(x) {
				return fmt.Errorf("argument %q: at most %d bytes of UTF-8", k, maxString)
			}
		case float64:
			if math.IsNaN(x) || math.IsInf(x, 0) || math.Abs(x) > maxNumber {
				return fmt.Errorf("argument %q: a number between -%d and %d", k, maxNumber, maxNumber)
			}
		case bool:
		default:
			return fmt.Errorf("argument %q: a string, number or boolean", k)
		}
	}
	if (st.Action == "launch" || st.Action == "terminate") && st.str("bundle_id") == "" {
		return errors.New("bundle_id is required")
	}
	if e := st.Element; e != nil {
		if e.Arg != "target" && e.Arg != "ref" || !slices.Contains(a.args, e.Arg) {
			return fmt.Errorf("element.arg %q is not a target argument of %s", e.Arg, st.Action)
		}
		if len(e.Label) > maxElement || len(e.ID) > maxElement || len(e.Role) > 64 {
			return fmt.Errorf("element: label and id of at most %d bytes", maxElement)
		}
		if !e.Findable() && (e.X == nil || e.Y == nil) {
			return errors.New("element: needs an id, a label, or x and y")
		}
		for _, n := range []*float64{e.X, e.Y} {
			if n != nil && (math.IsNaN(*n) || *n < 0 || *n > maxNumber) {
				return errors.New("element: x and y between 0 and 100000")
			}
		}
	}
	if len(st.Vars) > maxVars {
		return fmt.Errorf("at most %d vars", maxVars)
	}
	for _, v := range st.Vars {
		if !varName.MatchString(v) {
			return fmt.Errorf("var %q: capital letters, digits and _, starting with a letter", v)
		}
	}
	if len(st.Note) > maxNoteBytes {
		return fmt.Errorf("note: at most %d bytes", maxNoteBytes)
	}
	return nil
}

func (st Step) str(k string) string { s, _ := st.Args[k].(string); return s }

// Fill puts the values of the step's variables into its arguments (a copy); a variable without a value is an error.
func (st Step) Fill(values map[string]string) (map[string]any, error) {
	out := make(map[string]any, len(st.Args))
	for k, v := range st.Args {
		s, ok := v.(string)
		if !ok || len(st.Vars) == 0 {
			out[k] = v
			continue
		}
		var missing string
		out[k] = placeholder.ReplaceAllStringFunc(s, func(p string) string {
			name := p[2 : len(p)-1]
			if !slices.Contains(st.Vars, name) {
				return p // text that looks like a placeholder but was typed as it is
			}
			val, ok := values[name]
			if !ok && missing == "" {
				missing = name
			}
			return val
		})
		if missing != "" {
			return nil, fmt.Errorf("needs the value of %s (pass it in vars)", missing)
		}
	}
	return out, nil
}

// RenameVars gives each step's variables names unique in the script (PASSWORD, PASSWORD_2, ...) and lists them.
func (s *Script) RenameVars() {
	seen := map[string]int{}
	s.Vars = nil
	for i := range s.Steps {
		st := &s.Steps[i]
		if len(st.Vars) == 0 {
			continue
		}
		rename := map[string]string{}
		for j, v := range st.Vars {
			seen[v]++
			n := v
			if seen[v] > 1 {
				n = fmt.Sprintf("%s_%d", v, seen[v])
			}
			rename[v], st.Vars[j] = n, n
			s.Vars = append(s.Vars, n)
		}
		for k, a := range st.Args {
			if str, ok := a.(string); ok {
				st.Args[k] = placeholder.ReplaceAllStringFunc(str, func(p string) string {
					if n, ok := rename[p[2:len(p)-1]]; ok {
						return Placeholder(n)
					}
					return p
				})
			}
		}
	}
}

// Parse reads a script a caller sends: a JSON object, or a JSON string holding one.
func Parse(v any) (Script, error) {
	var raw []byte
	switch x := v.(type) {
	case string:
		raw = []byte(x)
	case map[string]any:
		b, err := json.Marshal(x)
		if err != nil {
			return Script{}, err
		}
		raw = b
	default:
		return Script{}, errors.New("script: a JSON object (session_export_test's graftdeck format)")
	}
	if len(raw) > 1<<20 {
		return Script{}, errors.New("script: at most 1 MiB")
	}
	var s Script
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return Script{}, fmt.Errorf("script: %w", err)
	}
	return s, s.Validate()
}

// --- secrets ---------------------------------------------------------------------------------------------------------

// secretLabel matches what a field holding a secret is called (its label, placeholder or identifier).
var secretLabel = regexp.MustCompile(`(?i)pass(word|code|phrase)?|pwd|\bpin\b|secret|one[ -]?time|\botp\b|\bcvv\b|\bcvc\b|security code|api[ _-]?key|token`)

// LooksSecret is true for a field whose name says it holds a secret.
func LooksSecret(e *Element) bool {
	return e != nil && (e.Secure || secretLabel.MatchString(e.Label) || secretLabel.MatchString(e.ID))
}

var emailOnly = regexp.MustCompile(`^[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}$`)

// SecretText is true for typed text that holds a credential by itself (a token, a key, a JWT: what Graftdeck's export
// masks), whatever field it went into. An e-mail address alone is a login name, not a secret.
func SecretText(s string) bool {
	if emailOnly.MatchString(s) {
		return false
	}
	return (&redact.Masker{}).String(s) != s
}

// MaskValues writes each value of vars in s as its ${NAME}: as it is, and as a Go or JSON string spells it, since
// an engine's error quotes what it was given (Android: unknown Android key %q, internal/backend/android_input.go).
// Longer values go first, so one that holds another is masked whole.
func MaskValues(s string, vars map[string]string) string {
	names := make([]string, 0, len(vars))
	for name, v := range vars {
		if v != "" {
			names = append(names, name)
		}
	}
	slices.SortFunc(names, func(a, b string) int { return cmp.Or(len(vars[b])-len(vars[a]), strings.Compare(a, b)) })
	for _, name := range names {
		v := vars[name]
		goQuoted := strconv.Quote(v)
		jsonQuoted, _ := json.Marshal(v)
		for _, form := range []string{goQuoted[1 : len(goQuoted)-1], string(jsonQuoted[1 : len(jsonQuoted)-1]), v} {
			s = strings.ReplaceAll(s, form, Placeholder(name))
		}
	}
	return s
}

// MaskURL masks the credentials in a URL with the export's rules; changed tells whether anything was masked.
func MaskURL(u string) (masked string, changed bool) {
	m := (&redact.Masker{}).String(u)
	return m, m != u
}
