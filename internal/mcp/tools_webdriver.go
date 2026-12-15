package mcp

import (
	"cmp"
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
			available := gateway() != nil
			base := strings.TrimRight(cmp.Or(c.PanelURL, d.PanelURL), "/")
			answer := webdriver.Info(base, available, d.AutomationVersions)
			text := fmt.Sprintf("Appium / WebDriver gateway: %s/wd/hub (Appium 1) or %s (Appium 2+), Bearer token or Basic with the token as password. Capabilities, commands and versions are in the structured answer.", base, base)
			if !available {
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
			for _, item := range webdriver.VisibleSessions(gw.Sessions(), m.Store, c.Sees) {
				visible = append(visible, item.SessionInfo)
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
