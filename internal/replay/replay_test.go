package replay

import (
	"strconv"
	"strings"
	"testing"
)

// x86sim's snapshot and action lines (x86sim ax.rs El::line / El::brief, axact.rs type_into), parsed from the right:
// the point, then the flags, then an unquoted id that may hold spaces.
func TestParseScreenReadsX86SimLines(t *testing.T) {
	long := strings.Repeat("a", 160) + "…"
	text := strings.Join([]string{
		"device ram2 · 402x874 pt · front com.example.app",
		"app com.example.app:",
		`@e17 button "General" id=com.apple.settings.general (201,319)`,
		`@e5 securefield "Password" [focused] (100,200)`,
		`@e9 textfield "Say \"hi\"" value="a@b.c" id=email field [disabled] [selected] (10.5,20)`,
		`@e30 statictext "` + long + `" (1,2)`,
		`@e31 statictext "Loading…" (1,3)`,
		`- @e3 button "Gone" (1,1)`,
		"tapped @e40 cell \"Row 1\" at (12,34)",
		"status bar: 2:23 AM",
	}, "\n")
	els, removed := ParseScreen(text)
	if len(removed) != 1 || removed[0] != "@e3" {
		t.Fatalf("removed refs: %v", removed)
	}
	if len(els) != 6 {
		t.Fatalf("elements: %+v", els)
	}
	at := func(e Element) string {
		if e.X == nil || e.Y == nil {
			return "-"
		}
		return strings.Join([]string{ftoa(*e.X), ftoa(*e.Y)}, ",")
	}
	for i, want := range []struct{ ref, role, label, id, at string }{
		{"@e17", "button", "General", "com.apple.settings.general", "201,319"},
		{"@e5", "securefield", "Password", "", "100,200"},
		{"@e9", "textfield", `Say "hi"`, "email field", "10.5,20"},
		{"@e30", "statictext", strings.Repeat("a", 160), "", "1,2"},
		{"@e31", "statictext", "Loading…", "", "1,3"},
		{"@e40", "cell", "Row 1", "", "12,34"},
	} {
		e := els[i]
		if e.Ref != want.ref || e.Role != want.role || e.Label != want.label || e.ID != want.id || at(e) != want.at {
			t.Errorf("line %d: %+v (at %s), want %+v", i, e, at(e), want)
		}
	}
	if !els[1].Secure || !els[1].Field || !els[1].Focused || els[0].Field || !els[2].Field || els[2].Secure {
		t.Errorf("field kinds: %+v", els[:3])
	}
	if !els[3].Truncated || els[4].Truncated {
		t.Errorf("a label cut at 160 characters is marked, a label ending in … is not: %v %v", els[3].Truncated, els[4].Truncated)
	}
}

func ftoa(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

// Android's snapshot lines (internal/backend/android_ui.go androidNodeLine): Go-quoted values, flags, bounds.
func TestParseScreenReadsAndroidLines(t *testing.T) {
	text := strings.Join([]string{
		`e1234 Button text="OK" content-desc="Confirm" resource-id="app:id/ok" clickable bounds=[0,0][10,20]`,
		`e1235 EditText resource-id="app:id/pw" focused enabled=false editable password bounds=[0,30][101,60]`,
		`e1236 "a.B$1" content-desc="Menu \"main\"" bounds=invalid`,
		`e1237 EditText text="me@example.com" content-desc="Email" resource-id="app:id/email" editable bounds=[0,70][100,90]`,
		`[Snapshot limited to 3 elements]`,
	}, "\n")
	els, _ := ParseScreen(text)
	if len(els) != 4 {
		t.Fatalf("elements: %+v", els)
	}
	ok, pw, menu, email := els[0], els[1], els[2], els[3]
	if email.Label != "Email" || !email.Field {
		t.Errorf("a field is named by its description, not by the text typed into it: %+v", email)
	}
	if ok.Ref != "e1234" || ok.Role != "Button" || ok.Label != "OK" || ok.ID != "app:id/ok" || *ok.X != 5 || *ok.Y != 10 || ok.Field {
		t.Errorf("button: %+v", ok)
	}
	if pw.Label != "" || pw.ID != "app:id/pw" || !pw.Secure || !pw.Field || !pw.Focused || *pw.X != 50 || *pw.Y != 45 {
		t.Errorf("password field: %+v", pw)
	}
	if menu.Role != "a.B$1" || menu.Label != `Menu "main"` || menu.X != nil {
		t.Errorf("content description as the label, no point for invalid bounds: %+v", menu)
	}
}

func TestFindPrefersTheIdThenTheNearestOfSeveral(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	screen := []Element{
		{Ref: "@e1", Role: "button", Label: "Delete", X: f(10), Y: f(10)},
		{Ref: "@e2", Role: "button", Label: "Delete", X: f(10), Y: f(300)},
		{Ref: "@e3", Role: "statictext", Label: "Delete", X: f(10), Y: f(290)},
		{Ref: "@e4", Role: "button", Label: "Save", ID: "save", X: f(50), Y: f(50)},
		{Ref: "@e5", Role: "statictext", Label: strings.Repeat("b", 170)},
	}
	if e := Find(screen, Element{Role: "button", Label: "Delete", X: f(12), Y: f(280)}); e == nil || e.Ref != "@e2" {
		t.Fatalf("nearest button: %+v", e)
	}
	if e := Find(screen, Element{Label: "Saved", ID: "save"}); e == nil || e.Ref != "@e4" {
		t.Fatalf("by id although the label changed: %+v", e)
	}
	if e := Find(screen, Element{Label: strings.Repeat("b", 160), Truncated: true}); e == nil || e.Ref != "@e5" {
		t.Fatalf("a cut label by its start: %+v", e)
	}
	if e := Find(screen, Element{Label: "Missing"}); e != nil {
		t.Fatalf("found %+v", e)
	}
}

func TestValidateRefusesWhatIsNotAStep(t *testing.T) {
	good := Script{Schema: Schema, Steps: []Step{{Action: "tap", Element: &Element{Arg: "target", Label: "OK"}},
		{Action: "type", Args: map[string]any{"text": "${PASSWORD}"}, Vars: []string{"PASSWORD"}},
		{Action: "launch", Args: map[string]any{"bundle_id": "lab.x"}}}}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]Script{
		"schema":         {Schema: "graftdeck.replay/v0", Steps: good.Steps},
		"no steps":       {Schema: Schema},
		"action":         {Schema: Schema, Steps: []Step{{Action: "session_close"}}},
		"session arg":    {Schema: Schema, Steps: []Step{{Action: "tap", Args: map[string]any{"session": "x", "target": "OK"}}}},
		"phone arg":      {Schema: Schema, Steps: []Step{{Action: "tap", Args: map[string]any{"phone": "other", "target": "OK"}}}},
		"nested":         {Schema: Schema, Steps: []Step{{Action: "type", Args: map[string]any{"text": map[string]any{"a": 1}}}}},
		"long string":    {Schema: Schema, Steps: []Step{{Action: "type", Args: map[string]any{"text": strings.Repeat("x", 5000)}}}},
		"huge number":    {Schema: Schema, Steps: []Step{{Action: "wait", Args: map[string]any{"seconds": 1e9}}}},
		"element arg":    {Schema: Schema, Steps: []Step{{Action: "tap", Element: &Element{Arg: "text", Label: "OK"}}}},
		"empty element":  {Schema: Schema, Steps: []Step{{Action: "tap", Element: &Element{Arg: "target"}}}},
		"var name":       {Schema: Schema, Steps: []Step{{Action: "type", Args: map[string]any{"text": "${pw}"}, Vars: []string{"pw"}}}},
		"launch no app":  {Schema: Schema, Steps: []Step{{Action: "launch"}}},
		"too many steps": {Schema: Schema, Steps: make([]Step, MaxSteps+1)},
	} {
		if err := s.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := Parse(map[string]any{"schema": Schema, "steps": []any{map[string]any{"action": "tap", "args": map[string]any{"target": "OK"}, "extra": 1}}}); err == nil {
		t.Error("an unknown field was accepted")
	}
	if s, err := Parse(`{"schema":"` + Schema + `","steps":[{"action":"key","args":{"key":"return"}}]}`); err != nil || s.Steps[0].Args["key"] != "return" {
		t.Errorf("a script as a JSON string: %+v %v", s, err)
	}
}

func TestVariablesAreNamedOnceAndFilled(t *testing.T) {
	s := Script{Schema: Schema, Steps: []Step{
		{Action: "type", Args: map[string]any{"text": "${PASSWORD}"}, Vars: []string{"PASSWORD"}},
		{Action: "type", Args: map[string]any{"text": "${PASSWORD}"}, Vars: []string{"PASSWORD"}},
		{Action: "type", Args: map[string]any{"text": "cost ${HOME} ${PASSWORD}"}},
	}}
	s.RenameVars()
	if strings.Join(s.Vars, ",") != "PASSWORD,PASSWORD_2" || s.Steps[1].Args["text"] != "${PASSWORD_2}" || s.Steps[2].Args["text"] != "cost ${HOME} ${PASSWORD}" {
		t.Fatalf("renamed: %+v %+v", s.Vars, s.Steps)
	}
	args, err := s.Steps[1].Fill(map[string]string{"PASSWORD_2": "s3cret"})
	if err != nil || args["text"] != "s3cret" {
		t.Fatalf("filled: %v %v", args, err)
	}
	if _, err := s.Steps[0].Fill(map[string]string{}); err == nil || !strings.Contains(err.Error(), "PASSWORD") {
		t.Fatalf("a missing value: %v", err)
	}
	if args, err := s.Steps[2].Fill(nil); err != nil || args["text"] != "cost ${HOME} ${PASSWORD}" {
		t.Fatalf("text typed as it is stays: %v %v", args, err)
	}
	if VarName("Confirm password", "SECRET") != "CONFIRM_PASSWORD" || VarName("•••", "SECRET") != "SECRET" || VarName("2FA code", "X") != "FA_CODE" {
		t.Fatalf("names: %s %s %s", VarName("Confirm password", "SECRET"), VarName("•••", "SECRET"), VarName("2FA code", "X"))
	}
}

func TestSecretsAreRecognised(t *testing.T) {
	for _, s := range []string{"gdk_0123456789abcdef01", "Bearer abcdefghijkl", "password=hunter22", "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.abcdefghijklmnop"} {
		if !SecretText(s) {
			t.Errorf("%q is a secret", s)
		}
	}
	for _, s := range []string{"me@example.com", "hello world", "42"} {
		if SecretText(s) {
			t.Errorf("%q is not a secret", s)
		}
	}
	if !LooksSecret(&Element{Label: "Password"}) || !LooksSecret(&Element{ID: "app:id/pin"}) || !LooksSecret(&Element{Secure: true}) || LooksSecret(&Element{Label: "Email"}) || LooksSecret(nil) {
		t.Error("secret fields")
	}
	for answer, want := range map[string][2]bool{ // secure, known
		`typed 8 characters into @e5 securefield "Code"` + "\nscreen": {true, true},
		`typed 8 characters into UISecureTextField "Password"`:        {true, true},
		`typed "hi" into @e9 textfield "Name" (now "hi")`:             {false, true},
		`typed "8 characters into" into UITextField "Name"`:           {false, true},
		"Input sent into a password field":                            {true, true},
		"Input sent into a text field":                                {false, true},
		"Input sent":                                                  {false, false},
		"screen\ntyped 8 characters into @e5 securefield \"Code\"":    {false, false},
	} {
		if secure, known := TypedField(answer); secure != want[0] || known != want[1] {
			t.Errorf("TypedField(%q) = %v, %v; want %v", answer, secure, known, want)
		}
	}
	if m, changed := MaskURL("https://example.test/login?token=abcdef123456"); !changed || strings.Contains(m, "abcdef123456") {
		t.Errorf("masked link %q", m)
	}
	if _, changed := MaskURL("myapp://item/42"); changed {
		t.Error("a plain deep link was masked")
	}
}

// MaskValues masks a value as it is and as Go's %q and JSON spell it; a value that holds another is masked whole.
func TestMaskValues(t *testing.T) {
	vars := map[string]string{"A": `p"w\1`, "B": "p", "LONG": "secret-long", "SHORT": "secret", "EMPTY": ""}
	in := `raw p"w\1, go "p\"w\\1", json {"k":"p\"w\\1"}, secret-long, secret`
	want := `raw ${A}, go "${A}", json {"k":"${A}"}, ${LONG}, ${SHORT}`
	if got := MaskValues(in, vars); got != want {
		t.Fatalf("MaskValues:\n%s\nwant\n%s", got, want)
	}
}
