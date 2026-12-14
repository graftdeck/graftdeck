package uitree

import (
	"fmt"
	"strconv"
	"strings"
)

type Locator struct{ Tool, Strategy, Value string }

func (s Screen) Locators(i int) []Locator {
	if i < 0 || i >= len(s.Elements) {
		return nil
	}
	e := s.Elements[i]
	var locators []Locator
	offer := func(tool, strategy, value, findStrategy, selector string) bool {
		found, err := s.Find(findStrategy, selector)
		if err != nil || len(found) != 1 || found[0] != i {
			return false
		}
		locators = append(locators, Locator{tool, strategy, value})
		return true
	}
	appium := func(strategy, selector string) bool {
		return offer("Appium", strategy, selector, strategy, selector)
	}
	addXPath := func(attrs ...sourceAttr) {
		tag := sourceTag(e.Type)
		for _, attr := range attrs {
			if literal, ok := xpathLiteral(attr.value); attr.value != "" && ok {
				if appium(xpathStrategy, "//"+tag+"[@"+attr.name+"="+literal+"]") {
					return
				}
			}
		}
		appium(xpathStrategy, s.positionalXPath(i))
	}
	switch s.Platform {
	case ios:
		if e.Name != "" {
			appium(accessibilityID, e.Name)
		}
		if (e.Label == "" || !appium(iosPredicate, comparison("label", e.Label))) && e.Name != "" {
			appium(iosPredicate, comparison("name", e.Name))
		}
		if e.Name != "" {
			test := strings.ReplaceAll(comparison("name", e.Name), "`", `\u0060`)
			appium(iosChain, "**/"+e.Type+"[`"+test+"`]")
		}
		addXPath(sourceAttr{"name", e.Name})
		if collection := xcuiCollections[e.Type]; collection != "" && e.Name != "" {
			value := "app." + collection + "[" + quoteValue(e.Name, true) + "]"
			test := comparison("type", e.Type) + " AND (" + comparison("name", e.Name) + " OR " + comparison("label", e.Name) + ")"
			offer("XCUITest", "query", value, iosPredicate, test)
		}
		if e.ID != "" {
			offer("Maestro", "tapOn", "tapOn:\n    id: "+quoteValue(e.ID, false), "id", e.ID)
		} else if e.Label != "" {
			offer("Maestro", "tapOn", "tapOn: "+quoteValue(e.Label, false), iosPredicate, comparison("label", e.Label))
		}
	case android:
		if e.ID != "" {
			appium("id", e.ID)
		}
		if e.Label != "" {
			appium(accessibilityID, e.Label)
		}
		if e.ID != "" {
			appium(uiAutomator, "new UiSelector().resourceId("+quoteValue(e.ID, false)+")")
		} else if e.Text != "" {
			appium(uiAutomator, "new UiSelector().text("+quoteValue(e.Text, false)+")")
		}
		addXPath(sourceAttr{"resource-id", e.ID}, sourceAttr{"content-desc", e.Label}, sourceAttr{"text", e.Text})
		pkg, id, hasPackage := strings.Cut(e.ID, ":id/")
		hasPackage = hasPackage && pkg != "" && id != ""
		if hasPackage && pkg == s.App && javaIdentifier(id) {
			offer("Espresso", "withId", "onView(withId(R.id."+id+"))", "id", e.ID)
		} else if e.Text != "" {
			offer("Espresso", "withText", "onView(withText("+quoteValue(e.Text, false)+"))", "name", e.Text)
		}
		if hasPackage {
			offer("UiAutomator", "By.res", "By.res("+quoteValue(pkg, false)+", "+quoteValue(id, false)+")", "id", e.ID)
		} else if e.Text != "" {
			offer("UiAutomator", "By.text", "By.text("+quoteValue(e.Text, false)+")", "name", e.Text)
		}
		if e.ID != "" {
			if !hasPackage {
				id = e.ID
			}
			offer("Maestro", "tapOn", "tapOn:\n    id: "+quoteValue(id, false), "id", id)
		} else if e.Text != "" {
			offer("Maestro", "tapOn", "tapOn: "+quoteValue(e.Text, false), "name", e.Text)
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

func (s Screen) positionalXPath(i int) string {
	tree := s.source()
	var steps []string
	for i != tree.root {
		tag := tree.nodes[i].tag
		pos := 1
		for _, sibling := range tree.children[tree.parent[i]][:tree.position[i]] {
			if tree.nodes[sibling].tag == tag {
				pos++
			}
		}
		steps = append(steps, tag+"["+strconv.Itoa(pos)+"]")
		i = tree.parent[i]
	}
	var path strings.Builder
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
