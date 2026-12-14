package webdriver

import (
	"fmt"
	"net/http"
	"path"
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

func TestUiAutomator2ElementState(t *testing.T) {
	inner := startInner(t, func(w http.ResponseWriter, r *http.Request) bool {
		name, ok := strings.CutPrefix(path.Base(r.URL.Path), "")
		if !strings.Contains(r.URL.Path, "/attribute/") || !ok {
			return false
		}
		value := map[string]string{"displayed": "true", "enabled": "false", "selected": "true", "className": "android.widget.Button"}[name]
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"value":%q,"sessionId":"inner-1"}`, value)
		return true
	})
	s := testServer(t, inner.broker(), Options{})
	android := create(t, s, "/session", androidRequest)
	ios := create(t, s, "/session", iosRequest)
	for _, tc := range []struct{ what, want, attribute string }{
		{"displayed", `true`, "displayed"}, {"enabled", `false`, "enabled"}, {"selected", `true`, "selected"},
		{"name", `"android.widget.Button"`, "className"},
	} {
		before := len(inner.requests())
		w := call(s, http.MethodGet, "/session/"+android+"/element/E%201/"+tc.what, "", "Bearer alpha")
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", tc.what, w.Code, w.Body)
		}
		assertJSON(t, w.Body.String(), `{"value":`+tc.want+`,"sessionId":"`+android+`"}`)
		got := inner.requests()[before:]
		if len(got) != 1 || !strings.HasSuffix(got[0].uri, "/element/E%201/attribute/"+tc.attribute) {
			t.Fatalf("%s reached the server as %+v", tc.what, got)
		}
	}
	// WebDriverAgent serves /displayed itself: iOS goes through as sent
	before := len(inner.requests())
	call(s, http.MethodGet, "/session/"+ios+"/element/E1/displayed", "", "Bearer alpha")
	if got := inner.requests()[before:]; len(got) != 1 || !strings.HasSuffix(got[0].uri, "/element/E1/displayed") {
		t.Fatalf("iOS displayed reached the server as %+v", got)
	}
}
