package uitree

import (
	"fmt"
	"strconv"
	"strings"
)

// Locator is one ready-to-paste way to find an element. Its JSON names are the panel's (inspector.js reads tool,
// strategy and value; without tags they went out capitalized and the Inspect tab showed empty locators, found in a
// browser on the Windows test PC, 15 Dec 2026).
type Locator struct {
	Tool     string `json:"tool"`
	Strategy string `json:"strategy"`
	Value    string `json:"value"`
}

const (
	idPrefix       = ":id/"
	noLocatorMatch = -2
)

type locatorKey struct{ field, tag, value string }

// LocatorIndex records the exact matches used by the generated selectors.
// Build it once for a screen and reuse it for each element.
type LocatorIndex struct {
	screen Screen
	unique map[locatorKey]int
	tree   treeLinks
	tags   []string
	ranks  []int
}

func (s Screen) LocatorIndex() LocatorIndex {
	tree := s.links(s.Platform == android)
	index := LocatorIndex{s, make(map[locatorKey]int), tree, make([]string, tree.root), make([]int, tree.root)}
	add := func(i int, key locatorKey) {
		if key.value == "" || len(key.value) > maxSelectorBytes {
			return
		}
		if previous, ok := index.unique[key]; ok && previous != i && previous != noLocatorMatch {
			i = -1
		}
		index.unique[key] = i
	}
	addID := func(i int, value string) {
		key := locatorKey{"android id", "", value}
		if _, needed := index.unique[key]; needed {
			add(i, key)
		}
	}
	if s.Platform == android {
		for _, e := range s.Elements {
			_, short, _ := strings.Cut(e.ID, idPrefix)
			for _, id := range []string{e.ID, short} {
				if id != "" && len(id) <= maxSelectorBytes {
					index.unique[locatorKey{"android id", "", id}] = noLocatorMatch
				}
			}
		}
	}
	belowApp := make([]bool, len(tree.parent))
	type siblingGroup struct {
		parent int
		tag    string
	}
	groups := make(map[siblingGroup]int)
	for i := range index.tags {
		parent := tree.parent[i]
		node := s.sourceNode(i, tree.position[i])
		index.tags[i] = node.tag
		group := siblingGroup{parent, node.tag}
		groups[group]++
		index.ranks[i] = groups[group]
		if i == len(s.Elements) {
			continue // The synthetic Android hierarchy has no locator candidates.
		}
		e := s.Elements[i]
		for _, attr := range node.attrs {
			switch attr.name {
			case "name", "resource-id", "content-desc", "text":
				if len(attr.value) <= maxSelectorBytes {
					add(i, locatorKey{"@" + attr.name, node.tag, sourceValue(attr.value)})
				}
			}
		}
		add(i, locatorKey{"id", "", e.ID})
		add(i, locatorKey{"accessibility", "", e.Label})
		if s.Platform == ios {
			belowApp[i] = parent == 0 || belowApp[parent]
			add(i, locatorKey{"accessibility", "", e.Name})
			add(i, locatorKey{"name", "", e.Name})
			add(i, locatorKey{"label", "", e.Label})
			add(i, locatorKey{"xcuitest", e.Type, e.Name})
			add(i, locatorKey{"xcuitest", e.Type, e.Label})
			if belowApp[i] {
				add(i, locatorKey{"class chain", e.Type, e.Name})
			}
		} else if s.Platform == android {
			add(i, locatorKey{"text", "", e.Text})
			addID(i, e.ID)
			// Find accepts a full ID or a suffix after any :id/ separator.
			tail := e.ID[max(0, len(e.ID)-maxSelectorBytes-len(idPrefix)):]
			for {
				_, suffix, found := strings.Cut(tail, idPrefix)
				if !found {
					break
				}
				addID(i, suffix)
				tail = suffix
			}
		}
	}
	return index
}

func (s Screen) Locators(i int) []Locator {
	if i < 0 || i >= len(s.Elements) {
		return nil
	}
	return s.LocatorIndex().Locators(i)
}

func (index LocatorIndex) Locators(i int) []Locator {
	if i < 0 || i >= len(index.screen.Elements) {
		return nil
	}
	e := index.screen.Elements[i]
	// All generated selectors need to fit the selector budget, even when
	// the original text is too large to quote into a selector.
	for _, value := range []*string{&e.Name, &e.Label, &e.ID, &e.Text} {
		if len(*value) > maxSelectorBytes {
			*value = ""
		}
	}
	var locators []Locator
	offer := func(tool, strategy, value, selector string, key locatorKey) bool {
		if found, ok := index.unique[key]; !ok || found != i || len(selector) > maxSelectorBytes {
			return false
		}
		locators = append(locators, Locator{tool, strategy, value})
		return true
	}
	appium := func(strategy, selector string, key locatorKey) bool {
		return offer("Appium", strategy, selector, selector, key)
	}
	addXPath := func(attrs ...sourceAttr) {
		tag := index.tags[i]
		if len(tag) > maxSelectorBytes {
			return
		}
		for _, attr := range attrs {
			if literal, ok := xpathLiteral(attr.value); attr.value != "" && ok {
				if appium(xpathStrategy, "//"+tag+"[@"+attr.name+"="+literal+"]", locatorKey{"@" + attr.name, tag, attr.value}) {
					return
				}
			}
		}
		if path := index.positionalXPath(i); path != "" {
			locators = append(locators, Locator{"Appium", xpathStrategy, path})
		}
	}
	switch index.screen.Platform {
	case ios:
		if e.Name != "" {
			appium(accessibilityID, e.Name, locatorKey{"accessibility", "", e.Name})
		}
		if (e.Label == "" || !appium(iosPredicate, comparison("label", e.Label), locatorKey{"label", "", e.Label})) && e.Name != "" {
			appium(iosPredicate, comparison("name", e.Name), locatorKey{"name", "", e.Name})
		}
		if e.Name != "" {
			test := strings.ReplaceAll(comparison("name", e.Name), "`", `\u0060`)
			appium(iosChain, "**/"+e.Type+"[`"+test+"`]", locatorKey{"class chain", e.Type, e.Name})
		}
		addXPath(sourceAttr{"name", e.Name})
		if collection := xcuiCollections[e.Type]; collection != "" && e.Name != "" {
			value := "app." + collection + "[" + quoteValue(e.Name, true) + "]"
			test := comparison("type", e.Type) + " AND (" + comparison("name", e.Name) + " OR " + comparison("label", e.Name) + ")"
			offer("XCUITest", "query", value, test, locatorKey{"xcuitest", e.Type, e.Name})
		}
		if e.ID != "" {
			offer("Maestro", "tapOn", "tapOn:\n    id: "+quoteValue(e.ID, false), e.ID, locatorKey{"id", "", e.ID})
		} else if e.Label != "" {
			offer("Maestro", "tapOn", "tapOn: "+quoteValue(e.Label, false), comparison("label", e.Label), locatorKey{"label", "", e.Label})
		}
	case android:
		if e.ID != "" {
			appium("id", e.ID, locatorKey{"android id", "", e.ID})
		}
		if e.Label != "" {
			appium(accessibilityID, e.Label, locatorKey{"accessibility", "", e.Label})
		}
		if e.ID != "" {
			appium(uiAutomator, "new UiSelector().resourceId("+quoteValue(e.ID, false)+")", locatorKey{"id", "", e.ID})
		} else if e.Text != "" {
			appium(uiAutomator, "new UiSelector().text("+quoteValue(e.Text, false)+")", locatorKey{"text", "", e.Text})
		}
		addXPath(sourceAttr{"resource-id", e.ID}, sourceAttr{"content-desc", e.Label}, sourceAttr{"text", e.Text})
		pkg, id, hasPackage := strings.Cut(e.ID, idPrefix)
		hasPackage = hasPackage && pkg != "" && id != ""
		idKey := locatorKey{"android id", "", e.ID}
		textKey := locatorKey{"text", "", e.Text}
		if hasPackage && pkg == index.screen.App && javaIdentifier(id) {
			offer("Espresso", "withId", "onView(withId(R.id."+id+"))", e.ID, idKey)
		} else if e.Text != "" {
			offer("Espresso", "withText", "onView(withText("+quoteValue(e.Text, false)+"))", e.Text, textKey)
		}
		if hasPackage {
			offer("UiAutomator", "By.res", "By.res("+quoteValue(pkg, false)+", "+quoteValue(id, false)+")", e.ID, idKey)
		} else if e.Text != "" {
			offer("UiAutomator", "By.text", "By.text("+quoteValue(e.Text, false)+")", e.Text, textKey)
		}
		if e.ID != "" {
			if !hasPackage {
				id = e.ID
			}
			offer("Maestro", "tapOn", "tapOn:\n    id: "+quoteValue(id, false), id, locatorKey{"android id", "", id})
		} else if e.Text != "" {
			offer("Maestro", "tapOn", "tapOn: "+quoteValue(e.Text, false), e.Text, textKey)
		}
	}
	return locators
}

var xcuiCollections = map[string]string{
	xc + "Button": "buttons", xc + "StaticText": "staticTexts", xc + "TextField": "textFields",
	xc + "SecureTextField": "secureTextFields", xc + "SearchField": "searchFields", xc + "Switch": "switches",
	xc + "Slider": "sliders", xc + "Image": "images", xc + "Link": "links", xc + "Cell": "cells",
	xc + "TabBar": "tabBars", xc + "Key": "keys", xc + "Icon": "icons", xc + "Table": "tables", xc + "Other": "otherElements",
}

func (index LocatorIndex) positionalXPath(i int) string {
	var steps []string
	size := 0
	for i != index.tree.root {
		tag, rank := index.tags[i], strconv.Itoa(index.ranks[i])
		size += len(tag) + len(rank) + len("/[]")
		if len(steps) >= maxSelectorParts || size > maxSelectorBytes {
			return ""
		}
		steps = append(steps, tag+"["+rank+"]")
		i = index.tree.parent[i]
	}
	var path strings.Builder
	path.Grow(size)
	for j := len(steps) - 1; j >= 0; j-- {
		path.WriteByte('/')
		path.WriteString(steps[j])
	}
	return path.String()
}

func xpathLiteral(value string) (string, bool) {
	if !strings.ContainsRune(value, '"') {
		return `"` + value + `"`, true
	}
	if !strings.ContainsRune(value, '\'') {
		return "'" + value + "'", true
	}
	return "", false
}

func javaIdentifier(value string) bool {
	for i, ch := range value {
		if !nameStart(ch) && !(i > 0 && asciiDigit(ch)) {
			return false
		}
	}
	return value != ""
}

func comparison(field, value string) string {
	return field + " == " + quoteValue(value, false)
}

// Swift uses a different Unicode escape from Java, predicates and YAML.
func quoteValue(value string, swift bool) string {
	var out strings.Builder
	out.WriteByte('"')
	for _, r := range value {
		switch r {
		case '\\', '"':
			out.WriteByte('\\')
			out.WriteRune(r)
		case '\n':
			out.WriteString(`\n`)
		case '\r':
			out.WriteString(`\r`)
		case '\t':
			out.WriteString(`\t`)
		default:
			if r < 0x20 || r == 0x7f || r == '\u0085' || r == '\u2028' || r == '\u2029' {
				if swift {
					fmt.Fprintf(&out, `\u{%X}`, r)
				} else {
					fmt.Fprintf(&out, `\u%04X`, r)
				}
			} else {
				out.WriteRune(r)
			}
		}
	}
	out.WriteByte('"')
	return out.String()
}
