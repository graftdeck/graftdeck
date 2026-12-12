package panel

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/store"
)

// A session id is one name inside the sessions folder. A member must not make a file of their own pass for a session
// record by naming its folder through the id ("../uploads/<org>/<upload>/src", sent with encoded slashes): it would
// make them the owner of a "session" whose device, project and id they wrote (security scan, 11 Dec 2026).
func TestSessionIDCannotNameAFolderOutsideTheSessions(t *testing.T) {
	e := newEnv(t)
	dev := e.member(t, "dev@example.com", identity.Developer)
	var me struct {
		User struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	_, b, _ := e.send(t, dev, "GET", "/api/me", nil)
	json.Unmarshal(b, &me)

	// what an upload of the developer could hold: a record naming them as the owner of a colleague's device
	planted := filepath.Join(e.home, "uploads", e.org, "up_0123456789abcdef", "src")
	os.MkdirAll(planted, 0o755)
	rec, _ := json.Marshal(store.Session{ID: "../uploads/" + e.org + "/up_0123456789abcdef/src", Org: e.org, Owner: "user:" + me.User.ID,
		State: store.Ready, Backend: "fake", Device: "iPhone 17 Pro", Endpoints: map[string]string{"device": "DEV-1"}})
	os.WriteFile(filepath.Join(planted, "session.json"), rec, 0o644)

	for _, id := range []string{"..%2Fuploads%2F" + e.org + "%2Fup_0123456789abcdef%2Fsrc", "%2E%2E%2Fuploads%2F" + e.org + "%2Fup_0123456789abcdef%2Fsrc"} {
		for _, path := range []string{"/api/sessions/" + id, "/api/sessions/" + id + "/live", "/api/sessions/" + id + "/events"} {
			method := "GET"
			if strings.HasSuffix(path, "/live") {
				method = "POST"
			}
			code, body, _ := e.send(t, dev, method, path, nil)
			if code != http.StatusNotFound {
				t.Errorf("%s %s: %d %s (the planted record was taken for a session)", method, path, code, body)
			}
		}
		if code, body, _ := e.send(t, dev, "POST", "/api/sessions/"+id+"/down", nil); code == http.StatusAccepted || code == http.StatusOK {
			t.Errorf("closing the planted session was accepted: %d %s", code, body)
		}
	}
	// a record copied into another session's folder is not that session either
	other := filepath.Join(e.home, "sessions", "20261211-000000-abcdef")
	os.MkdirAll(other, 0o755)
	os.WriteFile(filepath.Join(other, "session.json"), rec, 0o644)
	if code, body, _ := e.send(t, dev, "GET", "/api/sessions/20261211-000000-abcdef", nil); code != http.StatusNotFound || strings.Contains(string(body), "DEV-1") {
		t.Errorf("a record whose id is not its folder's was served: %d %s", code, body)
	}
}

// convertingFake is an engine that installs builds for a real iPhone by converting them, as x86sim does.
type convertingFake struct {
	*fake
	name string
}

func (c convertingFake) Name() string         { return c.name }
func (convertingFake) RunsDeviceBuilds() bool { return true }

// An app built for a real iPhone is refused before a device boots on an engine that installs simulator builds only
// (xnulinux: "Needs to Be Updated" after a two-minute boot, 11 Dec 2026), and the answer names the engine that can.
func TestDeviceBuildIsRefusedBeforeBootWhereTheEngineCannotInstallIt(t *testing.T) {
	e := newEnv(t)
	e.m.Backends["conv"] = convertingFake{&fake{}, "conv"}
	plist, _ := os.ReadFile(filepath.Join("..", "projects", "testdata", "Info.device.bin.plist"))
	ipa := e.sendUpload(t, e.owner, "Hello.ipa", zipWith(t, map[string][]byte{"Payload/Hello.app/Info.plist": plist}))
	before, _ := e.m.Store.List(false)

	code, b, _ := e.send(t, e.owner, "POST", "/api/sessions", map[string]any{"backend": "fake", "upload": ipa, "run": true})
	if code != http.StatusBadRequest || !strings.Contains(string(b), "built for a real iPhone") || !strings.Contains(string(b), "fake installs only apps built for the simulator") ||
		!strings.Contains(string(b), "open it on conv") {
		t.Fatalf("device build on an engine without conversion: %d %s", code, b)
	}
	if after, _ := e.m.Store.List(false); len(after) != len(before) {
		t.Fatalf("a session was opened for an app that cannot run: %d → %d", len(before), len(after))
	}
	// the engine that converts takes it
	code, b, _ = e.send(t, e.owner, "POST", "/api/sessions", map[string]any{"backend": "conv", "upload": ipa, "run": true})
	if code != http.StatusAccepted && code != http.StatusOK {
		t.Fatalf("device build on an engine that converts: %d %s", code, b)
	}
	var opened job
	json.Unmarshal(b, &opened)
	e.waitJob(t, opened.ID) // let the fake boot finish before the test's folder goes
	// the dialog learns which engines take one
	_, ob, _ := e.send(t, e.owner, "GET", "/api/options", nil)
	if !strings.Contains(string(ob), `"device_builds":true`) {
		t.Fatalf("options do not say which engine runs device builds: %s", ob)
	}
}
