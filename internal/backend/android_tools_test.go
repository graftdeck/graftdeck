package backend

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type androidToolAnswer struct {
	text   string
	images []string // base64 data
	mime   []string
	isErr  bool
}

func callAndroidTool(t *testing.T, ctx context.Context, a *Android, d Device, name string, args map[string]any) (androidToolAnswer, error) {
	t.Helper()
	raw, err := a.CallDeviceTool(ctx, d, name, args)
	if err != nil {
		return androidToolAnswer{}, err
	}
	var res struct {
		Content []struct{ Type, Text, Data, MimeType string }
		IsError bool
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatalf("%s answered %s: %v", name, raw, err)
	}
	ans := androidToolAnswer{isErr: res.IsError}
	for _, c := range res.Content {
		switch c.Type {
		case "text":
			ans.text += c.Text
		case "image":
			ans.images, ans.mime = append(ans.images, c.Data), append(ans.mime, c.MimeType)
		}
	}
	return ans, nil
}

func mustAndroidTool(t *testing.T, a *Android, d Device, name string, args map[string]any) androidToolAnswer {
	t.Helper()
	ans, err := callAndroidTool(t, t.Context(), a, d, name, args)
	if err != nil {
		t.Fatalf("%s %v: %v", name, args, err)
	}
	return ans
}

func androidInputs(t *testing.T, root string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, "input"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(root, "input"))
	return string(b)
}

func fastAndroidPoll(t *testing.T) {
	old := androidPollEvery
	androidPollEvery = 10 * time.Millisecond
	t.Cleanup(func() { androidPollEvery = old })
}

// queueAndroidScreens makes the next UI dumps show these hierarchies in order, then ui.xml again.
func queueAndroidScreens(t *testing.T, root string, screens ...string) {
	t.Helper()
	var names []string
	for i, s := range screens {
		name := "queued-" + string(rune('a'+i)) + ".xml"
		writeAndroidFile(t, filepath.Join(root, name), []byte(s), 0o600)
		names = append(names, name)
	}
	writeAndroidFile(t, filepath.Join(root, "ui-queue"), []byte(strings.Join(names, "\n")+"\n"), 0o600)
}

const androidLoadingHierarchy = `<?xml version="1.0" encoding="UTF-8"?>
<hierarchy rotation="0"><node class="android.widget.FrameLayout" bounds="[0,0][300,400]">
  <node class="android.widget.ProgressBar" content-desc="Loading" bounds="[100,100][200,200]"/>
</node></hierarchy>`

func androidListHierarchy(rows ...string) string {
	var b strings.Builder
	b.WriteString(`<hierarchy rotation="0"><node class="android.widget.FrameLayout" bounds="[0,0][300,400]">`)
	b.WriteString(`<node class="androidx.recyclerview.widget.RecyclerView" scrollable="true" bounds="[0,100][300,400]">`)
	for i, r := range rows {
		top := 100 + 50*i
		b.WriteString(`<node class="android.widget.TextView" text="` + r + `" bounds="[0,` + strconv.Itoa(top) + `][300,` + strconv.Itoa(top+50) + `]"/>`)
	}
	b.WriteString(`</node></node></hierarchy>`)
	return b.String()
}

// Targets resolve as x86sim's do (a ref, id:, label text), for tap and every new element tool alike.
func TestAndroidTapTargetsByIDAndLabel(t *testing.T) {
	a, root := androidUIFixture(t)
	d := startFakeAndroid(t, a, "targets", "")
	for _, target := range []string{"id:open", "id:demo:id/open", "Open & go", "Open", "& go", "start\nhere"} {
		mustAndroidTool(t, a, d, "tap", map[string]any{"target": target})
		if got := androidInputs(t, root); got != "input tap 30 40\n" {
			t.Errorf("tap %q sent %q", target, got)
		}
	}
	for _, target := range []string{"Nothing like it", "id:missing", "id:"} {
		if _, err := callAndroidTool(t, t.Context(), a, d, "tap", map[string]any{"target": target}); err == nil {
			t.Errorf("tap %q found an element", target)
		}
	}
	// the label is matched exactly before by prefix: "Open" names the button, not "Open later"
	writeAndroidFile(t, filepath.Join(root, "ui.xml"), []byte(`<hierarchy><node class="android.widget.FrameLayout" bounds="[0,0][300,400]">
<node class="android.widget.Button" text="Open later" bounds="[0,0][10,10]"/><node class="android.widget.Button" text="Open" bounds="[100,100][110,110]"/>
</node></hierarchy>`), 0o600)
	mustAndroidTool(t, a, d, "tap", map[string]any{"target": "Open", "hold_ms": 600})
	if got := androidInputs(t, root); got != "input swipe 105 105 105 105 600\n" {
		t.Errorf("exact label tap held = %q", got)
	}
	if _, err := callAndroidTool(t, t.Context(), a, d, "tap", map[string]any{"target": "Open", "hold_ms": 9000}); err == nil {
		t.Error("tap accepted hold_ms over 5000")
	}
}

func TestAndroidLongPressScrollSwipeAndPress(t *testing.T) {
	a, root := androidUIFixture(t)
	d := startFakeAndroid(t, a, "gestures", "")
	mustAndroidTool(t, a, d, "long_press", map[string]any{"target": "id:open"})
	mustAndroidTool(t, a, d, "long_press", map[string]any{"x": 5.0, "y": 6.0, "ms": 1200.0})
	// down shows the content below: the finger moves up the middle of the dumped window ([0,0][300,400])
	mustAndroidTool(t, a, d, "scroll", map[string]any{"direction": "down"})
	mustAndroidTool(t, a, d, "scroll", map[string]any{"direction": "left", "target": "id:open", "amount": 0.4})
	mustAndroidTool(t, a, d, "swipe", map[string]any{"direction": "up"})
	mustAndroidTool(t, a, d, "swipe", map[string]any{"x1": 1, "y1": 2, "x2": 3, "y2": 4, "ms": 90})
	mustAndroidTool(t, a, d, "press", map[string]any{"button": "home"})
	mustAndroidTool(t, a, d, "press", map[string]any{"button": "recents"})
	mustAndroidTool(t, a, d, "press", map[string]any{"button": "power", "ms": 800})
	want := "input swipe 30 40 30 40 800\ninput swipe 5 6 5 6 1200\ninput swipe 150 300 150 100 600\n" +
		"input swipe 22 40 38 40 600\ninput swipe 150 280 150 120 150\ninput swipe 1 2 3 4 90\n" +
		"input keyevent 3\ninput keyevent 187\ninput keyevent --longpress 26\n"
	if got := androidInputs(t, root); got != want {
		t.Fatalf("inputs\n%s\nwant\n%s", got, want)
	}
	for _, bad := range []struct {
		tool string
		args map[string]any
	}{
		{"long_press", map[string]any{}},
		{"long_press", map[string]any{"target": "Open", "x": 1, "y": 2}},
		{"long_press", map[string]any{"x": 1, "y": 2, "ms": 0}},
		{"scroll", map[string]any{"direction": "sideways"}},
		{"scroll", map[string]any{"direction": "down", "amount": 9}},
		{"swipe", map[string]any{"direction": "home"}},
		{"press", map[string]any{"button": "siri"}},
		{"press", map[string]any{}},
	} {
		if _, err := callAndroidTool(t, t.Context(), a, d, bad.tool, bad.args); err == nil {
			t.Errorf("%s accepted %v", bad.tool, bad.args)
		}
	}
	if got := androidInputs(t, root); got != "" {
		t.Fatalf("refused calls sent input: %q", got)
	}
}

func TestAndroidWaitForAndExpect(t *testing.T) {
	fastAndroidPoll(t)
	a, root := androidUIFixture(t)
	d := startFakeAndroid(t, a, "waits", "")
	queueAndroidScreens(t, root, androidLoadingHierarchy, androidLoadingHierarchy)
	ans := mustAndroidTool(t, a, d, "wait_for", map[string]any{"target": "Open", "timeout": 5})
	if ans.isErr || !strings.HasPrefix(ans.text, "Open is on screen: e") || !strings.Contains(ans.text, `Button text="Open & go"`) {
		t.Fatalf("wait_for = %+v", ans)
	}
	// its answer's refs are the device's: tap one
	ref := strings.Fields(strings.TrimPrefix(ans.text, "Open is on screen: "))[0]
	mustAndroidTool(t, a, d, "tap", map[string]any{"target": "@" + ref})
	if got := androidInputs(t, root); got != "input tap 30 40\n" {
		t.Fatalf("tap of wait_for's ref = %q", got)
	}
	started := time.Now()
	ans = mustAndroidTool(t, a, d, "wait_for", map[string]any{"target": "Welcome", "timeout": 0.2})
	if !ans.isErr || !strings.HasPrefix(ans.text, "Welcome did not appear within 200ms") || time.Since(started) > 5*time.Second {
		t.Fatalf("wait_for of a missing element = %+v after %s", ans, time.Since(started))
	}
	queueAndroidScreens(t, root, androidLoadingHierarchy)
	snapshot := mustAndroidTool(t, a, d, "snapshot", nil).text
	spinner := strings.Fields(snapshot)[0]
	if ans := mustAndroidTool(t, a, d, "wait_for", map[string]any{"target": "@" + spinner, "gone": true, "timeout": 2}); ans.isErr || !strings.HasPrefix(ans.text, "@"+spinner+" is gone") {
		t.Fatalf("wait_for gone of a ref = %+v", ans)
	}
	if ans := mustAndroidTool(t, a, d, "wait_for", map[string]any{"target": "Open", "gone": true, "timeout": 0}); !ans.isErr || !strings.Contains(ans.text, "still on screen") {
		t.Fatalf("wait_for gone of a present element = %+v", ans)
	}
	if _, err := callAndroidTool(t, t.Context(), a, d, "wait_for", map[string]any{"target": "@" + spinner}); err == nil {
		t.Fatal("wait_for accepted a ref of an old snapshot")
	}
	for _, bad := range []map[string]any{{"target": 3}, {"target": "Open", "timeout": 61}, {"target": "Open", "gone": "yes"}} {
		if _, err := callAndroidTool(t, t.Context(), a, d, "wait_for", bad); err == nil {
			t.Errorf("wait_for accepted %v", bad)
		}
	}

	for _, c := range []struct {
		args map[string]any
		pass bool
		want string
	}{
		{map[string]any{"target": "Open", "label": "Open & go", "enabled": true, "focused": true}, true, "PASS: e"},
		{map[string]any{"target": "Open", "contains": "go", "selected": false}, true, "PASS: e"},
		{map[string]any{"target": "id:open", "count": 1}, true, "PASS: 1 elements match id:open"},
		{map[string]any{"target": "Nothing", "exists": false}, true, "PASS: no element matches Nothing"},
		{map[string]any{"target": "Open", "enabled": false}, false, "enabled is true"},
		{map[string]any{"target": "Open", "value": "Shut"}, false, `value is not "Shut"`},
		{map[string]any{"target": "Open", "exists": false}, false, "FAIL: Open is there"},
		{map[string]any{"target": "id:open", "count": 2}, false, "FAIL: 1 elements match id:open, not 2"},
		{map[string]any{"target": "Nothing"}, false, "FAIL: no element matches Nothing; the screen has:\ne"},
	} {
		ans := mustAndroidTool(t, a, d, "expect", c.args)
		if ans.isErr == c.pass || !strings.Contains(ans.text, c.want) {
			t.Errorf("expect %v = %+v, want pass=%t with %q", c.args, ans, c.pass, c.want)
		}
	}
	// timeout waits for the condition to come true
	queueAndroidScreens(t, root, androidLoadingHierarchy)
	if ans := mustAndroidTool(t, a, d, "expect", map[string]any{"target": "Open", "timeout": 3}); ans.isErr {
		t.Fatalf("expect with timeout = %+v", ans)
	}
	for _, bad := range []map[string]any{{}, {"target": "Open", "count": -1}, {"target": "Open", "label": 5}, {"target": "Open", "enabled": "no"}} {
		if _, err := callAndroidTool(t, t.Context(), a, d, "expect", bad); err == nil {
			t.Errorf("expect accepted %v", bad)
		}
	}
}

func TestAndroidScrollTo(t *testing.T) {
	a, root := androidUIFixture(t)
	d := startFakeAndroid(t, a, "scroll-to", "")
	queueAndroidScreens(t, root, androidListHierarchy("Row 1", "Row 2"), androidListHierarchy("Row 3", "Row 4"))
	ans := mustAndroidTool(t, a, d, "scroll_to", map[string]any{"target": "Row 4"})
	if ans.isErr || !strings.HasPrefix(ans.text, "Row 4 is on screen after 1 scrolls: e") {
		t.Fatalf("scroll_to = %+v", ans)
	}
	// one scroll down in the list ([0,100][300,400]): the finger moves up 0.6 of it
	if got := androidInputs(t, root); got != "input swipe 150 340 150 160 600\n" {
		t.Fatalf("scroll_to swiped %q", got)
	}
	writeAndroidFile(t, filepath.Join(root, "ui.xml"), []byte(androidListHierarchy("Row 1", "Row 2")), 0o600)
	ans = mustAndroidTool(t, a, d, "scroll_to", map[string]any{"target": "Row 99", "direction": "up"})
	if !ans.isErr || !strings.HasPrefix(ans.text, "Row 99 not found: the content stopped moving after 1 scrolls up") {
		t.Fatalf("scroll_to at the end of a list = %+v", ans)
	}
	queueAndroidScreens(t, root, androidListHierarchy("A"), androidListHierarchy("B"), androidListHierarchy("C"))
	ans = mustAndroidTool(t, a, d, "scroll_to", map[string]any{"target": "Row 99", "max_steps": 2})
	if !ans.isErr || !strings.HasPrefix(ans.text, "Row 99 not found after 2 scrolls down") {
		t.Fatalf("scroll_to past max_steps = %+v", ans)
	}
	for _, bad := range []map[string]any{{}, {"target": "Row", "max_steps": 0}, {"target": "Row", "direction": "back"}} {
		if _, err := callAndroidTool(t, t.Context(), a, d, "scroll_to", bad); err == nil {
			t.Errorf("scroll_to accepted %v", bad)
		}
	}
}

func TestAndroidBatch(t *testing.T) {
	a, root := androidUIFixture(t)
	d := startFakeAndroid(t, a, "batch", "")
	link := "https://example.test/?token=secret"
	steps := []any{
		map[string]any{"tool": "tap", "target": "id:open"},
		map[string]any{"tool": "wait", "seconds": 0},
		map[string]any{"tool": "expect", "target": "Open", "focused": true},
		map[string]any{"tool": "open_url", "url": link},
		map[string]any{"tool": "press", "button": "back"},
	}
	args := map[string]any{"steps": steps}
	ans := mustAndroidTool(t, a, d, "batch", args)
	if ans.isErr || !strings.HasPrefix(ans.text, "1 tap: Input sent\n2 wait: waited 0s\n3 expect: PASS: e") ||
		!strings.HasSuffix(ans.text, "4 open_url: URL opened\n5 press: Input sent") {
		t.Fatalf("batch = %+v", ans)
	}
	if steps[3].(map[string]any)["url"] != "[redacted]" {
		t.Fatal("a batch step's link would reach the session's log")
	}
	if got, err := os.ReadFile(filepath.Join(root, "opened-url")); err != nil || string(got) != link+"\n" {
		t.Fatalf("batch opened %q, %v", got, err)
	}
	if got := androidInputs(t, root); got != "input tap 30 40\ninput keyevent 4\n" {
		t.Fatalf("batch inputs %q", got)
	}
	// every step is checked before the first one runs
	for _, bad := range [][]any{
		{map[string]any{"tool": "tap", "target": "id:open"}, map[string]any{"tool": "nope"}},
		{map[string]any{"tool": "tap", "target": "id:open"}, map[string]any{"tool": "batch", "steps": []any{}}},
		{map[string]any{"tool": "tap", "target": "id:open"}, map[string]any{"tool": "scroll", "direction": "sideways"}},
		{map[string]any{"tool": "tap", "target": "id:open"}, "tap"},
		{},
	} {
		if _, err := callAndroidTool(t, t.Context(), a, d, "batch", map[string]any{"steps": bad}); err == nil {
			t.Errorf("batch accepted %v", bad)
		}
	}
	if got := androidInputs(t, root); got != "" {
		t.Fatalf("a refused batch ran steps: %q", got)
	}
	failing := []any{
		map[string]any{"tool": "expect", "target": "Nothing"},
		map[string]any{"tool": "press", "button": "home"},
	}
	ans = mustAndroidTool(t, a, d, "batch", map[string]any{"steps": failing})
	if !ans.isErr || !strings.HasPrefix(ans.text, "1 expect FAILED: FAIL: no element matches Nothing") || !strings.HasSuffix(ans.text, "2 press: not run") {
		t.Fatalf("batch stopped on error = %+v", ans)
	}
	ans = mustAndroidTool(t, a, d, "batch", map[string]any{"steps": failing, "stop_on_error": false})
	if !ans.isErr || !strings.HasSuffix(ans.text, "2 press: Input sent") {
		t.Fatalf("batch going on after an error = %+v", ans)
	}
	if got := androidInputs(t, root); got != "input keyevent 3\n" {
		t.Fatalf("batch inputs %q", got)
	}
}

func TestAndroidOrientationClearDataAndAppLogs(t *testing.T) {
	a, root := androidUIFixture(t)
	d := startFakeAndroid(t, a, "system", "")
	// free: auto-rotate, its rotation the user_rotation setting (the fake's 2)
	if ans := mustAndroidTool(t, a, d, "sim_orientation", nil); ans.text != "orientation portraitUpsideDown (Android rotation 2, auto-rotate on)" {
		t.Fatalf("orientation report %q", ans.text)
	}
	for _, c := range []struct {
		args map[string]any
		lock string
	}{
		{map[string]any{"set": "landscapeLeft"}, "lock 1"},
		{map[string]any{"rotate": "left"}, "lock 2"},
		{map[string]any{"rotate": "right"}, "lock 1"},
		{map[string]any{"rotate": "right"}, "lock 0"},
		{map[string]any{"rotate": "right"}, "lock 3"},
	} {
		mustAndroidTool(t, a, d, "sim_orientation", c.args)
		if got, _ := os.ReadFile(filepath.Join(root, "rotation")); strings.TrimSpace(string(got)) != c.lock {
			t.Fatalf("sim_orientation %v left %q, want %q", c.args, got, c.lock)
		}
	}
	if ans := mustAndroidTool(t, a, d, "sim_orientation", nil); ans.text != "orientation landscapeRight (Android rotation 3, locked)" {
		t.Fatalf("orientation report %q", ans.text)
	}
	for _, bad := range []map[string]any{{"set": "faceUp"}, {"set": "sideways"}, {"rotate": "up"}, {"set": "portrait", "rotate": "left"}} {
		if _, err := callAndroidTool(t, t.Context(), a, d, "sim_orientation", bad); err == nil {
			t.Errorf("sim_orientation accepted %v", bad)
		}
	}

	if ans := mustAndroidTool(t, a, d, "app_clear_data", map[string]any{"bundle_id": "com.example.graftdeck"}); ans.text != "cleared the data of com.example.graftdeck" {
		t.Fatalf("app_clear_data = %+v", ans)
	}
	if _, err := os.Stat(filepath.Join(root, "cleared")); err != nil {
		t.Fatal("pm clear did not run")
	}
	// pm clear says Failed with exit status 0 for a package it does not have
	if _, err := callAndroidTool(t, t.Context(), a, d, "app_clear_data", map[string]any{"bundle_id": "com.example.other"}); err == nil || !strings.Contains(err.Error(), "could not clear") {
		t.Fatalf("app_clear_data of a missing package: %v", err)
	}
	if _, err := callAndroidTool(t, t.Context(), a, d, "app_clear_data", map[string]any{"bundle_id": "x; rm -rf /"}); err == nil {
		t.Fatal("app_clear_data accepted an invalid package name")
	}

	sep := "========================================\n"
	writeAndroidFile(t, filepath.Join(root, "dropbox-data_app_crash"), []byte(sep+
		"2026-12-13 03:55:44 data_app_crash (text, 300 bytes)\nProcess: com.example.graftdeck\nPID: 321\nPackage: com.example.graftdeck v1 (1.0)\n\njava.lang.IllegalStateException: boom\n\tat com.example.graftdeck.Main.onCreate(Main.kt:10)\n\n"+
		sep+"2026-12-13 03:56:00 data_app_crash (text, 100 bytes)\nProcess: com.example.other\nPID: 400\n\njava.lang.RuntimeException: not ours\n\n"), 0o600)
	writeAndroidFile(t, filepath.Join(root, "dropbox-data_app_anr"), []byte(sep+
		"2026-12-13 03:50:00 data_app_anr (text, 200 bytes)\nProcess: com.example.graftdeck:remote\nSubject: Input dispatching timed out\n\n"), 0o600)
	ans := mustAndroidTool(t, a, d, "app_logs", map[string]any{"bundle_id": "com.example.graftdeck", "lines": 5})
	anr := strings.Index(ans.text, "--- 2026-12-13 03:50:00 data_app_anr")
	crash := strings.Index(ans.text, "--- 2026-12-13 03:55:44 data_app_crash")
	if anr < 0 || crash < anr || !strings.Contains(ans.text, "IllegalStateException: boom") || strings.Contains(ans.text, "not ours") ||
		!strings.Contains(ans.text, "Log (last 5 lines):\nApp log line") {
		t.Fatalf("app_logs = %s", ans.text)
	}
	os.Remove(filepath.Join(root, "dropbox-data_app_crash"))
	os.Remove(filepath.Join(root, "dropbox-data_app_anr"))
	if ans := mustAndroidTool(t, a, d, "app_logs", map[string]any{"bundle_id": "com.example.graftdeck"}); !strings.Contains(ans.text, "newest last):\n(none)\n") {
		t.Fatalf("app_logs without reports = %s", ans.text)
	}
	for _, bad := range []map[string]any{{}, {"bundle_id": "com.example.graftdeck", "relaunch": true}, {"bundle_id": "com.example.graftdeck", "lines": 0}} {
		if _, err := callAndroidTool(t, t.Context(), a, d, "app_logs", bad); err == nil {
			t.Errorf("app_logs accepted %v", bad)
		}
	}
}

func androidFrame(t *testing.T, root string, w, h int, paint func(x, y int) color.NRGBA) {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetNRGBA(x, y, paint(x, y))
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	writeAndroidFile(t, filepath.Join(root, "frame.png"), buf.Bytes(), 0o600)
}

func decodeAndroidImage(t *testing.T, data string) image.Image {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		t.Fatal(err)
	}
	img, _, err := image.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func TestAndroidScreenshotAndScreenCompare(t *testing.T) {
	a, root := androidUIFixture(t)
	d := startFakeAndroid(t, a, "pixels", "")
	grey := func(int, int) color.NRGBA { return color.NRGBA{100, 100, 100, 255} }
	androidFrame(t, root, 60, 80, grey)
	ans := mustAndroidTool(t, a, d, "screenshot", nil)
	if len(ans.images) != 1 || ans.mime[0] != "image/png" || decodeAndroidImage(t, ans.images[0]).Bounds().Size() != image.Pt(60, 80) {
		t.Fatalf("screenshot = %+v", ans.text)
	}
	ans = mustAndroidTool(t, a, d, "screenshot", map[string]any{"region": []any{10.0, 20.0, 5.0, 7.0}, "format": "jpeg", "quality": 50})
	if ans.mime[0] != "image/jpeg" || decodeAndroidImage(t, ans.images[0]).Bounds().Size() != image.Pt(5, 7) {
		t.Fatalf("screenshot region = %+v", ans.text)
	}
	// the button's bounds [10,20][51,61] and a margin of 8
	ans = mustAndroidTool(t, a, d, "screenshot", map[string]any{"target": "id:open", "scale": 2})
	if got := decodeAndroidImage(t, ans.images[0]).Bounds().Size(); got != image.Pt(28, 28) {
		t.Fatalf("screenshot of an element is %v", got)
	}
	for _, bad := range []map[string]any{{"path": "/tmp/x.png"}, {"marks": true}, {"region": []any{1, 2, 3}}, {"format": "gif"}, {"region": []any{900, 900, 5, 5}}} {
		if _, err := callAndroidTool(t, t.Context(), a, d, "screenshot", bad); err == nil {
			t.Errorf("screenshot accepted %v", bad)
		}
	}

	if _, err := callAndroidTool(t, t.Context(), a, d, "screen_compare", map[string]any{"baseline": "home", "record_missing": true}); err == nil {
		t.Fatal("screen_compare kept a baseline outside a session")
	}
	ctx := WithLeaseSession(t.Context(), "pixels")
	compare := func(args map[string]any) androidToolAnswer {
		t.Helper()
		ans, err := callAndroidTool(t, ctx, a, d, "screen_compare", args)
		if err != nil {
			t.Fatalf("screen_compare %v: %v", args, err)
		}
		return ans
	}
	if _, err := callAndroidTool(t, ctx, a, d, "screen_compare", map[string]any{"baseline": "home"}); err == nil || !strings.Contains(err.Error(), "record_missing") {
		t.Fatalf("missing baseline: %v", err)
	}
	if ans := compare(map[string]any{"baseline": "/tmp/shots/home.png", "record_missing": true}); ans.isErr || !strings.HasPrefix(ans.text, "PASS: recorded baseline home.png (60x80 px)") {
		t.Fatalf("record = %+v", ans)
	}
	if ans := compare(map[string]any{"baseline": "home"}); ans.isErr || !strings.HasPrefix(ans.text, "PASS: 0 of 4800 compared pixels changed") {
		t.Fatalf("same screen = %+v", ans)
	}
	// a 4x4 change at 40,50; one pixel off by the tolerance is not one
	androidFrame(t, root, 60, 80, func(x, y int) color.NRGBA {
		if x >= 40 && x < 44 && y >= 50 && y < 54 {
			return color.NRGBA{255, 0, 0, 255}
		}
		if x == 0 && y == 0 {
			return color.NRGBA{108, 92, 100, 255}
		}
		return grey(x, y)
	})
	ans = compare(map[string]any{"baseline": "home.png", "diff": true})
	if !ans.isErr || !strings.HasPrefix(ans.text, "FAIL: 16 of 4800 compared pixels changed") || !strings.Contains(ans.text, "within [40, 50, 4, 4]") || len(ans.images) != 1 {
		t.Fatalf("changed screen = %+v", ans)
	}
	diff := decodeAndroidImage(t, ans.images[0])
	if r, g, b, _ := diff.At(41, 51).RGBA(); r>>8 != 255 || g != 0 || b != 0 {
		t.Fatalf("a change is not red in the diff: %v", diff.At(41, 51))
	}
	for _, args := range []map[string]any{
		{"baseline": "home", "threshold": "16"},
		{"baseline": "home", "threshold": "0.5%"},
		{"baseline": "home", "masks": []any{[]any{40, 50, 4, 4}}},
		{"baseline": "home", "tolerance": 255},
	} {
		if ans := compare(args); ans.isErr {
			t.Errorf("screen_compare %v = %+v", args, ans)
		}
	}
	if ans := compare(map[string]any{"baseline": "home", "tolerance": 7, "threshold": 16}); !ans.isErr || !strings.Contains(ans.text, "17 of 4800") {
		t.Fatalf("tolerance 7 = %+v", ans)
	}
	androidFrame(t, root, 80, 60, grey)
	if ans := compare(map[string]any{"baseline": "home"}); !ans.isErr || !strings.Contains(ans.text, "the screen is 80x60 px and baseline home.png is 60x80 px") {
		t.Fatalf("rotated screen = %+v", ans)
	}
	for _, bad := range []map[string]any{{"baseline": "../"}, {"baseline": "a b"}, {"baseline": "home", "threshold": "lots"}, {"baseline": "home", "image": "/etc/x.png"}, {"baseline": "home", "masks": []any{[]any{1, 2}}}} {
		if _, err := callAndroidTool(t, ctx, a, d, "screen_compare", bad); err == nil {
			t.Errorf("screen_compare accepted %v", bad)
		}
	}
	// another session does not see this one's baselines, and Release removes them
	if _, err := callAndroidTool(t, WithLeaseSession(t.Context(), "another"), a, d, "screen_compare", map[string]any{"baseline": "home"}); err == nil {
		t.Fatal("a baseline crossed sessions")
	}
	if _, err := os.Stat(a.baselineDir("pixels")); err != nil {
		t.Fatal(err)
	}
	if err := a.Release(WithLeaseSession(t.Context(), "pixels"), d); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(a.baselineDir("pixels")); !os.IsNotExist(err) {
		t.Fatalf("Release left the session's baselines: %v", err)
	}
}

func TestAndroidLocationOnEmulatorOnly(t *testing.T) {
	cuttlefish, _ := androidFixture(t)
	phone := startFakeAndroid(t, cuttlefish, "cuttlefish-location", "")
	if _, err := callAndroidTool(t, t.Context(), cuttlefish, phone, "sim_location", map[string]any{"action": "set", "lat": 41.0, "lon": 29.0}); err == nil ||
		!strings.Contains(err.Error(), "Android Emulator engine only") {
		t.Fatalf("sim_location on Cuttlefish: %v", err)
	}
	a, root := androidEmulatorFixture(t)
	d := startFakeAndroid(t, a, "emulator-location", "")
	if ans := mustAndroidTool(t, a, d, "sim_location", map[string]any{"action": "set", "lat": 41.0082, "lon": 28.9784}); ans.text != "location set to 41.0082, 28.9784" {
		t.Fatalf("sim_location = %+v", ans)
	}
	// the console takes longitude first
	if got := emulatorTestRead(t, filepath.Join(root, "geo")); !strings.HasPrefix(got, "emu geo fix 28.9784 41.0082\n") {
		t.Fatalf("geo fix %q", got)
	}
	writeAndroidFile(t, filepath.Join(root, "geo-ko"), nil, 0o600)
	if _, err := callAndroidTool(t, t.Context(), a, d, "sim_location", map[string]any{"action": "set", "lat": 1, "lon": 2}); err == nil {
		t.Fatal("a refused geo fix passed")
	}
	for _, bad := range []map[string]any{{"action": "clear"}, {"action": "set", "lat": 91, "lon": 0}, {"action": "set", "lat": 1}, {}} {
		if _, err := callAndroidTool(t, t.Context(), a, d, "sim_location", bad); err == nil {
			t.Errorf("sim_location accepted %v", bad)
		}
	}
}

// type and key take iOS scripts' arguments: target and submit work, the ones Android cannot do are refused by name
// rather than dropped (an ignored submit would answer "Input sent" with no Return pressed).
func TestAndroidTypeAndKeyTakeIOSArguments(t *testing.T) {
	a, root := androidUIFixture(t)
	d := startFakeAndroid(t, a, "typing", "")
	mustAndroidTool(t, a, d, "type", map[string]any{"text": "hello", "target": "id:open", "submit": true})
	mustAndroidTool(t, a, d, "type", map[string]any{"text": "two words", "submit": false})
	mustAndroidTool(t, a, d, "key", map[string]any{"key": "Back", "action": "press"})
	if got, want := androidInputs(t, root), "input tap 30 40\ninput text hello\ninput keyevent KEYCODE_ENTER\ninput text two%swords\ninput keyevent KEYCODE_BACK\n"; got != want {
		t.Fatalf("inputs %q, want %q", got, want)
	}
	for _, bad := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"type", map[string]any{"text": "x", "clear": true}, "Android type has no clear"},
		{"type", map[string]any{"text": "x", "keys": true}, "Android type has no keys"},
		{"type", map[string]any{"text": "x", "submit": "yes"}, "submit must be true or false"},
		{"type", map[string]any{"text": "x", "target": "Nothing here"}, "no Android element"},
		{"key", map[string]any{"key": "Enter", "hold_ms": 300}, "Android key has no hold_ms"},
		{"key", map[string]any{"key": "Enter", "action": "down"}, "no action down or up"},
	} {
		if _, err := callAndroidTool(t, t.Context(), a, d, bad.tool, bad.args); err == nil || !strings.Contains(err.Error(), bad.want) {
			t.Errorf("%s %v: %v, want %q", bad.tool, bad.args, err, bad.want)
		}
	}
	if got := androidInputs(t, root); got != "" {
		t.Fatalf("refused calls sent input: %q", got)
	}
	// a batch step that alone waits longer than a batch holds the device is refused before anything runs
	if _, err := callAndroidTool(t, t.Context(), a, d, "batch", map[string]any{"steps": []any{
		map[string]any{"tool": "press", "button": "home"}, map[string]any{"tool": "wait", "seconds": 120},
	}}); err == nil || !strings.Contains(err.Error(), "longer than a batch may hold the device") {
		t.Fatalf("batch with a long wait: %v", err)
	}
	if got := androidInputs(t, root); got != "" {
		t.Fatalf("a refused batch sent input: %q", got)
	}
}

// A lease that ends while a tool runs (between two steps of a batch) stops it as errAndroidLeaseEnded, not as a
// "could not connect" that reads like a device fault and that a batch would record and run on past.
func TestAndroidUIDumpForAnEndedLease(t *testing.T) {
	a, _ := androidSnapshotFixture(t)
	checkAndroidPool(t, a)
	first := WithLeaseSession(t.Context(), "first")
	d, err := a.Create(first, "first", Target{})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Release(first, d); err != nil {
		t.Fatal(err)
	}
	if _, err := a.readUI(first, d); !errors.Is(err, errAndroidLeaseEnded) {
		t.Fatalf("UI dump for the ended session: %v", err)
	}
}

// A UI dump that is not a hierarchy (cut short, empty, never written) is taken again, at most androidRedumps times in
// one call, before a tool fails.
func TestAndroidUIDumpIsRetried(t *testing.T) {
	a, root := androidUIFixture(t)
	d := startFakeAndroid(t, a, "redump", "")
	old := androidRedumpAfter
	androidRedumpAfter = time.Millisecond
	t.Cleanup(func() { androidRedumpAfter = old })
	queueAndroidScreens(t, root, `<?xml version="1.0"?><hierarchy rotation="0"><node class="android.widget.Fr`)
	if _, err := callAndroidTool(t, t.Context(), a, d, "snapshot", map[string]any{}); err != nil {
		t.Fatalf("one cut-short dump failed the snapshot: %v", err)
	}
	queueAndroidScreens(t, root, "", "", "")
	if _, err := callAndroidTool(t, t.Context(), a, d, "snapshot", map[string]any{}); err != nil {
		t.Fatalf("three bad dumps then a good one: %v", err)
	}
	queueAndroidScreens(t, root, "", "", "", "")
	if _, err := callAndroidTool(t, t.Context(), a, d, "snapshot", map[string]any{}); err == nil || !strings.Contains(err.Error(), "hierarchy") {
		t.Fatalf("%d bad dumps in a row: %v", androidRedumps, err)
	}
}

// An agent's tap does not start scrcpy (that took 8 s right after an app launch on the test PC): with no live screen
// running it, the input goes through adb at once.
func TestAndroidToolInputDoesNotStartScrcpy(t *testing.T) {
	a, root := androidUIFixture(t)
	d := startFakeAndroid(t, a, "noscrcpy", "")
	// starting scrcpy without its server file would fetch it: a fetch here means the tap tried to start scrcpy
	var fetched atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetched.Add(1)
		http.Error(w, "no", http.StatusNotFound)
	}))
	defer srv.Close()
	a.cfg.Scrcpy.Enabled = "on"
	a.cfg.Scrcpy.URL = srv.URL + "/scrcpy-server-v{version}"
	mustAndroidTool(t, a, d, "tap", map[string]any{"x": 30, "y": 40})
	if got := androidInputs(t, root); got != "input tap 30 40\n" {
		t.Fatalf("tap sent %q", got)
	}
	time.Sleep(200 * time.Millisecond) // the fetch would run in the background
	if fetched.Load() != 0 {
		t.Fatal("an agent's tap tried to start scrcpy")
	}
}

// A call that ends while it waits to take a bad UI dump again says it ended, not that the dump was bad.
func TestAndroidUIDumpRetryEndsWithTheCall(t *testing.T) {
	a, root := androidUIFixture(t)
	d := startFakeAndroid(t, a, "redump-cancel", "")
	old := androidRedumpAfter
	androidRedumpAfter = 5 * time.Second
	t.Cleanup(func() { androidRedumpAfter = old })
	queueAndroidScreens(t, root, "", "")
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	if _, err := a.readUI(ctx, d); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ended call: %v", err)
	}
}
