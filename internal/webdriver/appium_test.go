package webdriver

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestIOSAppRoutesValidateBundleIDs(t *testing.T) {
	inner := startInner(t, nil)
	b := inner.broker()
	s := testServer(t, b, Options{})
	for _, caps := range []string{
		`"appium:bundleId":"invalid id"`, `"bundleId":123`,
		`"appium:options":{"bundleId":"invalid id"}`,
	} {
		body := `{"capabilities":{"alwaysMatch":{"platformName":"iOS",` + caps + `}}}`
		assertError(t, call(s, http.MethodPost, "/session", body, "Bearer alpha"), 400, "invalid argument")
	}
	if len(b.opens) != 0 {
		t.Fatalf("bad bundle capabilities allocated %d devices", len(b.opens))
	}
	id := create(t, s, "/session", iosRequest)
	base := "/session/" + id
	for _, route := range []string{
		"/wda/apps/activate", "/wda/apps/launch", "/wda/apps/terminate", "/wda/apps/state", "/appium/device/activate_app", "/url",
	} {
		body := `{"bundleId":"invalid id","url":"example://test"}`
		assertError(t, call(s, http.MethodPost, base+route, body, "Bearer alpha"), 400, "invalid argument")
	}
	for _, action := range []string{"activateApp", "launchApp", "terminateApp", "queryAppState", "deepLink"} {
		body := `{"script":"mobile: ` + action + `","args":[{"bundleId":"invalid id","url":"example://test"}]}`
		assertError(t, call(s, http.MethodPost, base+"/execute/sync", body, "Bearer alpha"), 400, "invalid argument")
	}
	if got := inner.requests(); len(got) != 1 {
		t.Fatalf("unexpected requests to WDA: %+v", got)
	}
	body := `{"bundleId":"test.app","shouldWaitForQuiescence":false}`
	w := call(s, http.MethodPost, base+"/wda//apps/%6Caunch/", body, "Bearer alpha")
	if got := inner.requests(); w.Code != 200 || len(got) != 2 || got[1].uri != "/session/inner-1/wda/apps/launch" {
		t.Fatalf("valid WDA app route did not reach its canonical path: HTTP %d, %+v", w.Code, got)
	} else {
		assertJSON(t, got[1].body, body)
	}
}

func mobileScript(name, args string) string {
	return fmt.Sprintf(`{"script":%q,"args":%s}`, "mobile: "+name, args)
}

func TestAppiumProxyMappings(t *testing.T) {
	tests := []struct {
		name, mobile, route, input string
		method, inner, body, value string
	}{
		{"ios/activate legacy", "", "/appium/device/activate_app", `{"appId":"test.app","options":{"unused":true}}`, "POST", "/wda/apps/activate", `{"bundleId":"test.app"}`, ""},
		{"ios/activate", "activateApp", "", `[{"bundleId":"test.app"}]`, "POST", "/wda/apps/activate", `{"bundleId":"test.app"}`, ""},
		{"ios/launch", "launchApp", "", `[{"bundleId":"test.app","arguments":"--test","environment":{"mode":"test"},"asAppUnderTest":true}]`, "POST", "/wda/apps/launch", `{"bundleId":"test.app","arguments":["--test"],"environment":{"mode":"test"},"asAppUnderTest":true}`, ""},
		{"ios/terminate", "terminateApp", "", `[{"bundleId":"test.app"}]`, "POST", "/wda/apps/terminate", `{"bundleId":"test.app"}`, `true`},
		{"ios/terminate legacy", "", "/appium/device/terminate_app", `{"appId":"test.app"}`, "POST", "/wda/apps/terminate", `{"bundleId":"test.app"}`, `true`},
		{"ios/state legacy", "", "/appium/device/app_state", `{"bundleId":"test.app"}`, "POST", "/wda/apps/state", `{"bundleId":"test.app"}`, `4`},
		{"ios/state", "queryAppState", "", `[{"bundleId":"test.app"}]`, "POST", "/wda/apps/state", `{"bundleId":"test.app"}`, `4`},
		{"ios/background", "backgroundApp", "", `[{"seconds":2.5}]`, "POST", "/wda/deactivateApp", `{"duration":2.5}`, ""},
		{"ios/background legacy", "", "/appium/app/background", `{"seconds":-1}`, "POST", "^/wda/homescreen", `{}`, ""},
		{"ios/hide legacy", "", "/appium/device/hide_keyboard", `{"strategy":"pressKey","keyName":"Return","keyCode":13}`, "POST", "/wda/keyboard/dismiss", `{"keyNames":["13","Return","done"]}`, `true`},
		{"ios/hide no args", "hideKeyboard", "", `[]`, "POST", "/wda/keyboard/dismiss", `{"keyNames":["done"]}`, ""},
		{"ios/hide explicit done", "hideKeyboard", "/execute", `[{"keys":["done","Go"]}]`, "POST", "/wda/keyboard/dismiss", `{"keyNames":["done","Go"]}`, ""},
		{"ios/keyboard shown", "isKeyboardShown", "", `[]`, "POST", "/element", `{"using":"class name","value":"XCUIElementTypeKeyboard"}`, `true`},
		{"ios/keyboard absent", "", "GET /appium/device/is_keyboard_shown", "", "POST", "/element", `{"using":"class name","value":"XCUIElementTypeKeyboard"}`, `false`},
		{"ios/keys", "keys", "", `[{"keys":["a",{"key":"b","modifierFlags":2}]}]`, "POST", "/wda/element/0/keyboardInput", `{"keys":["a",{"key":"b","modifierFlags":2}]}`, ""},
		{"ios/link", "deepLink", "", `[{"url":"example://here","bundleId":"test.app","unknown":1}]`, "POST", "/url", `{"url":"example://here","bundleId":"test.app"}`, ""},
		{"ios/orientation", "", "GET /appium/device/orientation", "", "GET", "/orientation", "", ""},
		{"ios/simulated location set", "setSimulatedLocation", "", `[{"latitude":41,"longitude":29}]`, "POST", "/wda/simulatedLocation", `{"latitude":41,"longitude":29}`, ""},
		{"ios/simulated location get", "getSimulatedLocation", "", `[]`, "GET", "/wda/simulatedLocation", "", ""},
		{"ios/simulated location reset", "resetSimulatedLocation", "", `[]`, "DELETE", "/wda/simulatedLocation", "", ""},
		{"ios/clipboard set", "setClipboard", "", `[{"content":"aGVsbG8=","contentType":"plaintext","label":"ignore"}]`, "POST", "/wda/setPasteboard", `{"content":"aGVsbG8=","contentType":"plaintext"}`, ""},
		{"ios/clipboard get legacy", "", "/appium/device/get_clipboard", `{"contentType":"url"}`, "POST", "/wda/getPasteboard", `{"contentType":"url"}`, `"aGVsbG8="`},
		{"ios/lock", "", "/appium/device/lock", `{}`, "POST", "/wda/lock", "", ""},
		{"ios/unlock", "", "/appium/device/unlock", `{}`, "POST", "/wda/unlock", "", ""},
		{"ios/is locked", "isLocked", "", `[]`, "GET", "/wda/locked", "", `false`},
		{"ios/source", "source", "", `[{"format":"json","excludedAttributes":"visible,enabled"}]`, "GET", "/source?format=json&scope=AppiumAUT&excluded_attributes=visible%2Cenabled", "", ""},
		{"ios/alert accept", "alert", "", `[{"action":"accept","buttonLabel":"OK"}]`, "POST", "/alert/accept", `{"name":"OK"}`, ""},
		{"ios/alert dismiss", "alert", "", `[{"action":"dismiss"}]`, "POST", "/alert/dismiss", `{}`, ""},
		{"ios/alert buttons", "alert", "", `[{"action":"getButtons","buttonLabel":"ignore"}]`, "GET", "/wda/alert/buttons", "", `["OK","Cancel"]`},
		{"ios/active app", "activeAppInfo", "", `[]`, "GET", "/wda/activeAppInfo", "", ""},
		{"ios/swipe screen", "swipe", "", `[{"direction":"left","velocity":321}]`, "POST", "/wda/swipe", `{"direction":"left","velocity":321}`, ""},
		{"ios/swipe element", "swipe", "", `[{"direction":"up","elementId":{"element-6066-11e4-a52e-4f735466cecf":"id#1"}}]`, "POST", "/wda/element/id%231/swipe", `{"direction":"up"}`, ""},
		{"ios/scroll", "scroll", "", `[{"direction":"down","distance":0.5,"elementId":"el"}]`, "POST", "/wda/element/el/scroll", `{"direction":"down","distance":0.5}`, ""},
		{"ios/scroll strategy", "scroll", "", `[{"name":"last","direction":"down","distance":1}]`, "POST", "/wda/scroll", `{"name":"last"}`, ""},
		{"ios/tap", "tap", "", `[{"x":4,"y":5}]`, "POST", "/wda/tap", `{"x":4,"y":5}`, ""},
		{"ios/double tap", "doubleTap", "", `[{"elementId":{"ELEMENT":"el"}}]`, "POST", "/wda/element/el/doubleTap", `{}`, ""},
		{"ios/two finger tap", "twoFingerTap", "", `[]`, "POST", "/wda/twoFingerTap", "", ""},
		{"ios/pinch", "pinch", "", `[{"scale":1.5,"velocity":2}]`, "POST", "/wda/pinch", `{"scale":1.5,"velocity":2}`, ""},
		{"ios/touch hold", "touchAndHold", "", `[{"duration":0.5,"x":1,"y":2}]`, "POST", "/wda/touchAndHold", `{"duration":0.5,"x":1,"y":2}`, ""},
		{"ios/drag", "dragFromToForDuration", "", `[{"duration":1,"fromX":1,"fromY":2,"toX":3,"toY":4}]`, "POST", "/wda/dragfromtoforduration", `{"duration":1,"fromX":1,"fromY":2,"toX":3,"toY":4}`, ""},
		{"ios/scroll to", "scrollToElement", "", `[{"elementId":"el"}]`, "POST", "/wda/element/el/scrollTo", `{}`, ""},
		{"android/orientation", "", "GET /appium/device/orientation", "", "GET", "/orientation", `{}`, ""},
		{"android/clipboard set", "setClipboard", "", `[{"content":"aGVsbG8=","label":"sample"}]`, "POST", "/appium/device/set_clipboard", `{"content":"aGVsbG8=","contentType":"plaintext","label":"sample"}`, ""},
		{"android/clipboard get", "getClipboard", "", `[]`, "POST", "/appium/device/get_clipboard", `{}`, `"aGVsbG8="`},
		{"android/press key", "pressKey", "", `[{"keycode":4,"metastate":1,"flags":2,"isLongPress":false}]`, "POST", "/appium/device/press_keycode", `{"keycode":4,"metastate":1,"flags":2}`, ""},
		{"android/long press key", "pressKey", "", `[{"keycode":4,"isLongPress":true,"source":257}]`, "POST", "/appium/device/long_press_keycode", `{"keycode":4,"source":257}`, ""},
		{"android/notifications", "", "/appium/device/open_notifications", `{}`, "POST", "/appium/device/open_notifications", `{}`, ""},
		{"android/device", "deviceInfo", "", `[]`, "GET", "/appium/device/info", "", ""},
		{"android/battery", "batteryInfo", "", `[]`, "GET", "/appium/device/battery_info", `{}`, ""},
		{"android/alert accept", "acceptAlert", "", `[{"buttonLabel":"OK"}]`, "POST", "/alert/accept", `{"buttonLabel":"OK"}`, ""},
		{"android/alert dismiss", "dismissAlert", "", `[]`, "POST", "/alert/dismiss", `{}`, ""},
		{"android/click", "clickGesture", "", `[{"elementId":"el","x":1,"y":2}]`, "POST", "/appium/gestures/click", `{"origin":{"element-6066-11e4-a52e-4f735466cecf":"el"},"offset":{"x":1,"y":2}}`, ""},
		{"android/double click", "doubleClickGesture", "", `[{"x":4,"y":5}]`, "POST", "/appium/gestures/double_click", `{"offset":{"x":4,"y":5}}`, ""},
		{"android/long click", "longClickGesture", "", `[{"elementId":{"ELEMENT":"el"},"duration":400}]`, "POST", "/appium/gestures/long_click", `{"origin":{"element-6066-11e4-a52e-4f735466cecf":"el"},"duration":400}`, ""},
		{"android/drag", "dragGesture", "", `[{"startX":1,"startY":2,"endX":3,"endY":4,"speed":50}]`, "POST", "/appium/gestures/drag", `{"start":{"x":1,"y":2},"end":{"x":3,"y":4},"speed":50}`, ""},
		{"android/swipe", "swipeGesture", "", `[{"direction":"left","percent":0.75,"left":1,"top":2,"width":3,"height":4,"unused":5}]`, "POST", "/appium/gestures/swipe", `{"direction":"left","percent":0.75,"area":{"left":1,"top":2,"width":3,"height":4}}`, ""},
		{"android/scroll gesture", "scrollGesture", "", `[{"direction":"down","percent":1.5,"elementId":"el","left":1}]`, "POST", "/appium/gestures/scroll", `{"direction":"down","percent":1.5,"origin":{"element-6066-11e4-a52e-4f735466cecf":"el"}}`, `true`},
		{"android/fling", "flingGesture", "", `[{"direction":"down","elementId":"el","speed":1000}]`, "POST", "/appium/gestures/fling", `{"direction":"down","origin":{"element-6066-11e4-a52e-4f735466cecf":"el"},"speed":1000}`, `false`},
		{"android/pinch open", "pinchOpenGesture", "", `[{"percent":0.5,"elementId":"el"}]`, "POST", "/appium/gestures/pinch_open", `{"percent":0.5,"origin":{"element-6066-11e4-a52e-4f735466cecf":"el"}}`, ""},
		{"android/pinch close", "pinchCloseGesture", "", `[{"percent":0.5,"elementId":"el"}]`, "POST", "/appium/gestures/pinch_close", `{"percent":0.5,"origin":{"element-6066-11e4-a52e-4f735466cecf":"el"}}`, ""},
		{"android/scroll selector", "scroll", "", `[{"strategy":"accessibility id","selector":"last","maxSwipes":5,"elementId":"el"}]`, "POST", "/gestures/scroll_to", `{"origin":{"element-6066-11e4-a52e-4f735466cecf":"el"},"params":{"strategy":"accessibility id","selector":"last","maxSwipes":5}}`, ""},
		{"android/scroll back", "scrollBackTo", "", `[{"elementId":"el","elementToId":"other#1"}]`, "POST", "/appium/element/el/scroll_to/other%231", `{}`, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			inner := startInner(t, func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path == "/session" || r.Method == "DELETE" && r.URL.Path == "/session/inner-1" {
					return false
				}
				if tc.name == "ios/keyboard absent" {
					w.WriteHeader(http.StatusNotFound)
					fmt.Fprint(w, `{"value":{"error":"no such element","message":"no keyboard"}}`)
					return true
				}
				value := tc.value
				if value == "" {
					value = "null"
				}
				if tc.name == "ios/hide legacy" || tc.name == "ios/keyboard shown" {
					value = "null"
				}
				fmt.Fprintf(w, `{"value":%s}`, value)
				return true
			})
			b := inner.broker()
			s := testServer(t, b, Options{})
			platform := iosRequest
			if strings.HasPrefix(tc.name, "android/") {
				platform = androidRequest
			}
			id := create(t, s, "/wd/hub/session", platform)
			method, route, input := "POST", tc.route, tc.input
			if methodName, suffix, ok := strings.Cut(route, " "); ok {
				method, route = methodName, suffix
			}
			if tc.mobile != "" {
				if route == "" {
					route = "/execute/sync"
				}
				input = mobileScript(tc.mobile, input)
			}
			path := "/wd/hub/session/" + id + route
			got := call(s, method, path, input, "Bearer alpha")
			if got.Code != 200 {
				t.Fatalf("response = %d %s", got.Code, got.Body)
			}
			value := tc.value
			if value == "" {
				value = "null"
			}
			assertJSON(t, got.Body.String(), `{"value":`+value+`}`)
			requests := inner.requests()
			if len(requests) != 2 {
				t.Fatalf("expected one inner command after session creation: %v", requests)
			}
			request := requests[1]
			wantPath, standalone := strings.CutPrefix(tc.inner, "^")
			if !standalone {
				wantPath = "/session/inner-1" + wantPath
			}
			if request.method != tc.method || request.uri != wantPath {
				t.Fatalf("inner command = %s %s, want %s %s", request.method, request.uri, tc.method, wantPath)
			}
			if tc.body == "" {
				if request.body != "" {
					t.Fatalf("unexpected inner body: %s", request.body)
				}
			} else {
				assertJSON(t, request.body, tc.body)
			}
			b.mu.Lock()
			defer b.mu.Unlock()
			if len(b.tools) != 0 || len(b.records) != 1 || b.records[0].path != path || b.records[0].method != method {
				t.Fatalf("tool or activity: %v %v", b.tools, b.records)
			}
		})
	}
}

func TestAppiumToolMappings(t *testing.T) {
	tests := []struct {
		name, platform, route, body, tool, args, answer, value string
	}{
		{"ios remove", iosRequest, "/appium/device/remove_app", `{"bundleId":"test.app"}`, "app_uninstall", `{"bundle_id":"test.app"}`, "", `true`},
		{"ios installed", iosRequest, "/appium/device/app_installed", `{"appId":"test.app"}`, "app_state", `{"bundle_id":"test.app"}`, `{"structuredContent":{"apps":[{"installed":true}]}}`, `true`},
		{"ios press", iosRequest, "/execute", mobileScript("pressButton", `[{"name":"volumeUp"}]`), "press", `{"button":"volup"}`, "", `null`},
		{"android press", androidRequest, "/execute/sync", mobileScript("pressButton", `[{"name":" Back "}]`), "press", `{"button":"back"}`, "", `null`},
		{"ios legacy GPS", iosRequest, "/location", `{"location":{"latitude":"41.2","longitude":29}}`, "sim_location", `{"action":"set","lat":41.2,"lon":29}`, "", `{"latitude":41.2,"longitude":29,"altitude":0}`},
		// x86sim has no altitude: the position is set and the answer says altitude 0, as Appium does where it cannot set one
		{"ios GPS with altitude", iosRequest, "/location", `{"location":{"latitude":41.0082,"longitude":28.9784,"altitude":10}}`, "sim_location", `{"action":"set","lat":41.0082,"lon":28.9784}`, "", `{"latitude":41.0082,"longitude":28.9784,"altitude":0}`},
		{"ios orientation", iosRequest, "/appium/device/orientation", `{"orientation":"landscape"}`, "sim_orientation", `{"set":"landscapeLeft"}`, "", `null`},
		{"android activate", androidRequest, "/appium/device/activate_app", `{"appId":"test.app"}`, "app_launch", `{"bundle_id":"test.app"}`, "", `null`},
		{"android launch", androidRequest, "/execute/sync", mobileScript("launchApp", `[{"appId":"test.app"}]`), "app_launch", `{"bundle_id":"test.app"}`, "", `null`},
		{"android stop", androidRequest, "/execute/sync", mobileScript("terminateApp", `[{"appId":"test.app"}]`), "app_terminate", `{"bundle_id":"test.app"}`, "", `true`},
		{"android remove", androidRequest, "/execute/sync", mobileScript("removeApp", `[{"appId":"test.app"}]`), "app_uninstall", `{"bundle_id":"test.app"}`, "", `true`},
		{"android clear", androidRequest, "/execute/sync", mobileScript("clearApp", `[{"appId":"test.app"}]`), "app_clear_data", `{"bundle_id":"test.app"}`, "", `null`},
		{"android state", androidRequest, "/execute/sync", mobileScript("queryAppState", `[{"appId":"test.app"}]`), "app_state", `{"bundle_id":"test.app"}`, `{"structuredContent":{"apps":[{"installed":true,"state":4}]}}`, "4"},
		{"android installed", androidRequest, "/execute/sync", mobileScript("isAppInstalled", `[{"appId":"test.app"}]`), "app_state", `{"bundle_id":"test.app"}`, `{"structuredContent":{"apps":[{"installed":false,"state":0}]}}`, "false"},
		{"android url", androidRequest, "/url", `{"url":"https://example.test"}`, "open_url", `{"url":"https://example.test"}`, "", `null`},
		{"android deep link", androidRequest, "/execute/sync", mobileScript("deepLink", `[{"url":"example://view","waitForLaunch":true}]`), "open_url", `{"url":"example://view"}`, "", `null`},
		{"android GPS", androidRequest, "/execute/sync", mobileScript("setGeolocation", `[{"latitude":1,"longitude":2}]`), "sim_location", `{"action":"set","lat":1,"lon":2}`, "", `null`},
		{"android legacy GPS", androidRequest, "/location", `{"location":{"latitude":1,"longitude":2}}`, "sim_location", `{"action":"set","lat":1,"lon":2}`, "", `null`},
		{"android orientation", androidRequest, "/appium/device/orientation", `{"orientation":"PORTRAIT"}`, "sim_orientation", `{"set":"portrait"}`, "", `null`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			inner := startInner(t, nil)
			b := inner.broker()
			b.toolResult = json.RawMessage(tc.answer)
			s := testServer(t, b, Options{})
			id := create(t, s, "/session", tc.platform)
			path := "/session/" + id + tc.route
			got := call(s, "POST", path, tc.body, "Bearer alpha")
			if got.Code != http.StatusOK {
				t.Fatalf("response = %d %s", got.Code, got.Body)
			}
			assertJSON(t, got.Body.String(), `{"value":`+tc.value+`}`)
			if requests := inner.requests(); len(requests) != 1 {
				t.Fatalf("unexpected inner request: %v", requests[1:])
			}
			b.mu.Lock()
			defer b.mu.Unlock()
			if len(b.tools) != 1 {
				t.Fatalf("tool calls = %v", b.tools)
			}
			tool := b.tools[0]
			if tool.caller != "leader" || tool.id != id || tool.name != tc.tool {
				t.Fatalf("tool = %+v, want %s for %s", tool, tc.tool, id)
			}
			args, _ := json.Marshal(tool.args)
			assertJSON(t, string(args), tc.args)
		})
	}
}

func TestAppiumContextsAndErrors(t *testing.T) {
	tests := []struct {
		name, platform, method, route, body string
		status                              int
		code, message, value                string
	}{
		{"contexts", iosRequest, "GET", "/contexts", "", 200, "", "", `["NATIVE_APP"]`},
		{"current context", androidRequest, "GET", "/context", "", 200, "", "", `"NATIVE_APP"`},
		{"set context", iosRequest, "POST", "/context", `{"name":"NATIVE_APP"}`, 200, "", "", `null`},
		{"mobile contexts", androidRequest, "POST", "/execute/sync", mobileScript("getContexts", `[]`), 200, "", "", `["NATIVE_APP"]`},
		{"webview", androidRequest, "POST", "/context", `{"name":"WEBVIEW_test.app"}`, 404, "no such context", "web views are not supported", ""},
		{"bad context args", iosRequest, "POST", "/context", `[]`, 400, "invalid argument", "argument object", ""},
		{"altitude not a number", iosRequest, "POST", "/location", `{"location":{"latitude":1,"longitude":2,"altitude":"high"}}`, 400, "invalid argument", "", ""},
		{"missing context", androidRequest, "POST", "/context", `{}`, 400, "invalid argument", "name", ""},
		{"install legacy", iosRequest, "POST", "/appium/device/install_app", `{"appPath":"/client/test.ipa"}`, 500, "unsupported operation", "unsupported: upload the app with graftdeck:upload", ""},
		{"install mobile", androidRequest, "POST", "/execute/sync", mobileScript("installApp", `[{"appPath":"/client/test.apk"}]`), 500, "unsupported operation", "upload the app", ""},
		{"install APKs", androidRequest, "POST", "/execute/sync", mobileScript("installMultipleApks", `[]`), 500, "unsupported operation", "upload the app", ""},
		{"push", iosRequest, "POST", "/appium/device/push_file", `{"path":"/client/file"}`, 500, "unsupported operation", "pushing files", ""},
		{"pull", androidRequest, "POST", "/appium/device/pull_file", `{}`, 500, "unsupported operation", "pulling files", ""},
		{"pull folder", iosRequest, "POST", "/appium/device/pull_folder", `{}`, 500, "unsupported operation", "pulling folders", ""},
		{"delete file", androidRequest, "POST", "/execute/sync", mobileScript("deleteFile", `[]`), 500, "unsupported operation", "deleting device files", ""},
		{"start recording", iosRequest, "POST", "/appium/start_recording_screen", `{}`, 500, "unsupported operation", "screen recording", ""},
		{"stop recording", androidRequest, "POST", "/appium/stop_recording_screen", `{}`, 500, "unsupported operation", "screen recording", ""},
		{"invalid execute args", iosRequest, "POST", "/execute/sync", mobileScript("swipe", `{"direction":"left"}`), 400, "invalid argument", "argument object", ""},
		{"invalid element path", iosRequest, "POST", "/execute/sync", mobileScript("swipe", `[{"direction":"left","elementId":"../element"}]`), 400, "invalid argument", "path segment", ""},
		{"invalid direction", iosRequest, "POST", "/execute", mobileScript("swipe", `[{"direction":"backwards"}]`), 400, "invalid argument", "direction", ""},
		{"invalid area", androidRequest, "POST", "/execute/sync", mobileScript("swipeGesture", `[{"direction":"left","percent":0.5,"left":10}]`), 400, "invalid argument", "width and height", ""},
		{"wrong app id type", androidRequest, "POST", "/appium/device/activate_app", `{"appId":123}`, 400, "invalid argument", "appId", ""},
		{"bad location", iosRequest, "POST", "/location", `{"location":{"latitude":"NaN","longitude":10}}`, 400, "invalid argument", "latitude and longitude", ""},
		{"android hide keyboard", androidRequest, "POST", "/appium/device/hide_keyboard", `{}`, 500, "unsupported operation", "IME visibility", ""},
		{"android hide keyboard mobile", androidRequest, "POST", "/execute", mobileScript("hideKeyboard", `[]`), 500, "unsupported operation", "IME visibility", ""},
		{"android keyboard visibility", androidRequest, "GET", "/appium/device/is_keyboard_shown", "", 500, "unsupported operation", "IME visibility", ""},
		{"android GPS get", androidRequest, "GET", "/location", "", 500, "unsupported operation", "Appium Settings", ""},
		{"android mobile GPS get", androidRequest, "POST", "/execute", mobileScript("getGeolocation", `[]`), 500, "unsupported operation", "Appium Settings", ""},
		{"android mobile GPS reset", androidRequest, "POST", "/execute", mobileScript("resetGeolocation", `[]`), 500, "unsupported operation", "Appium Settings", ""},
		{"android lock", androidRequest, "POST", "/appium/device/lock", `{}`, 500, "unsupported operation", "ADB", ""},
		{"android unlock", androidRequest, "POST", "/appium/device/unlock", `{}`, 500, "unsupported operation", "ADB", ""},
		{"android lock state", androidRequest, "GET", "/appium/device/is_locked", "", 500, "unsupported operation", "ADB", ""},
		{"android background", androidRequest, "POST", "/appium/app/background", `{"seconds":5}`, 500, "unsupported operation", "ADB task state", ""},
		{"android package links", androidRequest, "POST", "/execute/sync", mobileScript("deepLink", `[{"url":"example://view","package":"test.app"}]`), 500, "unsupported operation", "explicit package", ""},
		{"android links without wait", androidRequest, "POST", "/execute/sync", mobileScript("deepLink", `[{"url":"example://view","waitForLaunch":false}]`), 500, "unsupported operation", "without waiting", ""},
		{"android keepData", androidRequest, "POST", "/appium/device/remove_app", `{"appId":"test.app","options":{"keepData":true}}`, 500, "unsupported operation", "keepData", ""},
		{"android clipboard image", androidRequest, "POST", "/appium/device/set_clipboard", `{"contentType":"image"}`, 500, "unsupported operation", "plaintext", ""},
		{"ios xpc clipboard", iosRequest, "POST", "/execute/sync", mobileScript("getClipboard", `[{"mode":"xpc"}]`), 500, "unsupported operation", "RemoteXPC", ""},
		{"ios timed lock", iosRequest, "POST", "/appium/device/lock", `{"seconds":5}`, 500, "unsupported operation", "timed device locking", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			inner := startInner(t, nil)
			b := inner.broker()
			s := testServer(t, b, Options{})
			id := create(t, s, "/session", tc.platform)
			got := call(s, tc.method, "/session/"+id+tc.route, tc.body, "Bearer alpha")
			if got.Code != tc.status {
				t.Fatalf("response = %d %s, want %d", got.Code, got.Body, tc.status)
			}
			if tc.code == "" {
				assertJSON(t, got.Body.String(), `{"value":`+tc.value+`}`)
			} else {
				var envelope struct{ Value errorValue }
				if err := json.Unmarshal(got.Body.Bytes(), &envelope); err != nil ||
					envelope.Value.Error != tc.code || !strings.Contains(envelope.Value.Message, tc.message) {
					t.Fatalf("response = %s, want error %q containing %q", got.Body, tc.code, tc.message)
				}
			}
			if requests := inner.requests(); len(requests) != 1 {
				t.Fatalf("unexpected inner request: %v", requests[1:])
			}
			b.mu.Lock()
			defer b.mu.Unlock()
			if len(b.tools) != 0 || len(b.records) != 1 || b.records[0].status != tc.status {
				t.Fatalf("tool or activity: %v %v", b.tools, b.records)
			}
		})
	}
}

func TestAppiumToolFailures(t *testing.T) {
	for _, tc := range []struct {
		name, result, code string
		err                error
	}{
		{"backend error", "", "unknown error", errors.New("private backend detail")},
		{"MCP error", `{"isError":true,"content":[{"type":"text","text":"private backend detail"}]}`, "unknown error", nil},
		{"invalid result", "oops", "unknown error", nil},
		{"unavailable state", `{"structuredContent":{"apps":[{"installed":true}]}}`, "unsupported operation", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inner := startInner(t, nil)
			b := inner.broker()
			b.toolResult, b.toolError = json.RawMessage(tc.result), tc.err
			s := testServer(t, b, Options{})
			id := create(t, s, "/session", androidRequest)
			path := "/session/" + id + "/appium/device/app_state"
			body := `{"appId":"test.app"}`
			if got := call(s, "POST", path, body, "Bearer beta"); got.Code != 404 {
				t.Fatalf("non-owner response = %d %s", got.Code, got.Body)
			}
			got := call(s, "POST", path, body, "Bearer alpha")
			if got.Code != 500 || !strings.Contains(got.Body.String(), `"error":"`+tc.code+`"`) ||
				strings.Contains(got.Body.String(), "private backend detail") {
				t.Fatalf("response = %d %s", got.Code, got.Body)
			}
			b.mu.Lock()
			defer b.mu.Unlock()
			if len(b.tools) != 1 || b.tools[0].caller != "leader" {
				t.Fatalf("tool calls = %v", b.tools)
			}
		})
	}
}

func TestAppiumPassThrough(t *testing.T) {
	for _, platform := range []string{iosRequest, androidRequest} {
		inner := startInner(t, nil)
		b := inner.broker()
		s := testServer(t, b, Options{})
		id := create(t, s, "/session", platform)
		tests := []struct{ method, uri, body string }{
			{"POST", "/element/el%231/click", "{}"},
			{"GET", "/element/el%231/attribute/text?foo=bar%2Bb", ""},
			{"GET", "/source", ""},
			{"GET", "/screenshot", ""},
			{"GET", "/orientation", ""},
			{"POST", "/actions", `{"actions":[]}`},
			{"GET", "/appium/settings", ""},
			{"POST", "/execute/sync", " { \"script\":\"return 42\", \"args\":[] }\n"},
			{"POST", "/execute", " { \"script\":\"mobile: futureCommand\", \"args\":{} }\n"},
			{"PATCH", "/appium/custom/", "test body"},
		}
		if platform == iosRequest {
			// Android's find bodies are translated for the UiAutomator2 server (TestUiAutomator2FindBodies).
			tests = append(tests, struct{ method, uri, body string }{"POST", "/element?foo=bar%2Bb", " { \"using\":\"accessibility id\", \"value\":\"test\" }\n"})
		}
		for i, tc := range tests {
			path := "/session/" + id + tc.uri
			if got := call(s, tc.method, path, tc.body, "Bearer alpha"); got.Code != 200 {
				t.Fatalf("%s %s: %d %s", tc.method, tc.uri, got.Code, got.Body)
			}
			got := inner.requests()[i+1]
			if got.method != tc.method || got.uri != "/session/inner-1"+tc.uri || got.body != tc.body {
				t.Fatalf("%s %s changed to %s %s %q", tc.method, tc.uri, got.method, got.uri, got.body)
			}
		}
	}
}

func TestAppiumRejectsUnknownButtons(t *testing.T) {
	inner := startInner(t, nil)
	b := inner.broker()
	s := testServer(t, b, Options{})
	ios := create(t, s, "/session", iosRequest)
	android := create(t, s, "/session", androidRequest)
	for _, tc := range []struct{ session, button string }{{ios, "arbitrary"}, {android, "arbitrary"}, {android, "siri"}, {ios, "recents"}} {
		body := mobileScript("pressButton", fmt.Sprintf(`[{"name":%q}]`, tc.button))
		assertError(t, call(s, http.MethodPost, "/session/"+tc.session+"/execute/sync", body, "Bearer alpha"), 400, "invalid argument")
	}
	if len(b.tools) != 0 || len(inner.requests()) != 2 {
		t.Errorf("invalid buttons reached automation: tools=%v, inner requests=%d", b.tools, len(inner.requests()))
	}
}

func TestAppiumURLSchemes(t *testing.T) {
	inner := startInner(t, nil)
	b := inner.broker()
	s := testServer(t, b, Options{})
	ios := create(t, s, "/session", iosRequest)
	android := create(t, s, "/session", androidRequest)
	for _, id := range []string{ios, android} {
		for _, link := range []string{"FiLe:///example", "content://example", "data:text/plain,example", "noScheme", "https:///missing-host"} {
			body := fmt.Sprintf(`{"url":%q}`, link)
			assertError(t, call(s, http.MethodPost, "/session/"+id+"/url", body, "Bearer alpha"), 400, "invalid argument")
			assertError(t, call(s, http.MethodPost, "/session/"+id+"/execute/sync", mobileScript("deepLink", "["+body+"]"), "Bearer alpha"), 400, "invalid argument")
		}
	}
	if len(b.tools) != 0 || len(inner.requests()) != 2 {
		t.Fatalf("invalid links reached automation: tools=%v, inner requests=%d", b.tools, len(inner.requests()))
	}
	w := call(s, http.MethodPost, "/session/"+ios+"/url", `{"url":"example://here","bundleId":"test.app","idleTimeoutMs":250}`, "Bearer alpha")
	if w.Code != http.StatusOK {
		t.Fatalf("valid deep link: %d %s", w.Code, w.Body)
	}
	assertJSON(t, inner.requests()[2].body, `{"url":"example://here","bundleId":"test.app","idleTimeoutMs":250}`)
}

func TestAppiumRefusesDirectDeviceRoutes(t *testing.T) {
	inner := startInner(t, nil)
	b := inner.broker()
	s := testServer(t, b, Options{})
	ios := create(t, s, "/session", iosRequest)
	android := create(t, s, "/session", androidRequest)
	for _, tc := range []struct{ id, method, path string }{
		{ios, http.MethodPost, "/wda/touch_id"},
		{ios, http.MethodPost, "/wda/video/start"},
		{ios, http.MethodPost, "/wda/%76ideo/stop/"},
		{ios, http.MethodGet, "/wda/video"},
		{android, http.MethodPost, "/appium/device/shell"},
		{android, http.MethodPost, "/appium/device/delete_file"},
		{android, http.MethodPost, "/se/file"},
	} {
		assertError(t, call(s, tc.method, "/session/"+tc.id+tc.path, "", "Bearer alpha"), 500, "unsupported operation")
	}
	if len(inner.requests()) != 2 || len(b.biometrics) != 0 || len(b.tools) != 0 {
		t.Error("refused routes reached automation")
	}
}

func TestAppiumIOSGeolocation(t *testing.T) {
	for _, tc := range []struct {
		name, simulated, device, want string
		status                        int
	}{
		{"simulated", `{"latitude":1,"longitude":2,"altitude":5}`, "", `{"value":{"latitude":1,"longitude":2,"altitude":0}}`, 200},
		{"device", `{"latitude":null,"longitude":null}`, `{"latitude":1,"longitude":2,"altitude":5,"authorizationStatus":3}`, `{"value":{"latitude":1,"longitude":2,"altitude":5}}`, 200},
		{"permission", `{"latitude":null,"longitude":null}`, `{"authorizationStatus":0}`, `{"value":{"error":"unknown error","message":"location access for WebDriverAgent must be set to Always","stacktrace":""}}`, 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inner := startInner(t, func(w http.ResponseWriter, r *http.Request) bool {
				switch r.URL.Path {
				case "/session/inner-1/wda/simulatedLocation":
					fmt.Fprintf(w, `{"value":%s}`, tc.simulated)
				case "/session/inner-1/wda/device/location":
					fmt.Fprintf(w, `{"value":%s}`, tc.device)
				default:
					return false
				}
				return true
			})
			s := testServer(t, inner.broker(), Options{})
			id := create(t, s, "/session", iosRequest)
			got := call(s, "GET", "/session/"+id+"/location", "", "Bearer alpha")
			if got.Code != tc.status {
				t.Fatalf("response = %d %s", got.Code, got.Body)
			}
			assertJSON(t, got.Body.String(), tc.want)
			want := []string{"/session/inner-1/wda/simulatedLocation"}
			if tc.device != "" {
				want = append(want, "/session/inner-1/wda/device/location")
			}
			requests := inner.requests()[1:]
			if len(requests) != len(want) {
				t.Fatalf("unexpected location requests: %v", requests)
			}
			for i, r := range requests {
				if r.uri != want[i] || r.method != "GET" || r.body != "" {
					t.Fatalf("request %d = %s %s %q", i, r.method, r.uri, r.body)
				}
			}
		})
	}
}
