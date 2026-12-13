package backend

import (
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
