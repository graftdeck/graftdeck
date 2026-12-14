package webdriver

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/graftdeck/graftdeck/internal/backend"
)

// References in this table are relative to appium-xcuitest-driver/package/build/lib.
var iosAppium = map[string]appiumCommand{
	"activateApp":            wdaApp("/wda/apps/activate"),                                                    // commands/app-management.js: mobileActivateApp
	"launchApp":              wdaLaunch,                                                                       // commands/app-management.js: mobileLaunchApp
	"terminateApp":           wdaApp("/wda/apps/terminate"),                                                   // commands/app-management.js: mobileTerminateApp
	"queryAppState":          wdaApp("/wda/apps/state"),                                                       // commands/app-management.js: mobileQueryAppState
	"isAppInstalled":         appStateTool(false),                                                             // commands/app-management.js: mobileIsAppInstalled (simulator)
	"removeApp":              deviceApp("app_uninstall", true),                                                // commands/app-management.js: mobileRemoveApp (simulator)
	"backgroundApp":          wdaBackground,                                                                   // commands/app-management.js: background
	"hideKeyboard":           wdaHideKeyboard(false),                                                          // commands/keyboard.js: mobileHideKeyboard
	"legacyHideKeyboard":     wdaHideKeyboard(true),                                                           // commands/keyboard.js: hideKeyboard
	"isKeyboardShown":        wdaFindKeyboard,                                                                 // commands/keyboard.js: isKeyboardShown
	"keys":                   wdaKeyboardInput,                                                                // commands/keyboard.js: mobileKeys
	"deepLink":               wdaDeepLink,                                                                     // commands/navigation.js: mobileDeepLink
	"pressButton":            pressDeviceButton(false),                                                        // commands/general.js: mobilePressButton (simulator HID)
	"getOrientation":         appiumNoBody("GET", "/orientation"),                                             // commands/orientation.js: getOrientation
	"setOrientation":         deviceOrientation,                                                               // commands/orientation.js: setOrientation (legacy device route)
	"setLocation":            wdaSetLocation,                                                                  // commands/location.js: setGeoLocation (simulator)
	"getLocation":            wdaGetLocation,                                                                  // commands/location.js: getGeoLocation
	"setSimulatedLocation":   forwardAppium("POST", "/wda/simulatedLocation", "latitude", "longitude"),        // commands/geolocation.js
	"getSimulatedLocation":   appiumNoBody("GET", "/wda/simulatedLocation"),                                   // commands/geolocation.js
	"resetSimulatedLocation": appiumNoBody("DELETE", "/wda/simulatedLocation"),                                // commands/geolocation.js
	"getClipboard":           wdaClipboard(false),                                                             // commands/clipboard.js: getClipboard
	"setClipboard":           wdaClipboard(true),                                                              // commands/clipboard.js: setClipboard
	"lock":                   wdaLock,                                                                         // commands/lock.js: lock
	"unlock":                 appiumNoBody("POST", "/wda/unlock"),                                             // commands/lock.js: unlock
	"isLocked":               appiumNoBody("GET", "/wda/locked"),                                              // commands/lock.js: isLocked
	"source":                 wdaSource,                                                                       // commands/source.js: mobileGetSource
	"alert":                  wdaAlert,                                                                        // commands/alert.js: mobileHandleAlert
	"activeAppInfo":          appiumNoBody("GET", "/wda/activeAppInfo"),                                       // commands/active-app-info.js
	"swipe":                  wdaSwipe,                                                                        // commands/gesture.js: mobileSwipe
	"scroll":                 wdaScroll,                                                                       // commands/gesture.js: mobileScroll
	"tap":                    wdaGesture("tap", "x", "y"),                                                     // commands/gesture.js: mobileTap
	"doubleTap":              wdaGesture("doubleTap", "x", "y"),                                               // commands/gesture.js: mobileDoubleTap
	"twoFingerTap":           wdaGesture("twoFingerTap"),                                                      // commands/gesture.js: mobileTwoFingerTap
	"pinch":                  wdaGesture("pinch", "scale", "velocity"),                                        // commands/gesture.js: mobilePinch
	"touchAndHold":           wdaGesture("touchAndHold", "duration", "x", "y"),                                // commands/gesture.js: mobileTouchAndHold
	"dragFromToForDuration":  wdaGesture("dragfromtoforduration", "duration", "fromX", "fromY", "toX", "toY"), // commands/gesture.js: mobileDragFromToForDuration
	"scrollToElement":        wdaScrollTo,                                                                     // commands/gesture.js: mobileScrollToElement
}

func validateIOSBundle(value any) error {
	id, _ := value.(string)
	return backend.ValidateBundleID(id)
}

func wdaAppRoute(route string) bool {
	switch strings.ToLower(route) {
	case "/wda/apps/launch", "/wda/apps/activate", "/wda/apps/terminate", "/wda/apps/state":
		return true
	}
	return false
}

func wdaApp(path string) appiumCommand {
	return func(args map[string]any) (appiumAction, error) {
		id, err := appIdentifier(args, "bundleId", "appId")
		if err == nil {
			err = validateIOSBundle(id)
		}
		return appiumAction{method: "POST", path: path, args: map[string]any{"bundleId": id}}, err
	}
}

func wdaLaunch(args map[string]any) (appiumAction, error) {
	action, err := wdaApp("/wda/apps/launch")(args)
	if err != nil {
		return appiumAction{}, err
	}
	switch v := args["arguments"].(type) {
	case string:
		action.args["arguments"] = []string{v}
	case []any:
		action.args["arguments"] = v
	case nil:
	default:
		return appiumAction{}, errors.New("arguments must be a string or an array")
	}
	if env := args["environment"]; env != nil {
		action.args["environment"] = env
	}
	if args["asAppUnderTest"] == true {
		action.args["asAppUnderTest"] = true
	}
	return action, nil
}

func wdaDeepLink(args map[string]any) (appiumAction, error) {
	if _, err := appiumURL(args); err != nil {
		return appiumAction{}, err
	}
	if id, present := args["bundleId"]; present {
		if err := validateIOSBundle(id); err != nil {
			return appiumAction{}, err
		}
	}
	return forwardAppium("POST", "/url", "url", "bundleId", "idleTimeoutMs")(args)
}

func pressDeviceButton(android bool) appiumCommand {
	return func(args map[string]any) (appiumAction, error) {
		name, err := stringArg(args, "name")
		if err != nil {
			return appiumAction{}, err
		}
		button := strings.ToLower(strings.TrimSpace(name))
		switch button {
		case "volumeup":
			button = "volup"
		case "volumedown":
			button = "voldown"
		}
		if !validDeviceButton(button, android) {
			return appiumAction{}, errors.New("unsupported button name")
		}
		return appiumAction{tool: "press", args: map[string]any{"button": button}}, nil
	}
}

func validDeviceButton(button string, android bool) bool {
	switch button {
	case "home", "volup", "voldown", "power", "lock", "side", "mute", "enter", "menu", "playpause", "select":
		return true
	case "back", "recents", "app_switch":
		return android
	case "action", "siri":
		return !android
	}
	return false
}

func wdaHideKeyboard(legacy bool) appiumCommand {
	return func(args map[string]any) (appiumAction, error) {
		keys := []string{}
		if legacy {
			for _, key := range []string{"key", "keyCode", "keyName"} {
				if value := args[key]; value != nil && value != "" && value != false {
					keys = append(keys, fmt.Sprint(value))
				}
			}
		} else if args["keys"] != nil {
			raw, ok := args["keys"].([]any)
			if !ok {
				return appiumAction{}, errors.New("keys must be an array of key names")
			}
			for _, key := range raw {
				name, ok := key.(string)
				if !ok {
					return appiumAction{}, errors.New("keys must be an array of key names")
				}
				keys = append(keys, name)
			}
		}
		if !slices.Contains(keys, "done") {
			keys = append(keys, "done")
		}
		return appiumAction{method: "POST", path: "/wda/keyboard/dismiss",
			args: map[string]any{"keyNames": keys}, legacyKeyboard: legacy}, nil
	}
}

func wdaFindKeyboard(map[string]any) (appiumAction, error) {
	return appiumAction{method: "POST", path: "/element", findKeyboard: true,
		args: map[string]any{"using": "class name", "value": "XCUIElementTypeKeyboard"}}, nil
}

func wdaKeyboardInput(args map[string]any) (appiumAction, error) {
	id, err := appiumElement(args["elementId"])
	if err != nil {
		return appiumAction{}, err
	}
	if id == "" {
		id = "0"
	}
	id, err = elementPath(id)
	if err != nil {
		return appiumAction{}, err
	}
	if _, ok := args["keys"].([]any); !ok {
		return appiumAction{}, errors.New("keys must be an array")
	}
	return forwardAppium("POST", "/wda/element/"+id+"/keyboardInput", "keys")(args)
}

func wdaClipboard(set bool) appiumCommand {
	return func(args map[string]any) (appiumAction, error) {
		if args["mode"] == "xpc" {
			return unsupportedAppium("RemoteXPC clipboard access is unavailable on iOS simulators")(args)
		}
		if set {
			return forwardAppium("POST", "/wda/setPasteboard", "content", "contentType")(args)
		}
		return forwardAppium("POST", "/wda/getPasteboard", "contentType")(args)
	}
}

func wdaBackground(args map[string]any) (appiumAction, error) {
	if seconds, ok := args["seconds"].(json.Number); ok {
		duration, err := seconds.Float64()
		if err != nil {
			return appiumAction{}, errors.New("seconds must be a finite number")
		}
		if duration >= 0 {
			return appiumAction{method: "POST", path: "/wda/deactivateApp", args: map[string]any{"duration": seconds}}, nil
		}
	}
	return appiumAction{method: "POST", path: "/wda/homescreen", standalone: true, args: map[string]any{}}, nil
}

func wdaLock(args map[string]any) (appiumAction, error) {
	if seconds, ok := args["seconds"].(json.Number); ok {
		if value, _ := seconds.Float64(); value > 0 {
			return unsupportedAppium("timed device locking is unavailable through the gateway")(args)
		}
	}
	return appiumNoBody("POST", "/wda/lock")(args)
}

func wdaSource(args map[string]any) (appiumAction, error) {
	format, _ := args["format"].(string)
	if format == "" {
		format = "xml"
	}
	query := "format=" + url.QueryEscape(format) + "&scope=AppiumAUT"
	if excluded, _ := args["excludedAttributes"].(string); excluded != "" {
		query += "&excluded_attributes=" + url.QueryEscape(excluded)
	}
	return appiumAction{method: "GET", path: "/source", query: query}, nil
}

func wdaAlert(args map[string]any) (appiumAction, error) {
	switch args["action"] {
	case "accept", "dismiss":
		action := appiumAction{method: "POST", path: "/alert/" + args["action"].(string), args: map[string]any{}}
		if label, _ := args["buttonLabel"].(string); label != "" {
			action.args["name"] = label
		}
		return action, nil
	case "getButtons":
		return appiumAction{method: "GET", path: "/wda/alert/buttons"}, nil
	default:
		return appiumAction{}, errors.New("action must be accept, dismiss or getButtons")
	}
}

func wdaGesture(gesture string, keys ...string) appiumCommand {
	return func(args map[string]any) (appiumAction, error) {
		path := "/wda/" + gesture
		id, err := appiumElement(args["elementId"])
		if err != nil {
			return appiumAction{}, err
		}
		if id != "" {
			id, err = elementPath(id)
			if err != nil {
				return appiumAction{}, err
			}
			path = "/wda/element/" + id + "/" + gesture
		}
		if gesture == "twoFingerTap" {
			return appiumNoBody("POST", path)(args)
		}
		return forwardAppium("POST", path, keys...)(args)
	}
}

func wdaSwipe(args map[string]any) (appiumAction, error) {
	if err := swipeDirection(args); err != nil {
		return appiumAction{}, err
	}
	return wdaGesture("swipe", "direction", "velocity")(args)
}

func swipeDirection(args map[string]any) error {
	direction, _ := args["direction"].(string)
	switch strings.ToLower(direction) {
	case "up", "down", "left", "right":
		return nil
	default:
		return errors.New("direction must be up, down, left or right")
	}
}

func wdaScroll(args map[string]any) (appiumAction, error) {
	switch {
	case args["name"] != nil && args["name"] != "":
		return wdaGesture("scroll", "name")(args)
	case args["direction"] != nil && args["direction"] != "":
		if err := swipeDirection(args); err != nil {
			return appiumAction{}, err
		}
		return wdaGesture("scroll", "direction", "distance")(args)
	case args["predicateString"] != nil && args["predicateString"] != "":
		return wdaGesture("scroll", "predicateString")(args)
	case args["toVisible"] == true:
		return wdaGesture("scroll", "toVisible")(args)
	default:
		return appiumAction{}, errors.New("scroll requires name, direction, predicateString or toVisible")
	}
}

func wdaScrollTo(args map[string]any) (appiumAction, error) {
	if args["elementId"] == nil {
		return appiumAction{}, errors.New("elementId is required")
	}
	return wdaGesture("scrollTo")(args)
}

func wdaSetLocation(args map[string]any) (appiumAction, error) {
	action, err := setDeviceLocation(args)
	if err != nil {
		return appiumAction{}, err
	}
	// x86sim's location has no altitude. Appium ignores an altitude a device cannot set (XCUITest driver
	// commands/location.js setGeoLocation, real devices) and Java's Location always carries one: set the position
	// and answer altitude 0 instead of refusing the call (the Windows test PC, 15 Dec 2026: set_location(lat, lon, 10)
	// was refused). An altitude that is not a number is still an invalid argument.
	if location, _ := args["location"].(map[string]any); location["altitude"] != nil {
		if _, err := locationNumber(location["altitude"], -math.MaxFloat64, math.MaxFloat64); err != nil {
			return appiumAction{}, err
		}
	}
	action.result = func(json.RawMessage) (any, error) {
		return map[string]any{"latitude": action.args["lat"], "longitude": action.args["lon"], "altitude": 0}, nil
	}
	return action, nil
}

func wdaGetLocation(map[string]any) (appiumAction, error) {
	return appiumAction{wdaLocation: true}, nil
}

func (s *Server) wdaGeolocation(w http.ResponseWriter, r *http.Request, d *session) int {
	read := func(path string) (innerResponse, error) {
		return s.sendInner(r.Context(), "GET", innerURL(d.base, d.innerPath+path, ""), nil, nil)
	}
	version, _ := d.driven.Extra["platformVersion"].(string)
	major, _, _ := strings.Cut(version, ".")
	if n, err := strconv.Atoi(major); err != nil || n >= 17 {
		reply, err := read("/wda/simulatedLocation")
		if err != nil || reply.status >= 300 {
			return s.writeInner(w, d, reply, err)
		}
		location, _ := reply.object["value"].(map[string]any)
		if location["latitude"] != nil && location["longitude"] != nil {
			return writeValue(w, http.StatusOK, map[string]any{
				"latitude": location["latitude"], "longitude": location["longitude"], "altitude": 0,
			})
		}
	}
	reply, err := read("/wda/device/location")
	if err != nil || reply.status >= 300 {
		return s.writeInner(w, d, reply, err)
	}
	location, _ := reply.object["value"].(map[string]any)
	if location["authorizationStatus"] != json.Number("3") {
		return writeError(w, "unknown error", "location access for WebDriverAgent must be set to Always")
	}
	return writeValue(w, http.StatusOK, selectArgs(location, "latitude", "longitude", "altitude"))
}
