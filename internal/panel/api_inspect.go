package panel

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg" // Android screenshots may be JPEG
	_ "image/png"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/graftdeck/graftdeck/internal/uitree"
)

// The device page's Inspect tab: the screen's elements over a screenshot, each with the locators a test would use,
// and taps and typing that go through the device tools (so they land in the activity and in test export).

const inspectTimeout = time.Minute

type inspectSession struct {
	server *Server
	id     string
}

var activeInspections sync.Map // inspectSession -> struct{}, held only during the request

// deviceToolResult is the MCP-style answer of a backend device tool.
type deviceToolResult struct {
	Content []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		Data     string `json:"data"`
		MimeType string `json:"mimeType"`
	} `json:"content"`
	Structured json.RawMessage `json:"structuredContent"`
	IsError    bool            `json:"isError"`
}

func (r deviceToolResult) text() string {
	var parts []string
	for _, c := range r.Content {
		if c.Type == "text" && c.Text != "" {
			parts = append(parts, c.Text)
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

// callTool runs one device tool for the panel and turns an answer marked isError into an error.
func (s *Server) callTool(ctx context.Context, r *http.Request, tool string, args map[string]any) (deviceToolResult, error) {
	raw, err := s.Manager.CallDeviceTool(ctx, actor(r), r.PathValue("id"), tool, args)
	if err != nil {
		return deviceToolResult{}, err
	}
	var res deviceToolResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return deviceToolResult{}, fmt.Errorf("%s answered something that is not a tool result", tool)
	}
	if res.IsError {
		msg := res.text()
		if msg == "" {
			msg = tool + " failed"
		}
		return res, errors.New(msg)
	}
	return res, nil
}

type inspectElement struct {
	Index     int                `json:"index"`
	Parent    int                `json:"parent"`
	Ref       string             `json:"ref,omitempty"`
	Type      string             `json:"type"`
	Name      string             `json:"name,omitempty"`
	Label     string             `json:"label,omitempty"`
	Text      string             `json:"text,omitempty"`
	Value     string             `json:"value,omitempty"`
	ID        string             `json:"id,omitempty"`
	Rect      map[string]float64 `json:"rect"`
	Enabled   bool               `json:"enabled"`
	Visible   bool               `json:"visible"`
	Selected  bool               `json:"selected"`
	Focused   bool               `json:"focused"`
	Checked   bool               `json:"checked"`
	Clickable bool               `json:"clickable"`
	Password  bool               `json:"password"`
	Attrs     map[string]string  `json:"attrs,omitempty"`
	Locators  []uitree.Locator   `json:"locators"`
}

func (s *Server) inspect(w http.ResponseWriter, r *http.Request) {
	key := inspectSession{s, r.PathValue("id")}
	if _, busy := activeInspections.LoadOrStore(key, struct{}{}); busy {
		writeError(w, http.StatusTooManyRequests, "an Inspect request is already running for this session")
		return
	}
	defer activeInspections.Delete(key)

	ctx, cancel := context.WithTimeout(r.Context(), inspectTimeout)
	defer cancel()
	snap, err := s.callTool(ctx, r, "snapshot", map[string]any{"json": true})
	if err != nil {
		fail(w, err)
		return
	}
	if len(snap.Structured) == 0 {
		fail(w, errors.New("this engine's snapshot has no structured form"))
		return
	}
	// the snapshot says which kind it is (an engine's name is the admin's choice)
	var kind struct {
		Platform string `json:"platform"`
	}
	_ = json.Unmarshal(snap.Structured, &kind)
	var screen uitree.Screen
	if kind.Platform == "android" {
		screen, err = uitree.FromAndroid(snap.Structured)
	} else {
		screen, err = uitree.FromX86Sim(snap.Structured)
	}
	if err != nil {
		fail(w, err)
		return
	}
	shot, err := s.callTool(ctx, r, "screenshot", map[string]any{})
	if err != nil {
		fail(w, err)
		return
	}
	var dataURL string
	scale := 1.0
	for _, c := range shot.Content {
		if c.Type != "image" || c.Data == "" {
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(c.Data)
		if err != nil {
			break
		}
		if cfg, _, err := image.DecodeConfig(bytes.NewReader(raw)); err == nil && screen.Width > 0 {
			scale = float64(cfg.Width) / screen.Width
		}
		mime := c.MimeType
		if mime == "" {
			mime = "image/png"
		}
		dataURL = "data:" + mime + ";base64," + c.Data
		break
	}
	if dataURL == "" {
		fail(w, errors.New("the screenshot came back without an image"))
		return
	}
	for i := range screen.Elements {
		if screen.Elements[i].Password {
			// a secure field's contents never leave the server: not in the element, its locators or the page source
			screen.Elements[i].Text, screen.Elements[i].Value = "", ""
		}
	}
	out, err := inspectElements(ctx, screen)
	if err != nil {
		fail(w, err)
		return
	}
	source := screen.PageSource()
	if err := ctx.Err(); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, map[string]any{"platform": screen.Platform, "app": screen.App, "width": screen.Width,
		"height": screen.Height, "screenshot": dataURL, "scale": scale, "elements": out, "source": source})
}

func inspectElements(ctx context.Context, screen uitree.Screen) ([]inspectElement, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	locators := screen.LocatorIndex()
	out := make([]inspectElement, 0, len(screen.Elements))
	for i, e := range screen.Elements {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		el := inspectElement{Index: e.Index, Parent: e.Parent, Ref: e.Ref, Type: e.Type, Name: e.Name, Label: e.Label,
			Text: e.Text, Value: e.Value, ID: e.ID,
			Rect:    map[string]float64{"x": e.Rect.X, "y": e.Rect.Y, "w": e.Rect.W, "h": e.Rect.H},
			Enabled: e.Enabled, Visible: e.Visible, Selected: e.Selected, Focused: e.Focused, Checked: e.Checked,
			Clickable: e.Clickable, Password: e.Password, Attrs: e.Attrs, Locators: locators.Locators(i)}
		if el.Locators == nil {
			el.Locators = []uitree.Locator{}
		}
		out = append(out, el)
	}
	return out, nil
}

// inspectTap taps an element by its snapshot ref, or a point, through the device's own tap tool.
func (s *Server) inspectTap(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Ref string   `json:"ref"`
		X   *float64 `json:"x"`
		Y   *float64 `json:"y"`
	}
	if err := decode(r, &body); err != nil {
		badRequest(w, "body: "+err.Error())
		return
	}
	args := map[string]any{}
	switch {
	case body.Ref != "":
		args["target"] = body.Ref
	case body.X != nil && body.Y != nil:
		args["x"], args["y"] = *body.X, *body.Y
	default:
		badRequest(w, "give ref, or x and y")
		return
	}
	s.inspectAction(w, r, "tap", args)
}

// inspectType types text into an element (by ref) or into the field that has the focus.
func (s *Server) inspectType(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Ref  string `json:"ref"`
		Text string `json:"text"`
	}
	if err := decode(r, &body); err != nil {
		badRequest(w, "body: "+err.Error())
		return
	}
	if body.Text == "" {
		badRequest(w, "text is empty")
		return
	}
	args := map[string]any{"text": body.Text}
	if body.Ref != "" {
		args["target"] = body.Ref
	}
	s.inspectAction(w, r, "type", args)
}

func (s *Server) inspectAction(w http.ResponseWriter, r *http.Request, tool string, args map[string]any) {
	ctx, cancel := context.WithTimeout(r.Context(), inspectTimeout)
	defer cancel()
	// x86sim answers with the whole screen otherwise (Android takes the argument and answers briefly anyway); the
	// pane reloads the screen itself
	args["after"] = "none"
	res, err := s.callTool(ctx, r, tool, args)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "message": res.text()})
}

// biometric enrolls or matches the device's simulated Face ID / Touch ID / fingerprint (x86sim and the Android
// Emulator: the sim_biometric device tool).
func (s *Server) biometric(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Action string `json:"action"`
		Kind   string `json:"kind"`
	}
	if err := decode(r, &body); err != nil {
		badRequest(w, "body: "+err.Error())
		return
	}
	switch body.Action {
	case "enroll", "unenroll", "match", "nomatch":
	default:
		badRequest(w, "action must be enroll, unenroll, match or nomatch")
		return
	}
	switch body.Kind {
	case "", "face", "touch", "optic":
	default:
		badRequest(w, "kind must be face, touch, optic or empty")
		return
	}
	args := map[string]any{"action": body.Action}
	if body.Kind != "" {
		args["kind"] = body.Kind
	}
	// enrolling on Android walks the Settings wizard and touches the sensor: allow it its time
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	res, err := s.callTool(ctx, r, "sim_biometric", args)
	if err != nil {
		fail(w, err)
		return
	}
	msg := res.text()
	if msg == "" || strings.HasPrefix(msg, "{") {
		// x86sim answers JSON ({"biometric": "match", ...}): say it in words
		msg = biometricMessages[body.Action]
	}
	writeJSON(w, map[string]any{"ok": true, "message": msg})
}

var biometricMessages = map[string]string{"enroll": "Enrolled", "unenroll": "Unenrolled",
	"match": "Matching biometric sent", "nomatch": "Non-matching biometric sent"}
