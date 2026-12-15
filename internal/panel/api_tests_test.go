package panel

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/session"
	"github.com/graftdeck/graftdeck/internal/store"
)

const panelJUnit = `<testsuite time="0.2"><testcase classname="LoginTests" name="testLogin"><failure message="Bad login" file="Login.swift" line="16"/></testcase></testsuite>`
const panelTestVideo = "test video bytes"

type panelTestBackend struct {
	fake
	started chan struct{}
	finish  chan struct{}
}

func (*panelTestBackend) RecordStart(context.Context, backend.Device, int) error { return nil }

func (*panelTestBackend) RecordStop(_ context.Context, _ backend.Device, w io.Writer) error {
	_, err := io.WriteString(w, panelTestVideo)
	return err
}

func (b *panelTestBackend) Test(ctx context.Context, d backend.Device, req backend.TestRequest, out io.Writer) (backend.TestOutput, error) {
	if d.ID != "DEV-1" || req.Workspace != "/remote/proj" || req.Scheme != "CI" {
		return backend.TestOutput{}, fmt.Errorf("wrong test request: %s %+v", d.ID, req)
	}
	io.WriteString(out, "unit test output\n")
	close(b.started)
	select {
	case <-b.finish:
		return backend.TestOutput{JUnit: []byte(panelJUnit)}, backend.TestVerdictExit{Code: 1}
	case <-ctx.Done():
		return backend.TestOutput{}, ctx.Err()
	}
}

func TestSessionTestAPIStreamsAndProtectsArtifacts(t *testing.T) {
	dir := t.TempDir()
	st, err := store.New(filepath.Join(dir, "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	ids, err := identity.Open(filepath.Join(dir, "identity.json"))
	if err != nil {
		t.Fatal(err)
	}
	user, org, err := ids.Setup("owner@example.com", "Owner", "a test password", "Team")
	if err != nil {
		t.Fatal(err)
	}
	otherOrg, err := ids.CreateOrg("Other", user.ID)
	if err != nil {
		t.Fatal(err)
	}
	newToken := func(org string, role identity.Role) (string, string) {
		raw, token, err := ids.CreateToken(identity.Agent, org, user.ID, string(role), role, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return raw, "token:" + token.ID
	}
	owner, subject := newToken(org.ID, identity.Developer)
	viewer, _ := newToken(org.ID, identity.Viewer)
	foreign, _ := newToken(otherOrg.ID, identity.Developer)
	b := &panelTestBackend{started: make(chan struct{}), finish: make(chan struct{})}
	m := &session.Manager{Store: st, Default: "fake", Backends: map[string]backend.Backend{"fake": b},
		Timeouts: session.Timeouts{Build: 5 * time.Second}}
	s := &Server{Manager: m, Identity: ids, PublicURL: "https://panel.example", Refresh: time.Second}
	x, err := m.Up(t.Context(), store.Actor{Org: org.ID, Owner: subject}, "", backend.Target{}, dir)
	if err != nil {
		t.Fatal(err)
	}
	handler := s.Handler()
	call := func(token, method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, s.PublicURL+path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		if strings.HasSuffix(path, "/video.mp4") {
			// Verify the handler supplies the media type even with a generic binary default.
			w.Header().Set("Content-Type", "application/octet-stream")
		}
		handler.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s: got %d, want %d (%s)", method, path, w.Code, want, w.Body)
		}
		return w
	}
	path := "/api/sessions/" + x.ID + "/test"
	call("", http.MethodGet, path, "", http.StatusUnauthorized)
	call(foreign, http.MethodGet, path, "", http.StatusNotFound)
	call(viewer, http.MethodPost, path, "{}", http.StatusForbidden)
	call(owner, http.MethodPost, path, "{", http.StatusBadRequest)
	reply := call(owner, http.MethodPost, path, `{"scheme":"CI","record":true}`, http.StatusAccepted)
	var started job
	if err := json.Unmarshal(reply.Body.Bytes(), &started); err != nil || started.Kind != "test" {
		t.Fatalf("test job: %s, %v", reply.Body, err)
	}
	select {
	case <-b.started:
	case <-time.After(time.Second):
		t.Fatal("test call did not reach the engine")
	}
	var recent struct{ Runs []automationRun }
	running := call(viewer, http.MethodGet, "/api/automation/runs?limit=1", "", http.StatusOK)
	if err := json.Unmarshal(running.Body.Bytes(), &recent); err != nil || len(recent.Runs) != 1 ||
		recent.Runs[0].Session != x.ID || recent.Runs[0].Status != "running" ||
		recent.Runs[0].Kind != "xctest" || !recent.Runs[0].Started.Equal(started.Started) {
		t.Fatalf("running test: %s, %v", running.Body, err)
	}
	jobPath := "/api/jobs/" + started.ID
	stream := call(viewer, http.MethodGet, jobPath, "", http.StatusOK)
	if !strings.Contains(stream.Body.String(), "unit test output") || !strings.Contains(stream.Body.String(), `"state":"running"`) {
		t.Fatalf("test log did not stream: %s", stream.Body)
	}
	release := time.AfterFunc(40*time.Millisecond, func() { close(b.finish) })
	defer release.Stop()
	completed := call(owner, http.MethodGet, jobPath+"?wait=1", "", http.StatusOK)
	var finished struct {
		State  string
		Result session.TestResult
	}
	if err := json.Unmarshal(completed.Body.Bytes(), &finished); err != nil || finished.State != "done" || finished.Result.Failed != 1 ||
		finished.Result.Failures[0].Line != 16 || finished.Result.Video != "video.mp4" {
		t.Fatalf("test verdict: %s, %v", completed.Body, err)
	}
	if err := m.Down(t.Context(), store.Actor{Org: org.ID, Owner: subject}, x.ID, "done"); err != nil {
		t.Fatal(err)
	}
	latest := call(viewer, http.MethodGet, path, "", http.StatusOK)
	if !strings.Contains(latest.Body.String(), finished.Result.ID) {
		t.Fatalf("closed session lost its report: %s", latest.Body)
	}
	archived := call(viewer, http.MethodGet, "/api/automation/runs?limit=1", "", http.StatusOK)
	if err := json.Unmarshal(archived.Body.Bytes(), &recent); err != nil || len(recent.Runs) != 1 ||
		recent.Runs[0].Status != "failed" || recent.Runs[0].Failed != 1 ||
		!recent.Runs[0].Started.Equal(finished.Result.Started) || recent.Runs[0].DurationMS != finished.Result.DurationMS {
		t.Fatalf("archived test: %s, %v", archived.Body, err)
	}
	artifact := path + "/" + finished.Result.ID + "/junit.xml"
	call(foreign, http.MethodGet, artifact, "", http.StatusNotFound)
	call(owner, http.MethodGet, path+"/test-1/%2e%2e%2fsession.json", "", http.StatusNotFound)
	xml := call(viewer, http.MethodGet, artifact, "", http.StatusOK)
	if xml.Body.String() != panelJUnit || xml.Header().Get("Content-Type") != "application/xml" ||
		!strings.HasPrefix(xml.Header().Get("Content-Disposition"), "attachment;") {
		t.Fatalf("JUnit download: %v, %s", xml.Header(), xml.Body)
	}
	videoPath := path + "/" + finished.Result.ID + "/" + finished.Result.Video
	call(foreign, http.MethodGet, videoPath, "", http.StatusNotFound)
	video := call(viewer, http.MethodGet, videoPath, "", http.StatusOK)
	if video.Body.String() != panelTestVideo || video.Header().Get("Content-Type") != "video/mp4" {
		t.Fatalf("video download: %v, %q", video.Header(), video.Body)
	}
}
