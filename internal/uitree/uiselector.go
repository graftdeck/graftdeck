package uitree

import (
	"strconv"
	"strings"
)

type uiSelection struct {
	tests    []nodeTest
	instance int
}

func (s Screen) findUiSelector(selector string) ([]int, error) {
	p := newParser(uiAutomator, selector)
	if err := p.expect("new"); err != nil {
		return nil, err
	}
	tree := s.links(false)
	if p.accept("UiScrollable") {
		if err := uiExpect(p, "(", "new"); err != nil {
			return nil, err
		}
		if _, err := s.uiSelection(p, tree.position); err != nil {
			return nil, err
		}
		if err := uiExpect(p, ")", ".", "scrollIntoView", "(", "new"); err != nil {
			return nil, err
		}
		query, err := s.uiSelection(p, tree.position)
		if err != nil {
			return nil, err
		}
		if err := p.expect(")"); err != nil {
			return nil, err
		}
		return s.uiMatches(p, query)
	}
	query, err := s.uiSelection(p, tree.position)
	if err != nil {
		return nil, err
	}
	return s.uiMatches(p, query)
}

func (s Screen) uiMatches(p *selectorParser, q uiSelection) ([]int, error) {
	if err := p.done(); err != nil {
		return nil, err
	}
	var matches []int
	seen := 0
	for i := range s.Elements {
		if !q.matches(i) {
			continue
		}
		if q.instance == seen {
			return []int{i}, nil
		}
		seen++
		if q.instance < 0 {
			matches = append(matches, i)
		}
	}
	return matches, nil
}

func uiExpect(p *selectorParser, tokens ...string) error {
	for _, tok := range tokens {
		if err := p.expect(tok); err != nil {
			return err
		}
	}
	return nil
}

func (q uiSelection) matches(i int) bool {
	for _, test := range q.tests {
		if !test(i) {
			return false
		}
	}
	return true
}

func (s Screen) uiSelection(p *selectorParser, positions []int) (uiSelection, error) {
	q := uiSelection{instance: -1}
	if err := uiExpect(p, "UiSelector", "(", ")"); err != nil {
		return q, err
	}
	for p.accept(".") {
		if err := p.take(&p.limits.predicates, "predicates"); err != nil {
			return q, err
		}
		method := p.current.text
		if p.current.kind != wordToken {
			return q, p.unexpected("UiSelector method")
		}
		p.next()
		if err := p.expect("("); err != nil {
			return q, err
		}
		switch method {
		case "instance", "index":
			value, err := p.integer()
			if err != nil {
				return q, err
			}
			if method == "instance" {
				q.instance = value
			} else {
				q.tests = append(q.tests, func(i int) bool {
					if sibling, err := strconv.Atoi(s.Elements[i].Attrs["sibling"]); err == nil {
						return sibling == value
					}
					return positions[i] == value
				})
			}
		case "clickable", "enabled", "checked", "selected", "scrollable":
			want := p.accept("true")
			if !want && !p.accept("false") {
				return q, p.unexpected("boolean true or false")
			}
			q.tests = append(q.tests, func(i int) bool { return uiBool(s.Elements[i], method) == want })
		case "text", "textContains", "textStartsWith", "textMatches", "description", "descriptionContains",
			"resourceId", "resourceIdMatches", "className", "classNameMatches":
			value, err := p.literal()
			if err != nil {
				return q, err
			}
			match, err := uiStringMatch(method, value)
			if err != nil {
				return q, err
			}
			q.tests = append(q.tests, func(i int) bool { return match(uiString(s.Elements[i], method)) })
		default:
			return q, invalid("UiSelector: unsupported method %q", method)
		}
		if err := p.expect(")"); err != nil {
			return q, err
		}
	}
	return q, nil
}

func uiBool(e Element, method string) bool {
	switch method {
	case "clickable":
		return e.Clickable
	case "enabled":
		return e.Enabled
	case "checked":
		return e.Checked
	case "selected":
		return e.Selected
	default:
		return e.Scrollable
	}
}

func uiString(e Element, method string) string {
	switch method {
	case "text", "textContains", "textStartsWith", "textMatches":
		return e.Text
	case "description", "descriptionContains":
		return e.Label
	case "resourceId", "resourceIdMatches":
		return e.ID
	default:
		return e.Type
	}
}

func uiStringMatch(method, value string) (func(string) bool, error) {
	switch {
	case strings.HasSuffix(method, "Matches"):
		re, err := wholeRegexp(value)
		if err != nil {
			return nil, err
		}
		return re.MatchString, nil
	case strings.HasSuffix(method, "Contains"):
		return func(got string) bool { return strings.Contains(got, value) }, nil
	case strings.HasSuffix(method, "StartsWith"):
		return func(got string) bool { return strings.HasPrefix(got, value) }, nil
	default:
		return func(got string) bool { return got == value }, nil
	}
}
