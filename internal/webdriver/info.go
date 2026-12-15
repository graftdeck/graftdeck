package webdriver

import "strings"

// capabilityNote is one capability the gateway reads when a client opens a session (internal/panel
// api_webdriver.go's broker; docs/guide/automation.md has the same table).
type capabilityNote struct {
	Name     string `json:"name"`
	Required bool   `json:"required"`
	Notes    string `json:"notes"`
}

var capabilityNotes = []capabilityNote{
	{"platformName", true, `"iOS" or "Android"`},
	{"appium:automationName", false, `"XCUITest" (iOS) or "UiAutomator2" (Android); accepted, not needed`},
	{"appium:deviceName", false, "device model, such as iPhone 17 Pro or Phone (devices_models lists them)"},
	{"appium:platformVersion", false, "OS version"},
	{"appium:app", false, "a Graftdeck upload id (upload_start), never a path"},
	{"graftdeck:project", false, "a project folder on the server (projects folder), such as HelloAgent/ios"},
	{"graftdeck:git", false, "an https Git repository to clone and build"},
	{"graftdeck:session", false, "an open Graftdeck session to drive (session_open's id); it stays open when the WebDriver session ends"},
	{"appium:bundleId", false, "iOS app to drive (default: the app Graftdeck built and installed)"},
	{"appium:appPackage", false, "Android app to drive and bring to the front"},
	{"appium:appActivity", false, "Android launch activity"},
	{"appium:shouldTerminateApp", false, "iOS: false keeps the app open when the WebDriver session ends (default true, as in Appium: WebDriverAgent closes it)"},
	{"appium:forceAppLaunch", false, "iOS: passed to WebDriverAgent (default true: the session relaunches the app); false keeps the app as the session left it"},
	{"appium:newCommandTimeout", false, "idle seconds before the WebDriver session ends: default 300, at most 3600; 0 means 3600"},
}

// Info describes the gateway for WebDriver clients using the panel or MCP.
func Info(panelURL string, available bool, versions map[string]string) map[string]any {
	base := strings.TrimRight(panelURL, "/")
	return map[string]any{
		"available": available,
		"urls":      map[string]string{"appium_1": base + "/wd/hub", "appium_2_plus": base},
		"auth": []string{
			"a personal or agent token with the developer or admin role, as Authorization: Bearer <token>",
			"or HTTP Basic: any user name and the token as the password (Python: AppiumClientConfig(username=\"graftdeck\", password=token))",
			"WebdriverIO: headers: {Authorization: 'Bearer <token>'} (its user/key reach only the request that opens the session)",
		},
		"capabilities": capabilityNotes,
		"session_url":  "the answer's graftdeck:sessionUrl capability opens the device live in the panel",
		"servers": map[string]any{
			"ios":     map[string]string{"server": "WebDriverAgent (appium-webdriveragent), built with x86sim", "version": versions["ios"]},
			"android": map[string]string{"server": "Appium UiAutomator2 server (appium-uiautomator2-server)", "version": versions["android"]},
		},
		"commands": Describe(),
		"lifecycle": "DELETE /session closes the Graftdeck session (attached sessions stay open); closing the Graftdeck " +
			"session (session_close, the panel, its idle timeout) ends the WebDriver session; webdriver_sessions lists them, webdriver_end ends one",
		"guide": "docs/guide/automation.md; examples/HelloAgent/appium has a Python and a WebdriverIO test",
	}
}
