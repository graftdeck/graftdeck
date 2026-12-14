package panel

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/admin"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/mcp"
)

func TestAdminMCPAndPanelShareJobsPermissionsAndAudit(t *testing.T) {
	f := fixture(t)
	f.XcodesDir = t.TempDir()
	f.Refresh = time.Second
	server := mcp.New("graftdeck", "test", mcp.Instructions)
	server.AllowAdmin = true
	f.MCPServer, f.MCP = server, server.HTTP(MCPIdentity)
	f.h = f.Handler()

	ownerToken, _, err := f.Identity.CreateToken(identity.Personal, f.org, f.owner.ID, "MCP owner", "", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	viewerToken, _, err := f.Identity.CreateToken(identity.Agent, f.org, "", "MCP viewer", identity.Viewer, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	call := func(token, tool string, args map[string]any) (string, bool) {
		t.Helper()
		data, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": tool, "arguments": args}})
		if err != nil {
			t.Fatal(err)
		}
		w := f.call(http.MethodPost, "/mcp", token, string(data))
		var resp struct {
			Result struct {
				IsError bool
				Content []mcp.Content
			}
		}
		err = json.Unmarshal(w.Body.Bytes(), &resp)
		if err != nil || w.Code != http.StatusOK || len(resp.Result.Content) != 1 {
			t.Fatalf("HTTP MCP %s failed with status %d (%v)", tool, w.Code, err)
		}
		return resp.Result.Content[0].Text, resp.Result.IsError
	}
	file := filepath.Join(t.TempDir(), "Xcode_27.2.xip")
	if err := os.WriteFile(file, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, failed := call(viewerToken, "xcode_add", map[string]any{"path": file}); !failed {
		t.Fatal("viewer started an installation job")
	}
	text, failed := call(ownerToken, "xcode_add", map[string]any{"path": file})
	var job admin.Job
	if err := json.Unmarshal([]byte(text), &job); failed || err != nil || job.ID == "" || job.Kind != "xcode.copy" {
		t.Fatalf("MCP did not return a copy job: %s (%v)", text, err)
	}
	w := f.call(http.MethodGet, "/api/jobs/"+job.ID+"?wait=1", ownerToken, "")
	if err := json.Unmarshal(w.Body.Bytes(), &job); w.Code != http.StatusOK || err != nil || job.State != "done" || len(job.Log) == 0 {
		t.Fatalf("panel could not read MCP job: %d %s (%v)", w.Code, w.Body, err)
	}
	if text, failed := call(viewerToken, "job_get", map[string]any{"job": job.ID}); !failed || text != "no such job" {
		t.Fatalf("viewer could see an installation job: %s", text)
	}
	rows, err := f.Audit.Query("", 10)
	if err != nil || len(rows) != 1 || rows[0].Action != "xcode.add" || rows[0].Target != filepath.Base(file) ||
		rows[0].Actor != "user:"+f.owner.ID || rows[0].IP != "192.0.2.1" || rows[0].Detail["how"] != "path" {
		t.Fatalf("unexpected audit for MCP xcode add: %+v (%v)", rows, err)
	}

	request, err := json.Marshal(map[string]string{"path": filepath.Join(filepath.Dir(file), "Xcode_27.3.xip")})
	if err != nil {
		t.Fatal(err)
	}
	w = f.call(http.MethodPost, "/api/xcodes/add", ownerToken, string(request))
	if err := json.Unmarshal(w.Body.Bytes(), &job); w.Code != http.StatusAccepted || err != nil || job.ID == "" {
		t.Fatalf("panel failed to start a job: %d %s (%v)", w.Code, w.Body, err)
	}
	if text, failed := call(ownerToken, "job_get", map[string]any{"job": job.ID, "wait": true}); failed || !strings.Contains(text, `"state": "failed"`) || !strings.Contains(text, "Xcode_27.3.xip") {
		t.Fatalf("MCP could not read the panel job's failure: %s", text)
	}
}
