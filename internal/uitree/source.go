package uitree

import (
	"encoding/xml"
	"math"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type sourceAttr struct{ name, value string }

type sourceNode struct {
	tag   string
	attrs []sourceAttr
}

type treeLinks struct {
	root             int
	parent, position []int
	children         [][]int
}

func (s Screen) links(hierarchy bool) treeLinks {
	n := len(s.Elements)
	t := treeLinks{root: n, parent: make([]int, n+1), position: make([]int, n+1), children: make([][]int, n+1)}
	top := t.root
	if hierarchy {
		t.root++
		t.parent = append(t.parent, -1)
		t.position = append(t.position, 0)
		t.children = append(t.children, []int{top})
		t.parent[top] = t.root
	}
	t.parent[t.root] = -1
	for i, e := range s.Elements {
		parent := e.Parent
		if parent < 0 || parent >= i {
			parent = top
		}
		t.parent[i] = parent
		t.position[i] = len(t.children[parent])
		t.children[parent] = append(t.children[parent], i)
	}
	return t
}

func (t treeLinks) visit(node int, visit func(int)) {
	pending := []int{node}
	for len(pending) != 0 {
		i := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		visit(i)
		children := t.children[i]
		for j := len(children) - 1; j >= 0; j-- {
			pending = append(pending, children[j])
		}
	}
}

type sourceTree struct {
	treeLinks
	nodes []sourceNode
}

func (s Screen) source() sourceTree {
	t := sourceTree{treeLinks: s.links(s.Platform == android)}
	t.nodes = make([]sourceNode, t.root+1)
	if s.Platform == android {
		t.nodes[len(s.Elements)] = sourceNode{"hierarchy", []sourceAttr{
			{"index", "0"}, {"class", "hierarchy"}, {"rotation", strconv.Itoa(s.rotation)},
			{"width", coord(s.Width)}, {"height", coord(s.Height)},
		}}
	}
	for i, e := range s.Elements {
		node := sourceNode{tag: sourceTag(e.Type)}
		index := strconv.Itoa(t.position[i])
		if s.Platform == android {
			node.attrs = e.androidAttrs(index)
		} else {
			node.attrs = e.iosAttrs(index)
		}
		t.nodes[i] = node
	}
	return t
}

// Android inner classes can contain a dollar sign, which XML names cannot carry.
func sourceTag(class string) string {
	if class == "" {
		return "node"
	}
	first := true
	return strings.Map(func(r rune) rune {
		valid := nameStart(r) || !first && (asciiDigit(r) || r == '-' || r == '.' || unicode.IsMark(r))
		first = false
		if valid {
			return r
		}
		return '_'
	}, class)
}

func coord(v float64) string {
	v = math.Round(v)
	if v == 0 {
		return "0"
	}
	return strconv.FormatFloat(v, 'f', 0, 64)
}

func (e Element) accessible() bool {
	return e.Type != xc+"Application" && e.Type != xc+"Window"
}

func (e Element) iosAttrs(index string) []sourceAttr {
	attrs := []sourceAttr{{"type", e.Type}}
	for _, attr := range []sourceAttr{{"name", e.Name}, {"label", e.Label}, {"value", e.Value}} {
		if attr.value != "" {
			attrs = append(attrs, attr)
		}
	}
	return append(attrs,
		sourceAttr{"enabled", strconv.FormatBool(e.Enabled)}, sourceAttr{"visible", strconv.FormatBool(e.Visible)},
		sourceAttr{"accessible", strconv.FormatBool(e.accessible())},
		sourceAttr{"x", coord(e.Rect.X)}, sourceAttr{"y", coord(e.Rect.Y)},
		sourceAttr{"width", coord(e.Rect.W)}, sourceAttr{"height", coord(e.Rect.H)},
		sourceAttr{"index", index},
	)
}

func (e Element) androidAttrs(index string) []sourceAttr {
	attrs := []sourceAttr{{"index", index}, {"package", e.Package}, {"class", e.Type}, {"text", e.Text}}
	if e.Label != "" {
		attrs = append(attrs, sourceAttr{"content-desc", e.Label})
	}
	rect := e.Rect
	bounds := "[" + coord(rect.X) + "," + coord(rect.Y) + "][" + coord(rect.X+rect.W) + "," + coord(rect.Y+rect.H) + "]"
	return append(attrs,
		sourceAttr{"resource-id", e.ID},
		sourceAttr{"checkable", strconv.FormatBool(e.Attrs["checkable"] == "true")},
		sourceAttr{"checked", strconv.FormatBool(e.Checked)}, sourceAttr{"clickable", strconv.FormatBool(e.Clickable)},
		sourceAttr{"enabled", strconv.FormatBool(e.Enabled)},
		sourceAttr{"focusable", strconv.FormatBool(e.Attrs["focusable"] == "true")},
		sourceAttr{"focused", strconv.FormatBool(e.Focused)},
		sourceAttr{"long-clickable", strconv.FormatBool(e.Attrs["long_clickable"] == "true")},
		sourceAttr{"password", strconv.FormatBool(e.Password)}, sourceAttr{"scrollable", strconv.FormatBool(e.Scrollable)},
		sourceAttr{"selected", strconv.FormatBool(e.Selected)}, sourceAttr{"bounds", bounds},
		sourceAttr{"displayed", strconv.FormatBool(e.Visible)},
	)
}

func (n sourceNode) attr(key string) (string, bool) {
	for _, attr := range n.attrs {
		if attr.name == key {
			return strings.Map(func(r rune) rune {
				if r < 0x20 && r != '\t' && r != '\n' && r != '\r' || r == 0xfffe || r == 0xffff {
					return utf8.RuneError
				}
				return r
			}, attr.value), true
		}
	}
	return "", false
}

func (s Screen) PageSource() string {
	tree := s.source()
	var out strings.Builder
	out.WriteString(xml.Header)
	// Hold open only the ancestors of the current node.
	var open []int
	tree.visit(tree.root, func(i int) {
		if i == tree.root {
			return
		}
		for len(open) != 0 && open[len(open)-1] != tree.parent[i] {
			writeSourceEnd(&out, tree, open)
			open = open[:len(open)-1]
		}
		node := tree.nodes[i]
		out.WriteString(strings.Repeat("  ", len(open)))
		out.WriteByte('<')
		out.WriteString(node.tag)
		for _, attr := range node.attrs {
			out.WriteByte(' ')
			out.WriteString(attr.name)
			out.WriteString(`="`)
			xml.EscapeText(&out, []byte(attr.value))
			out.WriteByte('"')
		}
		if len(tree.children[i]) == 0 {
			out.WriteString("/>\n")
		} else {
			out.WriteString(">\n")
			open = append(open, i)
		}
	})
	for len(open) != 0 {
		writeSourceEnd(&out, tree, open)
		open = open[:len(open)-1]
	}
	return out.String()
}

func writeSourceEnd(out *strings.Builder, tree sourceTree, open []int) {
	out.WriteString(strings.Repeat("  ", len(open)-1))
	out.WriteString("</")
	out.WriteString(tree.nodes[open[len(open)-1]].tag)
	out.WriteString(">\n")
}
