package webdriver

import (
	"net/http"
	"strings"
	"testing"
)

func TestFindBodies(t *testing.T) {
	inner := startInner(t, nil)
	s := testServer(t, inner.broker(), Options{})
	android := create(t, s, "/session", androidRequest)
	ios := create(t, s, "/session", iosRequest)
	for _, tc := range []struct {
		id, path, body, wantPath, wantBody string
	}{
		{android, "/element", `{"using":"id","value":"org.app:id/tap"}`,
			"/element", `{"strategy":"id","selector":"org.app:id/tap","context":"","multiple":false}`},
		{android, "/elements", `{"using":"xpath","value":"//android.widget.Button"}`,
			"/elements", `{"strategy":"xpath","selector":"//android.widget.Button","context":"","multiple":true}`},
		{android, "/element/E1/element", `{"using":"-android uiautomator","value":"new UiSelector().text(\"Unlock\")"}`,
			"/element", `{"strategy":"-android uiautomator","selector":"new UiSelector().text(\"Unlock\")","context":"E1","multiple":false}`},
		{android, "/element/E1/elements", `{"using":"class name","value":"android.widget.TextView"}`,
			"/elements", `{"strategy":"class name","selector":"android.widget.TextView","context":"E1","multiple":true}`},
		// Not a W3C find body, other commands and iOS go through as sent.
		{android, "/element", `{"strategy":"id","selector":"x"}`, "/element", `{"strategy":"id","selector":"x"}`},
		{android, "/element/E1/click", `{}`, "/element/E1/click", `{}`},
		{ios, "/element", `{"using":"accessibility id","value":"tap"}`, "/element", `{"using":"accessibility id","value":"tap"}`},
		// WDA's own names for Appium's iOS strategies.
		{ios, "/elements", `{"using":"-ios predicate string","value":"type == 'XCUIElementTypeButton'"}`,
			"/elements", `{"using":"predicate string","value":"type == 'XCUIElementTypeButton'"}`},
		{ios, "/element/E2/element", `{"using":"-ios class chain","value":"**/XCUIElementTypeButton"}`,
			"/element/E2/element", `{"using":"class chain","value":"**/XCUIElementTypeButton"}`},
		{ios, "/element", `{"using":"class name","value":"Button"}`, "/element", `{"using":"class name","value":"XCUIElementTypeButton"}`},
		{ios, "/element", `{"using":"class name","value":"UIAImageView"}`, "/element", `{"using":"class name","value":"XCUIElementTypeImage"}`},
		{ios, "/element", `{"using":"class name","value":"TextView"}`, "/element", `{"using":"class name","value":"XCUIElementTypeTextView"}`},
		{ios, "/element", `{"using":"class name","value":"XCUIElementTypeOther"}`, "/element", `{"using":"class name","value":"XCUIElementTypeOther"}`},
	} {
		before := len(inner.requests())
		if w := call(s, http.MethodPost, "/session/"+tc.id+tc.path, tc.body, "Bearer alpha"); w.Code != http.StatusOK {
			t.Fatalf("%s %s: status %d %s", tc.id, tc.path, w.Code, w.Body)
		}
		got := inner.requests()[before:]
		if len(got) != 1 || !strings.HasSuffix(got[0].uri, tc.wantPath) || strings.Count(got[0].uri, "/session/") != 1 {
			t.Fatalf("%s %s: inner requests %+v, want one to ...%s", tc.id, tc.path, got, tc.wantPath)
		}
		assertJSON(t, got[0].body, tc.wantBody)
	}
}
