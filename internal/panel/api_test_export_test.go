package panel

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/replay"
	"github.com/graftdeck/graftdeck/internal/store"
)

// A session's test export answers whoever may read its timeline, in either format; another organization's session
// does not exist for its members, and signed out nothing answers.
func TestSessionTestExportFollowsTheTimelinesRights(t *testing.T) {
	e := newEnv(t)
	owner := store.Actor{Kind: "human", Name: "Owner", Org: e.org, Owner: "user:x"}
	sess, err := e.m.Up(context.Background(), owner, "", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/sessions/" + sess.ID + "/test-export"
	if resp, b := e.get(t, e.owner, path+"?format=maestro"); resp.StatusCode != 400 || !strings.Contains(string(b), "appId") {
		t.Fatalf("a Maestro flow without an app: %d %s", resp.StatusCode, b)
	}
	if err := e.m.AppAction(context.Background(), owner, sess.ID, "launch", "lab.x"); err != nil {
		t.Fatal(err)
	}
	viewer := e.member(t, "viewer@example.com", identity.Viewer)
	resp, b := e.get(t, viewer, path+"?format=maestro")
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/yaml") ||
		!strings.Contains(resp.Header.Get("Content-Disposition"), sess.ID+".maestro.yaml") || !strings.Contains(string(b), "appId: \"lab.x\"\n---\n- launchApp\n") {
		t.Fatalf("maestro: %d %v %s", resp.StatusCode, resp.Header, b)
	}
	resp, b = e.get(t, viewer, path)
	var sc replay.Script
	if resp.StatusCode != 200 || json.Unmarshal(b, &sc) != nil || sc.Schema != replay.Schema || len(sc.Steps) != 1 || sc.Steps[0].Action != "launch" {
		t.Fatalf("graftdeck: %d %s", resp.StatusCode, b)
	}
	if resp, b := e.get(t, viewer, path+"?format=xml"); resp.StatusCode != 400 {
		t.Fatalf("unknown format: %d %s", resp.StatusCode, b)
	}

	code, ob := e.do(t, "POST", "/api/admin/orgs", map[string]any{"name": "Other"})
	var o2 identity.Org
	json.Unmarshal(ob, &o2)
	if code != 200 {
		t.Fatalf("org: %d %s", code, ob)
	}
	if code, _ := e.do(t, "POST", "/api/me/org", map[string]any{"org": o2.ID}); code != 200 {
		t.Fatalf("switch: %d", code)
	}
	outsider := e.member(t, "out@example.com", identity.Admin)
	if resp, b := e.get(t, outsider, path); resp.StatusCode != 404 || strings.Contains(string(b), "lab.x") {
		t.Fatalf("another organization's session: %d %s", resp.StatusCode, b)
	}
	if resp, _ := e.get(t, nil, path); resp.StatusCode != 401 {
		t.Fatalf("signed out: %d", resp.StatusCode)
	}
}
