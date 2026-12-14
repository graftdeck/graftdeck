package backend

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// uiautomator marks a password field (password="true", AOSP AccessibilityNodeInfoDumper); the snapshot says so, so a
// session's replay recording keeps the text typed into it out of the timeline.
func TestAndroidSnapshotMarksPasswordFields(t *testing.T) {
	xml := `<?xml version="1.0" encoding="UTF-8"?>
<hierarchy rotation="0">
  <node class="android.widget.EditText" text="alice" resource-id="app:id/user" password="false" bounds="[0,0][100,40]"/>
  <node class="android.widget.EditText" text="private PIN" resource-id="app:id/pin" password="true" focused="true" bounds="[0,50][100,90]"/>
</hierarchy>`
	screen, err := parseAndroidHierarchy(t.Context(), []byte(xml), 10, nil)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(screen.text, "\n")
	if len(lines) != 2 || len(screen.nodes) != 2 {
		t.Fatalf("snapshot: %q", screen.text)
	}
	if !strings.Contains(lines[0], `text="alice"`) || strings.Contains(lines[0], "password") ||
		!strings.HasSuffix(lines[1], `EditText resource-id="app:id/pin" focused editable password bounds=[0,50][100,90]`) ||
		strings.Contains(lines[1], "private PIN") {
		t.Fatalf("snapshot password redaction: %q", screen.text)
	}
}

func TestAndroidTypeSecretChecksFocusAfterTap(t *testing.T) {
	a, root := androidUIFixture(t)
	d := startFakeAndroid(t, a, "secret-focus", "")
	const password = `<node class="android.widget.EditText" resource-id="app:id/pin" password="true" bounds="[0,50][100,90]"/>`
	const email = `<node class="android.widget.EditText" resource-id="app:id/email" password="false" bounds="[0,0][100,40]"/>`
	hierarchy := func(email, password string) string { return `<hierarchy>` + email + password + `</hierarchy>` }
	focus := func(node string) string { return strings.Replace(node, "/>", ` focused="true"/>`, 1) }
	const tap = "input tap 50 70\n"
	for _, c := range []struct {
		name, before, after, wantInput string
		accept                         bool
	}{
		{"disabled before tap", strings.Replace(password, "/>", ` enabled="false"/>`, 1), "", "", false},
		{"focus stayed on email", password, password, tap, false},
		{"focus moved to a different id", password, focus(strings.Replace(password, "app:id/pin", "app:id/other", 1)), tap, false},
		{"focused field has different bounds", password, focus(strings.Replace(password, "[0,50][100,90]", "[1,50][99,90]", 1)), tap, false},
		{"focused field is readable", password, focus(strings.Replace(password, `password="true"`, `password="false"`, 1)), tap, false},
		{"focused field was disabled", password, focus(strings.Replace(password, "/>", ` enabled="false"/>`, 1)), tap, false},
		{"focused password", password, focus(password), tap + "input text example-secret\n", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			writeAndroidFile(t, filepath.Join(root, "ui.xml"), []byte(hierarchy(focus(email), c.before)), 0o600)
			afterEmail := email
			if c.after == password {
				afterEmail = focus(email)
			}
			writeAndroidFile(t, filepath.Join(root, "ui-after-tap.xml"), []byte(hierarchy(afterEmail, c.after)), 0o600)
			screen := androidSnapshotText(t, a, d)
			ref := strings.Fields(strings.Split(screen, "\n")[1])[0]
			ctx := WithAndroidPasswordCheck(t.Context())
			got, err := callAndroidTool(t, ctx, a, d, "type", map[string]any{"text": "example-secret", "target": "@" + ref})
			if c.accept {
				if err != nil || got.isErr || got.text != "Input sent into a password field" {
					t.Errorf("type = %+v, %v", got, err)
				}
			} else if !errors.Is(err, ErrAndroidPasswordFieldUnconfirmed) {
				t.Errorf("type = %+v, %v, want password field refusal", got, err)
			}
			if got := androidInputs(t, root); got != c.wantInput {
				t.Errorf("input = %q, want %q", got, c.wantInput)
			}
		})
	}
}

// type says what kind of field its target found, a password field or another text field, so a session's recording
// keeps a password typed before any snapshot out of the timeline (internal/replay TypedField reads these answers);
// when it found something that takes no text, or had no target, it cannot tell and answers "Input sent" alone.
func TestAndroidTypeSaysWhetherItsFieldIsAPasswordField(t *testing.T) {
	a, root := androidUIFixture(t)
	writeAndroidFile(t, filepath.Join(root, "ui.xml"), []byte(`<?xml version="1.0" encoding="UTF-8"?>
<hierarchy rotation="0">
  <node class="android.widget.EditText" resource-id="app:id/field1" password="true" bounds="[0,0][100,40]"/>
  <node class="android.widget.EditText" resource-id="app:id/field2" password="false" bounds="[0,50][100,90]"/>
  <node class="android.widget.Button" text="Next" resource-id="app:id/next" clickable="true" bounds="[0,100][100,140]"/>
</hierarchy>`), 0o600)
	d := startFakeAndroid(t, a, "typing", "")
	for _, c := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"text": "hunter2", "target": "id:field1"}, "Input sent into a password field"},
		{map[string]any{"text": "me", "target": "id:field2", "submit": true}, "Input sent into a text field"},
		{map[string]any{"text": "x", "target": "Next"}, "Input sent"},
		{map[string]any{"text": "x"}, "Input sent"},
	} {
		if ans := mustAndroidTool(t, a, d, "type", c.args); ans.isErr || ans.text != c.want {
			t.Errorf("type %v: %q, want %q", c.args, ans.text, c.want)
		}
	}
	if got := androidInputs(t, root); !strings.Contains(got, "input text hunter2\n") || strings.Count(got, "input tap ") != 3 {
		t.Fatalf("inputs %q", got)
	}
}
