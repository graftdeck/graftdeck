package uitree

import (
	"cmp"
	"slices"
	"strings"
)

type xpathParser struct {
	*selectorParser
	tree    sourceTree
	android bool
}

func (s Screen) findXPath(selector string) ([]int, error) {
	p := xpathParser{newParser(xpathStrategy, selector), s.source(), s.Platform == android}
	nodes, err := p.union()
	if err != nil {
		return nil, err
	}
	if err := p.done(); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(nodes, func(i int) bool { return i >= len(s.Elements) }), nil
}

func (p *xpathParser) union() ([]int, error) {
	if err := p.enter(); err != nil {
		return nil, err
	}
	defer func() { p.depth-- }()
	result, err := p.path()
	if err != nil || !p.accept("|") {
		return result, err
	}
	seen := make([]bool, len(p.tree.nodes))
	for _, i := range result {
		seen[i] = true
	}
	for {
		if err := p.take(&p.limits.unionBranches, "union branches"); err != nil {
			return nil, err
		}
		nodes, err := p.path()
		if err != nil {
			return nil, err
		}
		for _, i := range nodes {
			if !seen[i] {
				seen[i] = true
				result = append(result, i)
			}
		}
		if !p.accept("|") {
			return p.order(result), nil
		}
	}
}

func (p *xpathParser) path() ([]int, error) {
	contexts := []int{p.tree.root}
	desc := false
	switch {
	case p.accept("("):
		nodes, err := p.union()
		if err != nil {
			return nil, err
		}
		if err := p.expect(")"); err != nil {
			return nil, err
		}
		filters, err := p.filters()
		if err != nil {
			return nil, err
		}
		contexts = applyFilters(nodes, filters)
		desc = p.accept("//")
		if !desc && !p.accept("/") {
			return contexts, nil
		}
	case p.accept("//"):
		desc = true
	case p.accept("/"):
		if p.current.kind == endToken || p.is(")") || p.is("|") {
			return contexts, nil
		}
	}
	for {
		if err := p.take(&p.limits.steps, "steps"); err != nil {
			return nil, err
		}
		step := p.current.text
		switch {
		case p.accept("*"), p.accept("."), p.accept(".."):
		case p.current.kind == wordToken && !asciiDigit(rune(step[0])):
			p.next()
			if p.is("(") || p.is(":") {
				return nil, invalid("xpath: unsupported node test or axis %q", step+p.current.text)
			}
		default:
			return nil, p.unexpected("element name, *, . or ..")
		}
		filters, err := p.filters()
		if err != nil {
			return nil, err
		}
		contexts = p.step(contexts, desc, step, filters)
		desc = p.accept("//")
		if !desc && !p.accept("/") {
			return contexts, nil
		}
	}
}

type nodeFilter struct {
	test     nodeTest
	position int
}

func applyFilters(nodes []int, filters []nodeFilter) []int {
	for _, f := range filters {
		if f.test == nil {
			nodes = atPosition(nodes, f.position)
		} else {
			nodes = slices.DeleteFunc(nodes, func(i int) bool { return !f.test(i) })
		}
	}
	return nodes
}

func (p *xpathParser) step(contexts []int, desc bool, step string, filters []nodeFilter) []int {
	var result []int
	var candidates []int
	visit := func(i int) {
		candidates = candidates[:0]
		switch step {
		case ".":
			candidates = append(candidates, i)
		case "..":
			if parent := p.tree.parent[i]; parent >= 0 {
				candidates = append(candidates, parent)
			}
		default:
			for _, child := range p.tree.children[i] {
				if step == "*" || step == p.tree.nodes[child].tag {
					candidates = append(candidates, child)
				}
			}
		}
		result = append(result, applyFilters(candidates, filters)...)
	}
	if desc {
		// XPath expands // as descendant-or-self followed by the next step.
		seen := make([]bool, len(p.tree.nodes))
		for _, i := range contexts {
			if !seen[i] {
				for j := range p.tree.walk(i) {
					if !seen[j] {
						seen[j] = true
						visit(j)
					}
				}
			}
		}
	} else {
		for _, i := range contexts {
			visit(i)
		}
	}
	return p.order(result)
}

func (p *xpathParser) order(nodes []int) []int {
	firstVirtual := p.tree.root
	if p.android {
		firstVirtual--
	}
	order := func(i int) int {
		if i >= firstVirtual {
			return -i - 1
		}
		return i
	}
	slices.SortFunc(nodes, func(a, b int) int { return cmp.Compare(order(a), order(b)) })
	return slices.Compact(nodes)
}

func (p *xpathParser) filters() ([]nodeFilter, error) {
	var filters []nodeFilter
	for p.accept("[") {
		if err := p.take(&p.limits.predicates, "predicates"); err != nil {
			return nil, err
		}
		var filter nodeFilter
		var err error
		switch {
		case p.current.kind == wordToken && asciiDigit(rune(p.current.text[0])):
			filter.position, err = p.integer()
		case p.accept("last"):
			if err = p.expect("("); err == nil {
				err = p.expect(")")
			}
			filter.position = -1
		default:
			filter.test, err = p.boolean(p.atom)
		}
		if err != nil {
			return nil, err
		}
		if err := p.expect("]"); err != nil {
			return nil, err
		}
		filters = append(filters, filter)
	}
	return filters, nil
}

func (p *xpathParser) atom() (nodeTest, error) {
	negate := p.accept("not")
	if negate || p.is("(") {
		if err := p.expect("("); err != nil {
			return nil, err
		}
		if err := p.enter(); err != nil {
			return nil, err
		}
		defer func() { p.depth-- }()
		test, err := p.boolean(p.atom)
		if err != nil {
			return nil, err
		}
		if err := p.expect(")"); err != nil {
			return nil, err
		}
		if negate {
			return func(i int) bool { return !test(i) }, nil
		}
		return test, nil
	}
	if err := p.take(&p.limits.conditions, "conditions"); err != nil {
		return nil, err
	}
	if p.is("contains") || p.is("starts-with") {
		fn := p.current.text
		p.next()
		if err := p.expect("("); err != nil {
			return nil, err
		}
		attr, err := p.attribute()
		if err != nil {
			return nil, err
		}
		if err := p.expect(","); err != nil {
			return nil, err
		}
		value, err := p.literal()
		if err != nil {
			return nil, err
		}
		if err := p.expect(")"); err != nil {
			return nil, err
		}
		match := strings.Contains
		if fn == "starts-with" {
			match = strings.HasPrefix
		}
		return func(i int) bool {
			got, _ := p.attr(i, attr)
			return match(got, value)
		}, nil
	}
	attr, err := p.attribute()
	if err != nil {
		return nil, err
	}
	if p.accept("=") {
		value, err := p.literal()
		if err != nil {
			return nil, err
		}
		return func(i int) bool {
			got, ok := p.attr(i, attr)
			return ok && got == value
		}, nil
	}
	return func(i int) bool { _, ok := p.attr(i, attr); return ok }, nil
}

func (p *xpathParser) attribute() (string, error) {
	if p.accept("@") && p.current.kind == wordToken && !asciiDigit(rune(p.current.text[0])) {
		attr := p.current.text
		p.next()
		return attr, nil
	}
	if p.accept("text") {
		if err := p.expect("("); err != nil {
			return "", err
		}
		return "text()", p.expect(")")
	}
	return "", p.unexpected("@attribute or text()")
}

func (p *xpathParser) attr(node int, name string) (string, bool) {
	if name == "text()" && p.android {
		name = "text"
	}
	return p.tree.nodes[node].attr(name)
}
