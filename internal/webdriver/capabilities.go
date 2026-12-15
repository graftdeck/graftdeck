package webdriver

import (
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"time"
)

const defaultIdleTimeout = 300 * time.Second
const maxIdleSeconds = 3600
const maxFirstMatch = 16

type sessionCandidate struct {
	caps     Capabilities
	platform string
	idle     time.Duration
}

// sessionCandidates validates the full W3C capability matrix before acquiring
// any devices. Modern clients can send both formats in one request.
func sessionCandidates(body []byte) ([]sessionCandidate, error) {
	var request map[string]json.RawMessage
	if json.Unmarshal(body, &request) != nil || request == nil {
		return nil, errors.New("expected a JSON object with session capabilities")
	}
	always := Capabilities{}
	first := []Capabilities{{}}
	if raw, ok := request["capabilities"]; ok {
		var w3c map[string]json.RawMessage
		if json.Unmarshal(raw, &w3c) != nil || w3c == nil {
			return nil, errors.New("capabilities must be an object")
		}
		if raw, ok := w3c["alwaysMatch"]; ok {
			if json.Unmarshal(raw, &always) != nil || always == nil {
				return nil, errors.New("alwaysMatch must be an object")
			}
		}
		if raw, ok := w3c["firstMatch"]; ok {
			if json.Unmarshal(raw, &first) != nil || len(first) == 0 {
				return nil, errors.New("firstMatch must be a nonempty array of objects")
			}
			if len(first) > maxFirstMatch {
				return nil, errors.New("firstMatch must have at most 16 candidates")
			}
		}
	} else if raw, ok := request["desiredCapabilities"]; ok {
		if json.Unmarshal(raw, &always) != nil || always == nil {
			return nil, errors.New("desiredCapabilities must be an object")
		}
	}

	var candidates []sessionCandidate
	for _, entry := range first {
		if entry == nil {
			return nil, errors.New("firstMatch entries must be objects")
		}
		merged := maps.Clone(always)
		for key, value := range entry {
			if _, exists := merged[key]; exists {
				return nil, errors.New("alwaysMatch and firstMatch must not repeat a capability")
			}
			merged[key] = value
		}
		if err := expandAppiumOptions(merged); err != nil {
			return nil, err
		}
		platform, _ := merged["platformName"].(string)
		platform = strings.ToLower(platform)
		if platform != "ios" && platform != "android" {
			continue
		}
		if platform == "ios" {
			for _, key := range []string{"bundleId", "appium:bundleId", "appPackage", "appium:appPackage"} {
				if value, present := merged[key]; present {
					if err := validateIOSBundle(value); err != nil {
						return nil, err
					}
				}
			}
		}
		idle, err := idleTimeout(merged)
		if err != nil {
			return nil, err
		}
		candidates = append(candidates, sessionCandidate{merged, platform, idle})
	}
	if len(candidates) == 0 {
		return nil, errors.New("platformName must be iOS or Android")
	}
	return candidates, nil
}

func expandAppiumOptions(caps Capabilities) error {
	raw, exists := caps["appium:options"]
	if !exists {
		return nil
	}
	options, ok := raw.(map[string]any)
	if !ok {
		return errors.New("appium:options must be an object")
	}
	delete(caps, "appium:options")
	for key, value := range options {
		// A prefixed key inside options takes precedence over its short spelling.
		if !strings.Contains(key, ":") && key != "platformName" {
			if _, exists := options["appium:"+key]; exists {
				continue
			}
			key = "appium:" + key
		}
		caps[key] = value
	}
	return nil
}

func appiumCapability(caps Capabilities, name string) (any, bool) {
	if value, ok := caps["appium:"+name]; ok {
		return value, true
	}
	value, ok := caps[name]
	return value, ok
}

func idleTimeout(caps Capabilities) (time.Duration, error) {
	raw, exists := appiumCapability(caps, "newCommandTimeout")
	if !exists || raw == nil {
		return defaultIdleTimeout, nil
	}
	seconds, ok := raw.(float64)
	if !ok || seconds < 0 {
		return 0, errors.New("newCommandTimeout must be a nonnegative number of seconds")
	}
	if seconds == 0 {
		// Appium's 0 turns the timeout off. A shared farm never holds a device forever for a client that went away:
		// 0 is the longest timeout instead.
		return maxIdleSeconds * time.Second, nil
	}
	return max(time.Nanosecond, time.Duration(min(seconds, maxIdleSeconds)*float64(time.Second))), nil
}

func innerCapabilities(platform string, caps Capabilities) map[string]any {
	always := Capabilities{}
	first := []Capabilities{{}}
	if platform == "ios" {
		always = wdaCapabilities(caps)
	} else {
		for name, value := range caps {
			if !strings.HasPrefix(name, "appium:") && !strings.HasPrefix(name, "graftdeck:") {
				first[0][name] = value
			}
		}
		for name, value := range caps {
			if short, ok := strings.CutPrefix(name, "appium:"); ok {
				first[0][short] = value
			}
		}
	}
	return map[string]any{"capabilities": map[string]any{"alwaysMatch": always, "firstMatch": first}}
}

func wdaCapabilities(caps Capabilities) Capabilities {
	wda := Capabilities{}
	for _, name := range []string{
		"bundleId", "shouldUseTestManagerForVisibilityDetection", "maxTypingFrequency",
		"shouldUseSingletonTestManager", "eventloopIdleDelaySec", "defaultAlertAction",
		// WebDriverAgent 17.1.11 FBSessionCommands.m: whether ending the session closes the app (default yes, as in
		// Appium) and whether starting it relaunches the app (default yes).
		"shouldTerminateApp", "forceAppLaunch",
	} {
		if value, ok := appiumCapability(caps, name); ok {
			wda[name] = value
		}
	}
	if value, ok := appiumCapability(caps, "waitForQuiescence"); ok {
		wda["shouldWaitForQuiescence"] = value
	}
	if raw, _ := appiumCapability(caps, "processArguments"); raw != nil {
		if process, ok := raw.(map[string]any); ok {
			if args, exists := process["args"]; exists {
				wda["arguments"] = args
			}
			if env, exists := process["env"]; exists {
				wda["environment"] = env
			}
		}
	}
	if accept, _ := appiumCapability(caps, "autoAcceptAlerts"); accept == true {
		wda["defaultAlertAction"] = "accept"
	} else if dismiss, _ := appiumCapability(caps, "autoDismissAlerts"); dismiss == true {
		wda["defaultAlertAction"] = "dismiss"
	}
	return wda
}

func reportedCapabilities(candidate sessionCandidate, driven Driven) Capabilities {
	caps := Capabilities{
		"platformName":      candidate.caps["platformName"],
		"automationName":    "UiAutomator2",
		"graftdeck:session": driven.Session,
	}
	if candidate.platform == "ios" {
		caps["automationName"] = "XCUITest"
	}
	for _, name := range []string{"automationName", "deviceName", "platformVersion", "udid"} {
		if value, ok := appiumCapability(candidate.caps, name); ok && value != nil {
			caps[name] = value
		}
	}
	maps.Copy(caps, driven.Extra)
	caps["graftdeck:session"] = driven.Session
	return caps
}
