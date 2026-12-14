package uitree

import (
	"bytes"
	"encoding/xml"
	"errors"
	"iter"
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

func (t treeLinks) walk(node int) iter.Seq[int] {
	return func(yield func(int) bool) {
		pending := []int{node}
		for len(pending) != 0 {
			i := pending[len(pending)-1]
			pending = pending[:len(pending)-1]
			if !yield(i) {
				return
			}
			children := t.children[i]
			for j := len(children) - 1; j >= 0; j-- {
				pending = append(pending, children[j])
			}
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
	for i := 0; i < t.root; i++ {
		t.nodes[i] = s.sourceNode(i, t.position[i])
	}
	return t
}

func (s Screen) sourceNode(i, position int) sourceNode {
	if i == len(s.Elements) {
		return sourceNode{"hierarchy", []sourceAttr{
			{"index", "0"}, {"class", "hierarchy"}, {"rotation", strconv.Itoa(s.rotation)},
			{"width", coord(s.Width)}, {"height", coord(s.Height)},
		}}
	}
	e := s.Elements[i]
	tag, index := sourceTag(e.Type), strconv.Itoa(position)
	if s.Platform == android {
		return sourceNode{tag, e.androidAttrs(index)}
	}
	return sourceNode{tag, e.iosAttrs(index)}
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
			return sourceValue(attr.value), true
		}
	}
	return "", false
}

func sourceValue(value string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\t' && r != '\n' && r != '\r' || r == 0xfffe || r == 0xffff {
			return utf8.RuneError
		}
		return r
	}, value)
}

const (
	maxSourceBytes  = 2 << 20
	maxSourceIndent = 64
	sourceTruncated = "<!-- Page source truncated -->\n"
)

func (s Screen) PageSource() string {
	tree := s.links(s.Platform == android)
	var out sourceOutput
	out.WriteString(xml.Header)
	type ancestor struct {
		index int
		tag   string
	}
	var open []ancestor
	// Reserve room for the truncation marker and every open closing tag.
	reserved := len(sourceTruncated)
	closeNode := func() {
		end := open[len(open)-1]
		open = open[:len(open)-1]
		indent := min(len(open), maxSourceIndent) * 2
		reserved -= indent + len(end.tag) + len("</>\n")
		out.WriteString(strings.Repeat(" ", indent))
		out.WriteString("</" + end.tag + ">\n")
	}
	for i := range tree.walk(tree.root) {
		if i == tree.root {
			continue
		}
		for len(open) != 0 && open[len(open)-1].index != tree.parent[i] {
			closeNode()
		}
		node := s.sourceNode(i, tree.position[i])
		indent := min(len(open), maxSourceIndent) * 2
		leaf := len(tree.children[i]) == 0
		endSize := 0
		if !leaf {
			endSize = indent + len(node.tag) + len("</>\n")
		}
		start := out.Len()
		out.limit = maxSourceBytes - reserved - endSize
		if !out.start(node, indent, leaf) {
			out.Truncate(start)
			out.WriteString(sourceTruncated)
			if start == len(xml.Header) {
				out.WriteString("<truncated/>\n")
			}
			break
		}
		if !leaf {
			open = append(open, ancestor{i, node.tag})
			reserved += endSize
		}
	}
	for len(open) != 0 {
		closeNode()
	}
	return out.String()
}

type sourceOutput struct {
	bytes.Buffer
	limit int
}

var errSourceLimit = errors.New("page source size limit")

func (out *sourceOutput) Write(p []byte) (int, error) {
	if len(p) > out.limit-out.Len() {
		return 0, errSourceLimit
	}
	return out.Buffer.Write(p)
}

func (out *sourceOutput) start(node sourceNode, indent int, leaf bool) bool {
	if indent+len(node.tag)+len("< />\n") > out.limit-out.Len() {
		return false
	}
	out.WriteString(strings.Repeat(" ", indent))
	out.WriteByte('<')
	out.WriteString(node.tag)
	for _, attr := range node.attrs {
		if len(attr.name)+len(attr.value)+len(` =""`)+len("/>\n") > out.limit-out.Len() {
			return false
		}
		out.WriteByte(' ')
		out.WriteString(attr.name)
		out.WriteString(`="`)
		if err := xml.EscapeText(out, []byte(attr.value)); err != nil || out.limit-out.Len() < len("\"/>\n") {
			return false
		}
		out.WriteByte('"')
	}
	if leaf {
		out.WriteByte('/')
	}
	out.WriteString(">\n")
	return true
}
