package webdriver

import (
	"encoding/json"
	"errors"
	"fmt"
)

// References in this table are driver paths under their respective package/build/lib directories.
var androidAppium = map[string]appiumCommand{
	"activateApp":        deviceApp("app_launch", false),                                                             // android commands/app-management.js: activateApp
	"launchApp":          deviceApp("app_launch", false),                                                             // android commands/app-management.js: activateApp equivalent
	"terminateApp":       deviceApp("app_terminate", true),                                                           // android commands/app-management.js: terminateApp
	"removeApp":          androidRemoveApp,                                                                           // android commands/app-management.js: mobileRemoveApp
	"queryAppState":      appStateTool(true),                                                                         // android commands/app-management.js: queryAppState
	"isAppInstalled":     appStateTool(false),                                                                        // android commands/app-management.js: mobileIsAppInstalled
	"clearApp":           deviceApp("app_clear_data", false),                                                         // android commands/app-management.js: mobileClearApp
	"deepLink":           androidOpenURL,                                                                             // uiautomator2 commands/navigation.js: mobileDeepLink/setUrl
	"setLocation":        setDeviceLocation,                                                                          // android commands/geolocation.js: setGeoLocation
	"setGeolocation":     deviceLocation,                                                                             // android commands/geolocation.js: mobileSetGeolocation
	"getLocation":        unsupportedAppium("reading Android GPS coordinates requires Appium Settings"),              // android commands/geolocation.js
	"getGeolocation":     unsupportedAppium("reading Android GPS coordinates requires Appium Settings"),              // android commands/geolocation.js
	"resetGeolocation":   unsupportedAppium("resetting Android GPS coordinates requires Appium Settings"),            // android commands/geolocation.js
	"hideKeyboard":       unsupportedAppium("Android keyboard dismissal requires an IME visibility check over ADB"),  // android commands/keyboard.js: hideKeyboard
	"legacyHideKeyboard": unsupportedAppium("Android keyboard dismissal requires an IME visibility check over ADB"),  // android commands/keyboard.js: hideKeyboard
	"isKeyboardShown":    unsupportedAppium("Android keyboard visibility requires an IME visibility check over ADB"), // android commands/keyboard.js: isKeyboardShown
	"getClipboard":       forwardAppium("POST", "/appium/device/get_clipboard"),                                      // uiautomator2 commands/clipboard.js: getClipboard (pre-API 29)
	"setClipboard":       androidSetClipboard,                                                                        // uiautomator2 commands/clipboard.js: setClipboard
	"pressKey":           androidPressKey,                                                                            // uiautomator2 commands/keyboard.js: mobilePressKey
	"pressButton":        pressDeviceButton(true),                                                                    // Android HID button names
	"getOrientation":     forwardAppium("GET", "/orientation"),                                                       // uiautomator2 commands/misc.js: getOrientation
	"setOrientation":     deviceOrientation,                                                                          // uiautomator2 commands/misc.js: setOrientation (legacy device route)
	"openNotifications":  forwardAppium("POST", "/appium/device/open_notifications"),                                 // uiautomator2 commands/misc.js: openNotifications
	"deviceInfo":         appiumNoBody("GET", "/appium/device/info"),                                                 // uiautomator2 commands/misc.js: mobileGetDeviceInfo
	"batteryInfo":        forwardAppium("GET", "/appium/device/battery_info"),                                        // uiautomator2 commands/battery.js: mobileGetBatteryInfo
	"acceptAlert":        forwardAppium("POST", "/alert/accept", "buttonLabel"),                                      // uiautomator2 commands/alert.js: mobileAcceptAlert
	"dismissAlert":       forwardAppium("POST", "/alert/dismiss", "buttonLabel"),                                     // uiautomator2 commands/alert.js: mobileDismissAlert
	"clickGesture":       androidClick("click"),                                                                      // uiautomator2 commands/gestures.js: mobileClickGesture
	"doubleClickGesture": androidClick("double_click"),                                                               // uiautomator2 commands/gestures.js: mobileDoubleClickGesture
	"longClickGesture":   androidClick("long_click", "duration"),                                                     // uiautomator2 commands/gestures.js: mobileLongClickGesture
	"dragGesture":        androidDrag,                                                                                // uiautomator2 commands/gestures.js: mobileDragGesture
	"swipeGesture":       androidAreaGesture("swipe", "direction", "percent", "speed"),                               // uiautomator2 commands/gestures.js: mobileSwipeGesture
	"scrollGesture":      androidAreaGesture("scroll", "direction", "percent", "speed"),                              // uiautomator2 commands/gestures.js: mobileScrollGesture
	"flingGesture":       androidAreaGesture("fling", "direction", "speed"),                                          // uiautomator2 commands/gestures.js: mobileFlingGesture
	"pinchOpenGesture":   androidAreaGesture("pinch_open", "percent", "speed"),                                       // uiautomator2 commands/gestures.js: mobilePinchOpenGesture
	"pinchCloseGesture":  androidAreaGesture("pinch_close", "percent", "speed"),                                      // uiautomator2 commands/gestures.js: mobilePinchCloseGesture
	"scroll":             androidScroll,                                                                              // uiautomator2 commands/gestures.js: mobileScroll
	"scrollBackTo":       androidScrollBackTo,                                                                        // uiautomator2 commands/gestures.js: mobileScrollBackTo
	"lock":               unsupportedAppium("locking Android through Appium requires ADB lock state and controls"),   // android commands/lock.js
	"unlock":             unsupportedAppium("unlocking Android through Appium requires ADB lock state and controls"), // android commands/lock.js
	"isLocked":           unsupportedAppium("reading Android lock state requires ADB"),                               // android commands/lock.js
	"backgroundApp":      unsupportedAppium("Android Appium backgrounding requires ADB task state"),                  // android commands/app-management.js: background
}

func androidRemoveApp(args map[string]any) (appiumAction, error) {
	options, _ := args["options"].(map[string]any)
	if args["keepData"] == true || options["keepData"] == true {
		return unsupportedAppium("Android uninstall with keepData is unavailable through the gateway")(args)
	}
	return deviceApp("app_uninstall", true)(args)
}

func androidOpenURL(args map[string]any) (appiumAction, error) {
	value, err := appiumURL(args)
	if err != nil {
		return appiumAction{}, err
	}
	if args["package"] != nil && args["package"] != "" {
		return unsupportedAppium("opening Android deep links with an explicit package is unavailable through the gateway")(args)
	}
	if args["waitForLaunch"] == false {
		return unsupportedAppium("opening Android deep links without waiting is unavailable through the gateway")(args)
	}
	return appiumAction{tool: "open_url", args: map[string]any{"url": value}}, nil
}

func androidSetClipboard(args map[string]any) (appiumAction, error) {
	params := selectArgs(args, "content", "contentType", "label")
	if params["contentType"] == nil {
		params["contentType"] = "plaintext"
	}
	if params["contentType"] != "plaintext" {
		return unsupportedAppium("Android clipboard supports only plaintext")(args)
	}
	return appiumAction{method: "POST", path: "/appium/device/set_clipboard", args: params}, nil
}

func androidPressKey(args map[string]any) (appiumAction, error) {
	path := "/appium/device/press_keycode"
	if args["isLongPress"] == true {
		path = "/appium/device/long_press_keycode"
	}
	if _, ok := args["keycode"].(json.Number); !ok {
		return appiumAction{}, errors.New("keycode must be a number")
	}
	return forwardAppium("POST", path, "keycode", "metastate", "flags", "source")(args)
}

func androidOrigin(args, params map[string]any) (bool, error) {
	id, err := appiumElement(args["elementId"])
	if err != nil {
		return false, err
	}
	if id != "" {
		params["origin"] = map[string]string{w3cElement: id}
	}
	return id != "", nil
}

func androidPoint(params map[string]any, key string, x, y any) {
	_, xOK := x.(json.Number)
	_, yOK := y.(json.Number)
	if xOK && yOK {
		params[key] = map[string]any{"x": x, "y": y}
	}
}

func androidClick(gesture string, keys ...string) appiumCommand {
	return func(args map[string]any) (appiumAction, error) {
		action, _ := forwardAppium("POST", "/appium/gestures/"+gesture, keys...)(args)
		_, err := androidOrigin(args, action.args)
		androidPoint(action.args, "offset", args["x"], args["y"])
		return action, err
	}
}

func androidDrag(args map[string]any) (appiumAction, error) {
	action, _ := forwardAppium("POST", "/appium/gestures/drag", "speed")(args)
	_, err := androidOrigin(args, action.args)
	androidPoint(action.args, "start", args["startX"], args["startY"])
	androidPoint(action.args, "end", args["endX"], args["endY"])
	return action, err
}

func androidAreaGesture(gesture string, keys ...string) appiumCommand {
	return func(args map[string]any) (appiumAction, error) {
		action, _ := forwardAppium("POST", "/appium/gestures/"+gesture, keys...)(args)
		origin, err := androidOrigin(args, action.args)
		if err != nil {
			return appiumAction{}, err
		}
		area := selectArgs(args, "left", "top", "width", "height")
		numbers, provided := 0, 0
		for _, value := range area {
			if value != nil {
				provided++
			}
			if _, ok := value.(json.Number); ok {
				numbers++
			}
		}
		if numbers == 4 {
			action.args["area"] = area
		} else if provided != 0 && !origin {
			return appiumAction{}, errors.New("left, top, width and height must be provided together as numbers")
		}
		return action, nil
	}
}

func androidScroll(args map[string]any) (appiumAction, error) {
	for _, key := range []string{"strategy", "selector"} {
		if _, err := stringArg(args, key); err != nil {
			return appiumAction{}, err
		}
	}
	params := map[string]any{"params": selectArgs(args, "strategy", "selector", "maxSwipes", "direction", "fromStart")}
	_, err := androidOrigin(args, params)
	return appiumAction{method: "POST", path: "/gestures/scroll_to", args: params}, err
}

func androidScrollBackTo(args map[string]any) (appiumAction, error) {
	path := "/appium/element/"
	for i, key := range []string{"elementId", "elementToId"} {
		id, err := appiumElement(args[key])
		if err != nil || id == "" {
			return appiumAction{}, fmt.Errorf("%s must be an element reference or a non-empty string", key)
		}
		id, err = elementPath(id)
		if err != nil {
			return appiumAction{}, err
		}
		if i == 1 {
			path += "/scroll_to/"
		}
		path += id
	}
	return appiumAction{method: "POST", path: path, args: map[string]any{}}, nil
}
