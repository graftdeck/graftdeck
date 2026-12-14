package uitree

import (
	"errors"
	"fmt"
	"regexp"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

var ErrInvalidSelector = errors.New("invalid selector")

const (
	accessibilityID  = "accessibility id"
	xpathStrategy    = "xpath"
	iosPredicate     = "-ios predicate string"
	iosChain         = "-ios class chain"
	uiAutomator      = "-android uiautomator"
	maxSelectorBytes = 4 << 10
	maxSelectorParts = 64
	maxRegexpBytes   = 256
	maxCountedRepeat = 64
)

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidSelector, fmt.Sprintf(format, args...))
}

func (s Screen) Find(strategy, selector string) ([]int, error) {
	if len(selector) > maxSelectorBytes {
		return nil, invalid("selector exceeds %d bytes", maxSelectorBytes)
	}
	switch strategy {
	case xpathStrategy:
		return s.findXPath(selector)
	case iosPredicate:
		if s.Platform == ios {
			match, err := s.parsePredicate(selector)
			if err != nil {
				return nil, err
			}
			return s.matchElements(match), nil
		}
	case iosChain:
		if s.Platform == ios {
			return s.findClassChain(selector)
		}
	case uiAutomator:
		if s.Platform == android {
			return s.findUiSelector(selector)
		}
	case accessibilityID:
		return s.matchElements(func(i int) bool {
			e := s.Elements[i]
			return s.Platform == ios && e.Name == selector || e.Label == selector
		}), nil
	case "id":
		return s.matchElements(func(i int) bool {
			e := s.Elements[i]
			return e.ID == selector || s.Platform == android && strings.HasSuffix(e.ID, ":id/"+selector)
		}), nil
	case "name":
		return s.matchElements(func(i int) bool {
			e := s.Elements[i]
			if s.Platform == android {
				return e.Text == selector
			}
			return e.Name == selector
		}), nil
	case "class name":
		return s.matchElements(func(i int) bool { return s.Elements[i].Type == selector }), nil
	default:
		return nil, invalid("unsupported strategy %q", strategy)
	}
	return nil, invalid("strategy %q is unsupported on %s", strategy, s.Platform)
}

type nodeTest func(int) bool

func (s Screen) matchElements(test nodeTest) []int {
	var matches []int
	for i := range s.Elements {
		if test(i) {
			matches = append(matches, i)
		}
	}
	return matches
}

func inOrder(nodes []int) []int {
	slices.Sort(nodes)
	return slices.Compact(nodes)
}

func atPosition(nodes []int, position int) []int {
	if position < 0 && position >= -len(nodes) {
		return nodes[len(nodes)+position : len(nodes)+position+1]
	}
	if position > 0 && position <= len(nodes) {
		return nodes[position-1 : position]
	}
	return nil
}

func wholeRegexp(pattern string) (*regexp.Regexp, error) {
	return wholeRegexpWithFlags(pattern, 0)
}

func wholeRegexpWithFlags(pattern string, flags syntax.Flags) (*regexp.Regexp, error) {
	if len(pattern) > maxRegexpBytes {
		return nil, invalid("regexp exceeds %d bytes", maxRegexpBytes)
	}
	parsed, err := syntax.Parse(pattern, syntax.Perl|flags)
	if err != nil {
		return nil, invalid("unsupported or invalid regexp %q: %v", pattern, err)
	}
	if err := checkRepeats(parsed, false, false); err != nil {
		return nil, err
	}
	re, err := regexp.Compile(`\A(?:` + parsed.String() + `)\z`)
	if err != nil {
		return nil, invalid("unsupported or invalid regexp %q: %v", pattern, err)
	}
	return re, nil
}

func checkRepeats(re *syntax.Regexp, repeated, counted bool) error {
	switch re.Op {
	case syntax.OpRepeat:
		if re.Min > maxCountedRepeat || re.Max > maxCountedRepeat {
			return invalid("regexp counted repeat exceeds %d", maxCountedRepeat)
		}
		if repeated {
			return invalid("regexp has nested counted repeats")
		}
		counted, repeated = true, true
	case syntax.OpStar, syntax.OpPlus, syntax.OpQuest:
		if counted {
			return invalid("regexp has nested counted repeats")
		}
		repeated = true
	}
	for _, sub := range re.Sub {
		if err := checkRepeats(sub, repeated, counted); err != nil {
			return err
		}
	}
	return nil
}

type tokenKind uint8

const (
	endToken tokenKind = iota
	wordToken
	symbolToken
	stringToken
	backtickToken
	badToken
)

type token struct {
	kind tokenKind
	text string
}

type selectorParser struct {
	input   string
	label   string
	current token
	depth   int
	limits  *selectorLimits
}

type selectorLimits struct {
	steps, predicates, conditions, unionBranches int
}

func newParser(label, input string) *selectorParser {
	p := &selectorParser{input: input, label: label, limits: &selectorLimits{unionBranches: 1}}
	p.next()
	return p
}

func (p *selectorParser) next() {
	p.input = strings.TrimLeftFunc(p.input, unicode.IsSpace)
	p.current = token{}
	if p.input == "" {
		return
	}
	i, kind := 1, symbolToken
	switch first := p.input[0]; first {
	case '"', '\'', '`':
		kind = badToken
		var quote byte
		for i < len(p.input) {
			ch := p.input[i]
			i++
			if quote != 0 {
				if ch == '\\' && i < len(p.input) {
					i++
				} else if ch == quote {
					quote = 0
				}
				continue
			}
			if first == '`' && (ch == '"' || ch == '\'') {
				quote = ch
				continue
			}
			if ch == first {
				kind = stringToken
				if first == '`' {
					kind = backtickToken
				}
				break
			}
			if ch == '\\' && first != '`' && p.label != xpathStrategy && i < len(p.input) {
				i++
			}
		}
	case '/', '=', '!':
		if i < len(p.input) && (first == '/' && p.input[i] == '/' || first != '/' && p.input[i] == '=') {
			i++
		}
	case '.':
		if p.label == xpathStrategy && i < len(p.input) && p.input[i] == '.' {
			i++
		}
	default:
		r, size := utf8.DecodeRuneInString(p.input)
		if nameStart(r) || asciiDigit(r) {
			kind, i = wordToken, size
			for i < len(p.input) {
				r, size = utf8.DecodeRuneInString(p.input[i:])
				if !nameStart(r) && !asciiDigit(r) && !unicode.IsMark(r) &&
					!(p.label == xpathStrategy && (r == '.' || r == '-')) {
					break
				}
				i += size
			}
		}
	}
	p.current = token{kind, p.input[:i]}
	p.input = p.input[i:]
}

func nameStart(r rune) bool  { return r == '_' || unicode.IsLetter(r) }
func asciiDigit(r rune) bool { return '0' <= r && r <= '9' }

func (p *selectorParser) is(value string) bool {
	t := p.current
	if t.kind != wordToken && t.kind != symbolToken {
		return false
	}
	if p.label == iosPredicate && t.kind == wordToken {
		return strings.EqualFold(t.text, value)
	}
	return t.text == value
}

func (p *selectorParser) accept(value string) bool {
	if !p.is(value) {
		return false
	}
	p.next()
	return true
}

func (p *selectorParser) expect(value string) error {
	if !p.accept(value) {
		return p.unexpected(value)
	}
	return nil
}

func (p *selectorParser) unexpected(want string) error {
	if p.current.kind == endToken {
		return invalid("%s: expected %s at end of selector", p.label, want)
	}
	return invalid("%s: unsupported or unexpected %q, expected %s", p.label, p.current.text, want)
}

func (p *selectorParser) done() error {
	if p.current.kind != endToken {
		return p.unexpected("end of selector")
	}
	return nil
}

func (p *selectorParser) enter() error {
	if p.depth >= maxSelectorParts {
		return invalid("%s: unsupported nesting depth above %d", p.label, maxSelectorParts)
	}
	p.depth++
	return nil
}

func (p *selectorParser) take(count *int, part string) error {
	if *count >= maxSelectorParts {
		return invalid("%s exceeds %d %s", p.label, maxSelectorParts, part)
	}
	(*count)++
	return nil
}

func (p *selectorParser) literal() (string, error) {
	t := p.current
	if t.kind != stringToken || p.label == uiAutomator && t.text[0] != '"' {
		return "", p.unexpected("quoted string")
	}
	p.next()
	body := t.text[1 : len(t.text)-1]
	if p.label == xpathStrategy || !strings.ContainsRune(body, '\\') {
		return body, nil
	}
	var out strings.Builder
	for len(body) != 0 {
		if body[0] != '\\' {
			out.WriteByte(body[0])
			body = body[1:]
			continue
		}
		if strings.HasPrefix(body, `\u`) {
			r, rest, ok := unicodeEscape(body)
			if !ok {
				return "", invalid("%s: unsupported Unicode escape in %s", p.label, t.text)
			}
			out.WriteRune(r)
			body = rest
			continue
		}
		// Java accepts an escaped apostrophe in a string literal.
		if p.label == uiAutomator && strings.HasPrefix(body, `\'`) {
			out.WriteByte(39)
			body = body[2:]
			continue
		}
		r, multibyte, rest, err := strconv.UnquoteChar(body, t.text[0])
		if err != nil {
			return "", invalid("%s: unsupported string escape in %s", p.label, t.text)
		}
		if multibyte {
			out.WriteRune(r)
		} else {
			out.WriteByte(byte(r))
		}
		body = rest
	}
	return out.String(), nil
}

func unicodeEscape(body string) (rune, string, bool) {
	if len(body) < 6 || !strings.HasPrefix(body, `\u`) {
		return 0, "", false
	}
	code, err := strconv.ParseUint(body[2:6], 16, 16)
	if err != nil {
		return 0, "", false
	}
	r, rest := rune(code), body[6:]
	if !utf16.IsSurrogate(r) {
		return r, rest, true
	}
	if r >= 0xdc00 || len(rest) < 6 || !strings.HasPrefix(rest, `\u`) {
		return 0, "", false
	}
	low, err := strconv.ParseUint(rest[2:6], 16, 16)
	if err != nil || low < 0xdc00 || low > 0xdfff {
		return 0, "", false
	}
	return utf16.DecodeRune(r, rune(low)), rest[6:], true
}

func (p *selectorParser) integer() (int, error) {
	if p.current.kind != wordToken || !asciiDigit(rune(p.current.text[0])) {
		return 0, p.unexpected("nonnegative integer")
	}
	n, err := strconv.Atoi(p.current.text)
	if err != nil {
		return 0, invalid("%s: unsupported integer %q", p.label, p.current.text)
	}
	p.next()
	return n, nil
}

func (p *selectorParser) boolean(atom func() (nodeTest, error)) (nodeTest, error) {
	first, err := p.conjunction(atom)
	if err != nil || !p.is("or") {
		return first, err
	}
	terms := []nodeTest{first}
	for p.accept("or") {
		term, err := p.conjunction(atom)
		if err != nil {
			return nil, err
		}
		terms = append(terms, term)
	}
	return func(i int) bool { return slices.ContainsFunc(terms, func(test nodeTest) bool { return test(i) }) }, nil
}

func (p *selectorParser) conjunction(atom func() (nodeTest, error)) (nodeTest, error) {
	first, err := atom()
	if err != nil || !p.is("and") {
		return first, err
	}
	terms := []nodeTest{first}
	for p.accept("and") {
		term, err := atom()
		if err != nil {
			return nil, err
		}
		terms = append(terms, term)
	}
	return func(i int) bool { return !slices.ContainsFunc(terms, func(test nodeTest) bool { return !test(i) }) }, nil
}
