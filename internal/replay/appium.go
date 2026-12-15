package replay

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

// Appium writes a standalone Appium-Python-Client 5 test for the WebDriver gateway.
func Appium(s Script) ([]byte, error) {
	if s.AppID == "" {
		return nil, errors.New("the session never launched an app, and an Appium test needs its app ID: launch the app (session_run or session_app) in the session, then export")
	}
	w := appiumScript{android: s.Backend == "android"}
	for i, st := range s.Steps {
		if st.Note != "" {
			w.line("# Step %d (%s): %s", i+1, pythonComment(st.Action), pythonComment(st.Note))
		}
		var next Step
		if i+1 < len(s.Steps) {
			next = s.Steps[i+1]
		}
		if i > 0 && repeatedMatch(s.Steps[i-1], st) {
			// match_biometric already resends until the app changes: a match sent again because the first was dropped
			// is part of it, and on its own it would wait for a change that never comes
			w.line("# Step %d (%s): a repeated match, folded into the previous one", i+1, pythonComment(st.Action))
			continue
		}
		if why := w.step(s.AppID, i+1, st, next); why != "" {
			w.line("# Step %d (%s) not exported: %s", i+1, pythonComment(st.Action), why)
		}
	}
	var out strings.Builder
	out.WriteString("#!/usr/bin/env python3\n# Appium test exported by Graftdeck\n")
	for _, note := range s.Notes {
		fmt.Fprintf(&out, "# Note: %s\n", pythonComment(note))
	}
	out.WriteString("# Install Appium-Python-Client 5 and set GRAFTDECK_URL and GRAFTDECK_TOKEN.\n")
	out.WriteString("# Set GRAFTDECK_SESSION to attach, GRAFTDECK_PROJECT to build a project,\n")
	out.WriteString("# or GRAFTDECK_APP to install a Graftdeck upload. The first set value wins.\n")
	if len(s.Vars) > 0 {
		fmt.Fprintf(&out, "# Set the recorded variables in your environment: %s.\n", pythonComment(strings.Join(s.Vars, ", ")))
	}
	out.WriteString(appiumImports)
	if w.biometricMatch {
		out.WriteString(appiumBiometric)
	}
	if w.androidSwipe {
		out.WriteString(appiumAndroidSwipe)
	}
	platform, appCapability, automation := "iOS", "appium:bundleId", "XCUITest"
	if w.android {
		platform, appCapability, automation = "Android", "appium:appPackage", "UiAutomator2"
	}
	fmt.Fprintf(&out, appiumMain, q(platform), q(automation), q(appCapability), q(s.AppID))
	if !w.hasCommands {
		w.line("pass")
	}
	out.WriteString(w.body.String())
	out.WriteString("\n\nif __name__ == \"__main__\":\n    main()\n")
	return []byte(out.String()), nil
}

// repeatedMatch says that st repeats prev's biometric match (the same action and kind, nothing in between).
func repeatedMatch(prev, st Step) bool {
	return st.Action == "sim_biometric" && prev.Action == "sim_biometric" && st.str("action") == "match" &&
		prev.str("action") == "match" && st.str("kind") == prev.str("kind")
}

func pythonComment(s string) string {
	return strings.ReplaceAll(oneLine(strings.ToValidUTF8(s, "�")), "\x00", `\0`)
}

type appiumScript struct {
	body           strings.Builder
	android        bool
	biometricMatch bool
	androidSwipe   bool
	hasCommands    bool
}

func (w *appiumScript) line(format string, args ...any) {
	if !strings.HasPrefix(format, "#") {
		w.hasCommands = true
	}
	fmt.Fprintf(&w.body, "    "+format+"\n", args...)
}

func (w *appiumScript) step(app string, n int, st, next Step) string {
	switch st.Action {
	case "launch":
		// a launch starts the app afresh, as Maestro's launchApp does: a test attached to a session whose app already
		// ran must not inherit its state (the Windows test PC, 15 Dec 2026: an attached run found the app unlocked)
		id := q(cmpOr(st.str("bundle_id"), app))
		w.line("driver.terminate_app(%s)", id)
		w.line("driver.activate_app(%s)", id)
	case "terminate":
		w.line("driver.terminate_app(%s)", q(cmpOr(st.str("bundle_id"), app)))
	case "tap", "long_press":
		locator := w.locator(st)
		x, y, point := appiumPoint(st.Args["x"], st.Args["y"])
		if !point && st.Element != nil && st.Element.X != nil && st.Element.Y != nil {
			x, y, point = appiumPoint(*st.Element.X, *st.Element.Y)
		}
		hold := num(st.Args, "hold_ms")
		if st.Action == "long_press" {
			hold = num(st.Args, "ms")
			if hold == 0 {
				hold = 800
			}
		}
		switch {
		case locator != "" && hold < 500:
			w.line("find(driver, %s).click()", locator)
		case locator != "":
			w.line("rect = find(driver, %s).rect", locator)
			w.line("driver.tap([(int(rect[\"x\"] + rect[\"width\"] / 2), int(rect[\"y\"] + rect[\"height\"] / 2))], %d)", int(hold))
		case point:
			// Appium-Python-Client 5 implements tap with W3C touch pointer actions.
			if hold >= 500 {
				w.line("driver.tap([(%d, %d)], %d)", x, y, int(hold))
			} else {
				w.line("driver.tap([(%d, %d)])", x, y)
			}
		default:
			return "the tap has no locator or coordinates"
		}
	case "type":
		return w.typeText(st)
	case "swipe", "scroll":
		return w.gesture(st)
	case "press":
		return w.press(st)
	case "open_url":
		w.line("driver.get(%s)", appiumValue(st.str("url"), st.Vars))
	case "sim_biometric":
		return w.biometric(st, next)
	case "wait_for", "expect":
		condition := w.condition(st)
		if condition == "" {
			return "the check has no element locator"
		}
		timeout := num(st.Args, "timeout")
		if _, ok := st.Args["timeout"]; !ok && st.Action == "wait_for" {
			timeout = 20
		}
		w.line("wait(driver, %g).until(%s, \"Recorded step %d (%s)\")", timeout, condition, n, st.Action)
	case "screenshot":
		// Use a local filename derived from the step number so recordings never choose where to write.
		name := fmt.Sprintf("screenshot-%03d.png", n)
		w.line("if not driver.get_screenshot_as_file(%s):", q(name))
		w.line("    raise OSError(%s)", q("Could not save "+name))
	default:
		return "no Appium export for this action"
	}
	return ""
}

func (w *appiumScript) typeText(st Step) string {
	if st.str("keys") != "" {
		return "the step types a key sequence"
	}
	locator := w.locator(st)
	switch {
	case locator != "":
		w.line("field = find(driver, %s)", locator)
		w.line("field.click()")
	case hasTarget(st):
		return "the field has no element locator"
	default:
		w.line("field = wait(driver).until(lambda d: d.switch_to.active_element)")
	}
	if clear, _ := st.Args["clear"].(bool); clear {
		w.line("field.clear()")
	}
	text, newline := strings.CutSuffix(st.str("text"), "\n")
	submit, _ := st.Args["submit"].(bool)
	if !w.android && (submit || newline) {
		text += "\n"
	}
	if text != "" {
		w.line("field.send_keys(%s)", appiumValue(text, st.Vars))
	}
	if w.android && (submit || newline) {
		w.line("driver.press_keycode(66)")
	}
	return ""
}

func (w *appiumScript) locator(st Step) string {
	var id, label string
	xpath := st.str("xpath")
	truncated, targetLabel := false, false
	if e := st.Element; e != nil {
		id, label, truncated = e.ID, e.Label, e.Truncated
		xpath = cmpOr(e.XPath, xpath)
	}
	if id == "" && label == "" {
		target := cmpOr(st.str("target"), st.str("ref"))
		switch {
		case strings.HasPrefix(target, "id:"):
			id = strings.TrimPrefix(target, "id:")
		case strings.HasPrefix(target, "xpath:"):
			xpath = strings.TrimPrefix(target, "xpath:")
		case !refLike.MatchString(target):
			label = target
			targetLabel = true
		}
	}
	switch {
	case id != "" && w.android:
		return "AppiumBy.ID, " + q(id)
	case id != "":
		return "AppiumBy.ACCESSIBILITY_ID, " + q(id)
	case label != "" && w.android:
		method := "text"
		if truncated {
			method = "textStartsWith"
		}
		selector := "new UiSelector()." + method + "(" + q(label) + ")"
		locators := []string{"AppiumBy.ANDROID_UIAUTOMATOR, " + q(selector)}
		// The Android recording keeps text or content-desc in Label.
		literal := xpathString(label)
		if !truncated {
			locators = append(locators, appiumFallback("XPATH", "//*[@content-desc="+literal+"]"))
		}
		if targetLabel {
			for _, op := range []string{"starts-with", "contains"} {
				query := fmt.Sprintf("//*[%s(@text,%s) or %s(@content-desc,%s)]", op, literal, op, literal)
				locators = append(locators, appiumFallback("XPATH", query))
			}
		}
		if xpath != "" {
			locators = append(locators, appiumFallback("XPATH", xpath))
		}
		return strings.Join(locators, ", ")
	case label != "":
		operator := "=="
		if truncated {
			operator = "BEGINSWITH"
		}
		locators := []string{"AppiumBy.IOS_PREDICATE, " + q("label "+operator+" "+q(label))}
		if targetLabel {
			for _, op := range []string{"BEGINSWITH", "CONTAINS"} {
				locators = append(locators, appiumFallback("IOS_PREDICATE", "label "+op+" "+q(label)))
			}
		}
		if xpath != "" {
			locators = append(locators, appiumFallback("XPATH", xpath))
		}
		return strings.Join(locators, ", ")
	case xpath != "":
		return "AppiumBy.XPATH, " + q(xpath)
	}
	return ""
}

func appiumFallback(by, selector string) string {
	return "(AppiumBy." + by + ", " + q(selector) + ")"
}

func xpathString(s string) string {
	if !strings.ContainsRune(s, '\'') {
		return "'" + s + "'"
	}
	if !strings.ContainsRune(s, '"') {
		return "\"" + s + "\""
	}
	return "concat('" + strings.Join(strings.Split(s, "'"), `', "'", '`) + "')"
}

func appiumPoint(x, y any) (int, int, bool) {
	coordinate := func(v any) (int, bool) {
		switch n := v.(type) {
		case int:
			return n, n >= 0 && n <= maxNumber
		case float64:
			return int(math.Round(n)), n >= 0 && n <= maxNumber
		}
		return 0, false
	}
	px, okX := coordinate(x)
	py, okY := coordinate(y)
	return px, py, okX && okY
}

func (w *appiumScript) gesture(st Step) string {
	a := st.Args
	if st.Action == "swipe" && a["x1"] != nil {
		x1, y1, start := appiumPoint(a["x1"], a["y1"])
		x2, y2, end := appiumPoint(a["x2"], a["y2"])
		if !start || !end {
			return "the swipe has incomplete coordinates"
		}
		duration := num(a, "ms")
		if duration == 0 {
			duration = num(a, "duration_ms")
		}
		w.line("driver.swipe(%d, %d, %d, %d, %d)", x1, y1, x2, y2, int(duration))
		return ""
	}
	direction := strings.ToLower(st.str("direction"))
	amount := 0.4
	if st.Action == "scroll" {
		// Graftdeck scrolls toward more content. Appium's swipe follows the finger.
		opposite := map[string]string{"up": "down", "down": "up", "left": "right", "right": "left"}
		direction = opposite[cmpOr(direction, "down")]
		amount = num(a, "amount")
		if amount <= 0 {
			amount = 0.5
		}
	} else {
		direction = cmpOr(direction, "up")
	}
	switch direction {
	case "up", "down", "left", "right":
	default:
		return "the gesture has no Appium swipe direction"
	}
	target := "None"
	if hasTarget(st) {
		locator := w.locator(st)
		if locator == "" {
			return "the gesture target has no element locator"
		}
		target = "find(driver, " + locator + ").id"
	}
	if w.android {
		w.androidSwipe = true
		w.line("swipe_android(driver, %s, %g, %s)", q(direction), amount, target)
	} else if target != "None" {
		w.line("driver.execute_script(\"mobile: swipe\", {\"direction\": %s, \"elementId\": %s})", q(direction), target)
	} else {
		w.line("driver.execute_script(\"mobile: swipe\", {\"direction\": %s})", q(direction))
	}
	return ""
}

func (w *appiumScript) press(st Step) string {
	button := strings.ToLower(st.str("button"))
	if w.android {
		// android.view.KeyEvent codes, also used by Graftdeck's Android press tool.
		codes := map[string]int{"home": 3, "back": 4, "recents": 187, "app_switch": 187, "power": 26, "lock": 26,
			"side": 26, "volup": 24, "voldown": 25, "mute": 164, "enter": 66, "menu": 82, "playpause": 85, "select": 23}
		code, ok := codes[button]
		if !ok {
			return "Android has no mapping for the recorded button"
		}
		command := "press_keycode"
		if num(st.Args, "ms") >= 500 {
			command = "long_press_keycode"
		}
		w.line("driver.%s(%d)", command, code)
		return ""
	}
	if num(st.Args, "ms") >= 500 {
		return "mobile: pressButton cannot set the hold duration on iOS"
	}
	switch button {
	case "volup":
		button = "volumeUp"
	case "voldown":
		button = "volumeDown"
	case "home", "power", "lock", "side", "mute", "enter", "menu", "playpause", "select", "action", "siri":
	default:
		return "iOS has no mapping for the recorded button"
	}
	w.line("driver.execute_script(\"mobile: pressButton\", {\"name\": %s})", q(button))
	return ""
}

func (w *appiumScript) condition(st Step) string {
	locator := w.locator(st)
	if locator == "" {
		return ""
	}
	args := []string{locator}
	gone, _ := st.Args["gone"].(bool)
	exists, set := st.Args["exists"].(bool)
	if gone || set && !exists {
		args = append(args, "absent=True")
	}
	for _, key := range []string{"label", "value", "contains"} {
		if value, ok := st.Args[key].(string); ok {
			args = append(args, key+"="+appiumValue(value, st.Vars))
		}
	}
	for _, key := range []string{"enabled", "selected", "focused"} {
		if value, ok := st.Args[key].(bool); ok {
			condition := "False"
			if value {
				condition = "True"
			}
			args = append(args, key+"="+condition)
		}
	}
	if _, ok := st.Args["count"]; ok {
		args = append(args, "count="+strconv.Itoa(int(num(st.Args, "count"))))
	}
	return "lambda d: matches(d, " + strings.Join(args, ", ") + ")"
}

func (w *appiumScript) biometric(st, next Step) string {
	action, kind := st.str("action"), st.str("kind")
	if kind != "" && kind != "touch" && (kind != "face" || w.android) {
		return "the gateway has no Appium command for the recorded biometric kind"
	}
	switch action {
	case "enroll", "unenroll":
		enabled := "False"
		if action == "enroll" {
			enabled = "True"
		}
		w.line("driver.execute_script(\"mobile: enrollBiometric\", {\"isEnabled\": %s})", enabled)
	case "match", "nomatch":
		mobile := `"mobile: sendBiometricMatch", {"type": "faceId", "match": True}`
		if kind == "touch" {
			mobile = strings.Replace(mobile, "faceId", "touchId", 1)
		}
		if w.android {
			mobile = `"mobile: fingerprint", {"fingerprintId": 1}`
		}
		if action == "nomatch" {
			if w.android {
				mobile = `"mobile: fingerprint", {"fingerprintId": 2}`
			} else {
				mobile = strings.Replace(mobile, "True", "False", 1)
			}
			w.line("driver.execute_script(%s)", mobile)
			break
		}
		w.biometricMatch = true
		if next.Action == "wait_for" || next.Action == "expect" {
			if check := w.condition(next); check != "" {
				mobile += ", " + check
			}
		}
		w.line("match_biometric(driver, %s)", mobile)
	default:
		return "unknown biometric action"
	}
	return ""
}

// appiumValue substitutes only the step's own variables. q uses JSON string escapes, which are also Python escapes.
func appiumValue(s string, vars []string) string {
	var parts []string
	start := 0
	for _, match := range placeholder.FindAllStringSubmatchIndex(s, -1) {
		name := s[match[2]:match[3]]
		if !slices.Contains(vars, name) {
			continue
		}
		if start < match[0] {
			parts = append(parts, q(s[start:match[0]]))
		}
		parts = append(parts, "os.environ["+q(name)+"]")
		start = match[1]
	}
	if start < len(s) || len(parts) == 0 {
		parts = append(parts, q(s[start:]))
	}
	return strings.Join(parts, " + ")
}

const appiumImports = `
import os
import time

from appium import webdriver
from appium.options.common import AppiumOptions
from appium.webdriver.client_config import AppiumClientConfig
from appium.webdriver.common.appiumby import AppiumBy
from selenium.common.exceptions import StaleElementReferenceException, TimeoutException
from selenium.webdriver.support.ui import WebDriverWait


def wait(driver, timeout=15):
    return WebDriverWait(driver, timeout, ignored_exceptions=(StaleElementReferenceException,))


def locate(driver, by, selector, *fallbacks):
    for method, query in ((by, selector), *fallbacks):
        found = driver.find_elements(method, query)
        if found:
            return found
    return []


def find(driver, by, selector, *fallbacks):
    return wait(driver).until(lambda d: locate(d, by, selector, *fallbacks), repr(selector))[0]


def matches(driver, by, selector, *fallbacks, absent=False, count=None,
            label=None, value=None, contains=None, enabled=None, selected=None, focused=None):
    def meets(element):
        if label is not None or value is not None or contains is not None:
            text = element.text
            native_label = ""
            if label is not None or contains is not None:
                attr = "content-desc" if driver.capabilities["platformName"].lower() == "android" else "label"
                native_label = element.get_attribute(attr) or ""
            if label is not None and label not in (text, native_label):
                return False
            if value is not None and value != text:
                return False
            if contains is not None and contains not in text and contains not in native_label:
                return False
        if enabled is not None and (element.get_attribute("enabled") == "true") != enabled:
            return False
        if selected is not None:
            is_selected = element.get_attribute("selected") == "true"
            if not is_selected and driver.capabilities["platformName"].lower() == "android":
                is_selected = element.get_attribute("checked") == "true"
            if is_selected != selected:
                return False
        return focused is None or (element.get_attribute("focused") == "true") == focused

    matched = sum(meets(element) for element in locate(driver, by, selector, *fallbacks))
    if absent:
        return matched == 0
    if count is not None:
        return matched == count
    return matched > 0
`

const appiumBiometric = `

def match_biometric(driver, command, args, changed=None):
    if changed is None or changed(driver):
        before = driver.page_source
        changed = lambda d: d.page_source != before

    def send_match(d):
        # Give the prompt time to appear. The first match can be dropped.
        time.sleep(1)
        d.execute_script(command, args)
        try:
            return wait(d, 5).until(changed)
        except TimeoutException:
            return False

    wait(driver, 30).until(send_match, "The app did not change after a biometric match")
`

const appiumAndroidSwipe = `

def swipe_android(driver, direction, distance, element_id):
    area = {"elementId": element_id}
    if element_id is None:
        # The gateway proxies to the on-device server, which exposes this size route.
        driver.command_executor.add_command("nativeWindowSize", "GET", "/session/$sessionId/window/current/size")
        size = driver.execute("nativeWindowSize")["value"]
        area = {"left": 0, "top": 0, "width": size["width"], "height": size["height"]}
    # swipeGesture accepts at most one screen per swipe.
    while distance > 0:
        driver.execute_script("mobile: swipeGesture", {**area, "direction": direction, "percent": min(distance, 1)})
        distance -= 1
`

const appiumMain = `

def main():
    server_url = os.environ["GRAFTDECK_URL"].rstrip("/")
    if not server_url.endswith("/wd/hub"):
        server_url += "/wd/hub"
    options = AppiumOptions().load_capabilities({
        "platformName": %s,
        "appium:automationName": %s,
        %s: %s,
        "appium:newCommandTimeout": 300,
    })
    for name, capability in (
        ("GRAFTDECK_SESSION", "graftdeck:session"),
        ("GRAFTDECK_PROJECT", "graftdeck:project"),
        ("GRAFTDECK_APP", "graftdeck:upload"),
    ):
        if value := os.environ.get(name):
            options.set_capability(capability, value)
            break
    else:
        raise SystemExit("Set GRAFTDECK_SESSION, GRAFTDECK_PROJECT or GRAFTDECK_APP.")
    client_config = AppiumClientConfig(
        remote_server_addr=server_url, username="graftdeck",
        password=os.environ["GRAFTDECK_TOKEN"], timeout=300,
    )
    driver = webdriver.Remote(command_executor=server_url, options=options, client_config=client_config)
    try:
        run_test(driver)
    finally:
        driver.quit()


def run_test(driver):
`
