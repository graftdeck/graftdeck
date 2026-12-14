package uitree

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

type Platform string

const (
	ios     Platform = "ios"
	android Platform = "android"
	xc               = "XCUIElementType"

	maxTreeElements = 5000
	maxTreeDepth    = 256
	maxSnapshotSize = 16 << 20
)

// Decode the array incrementally so a large array of tiny objects cannot
// allocate more than the element limit before we reject it.
type snapshotElements[T any] []T

func (elements *snapshotElements[T]) UnmarshalJSON(raw []byte) error {
	if bytes.Equal(raw, []byte("null")) {
		*elements = nil
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if first, err := decoder.Token(); err != nil || first != json.Delim('[') {
		return fmt.Errorf("expected an array of UI elements")
	}
	*elements = nil
	for decoder.More() {
		if len(*elements) >= maxTreeElements {
			return fmt.Errorf("UI tree exceeds %d elements", maxTreeElements)
		}
		var el T
		if err := decoder.Decode(&el); err != nil {
			return err
		}
		*elements = append(*elements, el)
	}
	_, err := decoder.Token()
	return err
}

func decodeSnapshot(structured []byte, input any) error {
	if len(structured) > maxSnapshotSize {
		return fmt.Errorf("UI snapshot exceeds %d bytes", maxSnapshotSize)
	}
	return json.Unmarshal(structured, input)
}

type Rect struct{ X, Y, W, H float64 }

type Element struct {
	Index                                                                         int
	Parent                                                                        int
	Ref                                                                           string
	Type                                                                          string
	Name                                                                          string
	Label                                                                         string
	Text                                                                          string
	Value                                                                         string
	ID                                                                            string
	Package                                                                       string
	Rect                                                                          Rect
	Enabled, Visible, Selected, Focused, Checked, Clickable, Scrollable, Password bool
	Attrs                                                                         map[string]string
}

type Screen struct {
	Platform Platform
	App      string
	Width    float64
	Height   float64
	Elements []Element
	rotation int
}

type iosElement struct {
	Ref, Role, Label, Value, ID, App, Layer, Window, Container, Hint string
	Frame                                                            [4]float64
	Enabled                                                          *bool
	Focused, Selected, Offscreen, Covered, Empty, Web                bool
}

var iosTypes = map[string]string{
	"button": "Button", "text": "StaticText", "heading": "StaticText",
	"textfield": "TextField", "securefield": "SecureTextField", "searchfield": "SearchField",
	"switch": "Switch", "toggle": "Switch", "slider": "Slider",
	"image": "Image", "link": "Link", "cell": "Cell", "tabbar": "TabBar", "tab": "Button",
	"key": "Key", "icon": "Icon", "list": "Table", "webview": "WebView", "menu": "Menu",
}

func FromX86Sim(structured []byte) (Screen, error) {
	var input struct {
		Screen   [2]float64
		Front    []string
		Elements snapshotElements[iosElement]
	}
	if err := decodeSnapshot(structured, &input); err != nil {
		return Screen{}, fmt.Errorf("x86sim snapshot: %w", err)
	}
	s := Screen{Platform: ios, Width: input.Screen[0], Height: input.Screen[1]}
	if len(input.Front) != 0 {
		s.App = input.Front[0]
	}
	const springboard = "com.apple.springboard"
	if s.App == "" {
		for _, el := range input.Elements {
			if el.Layer == "home" && el.App == springboard {
				s.App = springboard
				break
			}
		}
	}
	name := s.App
	if s.App != "" && s.App != springboard {
		// The switcher's status elements can identify the foreground app by name.
		var container string
		for _, el := range input.Elements {
			if el.Layer != "status" || el.App != springboard || (el.Window != "" && el.Window != "SBMainSwitcherWindow") || el.Container == "" {
				continue
			}
			if container != "" && container != el.Container {
				container = ""
				break
			}
			container = el.Container
		}
		if container != "" {
			name = container
		}
	}
	full := Rect{W: s.Width, H: s.Height}
	s.Elements = []Element{
		{Index: 0, Parent: -1, Type: xc + "Application", Name: name, Label: name, Package: s.App, Rect: full, Enabled: true, Visible: true},
		{Index: 1, Parent: 0, Type: xc + "Window", Package: s.App, Rect: full, Enabled: true, Visible: true},
	}

	// Keep alerts after the app content, even when the capture interleaves them.
	var content, alerts []iosElement
	for _, el := range input.Elements {
		switch {
		case el.Layer == "system":
			alerts = append(alerts, el)
		case el.App == s.App && (el.Layer == "app" || s.App == springboard && el.Layer == "home"):
			content = append(content, el)
		}
	}
	// The synthetic application and window count toward the normalized limit.
	// The flat capture can only add content and one nested tab level.
	if len(s.Elements)+len(content)+len(alerts) > maxTreeElements {
		return Screen{}, fmt.Errorf("x86sim snapshot: UI tree exceeds %d elements", maxTreeElements)
	}
	s.appendIOS(append(content, alerts...))
	return s, nil
}

func (s *Screen) appendIOS(input []iosElement) {
	type window struct{ app, layer, class string }
	bars := make(map[window]int)
	tabs := make(map[int][]iosElement)
	nested := make([]bool, len(input))
	for i, el := range input {
		key := window{el.App, el.Layer, el.Window}
		switch el.Role {
		case "tabbar":
			bars[key] = i
		case "tab":
			if bar, ok := bars[key]; ok {
				tabs[bar] = append(tabs[bar], el)
				nested[i] = true
			}
		}
	}
	for i, el := range input {
		if nested[i] {
			continue
		}
		parent := len(s.Elements)
		s.Elements = append(s.Elements, el.element(parent, 1))
		for _, tab := range tabs[i] {
			s.Elements = append(s.Elements, tab.element(len(s.Elements), parent))
		}
	}
}

func (el iosElement) element(index, parent int) Element {
	t, ok := iosTypes[el.Role]
	if !ok {
		t = "Other"
	}
	e := Element{
		Index: index, Parent: parent, Ref: tapRef(el.Ref), Type: xc + t,
		Name: el.ID, ID: el.ID, Label: el.Label, Text: el.Label, Value: el.Value, Package: el.App,
		Rect:    Rect{el.Frame[0], el.Frame[1], el.Frame[2], el.Frame[3]},
		Enabled: el.Enabled == nil || *el.Enabled, Visible: !el.Offscreen && !el.Covered,
		Selected: el.Selected, Focused: el.Focused,
		Clickable: el.Role != "text" && el.Role != "heading" && el.Role != "image",
		Password:  el.Role == "securefield",
		Attrs:     map[string]string{"layer": el.Layer},
	}
	if e.Name == "" {
		e.Name = e.Label
	}
	switch el.Role {
	case "textfield", "searchfield":
		e.Text = e.Value
	case "securefield":
		e.Text, e.Value = "", ""
	case "heading":
		e.Attrs["traits"] = "header"
	case "adjustable":
		e.Attrs["traits"] = "adjustable"
	}
	for key, value := range map[string]string{"window": el.Window, "container": el.Container, "hint": el.Hint} {
		if value != "" {
			e.Attrs[key] = value
		}
	}
	for key, value := range map[string]bool{"offscreen": el.Offscreen, "covered": el.Covered, "empty": el.Empty, "web": el.Web} {
		if value {
			e.Attrs[key] = "true"
		}
	}
	return e
}

type androidNode struct {
	Index, Parent                                                                                         int
	Ref, Class, Package, Text, Desc, ID                                                                   string
	Bounds                                                                                                [4]float64
	Clickable, Checkable, Checked, Enabled, Focusable, Focused, Scrollable, Selected, Password, Displayed bool
	LongClickable                                                                                         bool `json:"long_clickable"`
	Sibling                                                                                               *int
}

func FromAndroid(structured []byte) (Screen, error) {
	var input struct {
		Package string
		Screen  [2]float64
		Rot     int
		Nodes   snapshotElements[androidNode]
	}
	if err := decodeSnapshot(structured, &input); err != nil {
		return Screen{}, fmt.Errorf("Android snapshot: %w", err)
	}
	s := Screen{Platform: android, App: input.Package, Width: input.Screen[0], Height: input.Screen[1], rotation: input.Rot}
	indices := make(map[int]int, len(input.Nodes))
	depths := make([]int, len(input.Nodes))
	for i, node := range input.Nodes {
		if _, exists := indices[node.Index]; node.Index < 0 || exists {
			return Screen{}, fmt.Errorf("Android snapshot: invalid node index %d", node.Index)
		}
		parent := -1
		depths[i] = 1
		if node.Parent != -1 {
			var ok bool
			parent, ok = indices[node.Parent]
			if !ok {
				return Screen{}, fmt.Errorf("Android snapshot: parent %d must precede node %d", node.Parent, node.Index)
			}
			depths[i] = depths[parent] + 1
			if depths[i] > maxTreeDepth {
				return Screen{}, fmt.Errorf("Android snapshot: UI tree exceeds %d levels", maxTreeDepth)
			}
		}
		indices[node.Index] = i
		l, t, r, b := node.Bounds[0], node.Bounds[1], node.Bounds[2], node.Bounds[3]
		txt := node.Text
		if node.Password {
			txt = ""
		}
		s.Elements = append(s.Elements, Element{
			Index: i, Parent: parent, Ref: tapRef(node.Ref), Type: node.Class, Name: node.ID, Label: node.Desc,
			Text: txt, ID: node.ID, Package: node.Package, Rect: Rect{l, t, r - l, b - t},
			Enabled: node.Enabled, Visible: node.Displayed, Selected: node.Selected, Focused: node.Focused,
			Checked: node.Checked, Clickable: node.Clickable, Scrollable: node.Scrollable, Password: node.Password,
			Attrs: map[string]string{
				"checkable": strconv.FormatBool(node.Checkable), "focusable": strconv.FormatBool(node.Focusable),
				"long_clickable": strconv.FormatBool(node.LongClickable),
			},
		})
		if node.Sibling != nil {
			s.Elements[i].Attrs["sibling"] = strconv.Itoa(*node.Sibling)
		}
	}
	return s, nil
}

func tapRef(ref string) string {
	if ref == "" || strings.HasPrefix(ref, "@") {
		return ref
	}
	return "@" + ref
}

func (s Screen) Within(parent int) []int {
	if parent < 0 || parent >= len(s.Elements) {
		return nil
	}
	descendant := make([]bool, len(s.Elements))
	descendant[parent] = true
	var matches []int
	for i := parent + 1; i < len(s.Elements); i++ {
		p := s.Elements[i].Parent
		if p >= 0 && p < i && descendant[p] {
			descendant[i] = true
			matches = append(matches, i)
		}
	}
	return matches
}
