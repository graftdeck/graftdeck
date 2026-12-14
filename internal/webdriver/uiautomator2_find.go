package webdriver

import (
	"encoding/json"
	"net/http"
	"strings"
)

// uiautomator2Find turns a W3C find command into the body the UiAutomator2 server reads. Appium's Android drivers
// send {strategy, selector, context, multiple} to /element or /elements, the context being the parent element
// (appium-android-driver build/lib/commands/find.js findElOrEls, appium-uiautomator2-driver
// build/lib/commands/find.js doFindElementOrEls); the server rejects W3C's {using, value}. It answers the inner
// path to use and the new body; ok is false for any other command, which passes through unchanged.
func uiautomator2Find(method, path string, body []byte) (inner string, translated []byte, ok bool) {
	if method != http.MethodPost {
		return "", nil, false
	}
	var context string
	multiple := false
	switch path {
	case "/element":
	case "/elements":
		multiple = true
	default:
		rest, found := strings.CutPrefix(path, "/element/")
		if !found {
			return "", nil, false
		}
		parent, kind, found := strings.Cut(rest, "/")
		if !found || parent == "" || (kind != "element" && kind != "elements") {
			return "", nil, false
		}
		context, multiple = parent, kind == "elements"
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
