package backend

import (
	"context"
	"encoding/xml"
	"image"
	"regexp"
	"strconv"
)

type androidUITree struct {
	Schema   int                 `json:"schema"`
	Platform string              `json:"platform"`
	Package  string              `json:"package"`
	Screen   [2]int              `json:"screen"`
	Rot      int                 `json:"rot"`
	Nodes    []androidUITreeNode `json:"nodes"`
	area     image.Rectangle
}

type androidUITreeNode struct {
	Index         int    `json:"index"`
	Parent        int    `json:"parent"`
	Ref           string `json:"ref"`
	Class         string `json:"class"`
	Package       string `json:"package"`
	Text          string `json:"text"`
	Desc          string `json:"desc"`
	ID            string `json:"id"`
	Bounds        [4]int `json:"bounds"`
	Clickable     bool   `json:"clickable"`
	LongClickable bool   `json:"long_clickable"`
	Checkable     bool   `json:"checkable"`
	Checked       bool   `json:"checked"`
	Enabled       bool   `json:"enabled"`
	Focusable     bool   `json:"focusable"`
	Focused       bool   `json:"focused"`
	Scrollable    bool   `json:"scrollable"`
	Selected      bool   `json:"selected"`
	Password      bool   `json:"password"`
	Displayed     bool   `json:"displayed"`
	Sibling       int    `json:"sibling"`
}

var androidUITreeBounds = regexp.MustCompile(`^\[(-?[0-9]+),(-?[0-9]+)\]\[(-?[0-9]+),(-?[0-9]+)\]$`)

func (t *androidUITree) addNode(token xml.StartElement, n androidUINode, parent int) int {
	pkg := nodeAttr(token, "package")
	if t.Package == "" {
		t.Package = pkg
	}
	sibling, _ := strconv.Atoi(nodeAttr(token, "index"))
	bounds, valid := androidBoundsCoords(androidUITreeBounds, nodeAttr(token, "bounds"))
	if valid && bounds[0] < bounds[2] && bounds[1] < bounds[3] {
		t.area = t.area.Union(image.Rect(bounds[0], bounds[1], bounds[2], bounds[3]))
	}
	// Keep the text snapshot's formatting independent of JSON password redaction.
	value := n.text
	if n.password {
		value = ""
	}
	index := len(t.Nodes)
	t.Nodes = append(t.Nodes, androidUITreeNode{
		Index: index, Parent: parent, Ref: n.ref, Class: nodeAttr(token, "class"), Package: pkg,
		Text: value, Desc: n.desc, ID: n.id, Bounds: bounds,
		Clickable: n.clickable, LongClickable: nodeAttr(token, "long-clickable") == "true",
		Checkable: n.checkable, Checked: n.checked, Enabled: !n.disabled,
		Focusable: nodeAttr(token, "focusable") == "true", Focused: n.focused,
		Scrollable: n.scrollable, Selected: n.selected, Password: n.password,
		// uiautomator omits the attribute on dumps that already filter to visible nodes.
		Displayed: nodeAttr(token, "displayed") != "false", Sibling: sibling,
	})
	return index
}

func (t *androidUITree) screenSize(ctx context.Context, a *Android, transport string) {
	if out, err := a.output(ctx, "Android snapshot screen size", a.sizeCommand(transport)); err == nil {
		if w, h, err := parseWMSize(out); err == nil {
			t.Screen = [2]int{w, h}
			return
		}
	}
	t.Screen = [2]int{t.area.Dx(), t.area.Dy()}
}
