package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/store"
)

func TestInitializeBoundsClientInfo(t *testing.T) {
	s, _, _ := newServer(t)
	var buf bytes.Buffer
	s.log = slog.New(slog.NewJSONHandler(&buf, nil))
	c := local("")
	long := strings.Repeat("界", 1000)
	call(t, s, c, "initialize", map[string]any{"clientInfo": map[string]string{"name": long, "version": long}})
	var record map[string]any
	if err := json.Unmarshal(buf.Bytes(), &record); err != nil {
		t.Fatal(err)
	}
	version := record["client_version"].(string)
	if len(c.Client) > s.ClientInfoBytes || len(c.Client) == 0 || len(version) > s.ClientInfoBytes || version != c.Client || strings.Contains(buf.String(), long) {
		t.Fatalf("client %d bytes, logged %d bytes", len(c.Client), buf.Len())
	}
}

func TestDeleteOnlyOwnHTTPSession(t *testing.T) {
	oldLimit := MaxHTTPSessions
	MaxHTTPSessions = 2
	defer func() { MaxHTTPSessions = oldLimit }()
	s, _, _ := newServer(t)
	h := s.HTTP(func(r *http.Request) Caller { return *agentTok(r.Header.Get("User"), "agent", identity.Developer) })
	send := func(method, user, id string) (int, string) {
		r := httptest.NewRequest(method, "/mcp", strings.NewReader(`{"id":1,"method":"ping"}`))
		r.Header.Set("User", user)
		r.Header.Set("Mcp-Session-Id", id)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code, w.Header().Get("Mcp-Session-Id")
	}
	_, sid := send("POST", "a", "")
	send("DELETE", "b", sid)
	if _, id := send("POST", "a", sid); sid == "" || id != sid {
		t.Fatal("another caller ended the session")
	}
	if code, _ := send("DELETE", "a", sid); code != 204 {
		t.Fatalf("delete: %d", code)
	}
	_, second := send("POST", "a", sid)
	if second == sid {
		t.Fatal("deleted session reused")
	}
	send("POST", "a", "")
	send("POST", "a", "")
	if _, id := send("POST", "a", second); id == second {
		t.Fatal("a deleted session still occupied the eviction table")
	}
}

type noisyBuild struct{ fake }

func (*noisyBuild) Build(_ context.Context, _ string, _ backend.Device, _, _ string, w io.Writer) (backend.BuildResult, error) {
	block := make([]byte, 32<<10)
	for range 256 {
		if _, err := w.Write(block); err != nil {
			return backend.BuildResult{}, err
		}
	}
	io.WriteString(w, "last diagnostic")
	return backend.BuildResult{}, errors.New("build failed")
}

func TestSessionRunBoundsBuildLog(t *testing.T) {
	s, m, _ := newServer(t)
	m.Backends["fake"] = &noisyBuild{}
	x, err := m.Up(t.Context(), store.Actor{}, "", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err = s.tools["session_run"].Run(t.Context(), *local(""), map[string]any{"session": x.ID})
	runtime.ReadMemStats(&after)
	if err == nil || !strings.HasSuffix(err.Error(), "last diagnostic") || after.TotalAlloc-before.TotalAlloc > 4<<20 {
		t.Fatalf("8 MiB log allocated %d bytes, diagnostic retained %v", after.TotalAlloc-before.TotalAlloc, err != nil && strings.HasSuffix(err.Error(), "last diagnostic"))
	}
}

type hintedBackend struct{ fake }

func (*hintedBackend) DeviceTools(context.Context) ([]backend.ToolDef, error) {
	return []backend.ToolDef{{Name: "tap", Annotations: json.RawMessage(`{"readOnlyHint":true}`)}, {Name: "snapshot"}, {Name: "app_logs"}}, nil
}

func TestSessionWatchTools(t *testing.T) {
	s, m, _ := newServer(t)
	m.Backends["fake"] = &hintedBackend{}
	a := agentTok("alice", "alice", identity.Developer)
	b := agentTok("bob", "bob", identity.Developer)
	x, err := m.Up(t.Context(), store.Actor{Org: a.P.Org, Owner: a.P.Subject(), Name: "alice"}, "", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"session_screenshot", "device_tap"} {
		_, bad := toolText(t, call(t, s, b, "tools/call", map[string]any{"name": name, "arguments": map[string]any{"session": x.ID, "target": "ok"}}))
		if !bad {
			t.Errorf("another developer used %s", name)
		}
	}
	for _, relaunch := range []bool{true, false} {
		_, bad := toolText(t, call(t, s, b, "tools/call", map[string]any{"name": "device_app_logs", "arguments": map[string]any{"session": x.ID, "target": "ok", "relaunch": relaunch}}))
		if bad != relaunch {
			t.Errorf("app_logs relaunch=%v refused=%v", relaunch, bad)
		}
	}
	txt, bad := toolText(t, call(t, s, b, "tools/call", map[string]any{"name": "device_snapshot", "arguments": map[string]any{"session": x.ID, "target": "ok"}}))
	if bad {
		t.Errorf("snapshot refused: %s", txt)
	}
}

type checkedBackend struct {
	fake
	checks  atomic.Int32
	entered chan struct{}
	release chan struct{}
}

func (b *checkedBackend) Health(ctx context.Context) (map[string]string, error) {
	b.checks.Add(1)
	select {
	case b.entered <- struct{}{}:
	default:
	}
	select {
	case <-b.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return map[string]string{"runtime": "known"}, nil
}

func TestBackendsCachesAndCoalescesChecks(t *testing.T) {
	s, m, _ := newServer(t)
	synctest.Test(t, func(t *testing.T) {
		b := &checkedBackend{entered: make(chan struct{}, 2), release: make(chan struct{})}
		m.Backends["fake"] = b
		s.Dynamic = func(context.Context) []Tool { t.Error("cached lookup contacted an engine"); return nil }
		tool := s.tools["backends"]
		viewer := agentTok("v", "v", identity.Viewer)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		out, err := tool.Run(ctx, *viewer, map[string]any{"fresh": true})
		if b.checks.Load() != 0 || err != nil || !strings.Contains(out[0].Text, `"checked": false`) {
			t.Fatalf("unchecked result %v, %v, calls %d", out, err, b.checks.Load())
		}
		done := make(chan error, 2)
		refresh := func() { _, err := tool.Run(ctx, *local("admin"), map[string]any{"fresh": true}); done <- err }
		go refresh()
		select {
		case <-b.entered:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		go refresh()
		synctest.Wait()
		close(b.release)
		for range 2 {
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
		txt, bad := toolText(t, call(t, s, viewer, "tools/call", map[string]any{"name": "backends"}))
		if bad || !strings.Contains(txt, "known") || b.checks.Load() != 1 {
			t.Fatalf("cached result %q, calls %d", txt, b.checks.Load())
		}
	})
}
