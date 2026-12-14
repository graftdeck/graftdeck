package webdriver

import (
	"encoding/json"
	"net/http"
	"strings"
)

// findTarget reads a W3C find command's path (/element, /elements, /element/{id}/element(s)): the parent element
// for a find from an element, and whether it finds all matches.
func findTarget(method, path string) (context string, multiple, ok bool) {
	if method != http.MethodPost {
		return "", false, false
	}
	switch path {
	case "/element":
		return "", false, true
	case "/elements":
		return "", true, true
	}
	rest, found := strings.CutPrefix(path, "/element/")
	if !found {
		return "", false, false
	}
	parent, kind, found := strings.Cut(rest, "/")
	if !found || parent == "" || (kind != "element" && kind != "elements") {
		return "", false, false
	}
	return parent, kind == "elements", true
}

// uiautomator2Find turns a W3C find command into the body the UiAutomator2 server reads. Appium's Android drivers
// send {strategy, selector, context, multiple} to /element or /elements, the context being the parent element
// (appium-android-driver build/lib/commands/find.js findElOrEls, appium-uiautomator2-driver
// build/lib/commands/find.js doFindElementOrEls); the server rejects W3C's {using, value}. It answers the inner
// path to use and the new body; ok is false for any other command, which passes through unchanged.
func uiautomator2Find(method, path string, body []byte) (inner string, translated []byte, ok bool) {
	context, multiple, ok := findTarget(method, path)
	if !ok {
		return "", nil, false
	}
	var find struct {
		Using *string `json:"using"`
		Value *string `json:"value"`
	}
	if json.Unmarshal(body, &find) != nil || find.Using == nil || find.Value == nil {
		return "", nil, false // not a W3C find body: let the server answer it
	}
	translated, err := json.Marshal(map[string]any{
		"strategy": *find.Using, "selector": *find.Value, "context": context, "multiple": multiple,
	})
	if err != nil {
		return "", nil, false
	}
	inner = "/element"
	if multiple {
		inner = "/elements"
	}
	return inner, translated, true
}

// wdaFind renames the strategies WebDriverAgent knows under other names, as Appium's XCUITest driver does before it
// sends a find to WDA (appium-xcuitest-driver build/lib/commands/find.js findNativeElementOrElements and
// stripViewFromSelector): "-ios predicate string" is WDA's "predicate string", "-ios class chain" its "class
// chain", and a class name gets the XCUIElementType prefix. ok is false when nothing changes.
func wdaFind(method, path string, body []byte) (translated []byte, ok bool) {
	if _, _, ok := findTarget(method, path); !ok {
		return nil, false
	}
	var find map[string]json.RawMessage
	var using, value string
	if json.Unmarshal(body, &find) != nil || json.Unmarshal(find["using"], &using) != nil ||
		json.Unmarshal(find["value"], &value) != nil {
		return nil, false
	}
	switch using {
	case "-ios predicate string":
		using = "predicate string"
	case "-ios class chain":
		using = "class chain"
	case "class name":
		name := strings.TrimPrefix(value, "UIA")
		if !strings.HasPrefix(name, "XCUIElementType") {
			name = "XCUIElementType" + name
			switch name {
			case "XCUIElementTypeScrollView", "XCUIElementTypeCollectionView", "XCUIElementTypeTextView", "XCUIElementTypeWebView":
			default:
				name = strings.TrimSuffix(name, "View")
			}
		}
		if name == value {
			return nil, false
		}
		value = name
	default:
		return nil, false
	}
	find["using"], _ = json.Marshal(using)
	find["value"], _ = json.Marshal(value)
	translated, err := json.Marshal(find)
	return translated, err == nil
}
