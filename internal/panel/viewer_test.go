package panel

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/store"
)

// liveFake is the fake backend with a device UI: its share links look like x86sim's ("/?t=<token>&phone=<device>").
type liveFake struct {
	fake
	link    string // the path the next link gets
	control []bool // what each link asked for
}

func (f *liveFake) DeviceUI() string                     { return "http://device.test" }
func (f *liveFake) EnsureDeviceUI(context.Context) error { return nil }
func (f *liveFake) LiveLink(_ context.Context, _ backend.Device, _ string, _ time.Duration, control bool) (backend.LiveLink, error) {
	f.control = append(f.control, control)
	return backend.LiveLink{Path: f.link, Expires: time.Unix(1797000000, 0).UTC()}, nil
}
func (f *liveFake) RevokeLinks(context.Context, backend.Device, string) error { return nil }

// A session's live screen opens Graftdeck's own viewer on the relay when there is one, with the link's own query;
// without a viewer, or for a link that is not one device's, the address is the device server's own page as before.
func TestLiveScreenOpensTheDeviceViewer(t *testing.T) {
	e := newEnv(t)
	lf := &liveFake{link: "/?t=tok-1&phone=device-a64-DEV-1"}
	e.m.Backends["fake"] = lf
	e.s.DevicePublicURL = "http://relay.test"
	s, err := e.m.Up(context.Background(), store.Actor{Kind: "human", Name: "Owner", Org: e.org}, "", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	live := func(c any) (string, bool) {
		t.Helper()
		var code int
		var b []byte
		if c == nil {
			code, b = e.do(t, "POST", "/api/sessions/"+s.ID+"/live", nil)
		} else {
			code, b, _ = e.send(t, e.member(t, c.(string), identity.Viewer), "POST", "/api/sessions/"+s.ID+"/live", nil)
		}
		var r struct {
			URL     string    `json:"url"`
			Expires time.Time `json:"expires"`
			Control bool      `json:"control"`
		}
		if code != 200 || json.Unmarshal(b, &r) != nil || r.Expires.Unix() != 1797000000 {
			t.Fatalf("live: %d %s", code, b)
		}
		return r.URL, r.Control
	}

	// no viewer configured: the device server's own page
	if u, _ := live(nil); u != "http://relay.test/?t=tok-1&phone=device-a64-DEV-1" {
		t.Fatalf("without a viewer: %s", u)
	}
	e.s.SetDeviceViewer("/graftdeck")
	u, control := live(nil)
	if u != "http://relay.test/graftdeck/?t=tok-1&phone=device-a64-DEV-1" || !control {
		t.Fatalf("with the viewer: %s control %v", u, control)
	}
	// a viewer of the organization gets the same viewer with a watch-only link
	u, control = live("watcher@example.com")
	if u != "http://relay.test/graftdeck/?t=tok-1&phone=device-a64-DEV-1" || control || lf.control[len(lf.control)-1] {
		t.Fatalf("a viewer's live screen: %s control %v, asked %v", u, control, lf.control)
	}
	// a link that is not one device's stays as the backend gave it
	lf.link = "/?t=tok-2"
	if u, _ := live(nil); u != "http://relay.test/?t=tok-2" {
		t.Fatalf("a link without a device: %s", u)
	}
	// and the setting can be taken back
	lf.link = "/?t=tok-3&phone=device-a64-DEV-1"
	e.s.SetDeviceViewer("")
	if u, _ := live(nil); u != "http://relay.test/?t=tok-3&phone=device-a64-DEV-1" {
		t.Fatalf("after removing the viewer: %s", u)
	}
}
