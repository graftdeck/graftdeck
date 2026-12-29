package replay

import (
	"strings"
	"testing"
)

func at(v float64) *float64 { return &v }

// iosScript is a script as an iPhone session exports it: launch, a tap by id, a text field by label only, and two checks.
func iosScript() Script {
	return Script{Schema: Schema, AppID: "dev.shop.ios", Backend: "x86sim", Steps: []Step{
		{Action: "launch", Args: map[string]any{"bundle_id": "dev.shop.ios"}},
		{Action: "tap", Element: &Element{Arg: "target", Role: "button", Label: "Log In", ID: "login", X: at(201), Y: at(525)}},
		{Action: "type", Args: map[string]any{"text": "ana"}, Element: &Element{Arg: "target", Role: "textfield", Label: "Name"}},
		{Action: "expect", Args: map[string]any{"target": "id:status", "label": "Hello ana"}},
		{Action: "wait_for", Args: map[string]any{"gone": true}, Element: &Element{Arg: "target", Role: "image", ID: "spinner"}},
	}}
}

func TestScriptForTheOtherPlatform(t *testing.T) {
	script := iosScript()
	got, err := script.For("android", "dev.shop.android")
	if err != nil {
		t.Fatal(err)
	}
	if got.Steps[0].Args["bundle_id"] != "dev.shop.android" {
		t.Fatalf("launch runs the device's own app: %+v", got.Steps[0])
	}
	if e := got.Steps[1].Element; !e.Across || e.X != nil || e.Y != nil || e.ID != "login" || e.Arg != "target" {
		t.Fatalf("an iPhone's points mean nothing on Android: %+v", e)
	}
	if got.Steps[3].Args["target"] != "id:status" || got.Steps[3].Args["label"] != "Hello ana" {
		t.Fatalf("expect: %+v", got.Steps[3])
	}
	// the element need not be there when the step starts, so the engine looks for it by name
	if st := got.Steps[4]; st.Element != nil || st.Args["target"] != "id:spinner" || st.Args["gone"] != true {
		t.Fatalf("wait_for: %+v", st)
	}
	if err := got.Validate(); err != nil {
		t.Fatal(err)
	}
	if script.Steps[0].Args["bundle_id"] != "dev.shop.ios" || script.Steps[1].Element.Across || script.Steps[1].Element.X == nil {
		t.Fatalf("the script the other device runs changed: %+v", script.Steps)
	}
	for _, same := range []string{"x86sim", "xnulinux", ""} {
		if got, err := script.For(same, "other"); err != nil || got.Steps[0].Args["bundle_id"] != "dev.shop.ios" || got.Steps[1].Element.X == nil {
			t.Fatalf("%q runs the script as it is: %v %+v", same, err, got.Steps[0])
		}
	}
}

func TestAndroidScriptForAnIPhone(t *testing.T) {
	script := Script{Schema: Schema, AppID: "dev.shop", Backend: "android", Steps: []Step{
		{Action: "tap", Element: &Element{Arg: "ref", Role: "Button", Label: "LOG IN", ID: "dev.shop:id/login", X: at(540), Y: at(1200)}},
		{Action: "tap", Args: map[string]any{"ref": "id:dev.shop:id/next"}},
		{Action: "expect", Args: map[string]any{"target": "id:dev.shop:id/status"}},
	}}
	got, err := script.For("x86sim", "dev.shop.ios")
	if err != nil {
		t.Fatal(err)
	}
	if e := got.Steps[0].Element; e.ID != "login" || e.Arg != "target" || e.X != nil {
		t.Fatalf("x86sim's tap has no ref argument: %+v", e)
	}
	if got.Steps[1].Args["target"] != "id:next" || got.Steps[1].Args["ref"] != nil || got.Steps[2].Args["target"] != "id:status" {
		t.Fatalf("resource-ids without their package: %+v", got.Steps)
	}
}

// Every step that cannot run on the other platform is named at once, before a device is touched.
func TestScriptForTheOtherPlatformNamesWhatCannotRun(t *testing.T) {
	script := Script{Schema: Schema, AppID: "dev.shop.ios", Backend: "x86sim", Steps: []Step{
		{Action: "launch", Args: map[string]any{"bundle_id": "com.apple.Preferences"}},
		{Action: "tap", Args: map[string]any{"x": 10.0, "y": 20.0}},
		{Action: "swipe", Args: map[string]any{"direction": "up"}},
		{Action: "swipe", Args: map[string]any{"x1": 1.0, "y1": 2.0, "x2": 3.0, "y2": 4.0}},
		{Action: "tap", Element: &Element{Arg: "target", Role: "image", X: at(5), Y: at(6)}},
		{Action: "launch", Args: map[string]any{"bundle_id": "dev.shop.ios"}},
	}}
	_, err := script.For("android", "")
	if err == nil {
		t.Fatal("a script of iPhone points ran on Android")
	}
	lines := strings.Split(err.Error(), "\n")
	want := []string{"step 1 (launch): com.apple.Preferences", "step 2 (tap): it touches a point of the iOS screen", "step 4 (swipe): it touches a point",
		"step 5 (tap): it touched an element without an id or a label", "step 6 (launch): no app was run on this Android device"}
	if len(lines) != len(want) {
		t.Fatalf("problems:\n%s", err)
	}
	for i := range want {
		if !strings.HasPrefix(lines[i], want[i]) {
			t.Fatalf("problem %d: %q, want %q", i, lines[i], want[i])
		}
	}
}

func TestFindAcross(t *testing.T) {
	android, _ := ParseScreen(`e1 TextView text="Log in to continue" bounds=[0,0][10,10]
e2 TextView text="LOG IN" bounds=[0,0][10,10]
e3 Button text="LOG IN" resource-id="dev.shop:id/enter" clickable bounds=[0,20][10,30]
e4 TextView text="Welcome" resource-id="dev.shop:id/status" bounds=[0,40][10,50]`)
	for _, c := range []struct {
		name, ref string
		want      Element
	}{
		{"by the identifier's name", "e4", Element{ID: "status", Label: "Something else"}},
		{"by its label when the identifiers differ, the button rather than the text", "e3", Element{ID: "login", Label: "Log In", Role: "button"}},
		{"the first when the kind does not help", "e2", Element{Label: "LOG IN", Role: "link"}},
		{"a cut label by its start", "e1", Element{Label: "Log in to", Truncated: true}},
		{"nothing", "", Element{ID: "gone", Label: "Log"}},
	} {
		got := FindAcross(android, c.want)
		if c.ref == "" && got != nil || c.ref != "" && (got == nil || got.Ref != c.ref) {
			t.Errorf("%s: %+v, want %s", c.name, got, c.ref)
		}
	}
}

func TestStepDescribe(t *testing.T) {
	for want, st := range map[string]Step{
		`tap button "Log In" id=login`:          {Action: "tap", Element: &Element{Arg: "target", Role: "button", Label: "Log In", ID: "login"}, Args: map[string]any{"target": "@e3"}},
		`type ${PASSWORD} submit=true`:          {Action: "type", Args: map[string]any{"text": "${PASSWORD}", "submit": true}},
		`expect id:status label=Hello`:          {Action: "expect", Args: map[string]any{"target": "id:status", "label": "Hello"}},
		`long press Photo ms=900`:               {Action: "long_press", Args: map[string]any{"target": "Photo", "ms": 900.0}},
		"wait seconds=2":                        {Action: "wait", Args: map[string]any{"seconds": 2.0}},
		"type " + strings.Repeat("é", 80) + "…": {Action: "type", Args: map[string]any{"text": strings.Repeat("é", 90)}},
	} {
		if got := st.Describe(); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}
