package panel

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/store"
)

// The session page takes a device over and hands it back; a viewer cannot, a second person gets a conflict, and an
// agent's token never does either.
func TestTakeOverFromThePanel(t *testing.T) {
	e := newEnv(t)
	x := &store.Session{ID: store.NewID(), State: store.Ready, Backend: "fake", Org: e.org}
	if err := e.m.Store.Create(x); err != nil {
		t.Fatal(err)
	}
	session, path := "/api/sessions/"+x.ID, "/api/sessions/"+x.ID+"/control"
	admin, viewer := e.member(t, "admin@example.com", identity.Admin), e.member(t, "viewer@example.com", identity.Viewer)

	type answer struct {
		Mine    bool `json:"control_mine"`
		Session struct {
			Control *store.Control `json:"control"`
		} `json:"session"`
	}
	get := func(c *http.Cookie) (out answer) {
		t.Helper()
		code, b, _ := e.send(t, c, "GET", session, nil)
		if err := json.Unmarshal(b, &out); err != nil || code != 200 {
			t.Fatalf("session: %d %s", code, b)
		}
		return out
	}
	if code, _, _ := e.send(t, viewer, "POST", path, nil); code != http.StatusForbidden {
		t.Fatalf("a viewer took it over: %d", code)
	}
	if code, b, _ := e.send(t, e.owner, "POST", path, nil); code != 200 {
		t.Fatalf("take over: %d %s", code, b)
	}
	mine := get(e.owner)
	if !mine.Mine || mine.Session.Control == nil || mine.Session.Control.Name == "" {
		t.Fatalf("the person who took it over sees %+v", mine)
	}
	if other := get(admin); other.Mine || other.Session.Control == nil {
		t.Fatalf("the admin sees %+v", other)
	}
	if code, b, _ := e.send(t, admin, "POST", path, nil); code != http.StatusConflict || !strings.Contains(string(b), mine.Session.Control.Name) {
		t.Fatalf("a second person: %d %s", code, b)
	}

	secret, _, err := e.s.Identity.CreateToken(identity.Agent, e.org, "", "ci", identity.Admin, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"POST", "DELETE"} {
		r, _ := http.NewRequest(method, e.srv.URL+path, nil)
		r.Header.Set("Authorization", "Bearer "+secret)
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("%s with an agent's token: %d", method, resp.StatusCode)
		}
	}
	if get(admin).Session.Control == nil {
		t.Fatal("the token ended the hold")
	}
	if code, b, _ := e.send(t, admin, "DELETE", path, nil); code != 200 {
		t.Fatalf("hand back: %d %s", code, b)
	}
	if s := get(e.owner); s.Session.Control != nil || s.Mine {
		t.Fatalf("still held: %+v", s)
	}
}
