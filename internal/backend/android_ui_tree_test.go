package backend

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestAndroidSnapshotJSON(t *testing.T) {
	a, root := androidUIFixture(t)
	d := startFakeAndroid(t, a, "snapshot-json", "")
	writeAndroidFile(t, filepath.Join(root, "wm-size"), []byte("Physical size: 720x1348\nOverride size: 1080x2400\n"), 0o600)
	writeAndroidFile(t, filepath.Join(root, "ui.xml"), []byte(`<hierarchy rotation="1">
<node index="0" class="android.widget.FrameLayout" package="app" enabled="true" bounds="[5,10][305,410]">
  <node index="2" class="android.widget.Button" package="app" text="Go &amp; see" content-desc="Open" resource-id="app:id/open" clickable="true" long-clickable="true" focusable="true" focused="true" checkable="true" checked="true" scrollable="true" selected="true" bounds="[10,20][50,60]">
    <node index="0" class="android.widget.EditText" package="app" text="secret pin" password="true" enabled="false" displayed="false" bounds="[80,100][80,100]"/>
  </node>
  <node index="3" class="android.widget.LinearLayout" package="app" bounds="[5,20][405,360]"/>
</node>
</hierarchy>`), 0o600)
	read := func(args map[string]any) (string, json.RawMessage) {
		t.Helper()
		raw, err := a.CallDeviceTool(t.Context(), d, "snapshot", args)
		if err != nil {
			t.Fatal(err)
		}
		var result struct {
			Content           []struct{ Type, Text string }
			StructuredContent json.RawMessage
		}
		if err := json.Unmarshal(raw, &result); err != nil || len(result.Content) != 1 || result.Content[0].Type != "text" {
			t.Fatalf("snapshot result = %s, %v", raw, err)
		}
		return result.Content[0].Text, result.StructuredContent
	}
	textLines := func(text string) (button, password, normalized string) {
		t.Helper()
		lines := strings.Split(text, "\n")
		if len(lines) != 2 {
			t.Fatalf("snapshot text = %q", text)
		}
		button, first, _ := strings.Cut(lines[0], " ")
		password, second, _ := strings.Cut(lines[1], " ")
		return button, password, first + "\n" + second
	}
	legacy, structured := read(nil)
	if structured != nil {
		t.Fatalf("default snapshot returned structuredContent: %s", structured)
	}
	plainText, structured := read(map[string]any{"json": false})
	_, _, legacyText := textLines(legacy)
	if _, _, got := textLines(plainText); got != legacyText || structured != nil {
		t.Fatalf("json=false = %q, %s", got, structured)
	}

	dumps := filepath.Join(root, "dumps")
	before := emulatorTestRead(t, dumps)
	withJSON, structured := read(map[string]any{"json": true})
	if got := emulatorTestRead(t, dumps); got != before+"dump\n" {
		t.Fatalf("JSON snapshot used %q extra dumps", strings.TrimPrefix(got, before))
	}
	button, password, gotText := textLines(withJSON)
	wantText := `Button text="Go & see" content-desc="Open" resource-id="app:id/open" clickable checkable checked selected focused scrollable bounds=[10,20][50,60]` +
		"\n" + `EditText text="secret pin" enabled=false editable password bounds=invalid`
	if gotText != wantText || gotText != legacyText {
		t.Fatalf("snapshot text = %q, legacy = %q, want %q", gotText, legacyText, wantText)
	}
	want := fmt.Sprintf(`{
  "schema": 1, "platform": "android", "package": "app", "screen": [1080, 2400], "rot": 90,
  "nodes": [
    {"index":0,"parent":-1,"ref":"","class":"android.widget.FrameLayout","package":"app","text":"","desc":"","id":"","bounds":[5,10,305,410],"clickable":false,"long_clickable":false,"checkable":false,"checked":false,"enabled":true,"focusable":false,"focused":false,"scrollable":false,"selected":false,"password":false,"displayed":true,"sibling":0},
    {"index":1,"parent":0,"ref":%q,"class":"android.widget.Button","package":"app","text":"Go & see","desc":"Open","id":"app:id/open","bounds":[10,20,50,60],"clickable":true,"long_clickable":true,"checkable":true,"checked":true,"enabled":true,"focusable":true,"focused":true,"scrollable":true,"selected":true,"password":false,"displayed":true,"sibling":2},
    {"index":2,"parent":1,"ref":%q,"class":"android.widget.EditText","package":"app","text":"","desc":"","id":"","bounds":[80,100,80,100],"clickable":false,"long_clickable":false,"checkable":false,"checked":false,"enabled":false,"focusable":false,"focused":false,"scrollable":false,"selected":false,"password":true,"displayed":false,"sibling":0},
    {"index":3,"parent":0,"ref":"","class":"android.widget.LinearLayout","package":"app","text":"","desc":"","id":"","bounds":[5,20,405,360],"clickable":false,"long_clickable":false,"checkable":false,"checked":false,"enabled":true,"focusable":false,"focused":false,"scrollable":false,"selected":false,"password":false,"displayed":true,"sibling":3}
  ]
}`, button, password)
	var gotTree, wantTree any
	if err := json.Unmarshal(structured, &gotTree); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(want), &wantTree); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotTree, wantTree) {
		t.Fatalf("structured snapshot\n got: %s\nwant: %s", structured, want)
	}
	jsonRef := gotTree.(map[string]any)["nodes"].([]any)[1].(map[string]any)["ref"].(string)
	mustAndroidTool(t, a, d, "tap", map[string]any{"ref": "@" + jsonRef})
	if got := androidInputs(t, root); got != "input tap 30 40\n" {
		t.Fatalf("tap of JSON ref sent %q", got)
	}

	a.cfg.SnapshotRefs = 1
	writeAndroidFile(t, filepath.Join(root, "wm-size"), []byte("unavailable\n"), 0o600)
	limited, structured := read(map[string]any{"json": true})
	var fallback struct {
		Screen [2]int
		Nodes  []struct{ Ref string }
	}
	if err := json.Unmarshal(structured, &fallback); err != nil {
		t.Fatal(err)
	}
	if fallback.Screen != [2]int{400, 400} || len(fallback.Nodes) != 4 ||
		fallback.Nodes[1].Ref != strings.Fields(limited)[0] || fallback.Nodes[2].Ref != "" ||
		!strings.HasSuffix(limited, "\n[Snapshot limited to 1 elements]") {
		t.Fatalf("snapshot with unknown wm size and a one-ref limit = %q, %s", limited, structured)
	}
}
