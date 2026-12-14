package backend

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"image"
	"regexp"
	"strconv"

	"github.com/graftdeck/graftdeck/internal/uitree"
)

type androidUITree struct {
	Schema        int                 `json:"schema"`
	Platform      string              `json:"platform"`
	Package       string              `json:"package"`
	Screen        [2]int              `json:"screen"`
	Rot           int                 `json:"rot"`
	Nodes         []androidUITreeNode `json:"nodes"`
	area          image.Rectangle
	nodeJSONBytes int // JSON size of the accepted nodes, including separators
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
var errAndroidUITreeBytes = fmt.Errorf("Android UI snapshot exceeds %d bytes", uitree.MaxSnapshotSize)

func (t *androidUITree) addNode(token xml.StartElement, n androidUINode, parent int) error {
	sibling, _ := strconv.Atoi(nodeAttr(token, "index"))
	bounds, valid := androidBoundsCoords(androidUITreeBounds, nodeAttr(token, "bounds"))
	if n.displayed && valid && bounds[0] < bounds[2] && bounds[1] < bounds[3] {
		t.area = t.area.Union(image.Rect(bounds[0], bounds[1], bounds[2], bounds[3]))
	}
	value := n.text
	if n.password {
		value = ""
	}
	node := androidUITreeNode{
		Index: len(t.Nodes), Parent: parent, Ref: n.ref, Class: nodeAttr(token, "class"), Package: n.pkg,
		Text: value, Desc: n.desc, ID: n.id, Bounds: bounds,
		Clickable: n.clickable, LongClickable: nodeAttr(token, "long-clickable") == "true",
		Checkable: n.checkable, Checked: n.checked, Enabled: !n.disabled,
		Focusable: nodeAttr(token, "focusable") == "true", Focused: n.focused,
		Scrollable: n.scrollable, Selected: n.selected, Password: n.password,
		// uiautomator omits the attribute on dumps that already filter to visible nodes.
		Displayed: n.displayed, Sibling: sibling,
	}
	// Leave room for the fixed fields around the node array. The top-level
	// package repeats a node field and is charged once when it is set.
	const headerBytes = 256
	remaining := uitree.MaxSnapshotSize - headerBytes - t.nodeJSONBytes
	if len(node.Class)+len(node.Package)+len(node.Text)+len(node.Desc)+len(node.ID) > remaining {
		return errAndroidUITreeBytes
	}
	encoded, err := json.Marshal(node)
	if err != nil {
		return err
	}
	size := len(encoded) + 1
	if t.Package == "" && n.pkg != "" {
		encoded, _ := json.Marshal(n.pkg)
		size += len(encoded)
		t.Package = n.pkg
	}
	if size > remaining {
		return errAndroidUITreeBytes
	}
	t.nodeJSONBytes += size
	t.Nodes = append(t.Nodes, node)
	return nil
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
