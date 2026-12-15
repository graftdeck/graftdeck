package panel

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/replay"
	"github.com/graftdeck/graftdeck/internal/store"
)

func newTestExportSession(t *testing.T) (*inspectEnv, store.Actor, string) {
	t.Helper()
	e := newInspectEnv(t, &inspectFake{fake: &fake{}})
	owner := store.Actor{Kind: "human", Name: "Owner", Org: e.org, Owner: e.user}
	sess, err := e.server.Manager.Up(t.Context(), owner, "", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	return e, owner, sess.ID
}

// A session's test export answers whoever may read its timeline, in all formats; another organization's session
// does not exist for its members, and signed out nothing answers.
func TestSessionTestExportFollowsTheTimelinesRights(t *testing.T) {
	e, owner, id := newTestExportSession(t)
	path := "/api/sessions/" + id + "/test-export"
	get := func(cookie *http.Cookie, suffix string) *httptest.ResponseRecorder {
		return e.request(t.Context(), cookie, "GET", path+suffix, nil)
	}
	if resp := get(e.owner, "?format=maestro"); resp.Code != 400 || !strings.Contains(resp.Body.String(), "appId") {
		t.Fatalf("a Maestro flow without an app: %d %s", resp.Code, resp.Body)
	}
	if resp := get(e.owner, "?format=appium"); resp.Code != 400 || !strings.Contains(resp.Body.String(), "app ID") {
		t.Fatalf("an Appium test without an app: %d %s", resp.Code, resp.Body)
	}
	if err := e.server.Manager.AppAction(t.Context(), owner, id, "launch", "lab.x"); err != nil {
		t.Fatal(err)
	}
	viewer := e.viewer(t)
	resp := get(viewer, "?format=maestro")
	if resp.Code != 200 || !strings.HasPrefix(resp.Header().Get("Content-Type"), "application/yaml") ||
		!strings.Contains(resp.Header().Get("Content-Disposition"), id+".maestro.yaml") || !strings.Contains(resp.Body.String(), "appId: \"lab.x\"\n---\n- launchApp\n") {
		t.Fatalf("maestro: %d %v %s", resp.Code, resp.Header(), resp.Body)
	}
	resp = get(viewer, "")
	var sc replay.Script
	if resp.Code != 200 || json.Unmarshal(resp.Body.Bytes(), &sc) != nil || sc.Schema != replay.Schema || len(sc.Steps) != 1 || sc.Steps[0].Action != "launch" {
		t.Fatalf("graftdeck: %d %s", resp.Code, resp.Body)
	}
	if resp := get(viewer, "?format=xml"); resp.Code != 400 || !strings.Contains(resp.Body.String(), "appium") {
		t.Fatalf("unknown format: %d %s", resp.Code, resp.Body)
	}

	ids := e.server.Identity
	outsider, err := ids.CreateUser("out@example.com", "Outsider", "outsider password!")
	if err != nil {
		t.Fatal(err)
	}
	other, err := ids.CreateOrg("Other", outsider.ID)
	if err != nil {
		t.Fatal(err)
	}
	token, err := ids.StartVerifiedSession(outsider, other.ID, "", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "?format=appium"} {
		if resp := get(&http.Cookie{Name: sessionCookie, Value: token}, suffix); resp.Code != 404 || strings.Contains(resp.Body.String(), "lab.x") {
			t.Fatalf("another organization's session: %d %s", resp.Code, resp.Body)
		}
		signedOut := httptest.NewRecorder()
		e.handler.ServeHTTP(signedOut, httptest.NewRequestWithContext(t.Context(), "GET", path+suffix, nil))
		if signedOut.Code != 401 {
			t.Fatalf("signed out: %d", signedOut.Code)
		}
	}
}

func TestSessionAppiumExportIncludesPanelBiometricsAndScreenshot(t *testing.T) {
	e, owner, id := newTestExportSession(t)
	if err := e.server.Manager.AppAction(t.Context(), owner, id, "launch", "lab.x"); err != nil {
		t.Fatal(err)
	}
	path := "/api/sessions/" + id
	if code, body := e.do(t, "POST", path+"/biometric", map[string]any{"action": "match", "kind": "touch"}); code != 200 {
		t.Fatalf("panel biometric: %d %s", code, body)
	}
	if code, body := e.do(t, "POST", path+"/biometric", map[string]any{"action": "enroll", "kind": "optic"}); code == 200 {
		t.Fatalf("a failed biometric must not become a step: %d %s", code, body)
	}
	if code, body := e.do(t, "POST", path+"/screenshot", nil); code != 200 {
		t.Fatalf("panel screenshot: %d %s", code, body)
	}
	viewer := e.viewer(t)
	resp := e.request(t.Context(), viewer, "GET", path+"/test-export?format=appium", nil)
	b := resp.Body.String()
	if resp.Code != 200 || resp.Header().Get("Content-Type") != "text/x-python; charset=utf-8" ||
		resp.Header().Get("Content-Disposition") != `attachment; filename="`+id+`.appium.py"` ||
		resp.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("appium download: %d %v %s", resp.Code, resp.Header(), b)
	}
	want := []string{
		`driver.activate_app("lab.x")`,
		`match_biometric(driver, "mobile: sendBiometricMatch", {"type": "touchId", "match": True})`,
		`driver.get_screenshot_as_file("screenshot-003.png")`,
	}
	remaining := b
	for _, line := range want {
		_, after, found := strings.Cut(remaining, line)
		if !found {
			t.Fatalf("appium missing %s in recorded order:\n%s", line, b)
		}
		remaining = after
	}
	if strings.Contains(b, "optic") {
		t.Fatalf("a failed biometric became a step: %s", b)
	}
	// These two commands do not change the Graftdeck replay format.
	resp = e.request(t.Context(), viewer, "GET", path+"/test-export?format=graftdeck", nil)
	var sc replay.Script
	if resp.Code != 200 || json.Unmarshal(resp.Body.Bytes(), &sc) != nil || len(sc.Steps) != 1 || sc.Steps[0].Action != "launch" {
		t.Fatalf("replay format: %d %s", resp.Code, resp.Body)
	}
}
