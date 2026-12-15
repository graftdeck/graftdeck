package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/graftdeck/graftdeck/internal/webdriver"
)

// WebDriverGateway is the panel's Appium / W3C WebDriver gateway (internal/webdriver) as the MCP tools see it.
type WebDriverGateway interface {
	Sessions() []webdriver.SessionInfo
	End(ctx context.Context, id string) bool
}

// webdriverCapability is one capability the gateway reads when a client opens a session (internal/panel
// api_webdriver.go's broker; docs/guide/automation.md has the same table).
type webdriverCapability struct {
	Name     string `json:"name"`
	Required bool   `json:"required"`
	Meaning  string `json:"meaning"`
}

var webdriverCapabilities = []webdriverCapability{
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
	{"appium:forceAppLaunch", false, "iOS: passed to WebDriverAgent (default true); on x86sim a session still starts with a fresh app, because WebDriverAgent's test run installs the app again"},
	{"appium:newCommandTimeout", false, "idle seconds before the WebDriver session ends: default 300, at most 3600; 0 means 3600"},
}

// registerWebDriver adds the tools that describe and manage the WebDriver gateway: what a test client connects to
// and what the gateway serves (webdriver_info), the WebDriver sessions open now (webdriver_sessions) and ending one
// (webdriver_end). The gateway runs in graftdeck serve; the stdio server has none.
func registerWebDriver(s *Server, d Deps) {
	m := d.Manager
	gateway := func() WebDriverGateway {
		if d.WebDriver == nil {
			return nil
		}
		return d.WebDriver()
	}
	structured := func(text string, answer any) (json.RawMessage, error) {
		return json.Marshal(map[string]any{"content": []Content{Text(text), JSON(answer)}, "structuredContent": answer})
	}

	s.Add(Tool{Name: "webdriver_info", ReadOnly: true,
		Description: "How to run Appium / W3C WebDriver tests on Graftdeck (it is an Appium server and device farm): the gateway's URLs, how to authenticate, the capabilities a session takes, the on-device servers and their pinned versions, and, from the gateway's own tables, the Appium commands it serves on each platform, the ones it translates and the ones it refuses. Read it before writing an Appium test; session_inspect gives locators for one.",
		Schema:      Object(map[string]any{}),
		Raw: func(ctx context.Context, c Caller, a map[string]any) (json.RawMessage, error) {
			base := strings.TrimRight(d.PanelURL, "/")
			answer := map[string]any{
				"available": gateway() != nil,
				"urls":      map[string]string{"appium_1": base + "/wd/hub", "appium_2_plus": base},
				"auth": []string{
					"a personal or agent token with the developer or admin role, as Authorization: Bearer <token>",
					"or HTTP Basic: any user name and the token as the password (Python: AppiumClientConfig(username=\"graftdeck\", password=token))",
					"WebdriverIO: headers: {Authorization: 'Bearer <token>'} (its user/key reach only the request that opens the session)",
				},
				"capabilities": webdriverCapabilities,
				"session_url":  "the answer's graftdeck:sessionUrl capability opens the device live in the panel",
				"servers": map[string]any{
					"ios":     map[string]string{"server": "WebDriverAgent (appium-webdriveragent), built with x86sim", "version": d.AutomationVersions["ios"]},
					"android": map[string]string{"server": "Appium UiAutomator2 server (appium-uiautomator2-server)", "version": d.AutomationVersions["android"]},
				},
				"commands": webdriver.Describe(),
				"lifecycle": "DELETE /session closes the Graftdeck session (attached sessions stay open); closing the Graftdeck " +
					"session (session_close, the panel, its idle timeout) ends the WebDriver session; webdriver_sessions lists them, webdriver_end ends one",
				"guide": "docs/guide/automation.md; examples/HelloAgent/appium has a Python and a WebdriverIO test",
			}
			text := fmt.Sprintf("Appium / WebDriver gateway: %s/wd/hub (Appium 1) or %s (Appium 2+), Bearer token or Basic with the token as password. Capabilities, commands and versions are in the structured answer.", base, base)
			if gateway() == nil {
				answer["available"] = false
				text = "The WebDriver gateway runs in graftdeck serve; this MCP server has none. Connect to the panel's /mcp, or point a test client at the panel's URL. " + text
			}
			return structured(text, answer)
		}})

	s.Add(Tool{Name: "webdriver_sessions", ReadOnly: true,
		Description: "The Appium / WebDriver sessions open now on sessions you can see: the Graftdeck session (also the WebDriver session id), platform, whether it is attached (ending it leaves the Graftdeck session open), commands so far, the last one, and when it ends if idle. session_timeline shows each command.",
		Schema:      Object(map[string]any{}),
		Raw: func(ctx context.Context, c Caller, a map[string]any) (json.RawMessage, error) {
			gw := gateway()
			if gw == nil {
				return structured("The WebDriver gateway runs in graftdeck serve; this MCP server has none.", map[string]any{"available": false, "sessions": []any{}})
			}
			visible := []webdriver.SessionInfo{}
			for _, info := range gw.Sessions() {
				if x, err := m.Store.Get(info.Session); err == nil && c.Sees(x.Org, x.Owner) {
					visible = append(visible, info)
				}
			}
			var b strings.Builder
			fmt.Fprintf(&b, "%d WebDriver session(s)", len(visible))
			for _, info := range visible {
				fmt.Fprintf(&b, "\n%s %s commands=%d last=%q attached=%v", info.Session, info.Platform, info.Commands, info.LastCommand, info.Attached)
			}
			return structured(b.String(), map[string]any{"available": true, "sessions": visible})
		}})

	s.Add(Tool{Name: "webdriver_end", Destructive: true,
		Description: "End the Appium / WebDriver session that drives a Graftdeck session: its on-device server (WebDriverAgent or UiAutomator2) stops and the test client's next command is refused. The Graftdeck session stays open (session_close closes it). Use it to stop a test that hangs or holds a device.",
		Schema:      Object(map[string]any{"session": sessionArg()}, "session"),
		Run: func(ctx context.Context, c Caller, a map[string]any) ([]Content, error) {
			x, err := replaySession(m, c, a, true)
			if err != nil {
				return nil, err
			}
			gw := gateway()
			if gw == nil {
				return nil, fmt.Errorf("the WebDriver gateway runs in graftdeck serve; this MCP server has none")
			}
			if !gw.End(ctx, x.ID) {
				return nil, fmt.Errorf("no WebDriver session drives session %s (webdriver_sessions lists them)", x.ID)
			}
			return []Content{Text("ended the WebDriver session of " + x.ID + "; the Graftdeck session stays open")}, nil
		}})
}
