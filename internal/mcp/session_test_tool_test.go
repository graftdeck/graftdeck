package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"testing"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/session"
	"github.com/graftdeck/graftdeck/internal/store"
)

type testToolBackend struct{ fake }

func (*testToolBackend) Test(_ context.Context, d backend.Device, req backend.TestRequest, _ io.Writer) (backend.TestOutput, error) {
	if d.ID != "dev-"+req.Session || req.Scheme != "Shared UI" || req.Target != "LoginTests" {
		return backend.TestOutput{}, fmt.Errorf("wrong device or selection: %s %+v", d.ID, req)
	}
	return backend.TestOutput{JUnit: []byte(`<testsuite><testcase classname="LoginTests" name="testLogin">
<failure message="Bad login">LoginTests.swift:42: bad login</failure></testcase>
<testcase classname="LoginTests" name="testInvalid"><skipped/></testcase></testsuite>`)}, backend.TestVerdictExit{Code: 1}
}

func TestSessionTestToolScopesDeviceAndReturnsStructuredVerdict(t *testing.T) {
	s, m, _ := newServer(t)
	m.Backends["fake"] = &testToolBackend{}
	owner := agentTok("test", "CI", identity.Developer)
	viewer := agentTok("watch", "watch", identity.Viewer)
	other := agentTok("other", "other", identity.Developer)
	x, err := m.Up(t.Context(), store.Actor{Org: owner.P.Org, Owner: owner.P.Subject()}, "", backend.Target{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if toolNames(t, s, owner)["session_test"] == nil || toolNames(t, s, viewer)["session_test"] != nil {
		t.Fatal("wrong permissions for the test tool")
	}
	args := map[string]any{"name": "session_test", "arguments": map[string]any{
		"session": x.ID, "scheme": "Shared UI", "target": "LoginTests", "phone": "some-other-phone",
	}}
	if msg, bad := toolText(t, call(t, s, other, "tools/call", args)); !bad {
		t.Fatalf("another agent can test this session: %s", msg)
	}
	reply := call(t, s, owner, "tools/call", args)
	msg, bad := toolText(t, reply)
	structured := reply["result"].(map[string]any)["structuredContent"].(map[string]any)
	if structured["failed"] != float64(1) || structured["junit"] != "junit.xml" {
		t.Fatalf("structured result: %v", structured)
	}
	var report session.TestResult
	if err := json.Unmarshal([]byte(msg), &report); bad || err != nil || report.Failed != 1 || report.Skipped != 1 ||
		report.JUnit != "junit.xml" || report.Failures[0].File != "LoginTests.swift" || report.Failures[0].Line != 42 {
		t.Fatalf("MCP test result: %s, %v", msg, err)
	}
}
