package mcp

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/inspect"
	"github.com/graftdeck/graftdeck/internal/session"
	"github.com/graftdeck/graftdeck/internal/store"
	"github.com/graftdeck/graftdeck/internal/uitree"
)

const defaultInspectMax = 200

var inspectRef = regexp.MustCompile(`^@e[0-9]+$`)

// locatorStrategies are the Appium locator strategies uitree.Screen.Find answers.
var locatorStrategies = []string{
	"accessibility id", "id", "name", "class name", "xpath", "-ios predicate string", "-ios class chain", "-android uiautomator",
}

func registerInspect(s *Server, m *session.Manager, who func(Caller) store.Actor, own func(Caller, map[string]any, bool) (string, error)) {
	snapshot := func(ctx context.Context, c Caller, a map[string]any) (uitree.Screen, error) {
		id, err := own(c, a, true)
		if err != nil {
			return uitree.Screen{}, err
		}
		raw, err := m.CallDeviceTool(ctx, who(c), id, "snapshot", map[string]any{"json": true})
		if err != nil {
			return uitree.Screen{}, err
		}
		var result struct {
			Structured json.RawMessage `json:"structuredContent"`
			IsError    bool            `json:"isError"`
		}
		if err := json.Unmarshal(raw, &result); err != nil {
			return uitree.Screen{}, errors.New("snapshot answered something that is not a tool result")
		}
		if result.IsError {
			return uitree.Screen{}, errors.New("the device snapshot failed")
		}
		return inspect.Parse(result.Structured)
	}

	s.Add(Tool{Name: "session_inspect", ReadOnly: true, Permission: identity.PermUse,
		Description: "Inspect the live UI and pick stable locators for Appium, XCUITest, Espresso, UiAutomator or Maestro tests. Takes one fresh structured device snapshot and checks locator uniqueness across the screen. Refs are the same as device_snapshot's and can change as the UI updates; on Android they change with every snapshot, so select elements there with an Appium locator (using and value), such as id and a resource id. Request one ref, a locator's matches or fewer elements to keep the answer small. XML page source is optional and can be large. Requires control of the session.",
		Schema: Object(map[string]any{
			"session": sessionArg(),
			"ref":     map[string]any{"type": "string", "pattern": inspectRef.String(), "description": "return only this element's device_snapshot ref, such as @e8"},
			"using":   map[string]any{"type": "string", "enum": locatorStrategies, "description": "return only the elements an Appium locator matches: its strategy (with value; not with ref)"},
			"value":   P("string", "the locator's selector, such as dev.example:id/tap for id"),
			"source":  map[string]any{"type": "boolean", "default": false, "description": "include the full screen's XML page source"},
			"max":     map[string]any{"type": "integer", "minimum": 1, "maximum": inspect.MaxElements, "default": defaultInspectMax, "description": "maximum elements to return"},
		}, "session"),
		Raw: func(ctx context.Context, c Caller, a map[string]any) (json.RawMessage, error) {
			opt := inspect.Options{MaxElements: defaultInspectMax}
			if value, present := a["ref"]; present {
				ref, ok := value.(string)
				if !ok || !inspectRef.MatchString(ref) {
					return nil, errors.New("ref must be one device_snapshot element ref such as @e8")
				}
				opt.Ref = ref
			}
			strategy, hasUsing := a["using"].(string)
			selector, hasValue := a["value"].(string)
			_, usingPresent := a["using"]
			_, valuePresent := a["value"]
			switch {
			case usingPresent != hasUsing || valuePresent != hasValue:
				return nil, errors.New("using and value must be strings")
			case hasUsing != hasValue:
				return nil, errors.New("give using and value together")
			case hasUsing && opt.Ref != "":
				return nil, errors.New("select elements by ref or by locator (using and value), not both")
			}
			if value, present := a["source"]; present {
				source, ok := value.(bool)
				if !ok {
					return nil, errors.New("source must be a boolean")
				}
				opt.Source = source
			}
			if value, present := a["max"]; present {
				limit := Int(a, "max", 0)
				if limit < 1 || limit > inspect.MaxElements || (value != limit && value != float64(limit)) {
					return nil, fmt.Errorf("max must be an integer between 1 and %d", inspect.MaxElements)
				}
				opt.MaxElements = limit
			}
			screen, err := snapshot(ctx, c, a)
			if err != nil {
				return nil, err
			}
			if hasUsing {
				if opt.Indices, err = screen.Find(strategy, selector); err != nil {
					return nil, err
				}
				if opt.Indices == nil {
					opt.Indices = []int{}
				}
			}
			result, err := inspect.Build(ctx, screen, nil, opt)
			if err != nil {
				return nil, err
			}
			return inspectAnswer(result)
		}})

	s.Add(Tool{Name: "session_locate", ReadOnly: true, Permission: identity.PermUse,
		Description: "Check an Appium locator before putting it in a test. Takes one fresh structured device snapshot and reports how many elements match and their device_snapshot refs when available. One match confirms uniqueness on this screen. Requires control of the session.",
		Schema: Object(map[string]any{
			"session": sessionArg(),
			"using":   map[string]any{"type": "string", "description": "Appium locator strategy", "enum": locatorStrategies},
			"value":   P("string", "the selector to check"),
		}, "session", "using", "value"),
		Raw: func(ctx context.Context, c Caller, a map[string]any) (json.RawMessage, error) {
			strategy, err := Need(a, "using")
			if err != nil {
				return nil, err
			}
			selector, ok := a["value"].(string)
			if !ok {
				return nil, errors.New(`argument "value" must be a string`)
			}
			screen, err := snapshot(ctx, c, a)
			if err != nil {
				return nil, err
			}
			indices, err := screen.Find(strategy, selector)
			if err != nil {
				return nil, err
			}
			matches := make([]map[string]any, 0, len(indices))
			var summary strings.Builder
			fmt.Fprintf(&summary, "Matched %d on the current screen.", len(indices))
			for i, index := range indices {
				e := screen.Elements[index]
				matches = append(matches, map[string]any{"ref": e.Ref, "type": e.Type, "id": e.ID, "label": e.Label, "text": e.Text,
					"rect": map[string]float64{"x": e.Rect.X, "y": e.Rect.Y, "w": e.Rect.W, "h": e.Rect.H}})
				if i < 3 {
					fmt.Fprintf(&summary, "\n%.60s", strings.TrimSpace(e.Ref+" "+e.Type))
					if label := cmp.Or(e.Label, e.Text, e.ID); label != "" {
						fmt.Fprintf(&summary, " %.80q", label)
					}
				}
			}
			return json.Marshal(map[string]any{"content": []Content{Text(summary.String())},
				"structuredContent": map[string]any{"count": len(matches), "matches": matches}})
		}})
}

func inspectAnswer(result inspect.Result) (json.RawMessage, error) {
	elements := make([]map[string]any, 0, len(result.Elements))
	var summary strings.Builder
	fmt.Fprintf(&summary, "%s UI. %d of %d elements shown.", result.Platform, len(result.Elements), result.Count)
	for i, e := range result.Elements {
		elements = append(elements, map[string]any{"ref": e.Ref, "type": e.Type, "name": e.Name, "label": e.Label,
			"text": e.Text, "value": e.Value, "id": e.ID, "rect": e.Rect, "enabled": e.Enabled, "visible": e.Visible,
			"selected": e.Selected, "focused": e.Focused, "checked": e.Checked, "clickable": e.Clickable,
			"password": e.Password, "locators": e.Locators})
		if i < 3 {
			fmt.Fprintf(&summary, "\n%.60s", strings.TrimSpace(e.Ref+" "+e.Type))
			if len(e.Locators) > 0 {
				best := e.Locators[0]
				fmt.Fprintf(&summary, " — %s %s %.120q", best.Tool, best.Strategy, best.Value)
			}
		}
	}
	answer := map[string]any{"platform": result.Platform, "app": result.App,
		"screen": map[string]float64{"width": result.Width, "height": result.Height},
		"count":  result.Count, "truncated": result.Truncated, "elements": elements}
	if result.Source != "" {
		answer["source"] = result.Source
	}
	return json.Marshal(map[string]any{"content": []Content{Text(summary.String())}, "structuredContent": answer})
}
