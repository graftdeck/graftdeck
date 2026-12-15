package webdriver

import (
	"slices"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/store"
)

// truncatePath caps a command path for the activity record and the sessions listing.
func truncatePath(p string) string {
	return strings.ToValidUTF8(p[:min(len(p), maxRecordPathBytes)], "")
}

// Route is an Appium route the gateway answers itself instead of passing it to the device's server.
type Route struct {
	Method  string `json:"method"`
	Path    string `json:"path"` // under /session/{id}
	Command string `json:"command"`
}

// Commands describes, from the gateway's own tables, what it does besides passing W3C commands to WebDriverAgent
// (iOS) or the UiAutomator2 server (Android): agents read it through MCP's webdriver_info, so it cannot drift from the
// code the way a hand-written list would.
type Commands struct {
	PassThrough string            `json:"pass_through"`
	Routes      []Route           `json:"routes"`
	IOS         []string          `json:"ios"`     // Appium commands served on iOS (also as mobile: <name>)
	Android     []string          `json:"android"` // the same on Android
	Biometric   map[string]string `json:"biometric"`
	Translated  []string          `json:"translated"`
	Unsupported map[string]string `json:"unsupported"` // command: why
	Contexts    string            `json:"contexts"`
}

// Describe answers the gateway's Commands.
func Describe() Commands {
	c := Commands{
		PassThrough: "Element commands, W3C actions, screenshots, page source, alerts and settings go to WebDriverAgent " +
			"(iOS) or the UiAutomator2 server (Android) unchanged; Appium locators behave as with Appium.",
		Biometric: map[string]string{
			"ios: mobile: enrollBiometric":     `{"isEnabled": true|false}: enroll or unenroll (Face ID, Touch ID or Optic ID, as the device has)`,
			"ios: mobile: sendBiometricMatch":  `{"type": "faceId"|"touchId", "match": true|false}: answer the app's prompt once it is up (on x86sim 2 s after the tap that asks); send it again if the app stays locked`,
			"android: mobile: enrollBiometric": `{"isEnabled": true|false}: Graftdeck's own: sets PIN 1111 and enrolls a fingerprint on Google's Android Emulator, then brings the app back`,
			"android: mobile: fingerprint":     `{"fingerprintId": 1 matches, any other id does not}`,
		},
		Translated: []string{
			"Android finds: W3C {using, value} becomes the UiAutomator2 server's {strategy, selector, context, multiple}",
			"iOS finds: -ios predicate string and -ios class chain become WebDriverAgent's predicate string and class chain; class names get the XCUIElementType prefix",
			"Android element displayed, enabled, selected and name are answered from the element's attributes",
			"iOS sessions without appium:bundleId drive the app Graftdeck built and installed",
		},
		Unsupported: map[string]string{},
		Contexts:    "NATIVE_APP only; web views are not reachable through the gateway yet",
	}
	for r, name := range appiumRoutes {
		c.Routes = append(c.Routes, Route{Method: r.method, Path: r.path, Command: name})
	}
	slices.SortFunc(c.Routes, func(a, b Route) int {
		return strings.Compare(a.Path+" "+a.Method, b.Path+" "+b.Method)
	})
	for name := range iosAppium {
		c.IOS = append(c.IOS, name)
	}
	for name := range androidAppium {
		c.Android = append(c.Android, name)
	}
	for name := range nfcAppium {
		c.Android = append(c.Android, name)
	}
	slices.Sort(c.IOS)
	slices.Sort(c.Android)
	for name, why := range appiumUnsupported {
		c.Unsupported[name] = why
	}
	return c
}

// SessionInfo is one WebDriver session the gateway holds.
type SessionInfo struct {
	Session     string    `json:"session"` // also the Graftdeck session id
	Platform    string    `json:"platform"`
	Attached    bool      `json:"attached"` // ending it leaves the Graftdeck session open
	Ready       bool      `json:"ready"`
	Closing     bool      `json:"closing"`
	Opened      time.Time `json:"opened,omitzero"`
	Commands    int       `json:"commands"`
	Active      int       `json:"active"`
	LastCommand string    `json:"last_command,omitempty"`
	IdleTimeout float64   `json:"idle_timeout_s"`
	IdleUntil   time.Time `json:"idle_until,omitzero"` // zero while a command runs
}

// VisibleSession pairs a gateway session with the Graftdeck session that owns it.
type VisibleSession struct {
	SessionInfo
	Record *store.Session
}

// VisibleSessions keeps the gateway's order and applies the caller's session visibility.
func VisibleSessions(all []SessionInfo, st *store.Store, sees func(org, owner string) bool) []VisibleSession {
	var visible []VisibleSession
	for _, info := range all {
		if x, err := st.Get(info.Session); err == nil && sees(x.Org, x.Owner) {
			visible = append(visible, VisibleSession{SessionInfo: info, Record: x})
		}
	}
	return visible
}

// Sessions answers the WebDriver sessions the gateway holds now, oldest first.
func (s *Server) Sessions() []SessionInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]SessionInfo, 0, len(s.sessions))
	for _, d := range s.sessions {
		info := SessionInfo{Session: d.driven.Session, Platform: d.driven.Platform, Attached: d.driven.Attached,
			Ready: d.ready, Closing: d.closing, Opened: d.opened, Commands: d.commands, Active: d.active, LastCommand: d.last,
			IdleTimeout: d.idle.Seconds()}
		if d.idleTimer != nil {
			info.IdleUntil = d.idleUntil
		}
		out = append(out, info)
	}
	slices.SortFunc(out, func(a, b SessionInfo) int { return a.Opened.Compare(b.Opened) })
	return out
}
