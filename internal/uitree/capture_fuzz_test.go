package uitree

import "testing"

func FuzzXPath(f *testing.F) {
	ios, android := iosScreen(f, "ios-edge"), androidScreen(f, "android-edge")
	for _, seed := range []string{
		"", "//", "/hierarchy/android.widget.FrameLayout/*[last()]", "(//*)[1]/..",
		`//*[@name="Tabs" or not(@label)] | //*[contains(text(),"👆")]`,
		"//*[starts-with(@name,'café') and @index='0']", "//*[unsupported(@name)]",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, selector string) {
		_, _ = ios.Find("xpath", selector)
		_, _ = android.Find("xpath", selector)
	})
}

func FuzzPredicate(f *testing.F) {
	s := iosScreen(f, "ios-edge")
	for _, seed := range []string{
		"", "NOT (enabled == 0 AND accessible != false)", `name BEGINSWITH[cd] "CAFE"`,
		`label MATCHES ".*👆"`, `value LIKE[d] "Caf?*"`, `label == "\"\uD83D\uDC46\""`,
		`**/XCUIElementTypeButton[` + "`name != 'One'`" + `][-1]`,
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, selector string) {
		_, _ = s.Find("-ios predicate string", selector)
		_, _ = s.Find("-ios class chain", selector)
	})
}

func FuzzUiSelector(f *testing.F) {
	s := androidScreen(f, "android-edge")
	for _, seed := range []string{
		"", "new UiSelector().instance(0).index(1)",
		`new UiSelector().description("Café \"OK\"").enabled(true)`,
		`new UiSelector().classNameMatches("android\\.widget\\.Button").textContains("\uD83D\uDC46")`,
		`new UiScrollable(new UiSelector().scrollable(true)).scrollIntoView(new UiSelector().textStartsWith("Café"))`,
		"new UiSelector().childSelector(new UiSelector())",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, selector string) {
		_, _ = s.Find("-android uiautomator", selector)
	})
}
