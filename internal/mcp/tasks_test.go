package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/identity"
)

// startTask calls a long tool as a 2026-07-28 client that declares the tasks extension and returns the task.
func startTaskCall(t *testing.T, s *Server, c *Caller, tool string) map[string]any {
	t.Helper()
	res := result(t, call(t, s, c, "tools/call", with26(map[string]any{"name": tool, "arguments": map[string]any{}}, true)))
	if res["resultType"] != "task" || res["status"] != "working" || !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(res["taskId"].(string)) ||
		res["createdAt"] == nil || res["lastUpdatedAt"] == nil || res["ttlMs"] == nil || res["pollIntervalMs"] == nil || serverInfoOf(res) == nil {
		t.Fatalf("%s did not become a task: %v", tool, res)
	}
	return res
}

func taskOp(t *testing.T, s *Server, c *Caller, method, id string) map[string]any {
	t.Helper()
	return call(t, s, c, method, with26(map[string]any{"taskId": id}, true))
}

// pollUntil polls tasks/get until the task leaves working.
func pollUntil(t *testing.T, s *Server, c *Caller, id string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		res := result(t, taskOp(t, s, c, "tasks/get", id))
		if res["status"] != "working" {
			return res
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("task %s still working", id)
	return nil
}

// Over HTTP the task answers at once, its work goes on after that request has ended, and tasks/get then returns what
// the call would have returned.
func TestTaskOutlivesItsRequestAndCompletes(t *testing.T) {
	s, lt := eraServer(t)
	alice := agentTok("t_a", "alice", identity.Developer)
	srv := httptest.NewServer(s.HTTP(func(*http.Request) Caller { return *alice }))
	defer srv.Close()
	post := func(method string, params map[string]any) map[string]any {
		body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": with26(params, true)})
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second) // a call that blocks (no task made) fails here
		defer cancel()
		r, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/mcp", bytes.NewReader(body))
		r.Header.Set("Accept", "application/json, text/event-stream")
		r.Header.Set("MCP-Protocol-Version", "2026-07-28")
		r.Header.Set("Mcp-Method", method)
		for _, k := range []string{"name", "taskId"} {
			if v, ok := params[k].(string); ok {
				r.Header.Set("Mcp-Name", v)
			}
		}
		resp, err := srv.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		var m map[string]any
		if resp.StatusCode != 200 || json.Unmarshal(b, &m) != nil || resp.Header.Get("Mcp-Session-Id") != "" {
			t.Fatalf("%s: %d %s", method, resp.StatusCode, b)
		}
		return result(t, m)
	}
	created := post("tools/call", map[string]any{"name": "session_run", "arguments": map[string]any{}})
	id, _ := created["taskId"].(string)
	if created["resultType"] != "task" || created["status"] != "working" || created["pollIntervalMs"] != 5000.0 {
		t.Fatalf("created %v", created)
	}
	<-lt.started
	time.Sleep(50 * time.Millisecond) // the request that started it is over; its context has ended
	if got := post("tasks/get", map[string]any{"taskId": id}); got["status"] != "working" || got["resultType"] != "complete" || got["result"] != nil {
		t.Fatalf("while working: %v", got)
	}
	close(lt.release)
	if err := <-lt.ended; err != nil {
		t.Fatalf("the task's work was stopped with its request: %v", err)
	}
	var done map[string]any
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if done = post("tasks/get", map[string]any{"taskId": id}); done["status"] != "working" {
			break
		}
	}
	inner, _ := done["result"].(map[string]any)
	if done["status"] != "completed" || done["resultType"] != "complete" || inner["resultType"] != "complete" {
		t.Fatalf("completed task %v", done)
	}
	if txt, isErr := toolText(t, map[string]any{"result": inner}); isErr || txt != "built for claude-code" {
		t.Fatalf("task result %q %v", txt, isErr)
	}
	// the answer stays readable for the keep time, from tasks/get again
	if again := post("tasks/get", map[string]any{"taskId": id}); again["status"] != "completed" {
		t.Fatalf("second read %v", again)
	}
}

// A tool's own error completes the task with isError, as in a request; a call that broke off fails it with the
// JSON-RPC error.
func TestTaskToolErrorCompletesAndPanicFails(t *testing.T) {
	s, _ := eraServer(t)
	alice := agentTok("t_a", "alice", identity.Developer)
	res := pollUntil(t, s, alice, startTaskCall(t, s, alice, "session_test")["taskId"].(string))
	inner, _ := res["result"].(map[string]any)
	if txt, isErr := toolText(t, map[string]any{"result": inner}); res["status"] != "completed" || !isErr || txt != "no shared test scheme" {
		t.Fatalf("tool error: %v", res)
	}
	res = pollUntil(t, s, alice, startTaskCall(t, s, alice, "state_save")["taskId"].(string))
	failure, _ := res["error"].(map[string]any)
	if res["status"] != "failed" || failure["code"] != -32603.0 || res["result"] != nil || res["statusMessage"] == nil {
		t.Fatalf("panicking tool: %v", res)
	}
	// the server is still there
	if txt, _ := toolText(t, call(t, s, alice, "tools/call", with26(map[string]any{"name": "whoami"}, true))); txt != "claude-code" {
		t.Fatal(txt)
	}
}

// Finished tasks are kept for a bounded time; after it, the id is unknown.
func TestTaskExpires(t *testing.T) {
	s, lt := eraServer(t)
	alice := agentTok("t_a", "alice", identity.Developer)
	created := startTaskCall(t, s, alice, "session_run")
	if created["ttlMs"].(float64) < float64(defaultTaskKeep.Milliseconds()) {
		t.Fatalf("ttl %v", created["ttlMs"])
	}
	close(lt.release)
	id := created["taskId"].(string)
	if res := pollUntil(t, s, alice, id); res["status"] != "completed" {
		t.Fatal(res)
	}
	s.tasks.mu.Lock()
	s.tasks.keep = 40 * time.Millisecond // shortened only now, so the poll above has no time window to hit
	s.tasks.mu.Unlock()
	time.Sleep(80 * time.Millisecond)
	if code, _ := rpcErr(t, taskOp(t, s, alice, "tasks/get", id)); code != -32602 {
		t.Fatalf("an expired task: %v", code)
	}
}

// A full table makes room only from the caller's own finished tasks: tasks are cheap to make (a session_wait for a
// made-up session ends at once), and one token must not push another's unread result out.
func TestTaskTableKeepsOthersResults(t *testing.T) {
	kept, total := maxCallerKept, maxTasks
	t.Cleanup(func() { maxCallerKept, maxTasks = kept, total })
	maxCallerKept, maxTasks = 3, 5
	s, _ := eraServer(t)
	bob := agentTok("t_b", "bob", identity.Developer)
	alice := agentTok("t_a", "alice", identity.Developer)
	finished := func(c *Caller) string {
		id := startTaskCall(t, s, c, "session_test")["taskId"].(string)
		pollUntil(t, s, c, id)
		return id
	}
	bobs := finished(bob)
	var alices []string
	for i := 0; i < 8; i++ { // past alice's own bound (3); the table (5) still has room
		alices = append(alices, finished(alice))
	}
	if res := result(t, taskOp(t, s, bob, "tasks/get", bobs)); res["status"] != "completed" {
		t.Fatalf("bob's result after alice's tasks: %v", res)
	}
	for i, id := range alices {
		_, gone := taskOp(t, s, alice, "tasks/get", id)["error"]
		if gone != (i < len(alices)-3) {
			t.Fatalf("alice's task %d: gone %v, want only her 3 newest kept", i, gone)
		}
	}
	// carol's task fills the table; dave has none to give up, so his call runs in its request
	finished(agentTok("t_c", "carol", identity.Developer))
	dave := agentTok("t_d", "dave", identity.Developer)
	if res := result(t, call(t, s, dave, "tools/call", with26(map[string]any{"name": "session_test"}, true))); res["resultType"] != "complete" {
		t.Fatalf("a call when none of the caller's tasks can give way: %v", res)
	}
	if res := result(t, taskOp(t, s, bob, "tasks/get", bobs)); res["status"] != "completed" {
		t.Fatalf("bob's result after a full table: %v", res)
	}
}

// Only the principal that started a task reads or cancels it: anyone else, in the organization or not, gets exactly
// what an unknown id gets.
func TestTaskOfAnotherPrincipalIsNotFound(t *testing.T) {
	s, lt := eraServer(t)
	alice := agentTok("t_a", "alice", identity.Developer)
	bob := agentTok("t_b", "bob", identity.Admin)
	eve := agentTok("t_e", "eve", identity.Admin)
	eve.P.Org, eve.P.Token.Org = "o2", "o2"
	aliceViewer := agentTok("t_a", "alice", identity.Viewer) // the same token after its role was lowered
	id := startTaskCall(t, s, alice, "session_run")["taskId"].(string)
	unknown, _ := json.Marshal(taskOp(t, s, alice, "tasks/get", "0123456789abcdef0123456789abcdef")["error"])
	for _, c := range []*Caller{bob, eve, aliceViewer} {
		for _, m := range []string{"tasks/get", "tasks/cancel", "tasks/update"} {
			got, _ := json.Marshal(taskOp(t, s, c, m, id)["error"])
			if !bytes.Equal(got, unknown) {
				t.Fatalf("%s %s on alice's task: %s, want %s", c.P.Token.Label, m, got, unknown)
			}
		}
	}
	if res := result(t, taskOp(t, s, alice, "tasks/get", id)); res["status"] != "working" {
		t.Fatalf("others' cancel reached alice's task: %v", res)
	}
	close(lt.release)
	pollUntil(t, s, alice, id)
}

// tasks/cancel acknowledges, ends the work's context and leaves the task cancelled; tasks/update is acknowledged
// (Graftdeck's tasks never ask for input).
func TestTaskCancel(t *testing.T) {
	s, lt := eraServer(t)
	alice := agentTok("t_a", "alice", identity.Developer)
	id := startTaskCall(t, s, alice, "session_run")["taskId"].(string)
	<-lt.started
	for _, m := range []string{"tasks/update", "tasks/cancel"} {
		if res := result(t, taskOp(t, s, alice, m, id)); len(res) != 2 || res["resultType"] != "complete" { // resultType and _meta
			t.Fatalf("%s: %v", m, res)
		}
	}
	select {
	case err := <-lt.ended:
		if err == nil {
			t.Fatal("the work was not cancelled")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the cancelled work kept running")
	}
	time.Sleep(20 * time.Millisecond) // the work returning must not turn a cancelled task into a completed one
	if res := result(t, taskOp(t, s, alice, "tasks/get", id)); res["status"] != "cancelled" || res["result"] != nil {
		t.Fatalf("after cancel: %v", res)
	}
}

// A client that does not declare the extension, and calls of tools that are not long, are answered in the request;
// past a principal's limit of working tasks a long call runs in its request too.
func TestCallsThatDoNotBecomeTasks(t *testing.T) {
	s, lt := eraServer(t)
	alice := agentTok("t_a", "alice", identity.Developer)
	res := result(t, call(t, s, alice, "tools/call", with26(map[string]any{"name": "session_test"}, false)))
	if res["resultType"] != "complete" || res["taskId"] != nil {
		t.Fatalf("without the extension: %v", res)
	}
	if res := result(t, call(t, s, alice, "tools/call", with26(map[string]any{"name": "whoami"}, true))); res["resultType"] != "complete" {
		t.Fatalf("a short tool: %v", res)
	}
	// a viewer may not call session_run: the answer is the refusal, at once, not a task
	viewer := agentTok("t_v", "v", identity.Viewer)
	if txt, isErr := toolText(t, call(t, s, viewer, "tools/call", with26(map[string]any{"name": "session_run"}, true))); !isErr || txt == "" {
		t.Fatalf("a forbidden tool: %q", txt)
	}
	// an initialize-era client never gets a task, whatever it sends
	if res := result(t, call(t, s, alice, "tools/call", map[string]any{"name": "session_test"})); res["taskId"] != nil {
		t.Fatalf("initialize era: %v", res)
	}
	for i := 0; i < maxCallerTasks; i++ {
		startTaskCall(t, s, alice, "session_run")
		<-lt.started
	}
	done := make(chan map[string]any)
	go func() { done <- call(t, s, alice, "tools/call", with26(map[string]any{"name": "session_run"}, true)) }()
	<-lt.started // decided while all of alice's tasks still work
	close(lt.release)
	if res := result(t, <-done); res["resultType"] != "complete" || res["taskId"] != nil {
		t.Fatalf("past the limit: %v", res)
	}
}

// The names that become tasks are Graftdeck's long tools; a renamed tool must not silently stop being one.
func TestTaskToolsAreRegistered(t *testing.T) {
	s, _, _ := newServer(t)
	tools := toolNames(t, s, local("x"))
	for name := range taskTools {
		if _, ok := tools[name]; !ok {
			t.Errorf("task tool %s is not registered", name)
		}
	}
}
