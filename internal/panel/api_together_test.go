package panel

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/mcp"
	"github.com/graftdeck/graftdeck/internal/store"
)

// screenFake is a device with one button; a tap on it waits for release (nil: at once).
type screenFake struct {
	fake
	name    string
	screen  string
	release chan struct{}
}

func (f *screenFake) Name() string { return f.name }
func (f *screenFake) DeviceTools(context.Context) ([]backend.ToolDef, error) {
	return []backend.ToolDef{{Name: "snapshot", InputSchema: json.RawMessage(`{"type":"object"}`)}, {Name: "tap", InputSchema: json.RawMessage(`{"type":"object"}`)}}, nil
}
func (f *screenFake) CallDeviceTool(ctx context.Context, _ backend.Device, name string, _ map[string]any) (json.RawMessage, error) {
	if name == "tap" && f.release != nil {
		select {
		case <-f.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return json.Marshal(map[string]any{"content": []map[string]string{{"type": "text", "text": f.screen}}})
}

// The Side by side page's "Run on both": a job whose result fills while the devices work, which the list of jobs leaves
// out, and which a colleague who may watch the devices can read but a viewer cannot start.
func TestTogetherRunsAsAJobReadWhileItWorks(t *testing.T) {
	e := newBareEnv(t)
	slow := &screenFake{name: "android", screen: `e7 Button text="Buy" resource-id="dev.shop:id/buy" clickable bounds=[0,0][10,10]`, release: make(chan struct{})}
	e.m.Backends = map[string]backend.Backend{"x86sim": &screenFake{name: "x86sim", screen: `@e3 button "Buy" id=buy (20,52)`}, "android": slow}
	ms := mcp.New("graftdeck", "test", mcp.Instructions)
	mcp.Register(ms, mcp.Deps{Manager: e.m, ProjectsDir: e.projects})
	e.s.MCPServer = ms
	code, b, c := e.send(t, nil, "POST", "/api/auth/setup", map[string]any{"code": token, "email": "owner@example.com", "name": "Owner", "password": "owner password!", "org": "Team"})
	if code != 200 {
		t.Fatalf("setup: %d %s", code, b)
	}
	e.owner, e.org = c, e.s.Identity.FirstOrg()
	viewer := e.member(t, "viewer@example.com", identity.Viewer)
	var ids []string
	for _, engine := range []string{"x86sim", "android"} {
		x := &store.Session{ID: store.NewID(), State: store.Ready, Backend: engine, Device: engine + " phone", Org: e.org}
		if err := e.m.Store.Create(x); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, x.ID)
		// the person has both devices: their own run is let in where an agent's is not
		if code, b, _ := e.send(t, e.owner, "POST", "/api/sessions/"+x.ID+"/control", nil); code != 200 {
			t.Fatalf("take over: %d %s", code, b)
		}
	}
	body := map[string]any{"sessions": ids, "script": map[string]any{"schema": "graftdeck.replay/v1", "backend": "x86sim", "steps": []any{
		map[string]any{"action": "tap", "element": map[string]any{"arg": "target", "role": "button", "label": "Buy", "id": "buy"}}}}}
	if code, _, _ := e.send(t, viewer, "POST", "/api/together", body); code != http.StatusForbidden {
		t.Fatalf("a viewer started it: %d", code)
	}
	if code, b, _ := e.send(t, e.owner, "POST", "/api/together", map[string]any{"sessions": []string{ids[0], "gone"}, "script": body["script"]}); code != http.StatusBadRequest {
		t.Fatalf("a session that is not there: %d %s", code, b)
	}
	secret, _, err := e.s.Identity.CreateToken(identity.Agent, e.org, "", "ci", identity.Admin, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(body)
	r, _ := http.NewRequest("POST", e.srv.URL+"/api/together", strings.NewReader(string(raw)))
	r.Header.Set("Authorization", "Bearer "+secret)
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("an agent's token on devices a person has: %d", resp.StatusCode)
	}

	code, b, _ = e.send(t, e.owner, "POST", "/api/together", body)
	var job struct {
		ID, State string
		Result    *struct {
			Running, Passed bool
			Devices         []struct {
				Session, Platform, State string
				Results                  []struct{ OK bool }
			}
		}
	}
	if err := json.Unmarshal(b, &job); err != nil || code != http.StatusAccepted || job.ID == "" {
		t.Fatalf("start: %d %s", code, b)
	}
	read := func(done func() bool) string {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			job.Result = nil
			code, b, _ := e.send(t, viewer, "GET", "/api/jobs/"+job.ID, nil)
			if err := json.Unmarshal(b, &job); err != nil || code != 200 {
				t.Fatalf("job: %d %s", code, b)
			}
			if job.Result != nil && len(job.Result.Devices) == 2 && done() {
				return string(b)
			}
		}
		t.Fatalf("never got there: %+v", job)
		return ""
	}
	read(func() bool { return job.Result.Devices[0].State == "passed" })
	if d := job.Result.Devices[1]; job.State != "running" || !job.Result.Running || d.State != "running" || len(d.Results) != 0 || d.Platform != "Android" {
		t.Fatalf("while the Android device works: %+v", job)
	}
	if _, b, _ := e.send(t, e.owner, "GET", "/api/jobs?session="+ids[0], nil); !strings.Contains(string(b), job.ID) || strings.Contains(string(b), `"result"`) {
		t.Fatalf("the list carries the job without its result: %s", b)
	}
	close(slow.release)
	if s := read(func() bool { return job.State != "running" }); job.State != "done" || !job.Result.Passed || job.Result.Running {
		t.Fatalf("finished: %s", s)
	}
}
