package webdriver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
)

const nativeContext = "NATIVE_APP"

// ErrToolUnsupported reports a device capability that the broker cannot provide.
var ErrToolUnsupported = errors.New("device tool is unsupported")

type appiumCommand func(map[string]any) (appiumAction, error)

type appiumAction struct {
	method, path, query string
	standalone          bool
	tool                string
	args                map[string]any
	result              func(json.RawMessage) (any, error)
	legacyKeyboard      bool
	findKeyboard        bool
	wdaLocation         bool
	nfc                 bool
}

type appiumRoute struct{ method, path string }

// Appium base-driver protocol/routes/appium-device.js and each driver's method-map.js.
var appiumRoutes = map[appiumRoute]string{
	{"GET", "/contexts"}:                          "contexts",
	{"GET", "/context"}:                           "currentContext",
	{"POST", "/context"}:                          "setContext",
	{"POST", "/appium/device/activate_app"}:       "activateApp",
	{"POST", "/appium/device/terminate_app"}:      "terminateApp",
	{"POST", "/appium/device/app_state"}:          "queryAppState",
	{"POST", "/appium/device/app_installed"}:      "isAppInstalled",
	{"POST", "/appium/device/install_app"}:        "installApp",
	{"POST", "/appium/device/remove_app"}:         "removeApp",
	{"POST", "/appium/device/hide_keyboard"}:      "legacyHideKeyboard",
	{"GET", "/appium/device/is_keyboard_shown"}:   "isKeyboardShown",
	{"POST", "/appium/device/set_clipboard"}:      "setClipboard",
	{"POST", "/appium/device/get_clipboard"}:      "getClipboard",
	{"GET", "/appium/device/orientation"}:         "getOrientation",
	{"POST", "/appium/device/orientation"}:        "setOrientation",
	{"POST", "/appium/device/lock"}:               "lock",
	{"POST", "/appium/device/unlock"}:             "unlock",
	{"POST", "/appium/device/is_locked"}:          "isLocked",
	{"GET", "/appium/device/is_locked"}:           "isLocked",
	{"POST", "/appium/app/background"}:            "backgroundApp",
	{"POST", "/appium/device/open_notifications"}: "openNotifications",
	{"POST", "/appium/device/push_file"}:          "pushFile",
	{"POST", "/appium/device/pull_file"}:          "pullFile",
	{"POST", "/appium/device/pull_folder"}:        "pullFolder",
	{"POST", "/appium/start_recording_screen"}:    "startScreenRecording",
	{"POST", "/appium/stop_recording_screen"}:     "stopScreenRecording",
	{"GET", "/location"}:                          "getLocation",
	{"POST", "/location"}:                         "setLocation",
}

var appiumUnsupported = map[string]string{
	"installApp":                        "unsupported: upload the app with graftdeck:upload",
	"installMultipleApks":               "unsupported: upload the app with graftdeck:upload",
	"pushFile":                          "pushing files to the device is not supported through the gateway",
	"pullFile":                          "pulling files from the device is not supported through the gateway",
	"pullFolder":                        "pulling folders from the device is not supported through the gateway",
	"deleteFile":                        "deleting device files is not supported through the gateway",
	"startScreenRecording":              "Appium screen recording is not supported through the gateway",
	"stopScreenRecording":               "Appium screen recording is not supported through the gateway",
	"startXCTestScreenRecording":        "XCTest screen recording is not supported through the gateway",
	"getXCTestScreenRecordingInfo":      "XCTest screen recording is not supported through the gateway",
	"stopXCTestScreenRecording":         "XCTest screen recording is not supported through the gateway",
	"startMediaProjectionRecording":     "Media Projection recording is not supported through the gateway",
	"isMediaProjectionRecordingRunning": "Media Projection recording is not supported through the gateway",
	"stopMediaProjectionRecording":      "Media Projection recording is not supported through the gateway",
	"shell":                             "device shell commands are not supported through the gateway",
}

func (s *Server) appium(w http.ResponseWriter, r *http.Request, caller Caller, d *session, commandPath string, body []byte) (int, bool) {
	route := commandPath
	if blockedInnerRoute(strings.ToLower(route)) {
		return writeError(w, "unsupported operation", "device automation route is not supported through the gateway"), true
	}
	if d.driven.Platform == "ios" && r.Method == http.MethodPost && wdaAppRoute(route) {
		args := map[string]any{}
		if !decodeAppiumArgs(body, &args) {
			return writeError(w, "invalid argument", "expected a WDA app argument object"), true
		}
		if err := validateIOSBundle(args["bundleId"]); err != nil {
			return writeError(w, "invalid argument", err.Error()), true
		}
		return s.appiumProxy(w, r, d, appiumAction{method: r.Method, path: route, args: args}), true
	}
	name := appiumRoutes[appiumRoute{r.Method, route}]
	mobile := r.Method == http.MethodPost && (route == "/execute/sync" || route == "/execute")
	var executeArgs json.RawMessage
	if mobile {
		// Read the script independently so malformed args for known methods
		// get an invalid argument response and unknown scripts pass through.
		var execute map[string]json.RawMessage
		var script string
		if json.Unmarshal(body, &execute) != nil || json.Unmarshal(execute["script"], &script) != nil {
			return 0, false
		}
		script, ok := strings.CutPrefix(strings.TrimSpace(script), "mobile:")
		if !ok {
			return 0, false
		}
		name = strings.TrimSpace(script)
		executeArgs = execute["args"]
	} else if r.Method == http.MethodPost && strings.EqualFold(route, "/url") {
		name = "deepLink"
	}

	if !mobile {
		switch name {
		case "contexts":
			return writeValue(w, http.StatusOK, []string{nativeContext}), true
		case "currentContext":
			return writeValue(w, http.StatusOK, nativeContext), true
		}
	}
	if message := appiumUnsupported[name]; message != "" {
		return writeError(w, "unsupported operation", message), true
	}
	var command appiumCommand
	if extension := nfcAppium[name]; mobile && extension != nil {
		if d.driven.Platform != "android" {
			return writeError(w, "unsupported operation", backend.NFCIOSNote), true
		}
		command = extension
	} else if d.driven.Platform == "ios" {
		command = iosAppium[name]
	} else {
		command = androidAppium[name]
	}
	setContext := !mobile && name == "setContext"
	getContexts := mobile && name == "getContexts"
	if command == nil && !setContext && !getContexts {
		return 0, false
	}

	args := map[string]any{}
	if mobile {
		var list []json.RawMessage
		if (executeArgs != nil && json.Unmarshal(executeArgs, &list) != nil) || len(list) > 1 ||
			(len(list) == 1 && !decodeAppiumArgs(list[0], &args)) {
			return writeError(w, "invalid argument", "expected one Appium argument object"), true
		}
	} else if len(body) != 0 && !decodeAppiumArgs(body, &args) {
		return writeError(w, "invalid argument", "expected an Appium argument object"), true
	}
	if getContexts {
		return writeValue(w, http.StatusOK, []string{nativeContext}), true
	}
	if setContext {
		requested, ok := args["name"].(string)
		if !ok {
			return writeError(w, "invalid argument", "name must be a context name string"), true
		}
		if requested != nativeContext {
			return writeError(w, "no such context", "web views are not supported through the gateway yet"), true
		}
		return writeValue(w, http.StatusOK, nil), true
	}

	action, err := command(args)
	if errors.Is(err, ErrToolUnsupported) {
		return writeError(w, "unsupported operation", err.Error()), true
	}
	if err != nil {
		return writeError(w, "invalid argument", err.Error()), true
	}
	if action.tool != "" {
		return s.appiumTool(w, r, caller, d, action), true
	}
	return s.appiumProxy(w, r, d, action), true
}

func blockedInnerRoute(route string) bool {
	switch route {
	case "/wda/touch_id", "/wda/video", "/wda/video/start", "/wda/video/stop",
		"/file", "/se/file", "/se/files", "/appium/device/delete_file",
		"/shell", "/appium/device/shell", "/appium/device/execute_shell":
		return true
	}
	return false
}

// appiumURL applies the Android open_url scheme policy to both platforms.
func appiumURL(args map[string]any) (string, error) {
	raw, err := stringArg(args, "url")
	if err != nil {
		return "", err
	}
	scheme, _, found := strings.Cut(raw, ":")
	u, err := url.Parse(raw)
	if !found || err != nil || u.Scheme == "" || strings.ContainsAny(raw, " \t\r\n") {
		return "", errors.New("expected an HTTP(S) URL or app deep link")
	}
	switch strings.ToLower(scheme) {
	case "http", "https":
		if u.Hostname() == "" {
			return "", errors.New("HTTP(S) URL needs a host")
		}
	case "file", "content", "data", "javascript", "intent", "android-app", "about", "blob":
		return "", errors.New("only HTTP(S) URLs and app deep links are supported")
	}
	return raw, nil
}

func decodeAppiumArgs(body []byte, args *map[string]any) bool {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	return json.Valid(body) && decoder.Decode(args) == nil && *args != nil
}

func (s *Server) appiumProxy(w http.ResponseWriter, r *http.Request, d *session, action appiumAction) int {
	if action.wdaLocation {
		return s.wdaGeolocation(w, r, d)
	}
	path := action.path
	if !action.standalone {
		path = d.innerPath + path
	}
	var body []byte
	if action.args != nil {
		body, _ = json.Marshal(action.args)
	}
	if int64(len(body)) > s.opts.MaxBodyBytes {
		return writeError(w, "invalid argument", "translated request body exceeds size limit")
	}
	query := action.query
	if query == "" {
		query = r.URL.RawQuery
	}
	headers := http.Header{"Content-Type": {"application/json"}}
	reply, err := s.sendInner(r.Context(), action.method, innerURL(d.base, path, query), headers, body)
	if err == nil {
		if action.findKeyboard {
			if reply.status < 300 {
				return writeValue(w, http.StatusOK, true)
			}
			if failure, ok := reply.object["value"].(map[string]any); ok && failure["error"] == "no such element" {
				return writeValue(w, http.StatusOK, false)
			}
		}
		if action.legacyKeyboard && reply.status < 300 {
			return writeValue(w, http.StatusOK, true)
		}
	}
	return s.writeInner(w, d, reply, err)
}

func (s *Server) appiumTool(w http.ResponseWriter, r *http.Request, caller Caller, d *session, action appiumAction) int {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	raw, err := s.broker.Tool(ctx, caller, d.driven.Session, action.tool, action.args)
	if errors.Is(err, ErrToolUnsupported) {
		return writeError(w, "unsupported operation", err.Error())
	}
	if action.nfc && err != nil {
		if _, ok := errors.AsType[backend.NFCArgumentError](err); ok {
			return writeError(w, "invalid argument", err.Error())
		}
		if _, ok := errors.AsType[backend.ErrUnsupported](err); ok {
			return writeError(w, "unsupported operation", err.Error())
		}
		if errors.Is(err, backend.ErrNFCNoHCE) {
			return writeError(w, "unknown error", backend.ErrNFCNoHCE.Error())
		}
	}
	var result struct {
		IsError bool `json:"isError"`
	}
	if err != nil || int64(len(raw)) > s.opts.MaxResponseBytes || (len(raw) > 0 && !json.Valid(raw)) {
		return writeError(w, "unknown error", "device tool "+action.tool+" failed")
	}
	_ = json.Unmarshal(raw, &result)
	if result.IsError {
		return writeError(w, "unknown error", "device tool "+action.tool+" failed")
	}
	var value any
	if action.result != nil {
		value, err = action.result(raw)
		if errors.Is(err, ErrToolUnsupported) {
			return writeError(w, "unsupported operation", err.Error())
		}
		if err != nil {
			return writeError(w, "unknown error", "invalid result from device tool "+action.tool)
		}
	}
	return writeValue(w, http.StatusOK, value)
}

func unsupportedAppium(message string) appiumCommand {
	return func(map[string]any) (appiumAction, error) {
		return appiumAction{}, fmt.Errorf("%s: %w", message, ErrToolUnsupported)
	}
}

func forwardAppium(method, path string, keys ...string) appiumCommand {
	return func(args map[string]any) (appiumAction, error) {
		return appiumAction{method: method, path: path, args: selectArgs(args, keys...)}, nil
	}
}

func appiumNoBody(method, path string) appiumCommand {
	return func(map[string]any) (appiumAction, error) {
		return appiumAction{method: method, path: path}, nil
	}
}

func selectArgs(args map[string]any, keys ...string) map[string]any {
	out := make(map[string]any, len(keys))
	for _, key := range keys {
		if value, ok := args[key]; ok {
			out[key] = value
		}
	}
	return out
}

func stringArg(args map[string]any, key string) (string, error) {
	value, ok := args[key].(string)
	if !ok || strings.TrimSpace(value) == "" {
		return "", fmt.Errorf("%s must be a non-empty string", key)
	}
	return value, nil
}

const w3cElement = "element-6066-11e4-a52e-4f735466cecf"

func appiumElement(value any) (string, error) {
	if value == nil {
		return "", nil
	}
	if ref, ok := value.(map[string]any); ok {
		value = ref[w3cElement]
		if value == nil {
			value = ref["ELEMENT"]
		}
	}
	id, ok := value.(string)
	if !ok || id == "" {
		return "", errors.New("elementId must be an element reference or a non-empty string")
	}
	return id, nil
}

func elementPath(id string) (string, error) {
	if !validID(id) {
		return "", errors.New("elementId is not a valid path segment")
	}
	return url.PathEscape(id), nil
}

func appIdentifier(args map[string]any, first, second string) (string, error) {
	if args[first] == nil {
		return stringArg(args, second)
	}
	return stringArg(args, first)
}

func deviceApp(tool string, returnsTrue bool) appiumCommand {
	return func(args map[string]any) (appiumAction, error) {
		id, err := appIdentifier(args, "appId", "bundleId")
		action := appiumAction{tool: tool, args: map[string]any{"bundle_id": id}}
		if returnsTrue {
			action.result = func(json.RawMessage) (any, error) { return true, nil }
		}
		return action, err
	}
}

func appStateTool(state bool) appiumCommand {
	return func(args map[string]any) (appiumAction, error) {
		action, err := deviceApp("app_state", false)(args)
		action.result = func(raw json.RawMessage) (any, error) {
			var response struct {
				Structured struct {
					Apps []struct {
						Installed bool `json:"installed"`
						State     *int `json:"state"`
					} `json:"apps"`
				} `json:"structuredContent"`
			}
			if err := json.Unmarshal(raw, &response); err != nil {
				return nil, err
			}
			if len(response.Structured.Apps) != 1 {
				return nil, errors.New("expected one app from app_state")
			}
			app := response.Structured.Apps[0]
			if !state {
				return app.Installed, nil
			}
			if app.State == nil {
				return nil, fmt.Errorf("Android background app state is unavailable through the gateway: %w", ErrToolUnsupported)
			}
			return *app.State, nil
		}
		return action, err
	}
}

func deviceLocation(args map[string]any) (appiumAction, error) {
	lat, latErr := locationNumber(args["latitude"], -90, 90)
	lon, lonErr := locationNumber(args["longitude"], -180, 180)
	if latErr != nil || lonErr != nil {
		return appiumAction{}, errors.New("expected latitude and longitude within [-90,90] and [-180,180]")
	}
	return appiumAction{tool: "sim_location", args: map[string]any{"action": "set", "lat": lat, "lon": lon}}, nil
}

func locationNumber(value any, min, max float64) (float64, error) {
	switch v := value.(type) {
	case json.Number:
		n, err := v.Float64()
		if err == nil && n >= min && n <= max {
			return n, nil
		}
	case string:
		return locationNumber(json.Number(v), min, max)
	}
	return 0, errors.New("coordinate out of range")
}

func setDeviceLocation(args map[string]any) (appiumAction, error) {
	location, ok := args["location"].(map[string]any)
	if !ok {
		return appiumAction{}, errors.New("location must be an object with latitude and longitude")
	}
	return deviceLocation(location)
}

func deviceOrientation(args map[string]any) (appiumAction, error) {
	orientation, _ := args["orientation"].(string)
	var set string
	switch strings.ToUpper(orientation) {
	case "PORTRAIT":
		set = "portrait"
	case "LANDSCAPE":
		set = "landscapeLeft"
	default:
		return appiumAction{}, errors.New("orientation must be PORTRAIT or LANDSCAPE")
	}
	return appiumAction{tool: "sim_orientation", args: map[string]any{"set": set}}, nil
}
