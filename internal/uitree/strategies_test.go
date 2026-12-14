package uitree

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

type selectorCase struct {
	strategy, selector string
	want               []int
}

func verifySelectors(t *testing.T, s Screen, cases []selectorCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.strategy+" "+tc.selector, func(t *testing.T) {
			got, err := s.Find(tc.strategy, tc.selector)
			if err != nil || !slices.Equal(got, tc.want) {
				t.Errorf("Find = %v, %v, want %v", got, err, tc.want)
			}
		})
	}
}

func TestCaptureDirectSelectors(t *testing.T) {
	verifySelectors(t, iosScreen(t, "ios-app"), []selectorCase{
		{"accessibility id", "tap", []int{5}}, {"accessibility id", "Tap me", []int{5}}, {"accessibility id", "Tap", nil},
		{"id", "tap", []int{5}}, {"id", "Tap me", nil},
		{"name", "Hello, agent", []int{3}}, {"name", "Tap me", nil},
		{"class name", "XCUIElementTypeButton", []int{5, 6}}, {"class name", "Button", nil},
	})
	verifySelectors(t, androidScreen(t, "android-edge"), []selectorCase{
		{"accessibility id", `Café "OK"`, []int{1, 2}}, {"accessibility id", "tap", nil},
		{"id", "tap", []int{1, 2}}, {"id", "dev.example:id/tap", []int{1, 2}}, {"id", "example:id/tap", nil},
		{"name", `说 "hi"\ 👆`, []int{4}}, {"name", "Other", nil},
		{"class name", "android.widget.Button", []int{1, 2, 4}}, {"class name", "Button", nil},
	})
	verifySelectors(t, androidScreen(t, "android-dump"), []selectorCase{
		{"id", "tap", []int{7}}, {"name", "👆", []int{4}},
		{"class name", "android.widget.Button", []int{7, 8}},
	})
}

func TestCaptureXPath(t *testing.T) {
	verifySelectors(t, iosScreen(t, "ios-edge"), []selectorCase{
		{"xpath", "/XCUIElementTypeApplication/XCUIElementTypeWindow/*[last()]", []int{9}},
		{"xpath", "./XCUIElementTypeApplication/*/XCUIElementTypeButton[2]", []int{9}},
		{"xpath", "//XCUIElementTypeButton[1]", []int{2, 7}},
		{"xpath", "(//XCUIElementTypeButton)[2]", []int{7}},
		{"xpath", "(//XCUIElementTypeButton | //XCUIElementTypeTextField)[last()]/..", []int{1}},
		{"xpath", "//XCUIElementTypeTabBar/*[last()]/../.", []int{6}},
		{"xpath", `//*[@name="Dismiss"] | //*[@label='One'] | //*[@name='Dismiss']`, []int{7, 9}},
		{"xpath", `//*[@value and (contains(@value,'Δ') or starts-with(@value,'no')) and not(@enabled = "true")]`, []int{3}},
		{"xpath", `//*[@index="0" and @accessible="true" and @visible='false']`, []int{2}},
		{"xpath", `//*[text()]`, nil},
		{"xpath", `//XCUIElementTypeButton[contains(@label,'missing')]`, nil},
		{"xpath", `/XCUIElementTypeApplication/*[5]`, nil},
	})
	verifySelectors(t, androidScreen(t, "android-edge"), []selectorCase{
		{"xpath", `/hierarchy[@rotation='90']/android.widget.FrameLayout/android.widget.Button[2]`, []int{2}},
		{"xpath", `hierarchy//android.widget.Button[@index='1']`, []int{2, 4}},
		{"xpath", `(//android.widget.Button)[last()]`, []int{4}},
		{"xpath", `(//*)[1]/android.widget.FrameLayout`, []int{0}},
		{"xpath", `//android.widget.Button[text()='说 "hi"\ 👆']`, []int{4}},
		{"xpath", `//*[contains(text(),'👆') and not(@content-desc='Other')]`, []int{1, 2}},
		{"xpath", `//android.widget.Button[@content-desc='Café "OK"']/../android.widget.EditText`, []int{3}},
		{"xpath", `//*[@content-desc and starts-with(@text,'Café')]`, []int{1, 2}},
		{"xpath", `//*[@text='secret']`, nil},
	})
}

func TestCaptureIOSSelectors(t *testing.T) {
	const pred, chain = "-ios predicate string", "-ios class chain"
	verifySelectors(t, iosScreen(t, "ios-edge"), []selectorCase{
		{pred, `label == 'Café <&> "it\'s" 👆'`, []int{2}},
		{pred, `identifier == "café` + "`" + `'​\"&"`, []int{2}},
		{pred, `name == "Input" AND type != "XCUIElementTypeButton" AND enabled == 0`, []int{3}},
		{pred, `value BEGINSWITH[d] 'Café' AND value ENDSWITH[c] "δ"`, []int{3}},
		{pred, `label CONTAINS[cd] "CAFE" AND NOT (visible != false OR accessible == 0)`, []int{2}},
		{pred, `label LIKE[c] "caf?*👆" OR label MATCHES "T(wo|hree)"`, []int{2, 8}},
		{pred, `label MATCHES 'é'`, nil},
		{pred, `label == "Café" OR label == "Two" AND enabled == false`, nil},
		{pred, `label == "Tab" OR (label == "One" AND visible == 1)`, []int{7}},
		{pred, `value == "secret"`, nil},
		{chain, "**/XCUIElementTypeButton", []int{2, 7, 8, 9}},
		{chain, "XCUIElementTypeWindow/XCUIElementTypeButton[2]", []int{9}},
		{chain, "**/XCUIElementTypeButton[-1]", []int{9}},
		{chain, "**/XCUIElementTypeTabBar/*[-1]", []int{8}},
		{chain, "**/XCUIElementTypeButton[`name BEGINSWITH[cd] 'CAFE'`]", []int{2}},
		{chain, "**/XCUIElementTypeButton[`name BEGINSWITH 'café`'`]", []int{2}},
		{chain, "*/XCUIElementTypeCell[`name == 'absent'`]", nil},
		{chain, "**/XCUIElementTypeButton[9]", nil},
	})
	verifySelectors(t, iosScreen(t, "ios-home"), []selectorCase{
		{chain, "**/XCUIElementTypeIcon[`name == 'Hello Agent'`]", []int{9}},
	})
}

func TestCaptureUiSelector(t *testing.T) {
	const strategy = "-android uiautomator"
	verifySelectors(t, androidScreen(t, "android-edge"), []selectorCase{
		{strategy, `new UiSelector().text("Café <&> \"it's\" \uD83D\uDC46")`, []int{1, 2}},
		{strategy, `new UiSelector().textContains("it's").textStartsWith("Café").textMatches("C.fé.*👆")`, []int{1, 2}},
		{strategy, `new UiSelector().description("Café \"OK\"").descriptionContains("OK").instance(1)`, []int{2}},
		{strategy, `new UiSelector().resourceId("dev.example:id/tap").resourceIdMatches("dev\\.example:id/(tap|read)").index(0)`, []int{1}},
		{strategy, `new UiSelector().className("android.widget.Button").classNameMatches("android\\.widget\\.Button").index(1)`, []int{2, 4}},
		{strategy, `new UiSelector().clickable(true).enabled(true).checked(true).selected(true).scrollable(false)`, []int{1, 2}},
		{strategy, `new UiScrollable(new UiSelector().scrollable(true)).scrollIntoView(new UiSelector().description("Other"))`, []int{4}},
		{strategy, `new UiSelector().textMatches("it's")`, nil},
		{strategy, `new UiSelector().textContains("Café").clickable(false)`, nil},
		{strategy, `new UiSelector().instance(99)`, nil},
		{strategy, `new UiSelector().text("secret")`, nil},
	})
}

func TestAndroidIndexUsesDumpIndex(t *testing.T) {
	s, err := FromAndroid([]byte(`{"nodes":[{"index":0,"parent":-1,"sibling":3,"class":"android.widget.Button"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	verifySelectors(t, s, []selectorCase{
		{"-android uiautomator", "new UiSelector().index(3)", []int{0}},
		{"-android uiautomator", "new UiSelector().index(0)", nil},
		{"xpath", "//android.widget.Button[@index='0']", []int{0}},
	})
}

func TestCaptureInvalidSelectors(t *testing.T) {
	ios, android := iosScreen(t, "ios-edge"), androidScreen(t, "android-edge")
	for _, tc := range []struct {
		s                          Screen
		strategy, selector, detail string
	}{
		{ios, "css selector", "button", "css selector"},
		{ios, "xpath", "//child::XCUIElementTypeButton", "axis"},
		{ios, "xpath", "//button[count(@x)>1]", "count"},
		{ios, "xpath", "//button[@x!='y']", "!="},
		{ios, "xpath", "//button[@x='unterminated]", "unterminated"},
		{ios, "xpath", "(//button | )", ")"},
		{ios, "xpath", strings.Repeat("(", 180) + "/" + strings.Repeat(")", 180), "depth"},
		{ios, "-ios predicate string", "rect.x == 12", "rect"},
		{ios, "-ios predicate string", "name IN 'x'", "IN"},
		{ios, "-ios predicate string", "name LIKE[z] 'x'", "z"},
		{ios, "-ios predicate string", "name MATCHES '['", "regexp"},
		{ios, "-ios predicate string", "enabled == 3", "boolean"},
		{ios, "-ios class chain", "**/Button", "Button"},
		{ios, "-ios class chain", "**/XCUIElementTypeButton[0]", "0"},
		{ios, "-ios class chain", "**/XCUIElementTypeButton[`rect.x == 3`]", "rect"},
		{ios, "-android uiautomator", "new UiSelector()", "android"},
		{android, "-ios predicate string", "name == 'x'", "ios"},
		{android, "-ios class chain", "**/XCUIElementTypeButton", "ios"},
		{android, "-android uiautomator", "new UiSelector().childSelector(new UiSelector())", "childSelector"},
		{android, "-android uiautomator", "new UiSelector().text('x')", "quoted"},
		{android, "-android uiautomator", "new UiSelector().textMatches(\"(?=hi)\")", "regexp"},
		{android, "-android uiautomator", "new UiSelector().instance(-1)", "integer"},
		{android, "-android uiautomator", "new UiScrollable(new UiSelector()).flingForward()", "flingForward"},
	} {
		t.Run(tc.strategy+" "+tc.selector, func(t *testing.T) {
			if got, err := tc.s.Find(tc.strategy, tc.selector); len(got) > 0 || !errors.Is(err, ErrInvalidSelector) ||
				!strings.Contains(strings.ToLower(err.Error()), strings.ToLower(tc.detail)) {
				t.Errorf("Find = %v, %v, want invalid selector mentioning %q", got, err, tc.detail)
			}
		})
	}
}
