package uitree

import (
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestLocatorExamples(t *testing.T) {
	i := iosScreen(t, "ios-app")
	wantIOS := []Locator{
		{"Appium", "accessibility id", "tap"},
		{"Appium", "-ios predicate string", `label == "Tap me"`},
		{"Appium", "-ios class chain", "**/XCUIElementTypeButton[`name == \"tap\"`]"},
		{"Appium", "xpath", `//XCUIElementTypeButton[@name="tap"]`},
		{"XCUITest", "query", `app.buttons["tap"]`},
		{"Maestro", "tapOn", "tapOn:\n    id: \"tap\""},
	}
	a := androidScreen(t, "android-dump")
	wantAndroid := []Locator{
		{"Appium", "id", "dev.graftdeck.helloagent:id/tap"},
		{"Appium", "-android uiautomator", `new UiSelector().resourceId("dev.graftdeck.helloagent:id/tap")`},
		{"Appium", "xpath", `//android.widget.Button[@resource-id="dev.graftdeck.helloagent:id/tap"]`},
		{"Espresso", "withId", `onView(withId(R.id.tap))`},
		{"UiAutomator", "By.res", `By.res("dev.graftdeck.helloagent", "tap")`},
		{"Maestro", "tapOn", "tapOn:\n    id: \"tap\""},
	}
	if got := i.Locators(5); !slices.Equal(got, wantIOS) {
		t.Errorf("iOS locators:\n%v\nwant\n%v", got, wantIOS)
	}
	if got := a.Locators(7); !slices.Equal(got, wantAndroid) {
		t.Errorf("Android locators:\n%v\nwant\n%v", got, wantAndroid)
	}
}

func TestLocatorRoundTripsAll(t *testing.T) {
	for _, s := range []Screen{
		iosScreen(t, "ios-app"), iosScreen(t, "ios-home"), iosScreen(t, "ios-selectors"),
		androidScreen(t, "android-dump"), androidScreen(t, "android-selectors"),
	} {
		index := s.LocatorIndex()
		for i, e := range s.Elements {
			var xpath bool
			for _, l := range index.Locators(i) {
				matchStrategy, selector := locatorQuery(t, s, l)
				got, err := s.Find(matchStrategy, selector)
				if err != nil || !slices.Equal(got, []int{i}) {
					t.Errorf("%s %d %q: %+v found %v (%v)", s.App, i, e.Name, l, got, err)
				}
				xpath = xpath || l.Strategy == "xpath"
			}
			if !xpath {
				t.Errorf("%s %d: missing XPath", s.App, i)
			}
		}
		if len(s.Locators(-1))+len(s.Locators(len(s.Elements))) != 0 {
			t.Errorf("%s: locators for an invalid index", s.App)
		}
	}
}

func TestLocatorIndexAccountsForSelectorAliases(t *testing.T) {
	s, err := FromAndroid([]byte(`{"nodes":[
		{"index":0,"parent":-1,"class":"Widget$Inner","id":"a:id/x"},
		{"index":1,"parent":-1,"class":"Widget_Inner","id":"b:id/a:id/x"},
		{"index":2,"parent":-1,"class":"Widget$Inner","desc":"\u0000"},
		{"index":3,"parent":-1,"class":"Widget_Inner","desc":"\uFFFD"}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	index := s.LocatorIndex()
	for i := range s.Elements {
		var xpath bool
		for _, locator := range index.Locators(i) {
			strategy, selector := locatorQuery(t, s, locator)
			nodes, err := s.Find(strategy, selector)
			if err != nil || !slices.Equal(nodes, []int{i}) {
				t.Errorf("%d: %+v found %v (%v)", i, locator, nodes, err)
			}
			if locator.Strategy == xpathStrategy {
				xpath = true
				if i >= 2 && !strings.HasPrefix(locator.Value, "/hierarchy[1]/Widget_Inner[") {
					t.Errorf("%d: expected positional XPath, got %s", i, locator.Value)
				}
			}
		}
		if !xpath {
			t.Errorf("%d: missing XPath", i)
		}
	}
}

func TestLocatorUniqueness(t *testing.T) {
	s := iosScreen(t, "ios-selectors")
	for _, l := range s.Locators(2) {
		switch {
		case l.Strategy == "xpath":
			if l.Value != "/XCUIElementTypeApplication[1]/XCUIElementTypeWindow[1]/XCUIElementTypeButton[1]" {
				t.Errorf("duplicate name must use a positional XPath: %s", l.Value)
			}
		case l.Strategy == "accessibility id", l.Strategy == "-ios class chain", l.Tool == "Maestro", l.Tool == "XCUITest":
			t.Errorf("ambiguous locator offered: %+v", l)
		}
	}
	for _, l := range s.Locators(10) {
		if l.Strategy == "xpath" && !strings.HasPrefix(l.Value, "/XCUIElementTypeApplication[1]/") {
			t.Errorf("XPath with both quote delimiters needs a positional fallback: %s", l.Value)
		}
	}
	a := androidScreen(t, "android-selectors")
	for _, i := range []int{1, 2} {
		for _, l := range a.Locators(i) {
			if l.Tool == "Maestro" {
				t.Errorf("ambiguous Android package-stripped ID offered: %+v", l)
			}
		}
	}
}

func TestSelectorEscapesAndBoundaries(t *testing.T) {
	i := iosScreen(t, "ios-selectors")
	a := androidScreen(t, "android-selectors")
	for _, tc := range []struct {
		s                  Screen
		strategy, selector string
		want               []int
	}{
		{i, "xpath", `//XCUIElementTypeButton[contains(@label,' & ')]`, []int{2}},
		{i, "xpath", `//XCUIElementTypeButton[contains(@label,' not present ')]`, nil},
		{i, "-ios predicate string", `label BEGINSWITH[cd] "CAFE"`, []int{2, 4}},
		{i, "-ios class chain", "**/XCUIElementTypeCell[`name == \"cell\\u0060'\\\"\"`]", []int{10}},
		{a, "xpath", `(//*)[1]/test.app.Example_Inner/android.widget.Button`, []int{5}},
		{a, "xpath", `/hierarchy[@rotation="90"]//android.widget.Button`, []int{1, 2, 5}},
		{a, "xpath", `//android.widget.Button[1]`, []int{1, 5}},
		{a, "xpath", `(//android.widget.Button)[1]`, []int{1}},
		{a, "-android uiautomator", `new UiSelector().text("Go\nnow")`, []int{5}},
	} {
		t.Run(tc.selector, func(t *testing.T) {
			got, err := tc.s.Find(tc.strategy, tc.selector)
			if err != nil || !slices.Equal(got, tc.want) {
				t.Errorf("Find = %v (%v), want %v", got, err, tc.want)
			}
		})
	}
}

func locatorQuery(t *testing.T, s Screen, l Locator) (string, string) {
	t.Helper()
	v := l.Value
	switch l.Tool {
	case "Appium":
		return l.Strategy, v
	case "XCUITest":
		collection, suffix, ok := strings.Cut(strings.TrimPrefix(v, "app."), "[")
		if ok && strings.HasSuffix(suffix, "]") {
			name := unquoteLocator(t, strings.TrimSuffix(suffix, "]"))
			collections := map[string]string{
				"buttons": "Button", "staticTexts": "StaticText", "textFields": "TextField",
				"secureTextFields": "SecureTextField", "searchFields": "SearchField", "switches": "Switch",
				"sliders": "Slider", "images": "Image", "links": "Link", "cells": "Cell", "tabBars": "TabBar",
				"keys": "Key", "icons": "Icon", "tables": "Table", "otherElements": "Other",
			}
			if typ := collections[collection]; typ != "" {
				return "-ios predicate string", "type == " + strconv.Quote("XCUIElementType"+typ) +
					" AND (name == " + strconv.Quote(name) + " OR label == " + strconv.Quote(name) + ")"
			}
		}
	case "Espresso":
		if inner, ok := locatorArgument(v, "onView(withId(R.id.", "))"); ok {
			return "id", s.App + ":id/" + inner
		}
		if inner, ok := locatorArgument(v, "onView(withText(", "))"); ok {
			return "name", unquoteLocator(t, inner)
		}
	case "UiAutomator":
		if arg, ok := locatorArgument(v, "By.res(", ")"); ok {
			pkg, id, ok := strings.Cut(arg, ", ")
			if ok {
				return "id", unquoteLocator(t, pkg) + ":id/" + unquoteLocator(t, id)
			}
		}
		if inner, ok := locatorArgument(v, "By.text(", ")"); ok {
			return "name", unquoteLocator(t, inner)
		}
	case "Maestro":
		if id, ok := strings.CutPrefix(v, "tapOn:\n    id: "); ok {
			return "id", unquoteLocator(t, id)
		}
		if arg, ok := strings.CutPrefix(v, "tapOn: "); ok {
			text := unquoteLocator(t, arg)
			if s.Platform == "ios" {
				return "-ios predicate string", "label == " + strconv.Quote(text)
			}
			return "name", text
		}
	}
	t.Fatalf("unsupported locator %+v", l)
	return "", ""
}

func locatorArgument(s, prefix, suffix string) (string, bool) {
	if inner, ok := strings.CutPrefix(s, prefix); ok {
		return strings.CutSuffix(inner, suffix)
	}
	return "", false
}

func unquoteLocator(t *testing.T, value string) string {
	t.Helper()
	s, err := strconv.Unquote(value)
	if err != nil {
		t.Fatalf("malformed quoted locator value %q: %v", value, err)
	}
	return s
}
