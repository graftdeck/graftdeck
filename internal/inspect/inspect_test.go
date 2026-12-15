package inspect

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/graftdeck/graftdeck/internal/uitree"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "uitree", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestBuildIOSInspect(t *testing.T) {
	screen, err := Parse(fixture(t, "ios-app.json"))
	if err != nil {
		t.Fatal(err)
	}
	var shot bytes.Buffer
	if err := png.Encode(&shot, image.NewGray(image.Rect(0, 0, 804, 1))); err != nil {
		t.Fatal(err)
	}
	result, err := Build(t.Context(), screen, shot.Bytes(), Options{Ref: "@e8", Source: true})
	if err != nil {
		t.Fatal(err)
	}
	if result.Platform != "ios" || result.App != "dev.graftdeck.helloagent" || result.Width != 402 || result.Height != 874 ||
		result.Scale != 2 || result.Truncated || result.Count != 1 || len(result.Elements) != 1 {
		t.Fatalf("unexpected iOS result: %+v", result)
	}
	e := result.Elements[0]
	if e.Ref != "@e8" || e.ID != "tap" || e.Type != "XCUIElementTypeButton" || e.Label != "Tap me" ||
		e.Rect["w"] != 113.7 || e.Attrs["layer"] != "app" || len(e.Locators) == 0 ||
		e.Locators[0] != (uitree.Locator{Tool: "Appium", Strategy: "accessibility id", Value: "tap"}) {
		t.Fatalf("unexpected button: %+v", e)
	}
	if result.Source != string(fixture(t, "ios-app.source.xml")) {
		t.Fatal("ref filter changed the full screen's XML")
	}
	result, err = Build(t.Context(), screen, nil, Options{MaxElements: 2})
	if err != nil || !result.Truncated || len(result.Elements) != 2 || result.Count != len(screen.Elements) ||
		result.Source != "" || result.Scale != 1 {
		t.Fatalf("unexpected capped result: %+v, %v", result, err)
	}
	if _, err := Build(t.Context(), screen, nil, Options{Ref: "@e999"}); err == nil || !strings.Contains(err.Error(), "@e999") {
		t.Fatalf("missing ref: %v", err)
	}
}

func TestBuildAndroidKeepsLocatorVerificationAcrossFilteredElements(t *testing.T) {
	screen, err := Parse(fixture(t, "android-edge.json"))
	if err != nil {
		t.Fatal(err)
	}
	result, err := Build(t.Context(), screen, nil, Options{Ref: "@e1"})
	if err != nil || result.Count != 1 || len(result.Elements) != 1 || result.Platform != "android" || result.App != "dev.example" {
		t.Fatalf("unexpected Android result: %+v, %v", result, err)
	}
	e := result.Elements[0]
	if e.Ref != "@e1" || e.Rect["x"] != -2 || e.Rect["w"] != 17 || !e.Checked || !e.Selected || !e.Focused ||
		e.Attrs["long_clickable"] != "true" || len(e.Locators) != 1 || e.Locators[0].Strategy != "xpath" {
		t.Fatalf("the duplicate Android button needs a positional locator: %+v", e)
	}
	l := e.Locators[0]
	indices, err := screen.Find(l.Strategy, l.Value)
	if err != nil || len(indices) != 1 || screen.Elements[indices[0]].Ref != e.Ref {
		t.Fatalf("locator did not match only %s: %v, %v", e.Ref, indices, err)
	}
}

// Index selection returns the chosen elements in order and keeps locators checked against the whole screen.
func TestBuildSelectsElementsByIndex(t *testing.T) {
	screen, err := Parse(fixture(t, "android-edge.json"))
	if err != nil {
		t.Fatal(err)
	}
	indices, err := screen.Find("id", "tap")
	if err != nil || len(indices) != 2 {
		t.Fatalf("fixture has two tap buttons: %v %v", indices, err)
	}
	result, err := Build(t.Context(), screen, nil, Options{Indices: indices})
	if err != nil || result.Count != 2 || len(result.Elements) != 2 || result.Truncated ||
		result.Elements[0].Ref != "@e1" || result.Elements[1].Ref != "@e2" {
		t.Fatalf("selected %+v, %v", result, err)
	}
	for _, e := range result.Elements {
		if len(e.Locators) != 1 || e.Locators[0].Strategy != "xpath" { // the id is shared, so only a positional locator is unique
			t.Fatalf("locators of %s were checked against the selection only: %+v", e.Ref, e.Locators)
		}
	}
	if result, err = Build(t.Context(), screen, nil, Options{Indices: indices, MaxElements: 1}); err != nil ||
		result.Count != 2 || !result.Truncated || len(result.Elements) != 1 || result.Elements[0].Ref != "@e1" {
		t.Fatalf("capped selection %+v, %v", result, err)
	}
	if result, err = Build(t.Context(), screen, nil, Options{Indices: []int{}}); err != nil || result.Count != 0 || len(result.Elements) != 0 {
		t.Fatalf("an empty selection returned %+v, %v", result, err)
	}
	for _, opt := range []Options{{Indices: []int{len(screen.Elements)}}, {Indices: []int{-1}}, {Ref: "@e1", Indices: []int{0}}} {
		if _, err := Build(t.Context(), screen, nil, opt); err == nil {
			t.Errorf("Build accepted %+v", opt)
		}
	}
}

func TestBuildMasksPasswordContents(t *testing.T) {
	for _, platform := range []string{"ios", "android"} {
		t.Run(platform, func(t *testing.T) {
			screen, err := Parse(fixture(t, platform+"-edge.json"))
			if err != nil {
				t.Fatal(err)
			}
			result, err := Build(t.Context(), screen, nil, Options{Source: true})
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, e := range result.Elements {
				if e.Password {
					found = true
					if e.Text != "" || e.Value != "" {
						t.Fatal("password text or value is present")
					}
				}
			}
			raw, err := json.Marshal(result)
			if err != nil || !found || bytes.Contains(raw, []byte("secret")) {
				t.Fatalf("invalid password result: field found=%t, marshal error=%v", found, err)
			}
			if result.Source != string(fixture(t, platform+"-edge.golden.xml")) {
				t.Fatal("page source differs from the masked fixture")
			}
		})
	}
}

type cancelsDuringLoop struct {
	context.Context
	cancel context.CancelFunc
	checks int
}

func (ctx *cancelsDuringLoop) Err() error {
	ctx.checks++
	if ctx.checks == 3 {
		ctx.cancel()
	}
	return ctx.Context.Err()
}

func TestInspectStopsLocatorsWhenCanceled(t *testing.T) {
	base, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx := &cancelsDuringLoop{Context: base, cancel: cancel}
	s := uitree.Screen{Elements: make([]uitree.Element, 100)}
	result, err := Build(ctx, s, nil, Options{})
	if len(result.Elements) != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("inspect after cancellation: %d elements, %v", len(result.Elements), err)
	}
}

func TestInspectReusesLocatorIndex(t *testing.T) {
	raw := []byte(`{"front":["app"],"elements":[` +
		strings.TrimSuffix(strings.Repeat(`{"app":"app","layer":"app","label":"same","role":"button"},`, 120), ",") + "]}")
	s, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	allocs := testing.AllocsPerRun(3, func() {
		result, err := Build(t.Context(), s, nil, Options{})
		elements := result.Elements
		if err != nil || len(elements) != len(s.Elements) || len(elements[len(elements)-1].Locators) == 0 {
			t.Fatalf("inspect: %d elements, %v", len(elements), err)
		}
	})
	if allocs > 10000 {
		t.Fatalf("allocated %.0f times for %d elements", allocs, len(s.Elements))
	}
}
