package replay

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Screen text as the engines write it. Each element of an x86sim snapshot is one line
// (x86sim tools/launcher/core/src/ax.rs, El::line):
//
//	@e17 button "General" value="On" id=com.apple.settings.general [focused] (201,319)
//
// the label and value quoted with \" escapes and cut at 160 characters with "…", the id unquoted, flags in brackets,
// the centre in points last. Actions name the element they acted on the same way (El::brief, "tapped @e17 button
// "General" at (201,319)", "typed 8 characters into @e5 securefield "Password""), and diffs prefix + - ~.
// Android's snapshot (internal/backend/android_ui.go, androidNodeLine) writes one line per node:
//
//	e123 Button text="OK" content-desc="Confirm" resource-id="app:id/ok" clickable focused editable password bounds=[0,0][10,10]
var (
	iosRef       = regexp.MustCompile(`(?:^|[\s:])(@e\d+) ([A-Za-z][A-Za-z0-9_-]*)`)
	iosPoint     = regexp.MustCompile(`\s*(?:\bat )?\((-?\d+(?:\.\d+)?),(-?\d+(?:\.\d+)?)\)\s*$`)
	iosFlag      = regexp.MustCompile(`\s*\[([^\]]*)\]\s*$`)
	androidLine  = regexp.MustCompile(`^(e\d+) ("(?:[^"\\]|\\.)*"|\S+)(.*)$`)
	androidBound = regexp.MustCompile(`^\[(\d+),(\d+)\]\[(\d+),(\d+)\]$`)
	// x86sim's quote() keeps 160 characters and adds "…" (ax.rs)
	iosLabelCut = 160
)

var fieldRoles = map[string]bool{"textfield": true, "securefield": true, "searchfield": true, "textview": true}

// ParseScreen reads the elements a tool's answer shows (snapshots, an action's next screen, the element it acted on), in
// order. removed lists the refs a diff says are gone.
func ParseScreen(text string) (els []Element, removed []string) {
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimRight(line, "\r")
		if m := androidLine.FindStringSubmatch(line); m != nil {
			if e, ok := parseAndroid(m); ok {
				e.Seen = true
				els = append(els, e)
			}
			continue
		}
		loc := iosRef.FindStringSubmatchIndex(line)
		if loc == nil {
			continue
		}
		ref := line[loc[2]:loc[3]]
		if strings.HasPrefix(strings.TrimSpace(line), "- ") {
			removed = append(removed, ref)
			continue
		}
		e := parseIOS(line[loc[5]:])
		e.Ref, e.Role, e.Seen = ref, line[loc[4]:loc[5]], true
		e.Secure = e.Role == "securefield"
		e.Field = fieldRoles[e.Role]
		els = append(els, e)
	}
	return els, removed
}

func parseIOS(rest string) Element {
	var e Element
	if m := iosPoint.FindStringSubmatchIndex(rest); m != nil {
		x, _ := strconv.ParseFloat(rest[m[2]:m[3]], 64)
		y, _ := strconv.ParseFloat(rest[m[4]:m[5]], 64)
		e.X, e.Y = &x, &y
		rest = rest[:m[0]]
	}
	for {
		m := iosFlag.FindStringSubmatchIndex(rest)
		if m == nil {
			break
		}
		if rest[m[2]:m[3]] == "focused" {
			e.Focused = true
		}
		rest = rest[:m[0]]
	}
	if strings.HasPrefix(rest, ` "`) {
		if label, after, ok := quoted(rest[1:]); ok {
			e.Label, rest = label, after
			if utf8.RuneCountInString(label) == iosLabelCut+1 && strings.HasSuffix(label, "…") {
				e.Label, e.Truncated = strings.TrimSuffix(label, "…"), true
			}
		}
	}
	if v, ok := strings.CutPrefix(rest, " value="); ok {
		if _, after, ok := quoted(v); ok {
			rest = after
		}
	}
	// El::line leaves the id out when it equals the label, so a label alone loses nothing
	if id, ok := strings.CutPrefix(rest, " id="); ok {
		e.ID = strings.TrimSpace(id)
	}
	return e
}

// quoted reads an x86sim quoted string ("a \"b\" c") at the start of s and returns it unescaped and what follows.
func quoted(s string) (string, string, bool) {
	if !strings.HasPrefix(s, `"`) {
		return "", s, false
	}
	var b strings.Builder
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			if i+1 < len(s) {
				i++
				b.WriteByte(s[i])
			}
		case '"':
			return b.String(), s[i+1:], true
		default:
			b.WriteByte(s[i])
		}
	}
	return "", s, false
}

func parseAndroid(m []string) (Element, bool) {
	e := Element{Ref: m[1], Role: m[2]}
	if r, err := strconv.Unquote(m[2]); err == nil {
		e.Role = r
	}
	var text, desc string
	rest := m[3]
	for rest != "" {
		rest = strings.TrimLeft(rest, " ")
		key, after, hasValue := strings.Cut(rest, "=")
		if sp := strings.IndexByte(rest, ' '); !hasValue || sp >= 0 && sp < len(key) {
			// a flag: clickable, focused, editable, password, ...
			word := rest
			if sp >= 0 {
				word, rest = rest[:sp], rest[sp:]
			} else {
				rest = ""
			}
			switch word {
			case "focused":
				e.Focused = true
			case "editable":
				e.Field = true
			case "password":
				e.Secure = true
			}
			continue
		}
		var val string
		if strings.HasPrefix(after, `"`) {
			end := goQuoteEnd(after)
			if end < 0 {
				return Element{}, false
			}
			v, err := strconv.Unquote(after[:end])
			if err != nil {
				return Element{}, false
			}
			val, rest = v, after[end:]
		} else {
			val, rest, _ = strings.Cut(after, " ")
		}
		switch key {
		case "text":
			text = val
		case "content-desc":
			desc = val
		case "resource-id":
			e.ID = val
		case "bounds":
			if b := androidBound.FindStringSubmatch(val); b != nil {
				var n [4]float64
				for i := range n {
					n[i], _ = strconv.ParseFloat(b[i+1], 64)
				}
				x, y := math.Floor((n[0]+n[2])/2), math.Floor((n[1]+n[3])/2)
				e.X, e.Y = &x, &y
			}
		}
	}
	e.Field = e.Field || e.Secure
	// a field's text is what was typed into it (or its hint): it is named by its description and resource-id only
	e.Label = desc
	if !e.Field && text != "" {
		e.Label = text
	}
	return e, true
}

// goQuoteEnd is the index after the closing quote of a Go-quoted string at the start of s (-1: none).
func goQuoteEnd(s string) int {
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '"':
			return i + 1
		}
	}
	return -1
}

// Find picks the element a new screen shows for one recorded before: by identifier, else by label (a cut label by
// its start), the same role first, and of several the nearest to where the recorded one was.
func Find(screen []Element, want Element) *Element {
	var hits []Element
	switch {
	case want.ID != "":
		for _, e := range screen {
			if e.ID == want.ID {
				hits = append(hits, e)
			}
		}
		if len(hits) > 1 && want.Label != "" {
			if same := filter(hits, func(e Element) bool { return e.Label == want.Label }); len(same) > 0 {
				hits = same
			}
		}
	case want.Label != "":
		for _, e := range screen {
			if e.Label == want.Label || want.Truncated && strings.HasPrefix(e.Label, want.Label) {
				hits = append(hits, e)
			}
		}
	}
	if len(hits) > 1 && want.Role != "" {
		if same := filter(hits, func(e Element) bool { return e.Role == want.Role }); len(same) > 0 {
			hits = same
		}
	}
	if len(hits) == 0 {
		return nil
	}
	best := hits[0]
	if want.X != nil && want.Y != nil {
		dist := func(e Element) float64 {
			if e.X == nil || e.Y == nil {
				return math.Inf(1)
			}
			return math.Hypot(*e.X-*want.X, *e.Y-*want.Y)
		}
		for _, e := range hits[1:] {
			if dist(e) < dist(best) {
				best = e
			}
		}
	}
	return &best
}

func filter(l []Element, keep func(Element) bool) []Element {
	var out []Element
	for _, e := range l {
		if keep(e) {
			out = append(out, e)
		}
	}
	return out
}

// TypedField reads what an engine's answer to type says of the field the text went into: secure (a password field)
// and known (the answer says which kind of field it was). x86sim counts the characters typed into a secure field
// instead of repeating them, and quotes the text for any other field (x86sim tools/launcher/core/src/axact.rs, shown()
// and type_into: "typed 8 characters into @e5 securefield "Password"", or with no target the focused field as
// describe_focus names it, "typed 8 characters into UISecureTextField "Password""; typed "hi" into @e9 textfield ...).
// Android names the field a target found (internal/backend/android_tools_ui.go, prepareType: "Input sent into a
// password field", "Input sent into a text field") and answers "Input sent" alone when it did not look.
func TypedField(answer string) (secure, known bool) {
	switch {
	case typedSecure.MatchString(answer), strings.HasPrefix(answer, "Input sent into a password field"):
		return true, true
	case strings.HasPrefix(answer, `typed "`), strings.HasPrefix(answer, "Input sent into a text field"):
		return false, true
	}
	return false, false
}

var typedSecure = regexp.MustCompile(`^typed \d+ characters into `)
