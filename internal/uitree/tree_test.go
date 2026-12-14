package uitree

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func fixture(t testing.TB, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func iosScreen(t testing.TB, name string) Screen {
	t.Helper()
	s, err := FromX86Sim(fixture(t, name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func androidScreen(t testing.TB, name string) Screen {
	t.Helper()
	data := []byte(nil)
	if name == "android-dump" {
		data = dumpJSON(t)
	} else {
		data = fixture(t, name+".json")
	}
	s, err := FromAndroid(data)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

type dumpNode struct {
	Index         int        `xml:"index,attr"`
	Class         string     `xml:"class,attr"`
	Package       string     `xml:"package,attr"`
	Text          string     `xml:"text,attr"`
	Desc          string     `xml:"content-desc,attr"`
	ID            string     `xml:"resource-id,attr"`
	Bounds        string     `xml:"bounds,attr"`
	Checkable     bool       `xml:"checkable,attr"`
	Checked       bool       `xml:"checked,attr"`
	Clickable     bool       `xml:"clickable,attr"`
	Enabled       bool       `xml:"enabled,attr"`
	Focusable     bool       `xml:"focusable,attr"`
	Focused       bool       `xml:"focused,attr"`
	LongClickable bool       `xml:"long-clickable,attr"`
	Password      bool       `xml:"password,attr"`
	Scrollable    bool       `xml:"scrollable,attr"`
	Selected      bool       `xml:"selected,attr"`
	Children      []dumpNode `xml:"node"`
}

func dumpJSON(t testing.TB) []byte {
	t.Helper()
	var dump struct {
		XMLName  xml.Name   `xml:"hierarchy"`
		Rotation int        `xml:"rotation,attr"`
		Nodes    []dumpNode `xml:"node"`
	}
	// The dump command appends a status line after the closing hierarchy tag.
	data := fixture(t, "android-dump.xml")
	if err := xml.Unmarshal(data, &dump); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(fixture(t, "android-app.txt"))), "\n")
	var nodes []map[string]any
	var width, height int
	var appendNode func(dumpNode, int)
	appendNode = func(n dumpNode, parent int) {
		i := len(nodes)
		var bounds [4]int
		if _, err := fmt.Sscanf(n.Bounds, "[%d,%d][%d,%d]", &bounds[0], &bounds[1], &bounds[2], &bounds[3]); err != nil {
			t.Fatalf("bounds %q: %v", n.Bounds, err)
		}
		width, height = max(bounds[2], width), max(bounds[3], height)
		var ref string
		if n.Text != "" || n.Desc != "" || n.ID != "" {
			if len(lines) == 0 {
				t.Fatalf("missing snapshot ref for %v", n)
			}
			ref = strings.Fields(lines[0])[0]
			if !strings.HasSuffix(lines[0], "bounds="+n.Bounds) {
				t.Fatalf("snapshot ref %s has a different frame from %s", ref, n.Bounds)
			}
			lines = lines[1:]
		}
		if n.Password {
			n.Text = ""
		}
		nodes = append(nodes, map[string]any{
			"index": i, "parent": parent, "sibling": n.Index, "ref": ref, "class": n.Class, "package": n.Package,
			"text": n.Text, "desc": n.Desc, "id": n.ID, "bounds": bounds, "clickable": n.Clickable,
			"checkable": n.Checkable, "checked": n.Checked, "enabled": n.Enabled,
			"focusable": n.Focusable, "focused": n.Focused, "long_clickable": n.LongClickable,
			"password": n.Password, "scrollable": n.Scrollable, "selected": n.Selected, "displayed": true,
		})
		for _, child := range n.Children {
			appendNode(child, i)
		}
	}
	for _, n := range dump.Nodes {
		appendNode(n, -1)
	}
	if len(lines) != 0 {
		t.Fatalf("%d snapshot refs left", len(lines))
	}
	data, err := json.Marshal(map[string]any{
		"schema": 1, "platform": "android", "package": dump.Nodes[0].Package,
		"screen": [2]int{width, height}, "rot": dump.Rotation * 90, "nodes": nodes,
	})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestFromX86SimCaptures(t *testing.T) {
	for _, tc := range []struct {
		file, app, title string
		count            int
		first            string
	}{
		{"ios-app", "dev.graftdeck.helloagent", "Hello Agent", 8, "@e5"},
		{"ios-home", "com.apple.springboard", "com.apple.springboard", 13, "@e17"},
	} {
		t.Run(tc.file, func(t *testing.T) {
			s := iosScreen(t, tc.file)
			if s.Platform != "ios" || s.App != tc.app || s.Width != 402 || s.Height != 874 || len(s.Elements) != tc.count {
				t.Fatalf("unexpected screen: %+v", s)
			}
			a, w := s.Elements[0], s.Elements[1]
			if a.Type != "XCUIElementTypeApplication" || a.Name != tc.title || a.Label != tc.title || a.Parent != -1 ||
				w.Type != "XCUIElementTypeWindow" || w.Parent != 0 || a.Rect != (Rect{W: 402, H: 874}) || w.Rect != a.Rect ||
				a.Ref != "" || w.Ref != "" {
				t.Fatalf("unexpected synthetic nodes: %+v %+v", a, w)
			}
			for i, e := range s.Elements[2:] {
				if e.Index != i+2 || e.Parent != 1 || !e.Enabled || !e.Visible || e.Package != s.App {
					t.Fatalf("element %d: %+v", i+2, e)
				}
			}
			if s.Elements[2].Ref != tc.first {
				t.Errorf("first ref = %s, want %s", s.Elements[2].Ref, tc.first)
			}
		})
	}
}

func TestFromX86SimElements(t *testing.T) {
	s := iosScreen(t, "ios-selectors")
	if got := len(s.Elements); got != 13 {
		t.Fatalf("elements = %d, want 13", got)
	}
	b := s.Elements[2]
	if b.ID != "repeat" || b.Name != "repeat" || b.Value != "" || b.Text != b.Label ||
		b.Rect != (Rect{-0.4, 1.5, 21.4, 20.5}) || !b.Selected || !b.Clickable || !b.Enabled ||
		s.Elements[3].Enabled || s.Elements[3].Visible {
		t.Errorf("button fields: %+v, %+v", b, s.Elements[3])
	}
	if h := s.Elements[4]; h.Type != "XCUIElementTypeStaticText" || h.Clickable || h.Attrs["traits"] != "header" || h.Name != h.Label {
		t.Errorf("heading: %+v", h)
	}
	if got := s.Within(5); !slices.Equal(got, []int{6, 7}) || s.Elements[6].Type != "XCUIElementTypeButton" {
		t.Errorf("tab bar descendants = %v", got)
	}
	if e := s.Elements[8]; e.Text != "A < B" || e.Value != e.Text || e.ID != "input" || !e.Focused {
		t.Errorf("input: %+v", e)
	}
	if e := s.Elements[9]; !e.Password || e.Text != "" || e.Value != "" {
		t.Errorf("secure field: %+v", e)
	}
	if e := s.Elements[11]; e.Visible || e.Ref != "@e13" || e.Text != "foo" {
		t.Errorf("search field: %+v", e)
	}
	if e := s.Elements[12]; e.Label != "Allow" || e.Attrs["layer"] != "system" || e.Parent != 1 {
		t.Errorf("alert: %+v", e)
	}
}

func TestFromAndroidTrees(t *testing.T) {
	s := androidScreen(t, "android-dump")
	if s.Platform != "android" || s.App != "dev.graftdeck.helloagent" || s.Width != 1080 || s.Height != 2400 || len(s.Elements) != 10 {
		t.Fatalf("unexpected screen: %+v", s)
	}
	for i, parent := range []int{-1, 0, 1, 2, 3, 3, 3, 3, 3, 3} {
		if e := s.Elements[i]; e.Index != i || e.Parent != parent || !e.Enabled || !e.Visible {
			t.Errorf("node %d: %+v", i, e)
		}
	}
	if e := s.Elements[7]; e.Rect != (Rect{413, 1360, 254, 128}) || !e.Clickable || e.Ref != "@e149310150179422" || e.Text != "Tap me" || e.Value != "" || e.Name != "dev.graftdeck.helloagent:id/tap" {
		t.Errorf("Tap me: %+v", e)
	}
	if got := s.Within(1); !slices.Equal(got, []int{2, 3, 4, 5, 6, 7, 8, 9}) {
		t.Errorf("Within(1) = %v", got)
	}
	for _, i := range []int{-1, 7, 10} {
		if got := s.Within(i); len(got) != 0 {
			t.Errorf("Within(%d) = %v", i, got)
		}
	}
	hand := androidScreen(t, "android-selectors")
	if got := hand.Within(0); !slices.Equal(got, []int{1, 2, 3}) || hand.Elements[5].Parent != 4 {
		t.Errorf("sparse parent indices: Within(0) = %v, second root child: %+v", got, hand.Elements[5])
	}
	if p := hand.Elements[3]; !p.Password || p.Text != "" || p.Value != "" || p.Visible || p.Enabled {
		t.Errorf("password node: %+v", p)
	}
	if a := hand.Elements[1]; !a.Focused || a.Attrs["long_clickable"] != "true" || a.Attrs["focusable"] != "true" {
		t.Errorf("Android attributes: %+v", a)
	}
}

func TestInvalidSnapshots(t *testing.T) {
	if _, err := FromX86Sim([]byte(`{"elements":"not a list"}`)); err == nil {
		t.Error("FromX86Sim accepted malformed elements")
	}
	for _, payload := range []string{
		`{"nodes":"not a list"}`,
		`{"nodes":[{"index":0,"parent":-1},{"index":0,"parent":-1}]}`,
		`{"nodes":[{"index":1,"parent":0},{"index":0,"parent":-1}]}`,
	} {
		if _, err := FromAndroid([]byte(payload)); err == nil {
			t.Errorf("FromAndroid accepted %s", payload)
		}
	}
}

func TestPageSourceGolden(t *testing.T) {
	for _, name := range []string{"ios-app", "ios-home", "ios-selectors", "android-dump", "android-selectors"} {
		t.Run(name, func(t *testing.T) {
			var s Screen
			if strings.HasPrefix(name, "ios") {
				s = iosScreen(t, name)
			} else {
				s = androidScreen(t, name)
			}
			got := s.PageSource()
			want := string(fixture(t, name+".source.xml"))
			gotLines, wantLines := strings.Split(got, "\n"), strings.Split(want, "\n")
			for i := 0; i < min(len(gotLines), len(wantLines)); i++ {
				if gotLines[i] != wantLines[i] {
					t.Fatalf("line %d\n got %s\nwant %s", i+1, gotLines[i], wantLines[i])
				}
			}
			if len(gotLines) != len(wantLines) {
				t.Fatalf("lines = %d, want %d", len(gotLines), len(wantLines))
			}
			var root struct{ XMLName xml.Name }
			if err := xml.Unmarshal([]byte(got), &root); err != nil {
				t.Fatalf("invalid page source XML: %v", err)
			}
		})
	}
}
