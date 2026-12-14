package mcp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/projects"
)

func TestAndroidMCPUploaderSessionAndInput(t *testing.T) {
	_, m, ios := newServer(t)
	localFiles := t.TempDir()
	cfg := config.Default().Backend.Android
	cfg.Capacity = "fixed"
	cfg.ImageDir = filepath.Join(localFiles, "image")
	cfg.Workspace = filepath.Join(localFiles, "workspace")
	cvd, _ := filepath.Abs("../backend/testdata/android/cvd.sh")
	adb, _ := filepath.Abs("../backend/testdata/android/adb.sh")
	cfg.CVD, cfg.ADB = []string{"sh", cvd, localFiles}, []string{"sh", adb, localFiles}
	m.Backends["android"] = backend.NewAndroid(cfg, filepath.Join(localFiles, "state"), false, 4096)
	m.LinkTTL = time.Hour
	s := New("graftdeck", "test", Instructions)
	s.WatchTools = []string{"tap"} // An Android input tool must still require drive rights.
	uploads := &projects.Store{Root: t.TempDir(), Limits: projects.DefaultLimits}
	Register(s, Deps{Manager: m, Uploads: uploads, PanelURL: "https://graftdeck.example", DefaultDevice: "iPhone 17 Pro"})
	fetch := m.Backends["android"].(backend.ImageFetcher)
	if err := fetch.FetchImage(t.Context(), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	frame, err := os.Create(filepath.Join(localFiles, "frame.png"))
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(frame, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	frame.Close()
	agent := agentTok("t_android", "android-agent", identity.Developer)
	bob := agentTok("t_other", "other", identity.Developer)
	tool := func(c *Caller, name string, args map[string]any) map[string]any {
		return call(t, s, c, "tools/call", map[string]any{"name": name, "arguments": args})
	}
	defs := toolNames(t, s, agent)
	tap := defs["device_tap"]
	if tap == nil || !strings.Contains(fmt.Sprint(tap["inputSchema"]), "target") || !strings.Contains(fmt.Sprint(tap["inputSchema"]), "x:") {
		t.Fatalf("schema lost an engine's arguments: %v", tap)
	}
	if _, ok := toolNames(t, s, agentTok("t_view", "viewer", identity.Viewer))["device_tap"]; ok {
		t.Fatal("Android input offered as a read-only tool")
	}
	apk, err := os.ReadFile("../projects/testdata/android.apk")
	if err != nil {
		t.Fatal(err)
	}
	txt, isErr := toolText(t, tool(agent, "upload_start", map[string]any{"name": "Agent.apk", "size": len(apk)}))
	var up struct {
		Upload string
	}
	if isErr || json.Unmarshal([]byte(txt), &up) != nil || up.Upload == "" {
		t.Fatalf("upload_start: %s", txt)
	}
	if _, err := uploads.Append(agent.P.Org, up.Upload, 0, bytes.NewReader(apk)); err != nil {
		t.Fatal(err)
	}
	txt, isErr = toolText(t, tool(agent, "session_open", map[string]any{"backend": "android", "upload": up.Upload}))
	var opened struct{ Session, Device string }
	if isErr || json.Unmarshal([]byte(txt), &opened) != nil || opened.Session == "" || opened.Device != "Phone" {
		t.Fatalf("Android session_open: %s", txt)
	}
	id := opened.Session
	waitReady(t, m, id)
	args := map[string]any{"session": id}
	txt, isErr = toolText(t, tool(agent, "session_run", args))
	if isErr || !strings.Contains(txt, "com.example.graftdeck") {
		t.Fatalf("session_run: %s", txt)
	}
	if !strings.Contains(txt, `"incremental": `) || !strings.Contains(txt, `"install_skipped": false`) {
		t.Fatalf("session_run does not say whether the build was incremental or the install skipped: %s", txt)
	}
	// the same unchanged app on the same device is not installed again, and the agent is told so
	if txt, isErr = toolText(t, tool(agent, "session_run", args)); isErr || !strings.Contains(txt, `"install_skipped": true`) {
		t.Fatalf("second session_run: %s", txt)
	}
	// new code goes to the same session as an upload: same session, same device (no new session to find)
	again, err := uploads.Start(agent.P.Org, "token:t_android", "Agent.apk", int64(len(apk)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := uploads.Append(agent.P.Org, again.ID, 0, bytes.NewReader(apk)); err != nil {
		t.Fatal(err)
	}
	before, _ := m.Store.Get(id)
	if txt, isErr = toolText(t, tool(agent, "session_run", map[string]any{"session": id, "upload": again.ID})); isErr || !strings.Contains(txt, "com.example.graftdeck") {
		t.Fatalf("session_run with new code: %s", txt)
	}
	// (identical bytes are kept as one upload, so the project folder may stay the same; the session says it took it)
	replaced := false
	if timeline, err := m.Timeline(t.Context(), id); err == nil {
		for _, e := range timeline {
			replaced = replaced || e.Event == "project.replace" && e.OK != nil && *e.OK
		}
	}
	if after, _ := m.Store.Get(id); !replaced || after.Endpoints["device"] != before.Endpoints["device"] {
		t.Fatalf("new code did not land in the same session: replaced=%t, %+v → %+v", replaced, before.Endpoints, after.Endpoints)
	}
	// an upload of another organization is not this session's to take
	foreign, err := uploads.Start("o2", "token:other", "Agent.apk", int64(len(apk)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := uploads.Append("o2", foreign.ID, 0, bytes.NewReader(apk)); err != nil {
		t.Fatal(err)
	}
	if txt, isErr = toolText(t, tool(agent, "session_run", map[string]any{"session": id, "upload": foreign.ID})); !isErr {
		t.Fatalf("another organization's upload ran in this session: %s", txt)
	}
	for _, name := range []string{"session_apps", "session_app_log", "session_live_link"} {
		callArgs := map[string]any{"session": id, "bundle_id": "com.example.graftdeck"}
		txt, isErr = toolText(t, tool(agent, name, callArgs))
		want := map[string]string{"session_apps": "com.example.graftdeck", "session_app_log": "App log line", "session_live_link": "https://graftdeck.example/android-live/"}[name]
		if isErr || !strings.Contains(txt, want) {
			t.Errorf("%s: %s", name, txt)
		}
	}
	// without bundle_id: the app in front, however it was opened; the home screen is said as such
	if txt, isErr = toolText(t, tool(agent, "session_app_log", map[string]any{"session": id})); isErr || !strings.HasPrefix(txt, "No app is in front") {
		t.Errorf("session_app_log on the home screen: %s", txt)
	}
	if err := os.WriteFile(filepath.Join(localFiles, "front-app"), []byte("com.example.graftdeck\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if txt, isErr = toolText(t, tool(agent, "session_app_log", map[string]any{"session": id})); isErr ||
		!strings.HasPrefix(txt, "App in front: com.example.graftdeck (pid 321)\n") || !strings.Contains(txt, "App log line") {
		t.Errorf("session_app_log of the app in front: %s", txt)
	}
	shot := tool(agent, "session_screenshot", args)
	if got := shot["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["mimeType"]; got != "image/png" {
		t.Errorf("screenshot MIME type: %v", got)
	}
	tapArgs := map[string]any{"session": id, "x": 15, "y": 17, "phone": "unowned"}
	txt, isErr = toolText(t, tool(bob, "device_tap", tapArgs))
	if !isErr || !strings.Contains(txt, "not yours to drive") {
		t.Fatalf("agent drove another agent's Android: %s", txt)
	}
	txt, isErr = toolText(t, tool(agent, "device_tap", tapArgs))
	if isErr || txt != "Input sent" || len(ios.calledOn) != 0 {
		t.Fatalf("Android tap was misrouted: %s, %v", txt, ios.calledOn)
	}
	txt, isErr = toolText(t, tool(agent, "session_close", args))
	if isErr {
		t.Fatalf("close: %s", txt)
	}
}
