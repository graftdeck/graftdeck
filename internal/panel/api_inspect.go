package panel

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/graftdeck/graftdeck/internal/inspect"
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
	screen, err := inspect.Parse(snap.Structured)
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
	var screenshot []byte
	for _, c := range shot.Content {
		if c.Type != "image" || c.Data == "" {
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(c.Data)
		if err != nil {
			break
		}
		screenshot = raw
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
	out, err := inspect.Build(ctx, screen, screenshot, inspect.Options{Source: true})
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, map[string]any{"platform": out.Platform, "app": out.App, "width": out.Width,
		"height": out.Height, "screenshot": dataURL, "scale": out.Scale, "elements": out.Elements, "source": out.Source})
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
