// Package inspect prepares device snapshots for the panel and MCP.
package inspect

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg" // Android screenshots may be JPEG.
	_ "image/png"
	"slices"

	"github.com/graftdeck/graftdeck/internal/uitree"
)

const MaxElements = uitree.MaxTreeElements

type Options struct {
	Ref         string // Empty selects all elements.
	Indices     []int  // Positions in the screen's elements, such as Screen.Find's answer; nil selects all. Not with Ref.
	Source      bool   // Include the full screen's XML, even with a ref or an element limit.
	MaxElements int    // Zero uses the package limit.
}

type Result struct {
	Platform      uitree.Platform
	App           string
	Width, Height float64
	Scale         float64
	Count         int // Number of elements after ref or index filtering and before the limit.
	Truncated     bool
	Elements      []Element
	Source        string
}

// Element's JSON tags also define the panel's Inspect response.
type Element struct {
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

// Parse normalizes a structured snapshot and masks password contents before callers can search it or export it.
func Parse(snapshot json.RawMessage) (uitree.Screen, error) {
	if len(snapshot) == 0 || bytes.Equal(bytes.TrimSpace(snapshot), []byte("null")) {
		return uitree.Screen{}, errors.New("this engine's snapshot has no structured form")
	}
	if len(snapshot) > uitree.MaxSnapshotSize {
		return uitree.Screen{}, fmt.Errorf("UI snapshot exceeds %d bytes", uitree.MaxSnapshotSize)
	}
	// The snapshot identifies the platform. The engine's name is the admin's choice.
	var kind struct {
		Platform string `json:"platform"`
	}
	_ = json.Unmarshal(snapshot, &kind)
	var screen uitree.Screen
	var err error
	if kind.Platform == "android" {
		screen, err = uitree.FromAndroid(snapshot)
	} else {
		screen, err = uitree.FromX86Sim(snapshot)
	}
	if err != nil {
		return uitree.Screen{}, err
	}
	for i := range screen.Elements {
		if el := &screen.Elements[i]; el.Password {
			el.Text, el.Value = "", ""
		}
	}
	return screen, nil
}

// Build formats a screen returned by Parse. An optional screenshot supplies the scale for the panel overlay.
func Build(ctx context.Context, screen uitree.Screen, screenshot []byte, opt Options) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	selected := opt.Indices
	switch {
	case opt.Ref != "" && opt.Indices != nil:
		return Result{}, errors.New("select elements by ref or by index, not both")
	case opt.Ref != "":
		i := slices.IndexFunc(screen.Elements, func(e uitree.Element) bool { return e.Ref == opt.Ref })
		if i == -1 {
			return Result{}, fmt.Errorf("no element with ref %q in this snapshot", opt.Ref)
		}
		selected = []int{i}
	case selected == nil:
		selected = make([]int, len(screen.Elements))
		for i := range selected {
			selected[i] = i
		}
	}
	for _, i := range selected {
		if i < 0 || i >= len(screen.Elements) {
			return Result{}, fmt.Errorf("element index %d is outside this snapshot", i)
		}
	}
	count := len(selected)
	limit := MaxElements
	if opt.MaxElements > 0 {
		limit = min(opt.MaxElements, limit)
	}
	result := Result{Platform: screen.Platform, App: screen.App, Width: screen.Width, Height: screen.Height,
		Scale: 1, Count: count, Truncated: count > limit}
	if len(screenshot) != 0 && screen.Width > 0 {
		if cfg, _, err := image.DecodeConfig(bytes.NewReader(screenshot)); err == nil {
			result.Scale = float64(cfg.Width) / screen.Width
		}
	}
	// Locator uniqueness is checked against the whole screen, including elements outside the response.
	locators := screen.LocatorIndex()
	result.Elements = make([]Element, 0, min(count, limit))
	for _, i := range selected[:min(count, limit)] {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		e := screen.Elements[i]
		el := Element{Index: e.Index, Parent: e.Parent, Ref: e.Ref, Type: e.Type, Name: e.Name, Label: e.Label,
			Text: e.Text, Value: e.Value, ID: e.ID,
			Rect:    map[string]float64{"x": e.Rect.X, "y": e.Rect.Y, "w": e.Rect.W, "h": e.Rect.H},
			Enabled: e.Enabled, Visible: e.Visible, Selected: e.Selected, Focused: e.Focused, Checked: e.Checked,
			Clickable: e.Clickable, Password: e.Password, Attrs: e.Attrs, Locators: locators.Locators(i)}
		if el.Locators == nil {
			el.Locators = []uitree.Locator{}
		}
		result.Elements = append(result.Elements, el)
	}
	if opt.Source {
		result.Source = screen.PageSource()
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	return result, nil
}
