package backend

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const fakeAndroidHierarchy = `<?xml version="1.0" encoding="UTF-8"?>
<hierarchy rotation="0">
  <node class="android.widget.FrameLayout" bounds="[0,0][300,400]">
    <node class="android.widget.Button" text="Open &amp; go" content-desc="start&#10;here" resource-id="demo:id/open" clickable="true" focused="true" bounds="[10,20][51,61]"/>
    <node class="android.widget.EditText" enabled="false" bounds="[20,70][120,100]"/>
    <node class="android.widget.CheckBox" checkable="true" checked="true" bounds="[20,110][120,120]"/>
    <node class="android.widget.ScrollView" scrollable="true" bounds="[20,130][120,350]"/>
    <node class="android.widget.TextView" text="Off-screen" bounds="[-1,0][9999999999999999999999,0]"/>
  </node>
</hierarchy>`

func androidUIFixture(t *testing.T) (*Android, string) {
	t.Helper()
	a, root := androidFixture(t)
	a.cfg.SnapshotDir = filepath.Join(root, "guest dir ' with space")
	wrapper := filepath.Join(root, "ui.sh")
	writeAndroidFile(t, wrapper, []byte(`#!/bin/sh
set -eu
base=$1
root=$2
shift 2
if [ "${1:-}" = -t ]; then
  case "${3:-}" in
  shell)
    case "$4" in
    "'uiautomator' 'dump' "*)
      eval "set -- $4"
      [ "$#" = 3 ]
      src="$root/ui.xml"
      # ui-queue: the hierarchies the next dumps show, one file name a line, before ui.xml again
      if [ -s "$root/ui-queue" ]; then
        src="$root/$(head -n 1 "$root/ui-queue")"
        tail -n +2 "$root/ui-queue" > "$root/ui-queue.next" && mv "$root/ui-queue.next" "$root/ui-queue"
      elif [ -f "$root/ui-after-tap.xml" ] && grep -qs '^input tap ' "$root/input"; then
        src="$root/ui-after-tap.xml"
      fi
      echo dump >> "$root/dumps"
      cp "$src" "$3"
      printf '%s\n' "$3" > "$root/ui-path"
      if [ -f "$root/fail-dump" ]; then echo 'private guest data' >&2; exit 1; fi
      exit;;
    "'rm' '-f' '--' "*)
      eval "set -- $4"
      [ "$#" = 4 ] && [ "$4" = "$(cat "$root/ui-path")" ]
      rm -f -- "$4"
      printf '%s\n' "$4" >> "$root/ui-cleanups"
      exit;;
    "'am' 'start' '-a' 'android.intent.action.VIEW' '-d' "*)
      eval "set -- $4"
      [ "$#" = 6 ]
      printf '%s\n' "$6" > "$root/opened-url"
      if [ -f "$root/fail-open" ]; then printf 'Error: unresolved %s\n' "$6" >&2; fi
      exit;;
    esac;;
  exec-out)
    if [ "${4:-}" = cat ]; then
      [ "$#" = 5 ] && [ "$5" = "$(cat "$root/ui-path")" ]
      exec cat -- "$5"
    fi;;
  esac
fi
exec sh "$base" "$root" "$@"
`), 0o700)
	a.cfg.ADB = []string{"sh", wrapper, a.cfg.ADB[1], root}
	writeAndroidFile(t, filepath.Join(a.cfg.SnapshotDir, ".exists"), nil, 0o600)
	writeAndroidFile(t, filepath.Join(root, "ui.xml"), []byte(fakeAndroidHierarchy), 0o600)
	return a, root
}

func androidSnapshotText(t *testing.T, a *Android, d Device) string {
	t.Helper()
	result, err := a.CallDeviceTool(t.Context(), d, "snapshot", nil)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Content []struct{ Type, Text string }
	}
	if err := json.Unmarshal(result, &decoded); err != nil || len(decoded.Content) != 1 || decoded.Content[0].Type != "text" {
		t.Fatalf("unexpected tool result %s: %v", result, err)
	}
	return decoded.Content[0].Text
}

func checkAndroidSnapshotRemoved(t *testing.T, root string) {
	t.Helper()
	guestPath, err := os.ReadFile(filepath.Join(root, "ui-path"))
	if err != nil {
		t.Fatal(err)
	}
	if name := strings.TrimSpace(string(guestPath)); !strings.HasSuffix(name, ".xml") {
		t.Fatalf("missing dump filename: %q", name)
	} else if _, err := os.Stat(name); !os.IsNotExist(err) {
		t.Fatalf("snapshot file was left on the device: %v", err)
	}
}

func TestAndroidSnapshotAndTapRef(t *testing.T) {
	a, root := androidUIFixture(t)
	phone := startFakeAndroid(t, a, "phone", "")
	tablet := startFakeAndroid(t, a, "tablet", "Tablet")
	snapshot := androidSnapshotText(t, a, phone)
	lines := strings.Split(snapshot, "\n")
	if len(lines) != 5 || strings.Contains(snapshot, "FrameLayout") {
		t.Fatalf("snapshot should contain only meaningful nodes: %s", snapshot)
	}
	for _, want := range []string{
		`Button text="Open & go" content-desc="start\nhere" resource-id="demo:id/open" clickable focused bounds=[10,20][51,61]`,
		`EditText enabled=false editable bounds=[20,70][120,100]`,
		`CheckBox checkable checked bounds=[20,110][120,120]`,
		`ScrollView scrollable bounds=[20,130][120,350]`,
		`TextView text="Off-screen" bounds=invalid`,
	} {
		if !strings.Contains(snapshot, want) {
			t.Errorf("snapshot missing %q: %s", want, snapshot)
		}
	}
	checkAndroidSnapshotRemoved(t, root)
	oldRef := strings.Fields(lines[0])[0]
	badBounds := strings.Fields(lines[4])[0]
	tap := func(d Device, ref string) error {
		t.Helper()
		_, err := a.CallDeviceTool(t.Context(), d, "tap", map[string]any{"ref": ref})
		return err
	}
	if err := tap(phone, badBounds); err == nil || !strings.Contains(err.Error(), "new snapshot") {
		t.Fatalf("invalid bounds allowed: %v", err)
	}
	if err := tap(tablet, oldRef); err == nil || !strings.Contains(err.Error(), "new snapshot") {
		t.Fatalf("ref crossed devices: %v", err)
	}
	nextRef := strings.Fields(androidSnapshotText(t, a, phone))[0]
	if nextRef == oldRef {
		t.Fatalf("two snapshots reused %q", oldRef)
	}
	if err := tap(phone, oldRef); err == nil || !strings.Contains(err.Error(), "new snapshot") {
		t.Fatalf("old ref allowed: %v", err)
	}
	if _, err := a.CallDeviceTool(t.Context(), phone, "tap", map[string]any{"ref": nextRef, "x": 1, "y": 2}); err == nil {
		t.Fatal("tap accepted ref and coordinates together")
	}
	if err := tap(phone, nextRef); err != nil {
		t.Fatal(err)
	}
	if err := tap(phone, nextRef); err == nil || !strings.Contains(err.Error(), "new snapshot") {
		t.Fatalf("previous action did not invalidate refs: %v", err)
	}
	if _, err := a.CallDeviceTool(t.Context(), phone, "tap", map[string]any{"x": 5, "y": 9}); err != nil {
		t.Fatal(err)
	}
	if input, err := os.ReadFile(filepath.Join(root, "input")); err != nil || string(input) != "input tap 30 40\ninput tap 5 9\n" {
		t.Fatalf("unexpected taps: %q, %v", input, err)
	}
	ref := strings.Fields(androidSnapshotText(t, a, phone))[0]
	if err := a.Release(t.Context(), phone); err != nil {
		t.Fatal(err)
	}
	if err := tap(phone, ref); err == nil || !strings.Contains(err.Error(), "new snapshot") {
		t.Fatalf("ref survived Release: %v", err)
	}
}

func TestAndroidSnapshotBoundsXMLAndCleansOnFailure(t *testing.T) {
	a, root := androidUIFixture(t)
	d := startFakeAndroid(t, a, "one", "")
	a.cfg.SnapshotRefs = 1
	snapshot := androidSnapshotText(t, a, d)
	if !strings.Contains(snapshot, "limited to 1 elements") || strings.Contains(snapshot, "EditText") {
		t.Fatalf("element limit ignored: %s", snapshot)
	}
	ref := strings.Fields(snapshot)[0]
	a.cfg.SnapshotBytes = 32
	if _, err := a.CallDeviceTool(t.Context(), d, "snapshot", nil); err == nil || !strings.Contains(err.Error(), "output exceeds 32 bytes") {
		t.Fatalf("oversize UI dump accepted: %v", err)
	}
	checkAndroidSnapshotRemoved(t, root)
	if _, err := a.CallDeviceTool(t.Context(), d, "tap", map[string]any{"ref": ref}); err == nil || !strings.Contains(err.Error(), "new snapshot") {
		t.Fatalf("failed replacement snapshot left a stale ref: %v", err)
	}
	a.cfg.SnapshotBytes = 4096
	for _, bad := range []string{`<hierarchy><node></hierarchy>`, `<node/>`, `<hierarchy/><hierarchy/>`, `<hierarchy/>leaked`} {
		writeAndroidFile(t, filepath.Join(root, "ui.xml"), []byte(bad), 0o600)
		if _, err := a.CallDeviceTool(t.Context(), d, "snapshot", nil); err == nil || !strings.Contains(err.Error(), "invalid Android UI hierarchy") {
			t.Fatalf("malformed dump %q accepted: %v", bad, err)
		}
		checkAndroidSnapshotRemoved(t, root)
	}
	writeAndroidFile(t, filepath.Join(root, "fail-dump"), nil, 0o600)
	if _, err := a.CallDeviceTool(t.Context(), d, "snapshot", nil); err == nil || strings.Contains(err.Error(), "private guest data") {
		t.Fatalf("dump failed without a safe error: %v", err)
	}
	checkAndroidSnapshotRemoved(t, root)
}

func TestAndroidOpenURLQuotesAndRedacts(t *testing.T) {
	a, root := androidUIFixture(t)
	d := startFakeAndroid(t, a, "browser", "")
	marker := filepath.Join(root, "injected")
	deepLink := "demo+v1.2-test://open?token=secret&query=';$(touch${IFS}" + marker + ")"
	for _, raw := range []string{"https://example.test/?one=1&two=2", deepLink} {
		args := map[string]any{"url": raw}
		if _, err := a.CallDeviceTool(t.Context(), d, "open_url", args); err != nil {
			t.Fatal(err)
		}
		if args["url"] == raw {
			t.Fatal("raw URL would reach the session audit log")
		}
		if got, err := os.ReadFile(filepath.Join(root, "opened-url")); err != nil || string(got) != raw+"\n" {
			t.Fatalf("URL changed by shell quoting: %q, %v", got, err)
		}
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("shell metacharacters wrote a file: %v", err)
	}
	for _, raw := range []string{
		"//example.test", "http:no-host", "https://", "https://exa mple.test", "9app://open",
		"bad_scheme://open", "javascript:alert(1)", "file:///data/local/tmp/file", "content://settings", "intent://open",
	} {
		if _, err := a.CallDeviceTool(t.Context(), d, "open_url", map[string]any{"url": raw}); err == nil {
			t.Fatalf("invalid URL accepted: %q", raw)
		}
	}
	if got, err := os.ReadFile(filepath.Join(root, "opened-url")); err != nil || string(got) != deepLink+"\n" {
		t.Fatalf("invalid URL reached the guest: %q, %v", got, err)
	}
	writeAndroidFile(t, filepath.Join(root, "fail-open"), nil, 0o600)
	args := map[string]any{"url": "https://example.test/?token=secret"}
	if _, err := a.CallDeviceTool(t.Context(), d, "open_url", args); err == nil || strings.Contains(err.Error(), "secret") || args["url"] != "[redacted]" {
		t.Fatalf("activity manager failure did not return a safe error: %v", err)
	}
}

// Agents tap Android elements the way they tap iOS ones, {target: "@e3"}; the snapshot prints "e3". Both forms work
// (the first real agent run sent target "@e…" and got "needs integer pixel coordinates").
func TestAndroidTapAcceptsTheIOSTargetForm(t *testing.T) {
	a, _ := androidUIFixture(t)
	phone := startFakeAndroid(t, a, "phone", "")
	for _, form := range []func(string) map[string]any{
		func(r string) map[string]any { return map[string]any{"target": "@" + r} },
		func(r string) map[string]any { return map[string]any{"target": r} },
		func(r string) map[string]any { return map[string]any{"ref": "@" + r} },
	} {
		ref := strings.Fields(androidSnapshotText(t, a, phone))[0]
		if _, err := a.CallDeviceTool(t.Context(), phone, "tap", form(ref)); err != nil {
			t.Fatalf("tap %v: %v", form(ref), err)
		}
	}
}

func TestAndroidTapExclusiveForms(t *testing.T) {
	a, _ := androidUIFixture(t)
	d := startFakeAndroid(t, a, "tap-forms", "")
	for _, args := range []map[string]any{{"ref": "e1", "target": "e1"}, {"target": 5, "x": 1, "y": 2}, {"target": nil, "x": 1, "y": 2}} {
		ref := strings.Fields(androidSnapshotText(t, a, d))[0]
		if _, ok := args["ref"]; ok {
			args["ref"] = ref
		}
		if _, err := a.CallDeviceTool(t.Context(), d, "tap", args); err == nil {
			t.Errorf("accepted conflicting or invalid tap %v", args)
		}
	}
	ref := strings.Fields(androidSnapshotText(t, a, d))[0]
	args := map[string]any{"target": ref}
	if _, err := a.CallDeviceTool(t.Context(), d, "tap", args); err != nil || len(args) != 1 || args["target"] != ref {
		t.Errorf("target tap mutated: %v, %v", args, err)
	}
}
