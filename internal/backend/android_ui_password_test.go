package backend

import (
	"path/filepath"
	"strings"
	"testing"
)

// uiautomator marks a password field (password="true", AOSP AccessibilityNodeInfoDumper); the snapshot says so, so a
// session's replay recording keeps the text typed into it out of the timeline.
func TestAndroidSnapshotMarksPasswordFields(t *testing.T) {
	xml := `<?xml version="1.0" encoding="UTF-8"?>
<hierarchy rotation="0">
  <node class="android.widget.EditText" resource-id="app:id/user" password="false" bounds="[0,0][100,40]"/>
  <node class="android.widget.EditText" resource-id="app:id/pin" password="true" focused="true" bounds="[0,50][100,90]"/>
</hierarchy>`
	screen, err := parseAndroidHierarchy(t.Context(), []byte(xml), 10)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(screen.text, "\n")
	if len(lines) != 2 || len(screen.nodes) != 2 {
		t.Fatalf("snapshot: %q", screen.text)
	}
	if strings.Contains(lines[0], "password") || !strings.HasSuffix(lines[1], `EditText resource-id="app:id/pin" focused editable password bounds=[0,50][100,90]`) {
		t.Fatalf("password flag: %q", screen.text)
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
