package uitree

import (
	"regexp"
	"regexp/syntax"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

type predicateParser struct {
	*selectorParser
	screen Screen
}

func (s Screen) parsePredicate(selector string) (nodeTest, error) {
	return s.predicate(newParser(iosPredicate, selector))
}

func (s Screen) predicate(parser *selectorParser) (nodeTest, error) {
	p := predicateParser{parser, s}
	test, err := p.boolean(p.atom)
	if err != nil {
		return nil, err
	}
	return test, p.done()
}

func (p *predicateParser) atom() (nodeTest, error) {
	if p.is("not") || p.is("(") {
		if err := p.enter(); err != nil {
			return nil, err
		}
		defer func() { p.depth-- }()
		if p.accept("not") {
			test, err := p.atom()
			if err != nil {
				return nil, err
			}
			return func(i int) bool { return !test(i) }, nil
		}
		p.next()
		test, err := p.boolean(p.atom)
		if err != nil {
			return nil, err
		}
		return test, p.expect(")")
	}
	if err := p.take(&p.limits.conditions, "conditions"); err != nil {
		return nil, err
	}
	field := strings.ToLower(p.current.text)
	if p.current.kind != wordToken {
		return nil, p.unexpected("predicate property")
	}
	p.next()
	switch field {
	case "enabled", "visible", "accessible":
		return p.boolComparison(field)
	case "name", "label", "value", "type", "identifier":
		return p.textComparison(field)
	default:
		return nil, invalid("iOS predicate: unsupported property %q", field)
	}
}

func (p *predicateParser) boolComparison(field string) (nodeTest, error) {
	negate := p.accept("!=")
	if !negate && !p.accept("==") {
		return nil, p.unexpected("== or != for " + field)
	}
	var want bool
	switch {
	case p.accept("true"), p.accept("1"):
		want = true
	case p.accept("false"), p.accept("0"):
	default:
		return nil, p.unexpected("boolean true, false, 1 or 0")
	}
	return func(i int) bool {
		e := p.screen.Elements[i]
		var got bool
		switch field {
		case "enabled":
			got = e.Enabled
		case "visible":
			got = e.Visible
		case "accessible":
			got = e.accessible()
		}
		return (got == want) != negate
	}, nil
}

func (p *predicateParser) textComparison(field string) (nodeTest, error) {
	op := strings.ToUpper(p.current.text)
	switch op {
	case "==", "!=", "CONTAINS", "BEGINSWITH", "ENDSWITH", "LIKE", "MATCHES":
		if p.current.kind != wordToken && p.current.kind != symbolToken {
			return nil, p.unexpected("comparison operator")
		}
	default:
		return nil, p.unexpected("comparison operator")
	}
	p.next()
	var insensitive, strip bool
	if p.accept("[") {
		switch {
		case p.accept("c"):
			insensitive = true
		case p.accept("d"):
			strip = true
		case p.accept("cd"):
			insensitive, strip = true, true
		default:
			return nil, p.unexpected("modifier c, d or cd")
		}
		if err := p.expect("]"); err != nil {
			return nil, err
		}
	}
	value, err := p.literal()
	if err != nil {
		return nil, err
	}
	match, err := predicateMatch(op, value, insensitive, strip)
	if err != nil {
		return nil, err
	}
	return func(i int) bool {
		e := p.screen.Elements[i]
		switch field {
		case "name":
			return match(e.Name)
		case "label":
			return match(e.Label)
		case "value":
			return match(e.Value)
		case "type":
			return match(e.Type)
		default:
			return match(e.ID)
		}
	}, nil
}

func predicateMatch(op, value string, insensitive, strip bool) (func(string) bool, error) {
	regex := op == "LIKE" || op == "MATCHES"
	if regex && len(value) > maxRegexpBytes {
		return nil, invalid("regexp exceeds %d bytes", maxRegexpBytes)
	}
	if strip {
		value = removeDiacritics(value)
	}
	if regex {
		var flags syntax.Flags
		if op == "LIKE" {
			flags |= syntax.DotNL
			value = strings.NewReplacer(`\*`, ".*", `\?`, ".").Replace(regexp.QuoteMeta(value))
		}
		if insensitive {
			flags |= syntax.FoldCase
		}
		re, err := wholeRegexpWithFlags(value, flags)
		if err != nil {
			return nil, err
		}
		return func(got string) bool {
			if strip {
				got = removeDiacritics(got)
			}
			return re.MatchString(got)
		}, nil
	}
	normalize := func(value string) string {
		if strip {
			value = removeDiacritics(value)
		}
		if insensitive {
			value = strings.Map(foldCase, value)
		}
		return value
	}
	if insensitive {
		value = strings.Map(foldCase, value)
	}
	return func(got string) bool {
		got = normalize(got)
		switch op {
		case "==":
			return got == value
		case "!=":
			return got != value
		case "CONTAINS":
			return strings.Contains(got, value)
		case "BEGINSWITH":
			return strings.HasPrefix(got, value)
		default:
			return strings.HasSuffix(got, value)
		}
	}, nil
}

func foldCase(r rune) rune {
	minimum := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		minimum = min(minimum, f)
	}
	return minimum
}

func removeDiacritics(value string) string {
	var out strings.Builder
	out.Grow(len(value))
	for _, r := range value {
		if base, ok := diacriticBases[r]; ok {
			out.WriteString(base)
		} else if !unicode.Is(unicode.Mn, r) {
			out.WriteRune(r)
		}
	}
	return out.String()
}

func (s Screen) findClassChain(selector string) ([]int, error) {
	p := newParser(iosChain, selector)
	tree := s.links(false)
	var contexts []int
	if len(s.Elements) != 0 {
		contexts = []int{0}
	}
	for {
		if err := p.take(&p.limits.steps, "steps"); err != nil {
			return nil, err
		}
		desc := false
		tag := "*"
		if p.accept("*") {
			if p.accept("*") {
				if err := p.expect("/"); err != nil {
					return nil, err
				}
				desc = true
			}
		} else {
			tag = ""
		}
		if tag == "" || desc {
			if p.accept("*") {
				tag = "*"
			} else if p.current.kind == wordToken && strings.HasPrefix(p.current.text, xc) && len(p.current.text) > len(xc) {
				tag = p.current.text
				p.next()
			} else {
				return nil, p.unexpected("XCUIElementType or *")
			}
		}
		var filters []nodeFilter
		for p.accept("[") {
			if err := p.take(&p.limits.predicates, "predicates"); err != nil {
				return nil, err
			}
			f, err := s.classChainFilter(p)
			if err != nil {
				return nil, err
			}
			if err := p.expect("]"); err != nil {
				return nil, err
			}
			filters = append(filters, f)
		}
		if desc {
			contexts = s.classDescendants(tree, contexts, tag, filters)
		} else {
			var result, candidates []int
			for _, root := range contexts {
				candidates = candidates[:0]
				for _, child := range tree.children[root] {
					if tag == "*" || s.Elements[child].Type == tag {
						candidates = append(candidates, child)
					}
				}
				result = append(result, applyFilters(candidates, filters)...)
			}
			contexts = inOrder(result)
		}
		if !p.accept("/") {
			return contexts, p.done()
		}
	}
}

func (s Screen) classDescendants(tree treeLinks, contexts []int, tag string, filters []nodeFilter) []int {
	if len(contexts) == 0 {
		return nil
	}
	// Mark descendants of any context once, even when the contexts overlap.
	covered := make([]bool, len(tree.parent))
	for _, root := range contexts {
		covered[root] = true
	}
	var candidates []int
	for i := range s.Elements {
		if covered[tree.parent[i]] {
			covered[i] = true
			if tag == "*" || s.Elements[i].Type == tag {
				candidates = append(candidates, i)
			}
		}
	}
	firstPosition := slices.IndexFunc(filters, func(f nodeFilter) bool { return f.test == nil })
	if firstPosition < 0 {
		return applyFilters(candidates, filters)
	}

	// A positional filter needs each context's own descendants in traversal
	// order. Index subtree ranges and run the preceding tests once per node.
	starts, sizes := make([]int, len(tree.parent)), make([]int, len(tree.parent))
	pos := 0
	for i := range tree.walk(tree.root) {
		starts[i] = pos
		pos++
	}
	for i := len(s.Elements) - 1; i >= 0; i-- {
		sizes[i]++
		sizes[tree.parent[i]] += sizes[i]
	}
	candidates = applyFilters(candidates, filters[:firstPosition])
	slices.SortFunc(candidates, func(a, b int) int { return starts[a] - starts[b] })
	bound := func(pos int) int {
		return sort.Search(len(candidates), func(i int) bool { return starts[candidates[i]] >= pos })
	}
	var result []int
	for _, root := range contexts {
		nodes := candidates[bound(starts[root]+1):bound(starts[root]+sizes[root])]
		nodes = atPosition(nodes, filters[firstPosition].position)
		if len(nodes) != 0 {
			one := [1]int{nodes[0]}
			result = append(result, applyFilters(one[:], filters[firstPosition+1:])...)
		}
	}
	return inOrder(result)
}

func (s Screen) classChainFilter(p *selectorParser) (nodeFilter, error) {
	if p.current.kind == backtickToken {
		text := p.current.text
		p.next()
		parser := newParser(iosPredicate, text[1:len(text)-1])
		parser.limits = p.limits
		test, err := s.predicate(parser)
		return nodeFilter{test: test}, err
	}
	negative := p.accept("-")
	position, err := p.integer()
	if err != nil {
		return nodeFilter{}, err
	}
	if position == 0 {
		return nodeFilter{}, invalid("iOS class chain: unsupported position %s", strconv.Itoa(position))
	}
	if negative {
		position = -position
	}
	return nodeFilter{position: position}, nil
}
