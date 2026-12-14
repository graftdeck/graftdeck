package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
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

// A session id that cannot be one is answered at once in the request, quoted only as far as an id can be long: no
// task keeps an error that quotes the megabytes a viewer sent. A well-formed id still becomes a task.
func TestTaskNotMadeForAnInvalidSessionID(t *testing.T) {
	s, _, _ := newServer(t)
	viewer := agentTok("t_v", "v", identity.Viewer)
	wait := func(id string) map[string]any {
		return call(t, s, viewer, "tools/call", with26(map[string]any{"name": "session_wait", "arguments": map[string]any{"session": id}}, true))
	}
	r := wait("../" + strings.Repeat("x", 1<<20))
	txt, isErr := toolText(t, r)
	if res := result(t, r); res["resultType"] != "complete" || !isErr || !strings.HasPrefix(txt, "no session ") || len(txt) > 200 {
		t.Fatalf("session_wait of a 1 MiB id: %v, %d bytes %.80q", res["resultType"], len(txt), txt)
	}
	s.tasks.mu.Lock()
	n := len(s.tasks.tasks)
	s.tasks.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d tasks kept for an invalid session id", n)
	}
	if res := result(t, wait("20261214-000000-0123456789abcdef01234567")); res["resultType"] != "task" {
		t.Fatalf("a well-formed id: %v", res)
	}
	// the task's work runs on after this call: let it end before the next test changes the package's limits
	waitTasksDone(t, s)
}

// waitTasksDone waits until every task of s has returned (the race detector saw a task outlive its test).
func waitTasksDone(t *testing.T, s *Server) {
	t.Helper()
	s.tasks.mu.Lock()
	var done []chan struct{}
	for _, tk := range s.tasks.tasks {
		done = append(done, tk.done)
	}
	s.tasks.mu.Unlock()
	for _, d := range done {
		select {
		case <-d:
		case <-time.After(10 * time.Second):
			t.Fatal("a task did not end")
		}
	}
}

// Finished answers are bounded in bytes as they are in number: a caller's oldest give way to its newest, an answer
// past the caller's bound is kept as a short error, and when all tasks together are full a caller with nothing of
// its own to give up gets that short error too, while the others' answers stay.
func TestTaskAnswersAreBoundedInBytes(t *testing.T) {
	callerBytes, total := maxCallerBytes, maxTaskBytes
	t.Cleanup(func() { maxCallerBytes, maxTaskBytes = callerBytes, total })
	maxCallerBytes, maxTaskBytes = 4096, 10000
	s, _ := eraServer(t)
	s.Add(Tool{Name: "session_wait", ReadOnly: true, Schema: Object(map[string]any{}), Run: func(_ context.Context, _ Caller, a map[string]any) ([]Content, error) {
		return nil, errors.New(strings.Repeat("x", Int(a, "n", 0))) // as a tool error that quotes its argument
	}})
	finished := func(c *Caller, n int) (string, map[string]any) {
		r := call(t, s, c, "tools/call", with26(map[string]any{"name": "session_wait", "arguments": map[string]any{"n": n}}, true))
		id, _ := result(t, r)["taskId"].(string)
		if id == "" {
			t.Fatalf("no task: %v", r)
		}
		return id, pollUntil(t, s, c, id)
	}
	text := func(res map[string]any) string {
		inner, _ := res["result"].(map[string]any)
		txt, _ := toolText(t, map[string]any{"result": inner})
		return txt
	}
	gone := func(c *Caller, id string) bool { _, e := taskOp(t, s, c, "tasks/get", id)["error"]; return e }
	alice := agentTok("t_a", "alice", identity.Viewer)
	if _, res := finished(alice, 8000); res["status"] != "completed" || !strings.Contains(text(res), "was 8") ||
		!strings.Contains(text(res), "more than Graftdeck keeps for a task") {
		t.Fatalf("an answer past the caller's bound: %v %.80q", res["status"], text(res))
	}
	var alices []string
	for i := 0; i < 3; i++ {
		id, res := finished(alice, 1500)
		if text(res) != strings.Repeat("x", 1500) {
			t.Fatalf("alice's answer %d: %.80q", i, text(res))
		}
		alices = append(alices, id)
	}
	if !gone(alice, alices[0]) || gone(alice, alices[1]) || gone(alice, alices[2]) {
		t.Fatal("past alice's bytes, not exactly her oldest answer gave way")
	}
	bob, carol, dave := agentTok("t_b", "bob", identity.Viewer), agentTok("t_c", "carol", identity.Viewer), agentTok("t_d", "dave", identity.Viewer)
	bobs, _ := finished(bob, 1500)
	finished(bob, 1500)
	finished(carol, 1500)
	if _, res := finished(dave, 2500); !strings.Contains(text(res), "more than Graftdeck keeps for a task") {
		t.Fatalf("dave's answer past the bound of all tasks: %.80q", text(res))
	}
	if gone(bob, bobs) || gone(alice, alices[1]) {
		t.Fatal("dave's answer pushed out another principal's")
	}
	s.tasks.mu.Lock()
	defer s.tasks.mu.Unlock()
	sum := 0
	for _, x := range s.tasks.tasks {
		sum += x.size
	}
	if sum != s.tasks.bytes || sum > maxTaskBytes {
		t.Fatalf("kept %d bytes, counted %d (bound %d)", sum, s.tasks.bytes, maxTaskBytes)
	}
}

// A task's work stops once the credential that started it no longer holds (the panel's Caller.Holds: a revoked token,
// a user disabled or lowered), asked again while it works; Holds reaches the task through the HTTP transport.
func TestTaskStopsWhenItsCredentialNoLongerHolds(t *testing.T) {
	s, lt := eraServer(t)
	logged := logTo(s)
	s.tasks.recheck = 10 * time.Millisecond
	var holds atomic.Bool
	holds.Store(true)
	alice := *agentTok("t_a", "alice", identity.Developer)
	alice.Holds = holds.Load
	h := s.HTTP(func(*http.Request) Caller { return alice })
	_, m := post26(t, h, "tools/call", with26(map[string]any{"name": "session_run", "arguments": map[string]any{}}, true), nil)
	id, _ := result(t, m)["taskId"].(string)
	<-lt.started
	select {
	case err := <-lt.ended:
		t.Fatalf("the work stopped while its credential held: %v", err)
	case <-time.After(60 * time.Millisecond): // several rechecks
	}
	holds.Store(false)
	select {
	case err := <-lt.ended:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the work ended with %v, want its context cancelled", err)
		}
	case <-time.After(2 * time.Second):
		close(lt.release)
		t.Fatal("the work went on after its credential stopped holding")
	}
	_, m = post26(t, h, "tasks/get", with26(map[string]any{"taskId": id}, true), nil)
	if res := result(t, m); res["status"] != "cancelled" || !strings.Contains(fmt.Sprint(res["statusMessage"]), "credential") {
		t.Fatalf("after the credential lapsed: %v", res)
	}
	if !strings.Contains(logged.String(), "task stopped: its credential no longer holds") {
		t.Fatalf("not in the log:\n%s", logged.String())
	}
}

// A token's expiry is its task's deadline; an MCP sign-in's access token is renewed by refresh, so only its grant's
// end is.
func TestTaskWorkEndsWithItsToken(t *testing.T) {
	s, lt := eraServer(t)
	soon := time.Now().Add(100 * time.Millisecond)
	alice := agentTok("t_a", "alice", identity.Developer)
	alice.P.Token.Expires = &soon
	startTaskCall(t, s, alice, "session_run")
	<-lt.started
	select {
	case err := <-lt.ended:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("the work ended with %v, want its token's deadline", err)
		}
	case <-time.After(2 * time.Second):
		close(lt.release)
		t.Fatal("the work went on past its token's expiry")
	}
	access, grant := time.Now().Add(50*time.Millisecond), time.Now().Add(time.Hour)
	bob := &Caller{Transport: "test", DefaultOrg: "o1", P: identity.Principal{Kind: "token", Org: "o1", Role: identity.Developer, Via: "oauth",
		User: &identity.User{ID: "u_b"}, Token: &identity.Token{ID: "t_b", Kind: identity.Personal, Org: "o1", User: "u_b", Label: "Claude Code",
			Client: "client-1", Expires: &access, RefreshExpires: &grant}}}
	startTaskCall(t, s, bob, "session_run")
	<-lt.started
	select {
	case err := <-lt.ended:
		t.Fatalf("a sign-in's work ended with its access token: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	close(lt.release)
	if err := <-lt.ended; err != nil {
		t.Fatal(err)
	}
	waitTasksDone(t, s) // the task records its answer after the work returns: let it before the next test's limits
}

// When the byte budget is exhausted, an oversized task's fallback error must still obey both the global and per-caller
// byte caps: evicting only the caller's own older answers if that makes room, or recording the task as failed with no
// stored result bytes when the global cap leaves no room for the fallback either.
func TestTaskFallbackRespectsByteLimits(t *testing.T) {
	callerBytes, total := maxCallerBytes, maxTaskBytes
	t.Cleanup(func() { maxCallerBytes, maxTaskBytes = callerBytes, total })

	// Case 1: global cap nearly full from alice; bob's oversized answer and its fallback both exceed remaining room.
	maxCallerBytes, maxTaskBytes = 4000, 3800
	s, _ := eraServer(t)
	t.Cleanup(func() { waitTasksDone(t, s) }) // runs before the limits are put back
	s.Add(Tool{Name: "session_wait", ReadOnly: true, Schema: Object(map[string]any{}), Run: func(_ context.Context, _ Caller, a map[string]any) ([]Content, error) {
		return nil, errors.New(strings.Repeat("x", Int(a, "n", 0)))
	}})
	finished := func(srv *Server, c *Caller, n int) (string, map[string]any) {
		r := call(t, srv, c, "tools/call", with26(map[string]any{"name": "session_wait", "arguments": map[string]any{"n": n}}, true))
		id, _ := result(t, r)["taskId"].(string)
		if id == "" {
			t.Fatalf("no task: %v", r)
		}
		return id, pollUntil(t, srv, c, id)
	}
	alice := agentTok("t_a", "alice", identity.Viewer)
	bob := agentTok("t_b", "bob", identity.Viewer)
	a1, _ := finished(s, alice, 1700)
	a2, _ := finished(s, alice, 1700)
	_, bRes := finished(s, bob, 1000)
	failure, _ := bRes["error"].(map[string]any)
	if bRes["status"] != "failed" || bRes["result"] != nil || failure["code"] != -32603.0 ||
		!strings.Contains(fmt.Sprint(bRes["statusMessage"]), "more than Graftdeck keeps for a task") {
		t.Fatalf("bob's fallback when global cap is exhausted: %v", bRes)
	}
	for _, id := range []string{a1, a2} {
		if res := result(t, taskOp(t, s, alice, "tasks/get", id)); res["status"] != "completed" {
			t.Fatalf("alice's task %s was evicted: %v", id, res)
		}
	}
	s.tasks.mu.Lock()
	sum := 0
	for _, x := range s.tasks.tasks {
		sum += x.size
	}
	counted := s.tasks.bytes
	s.tasks.mu.Unlock()
	if sum != counted || sum > maxTaskBytes {
		t.Fatalf("global cap exceeded: kept %d bytes, counted %d (bound %d)", sum, counted, maxTaskBytes)
	}
	waitTasksDone(t, s)

	// Case 2: per-caller cap nearly full from carol; carol's oversized answer evicts her old answer to fit the fallback.
	maxCallerBytes, maxTaskBytes = 2000, 10000
	s2, _ := eraServer(t)
	s2.Add(Tool{Name: "session_wait", ReadOnly: true, Schema: Object(map[string]any{}), Run: func(_ context.Context, _ Caller, a map[string]any) ([]Content, error) {
		return nil, errors.New(strings.Repeat("x", Int(a, "n", 0)))
	}})
	carol := agentTok("t_c", "carol", identity.Viewer)
	c1, _ := finished(s2, carol, 1700)
	_, cRes := finished(s2, carol, 5000)
	if cRes["status"] != "completed" {
		t.Fatalf("carol's fallback should fit after evicting her older answer: %v", cRes)
	}
	if _, gone := taskOp(t, s2, carol, "tasks/get", c1)["error"]; !gone {
		t.Fatalf("carol's older answer was not evicted to keep her fallback within maxCallerBytes")
	}
	s2.tasks.mu.Lock()
	carolBytes := 0
	for _, x := range s2.tasks.tasks {
		carolBytes += x.size
	}
	s2Counted := s2.tasks.bytes
	s2.tasks.mu.Unlock()
	if carolBytes != s2Counted || carolBytes > maxCallerBytes {
		t.Fatalf("caller cap exceeded: kept %d bytes, counted %d (bound %d)", carolBytes, s2Counted, maxCallerBytes)
	}
	waitTasksDone(t, s2)
}

// When a task's work stops because its credential expired or was revoked, its context carries the credential cause and
// tasks/get reports cancellation due to the credential rather than a tool's build-timeout error; a plain maxRun
// timeout still completes with the tool's result.
func TestTaskCredentialExpiryAndRevocationReportCauseNotBuildTimeout(t *testing.T) {
	newTestServer := func(t *testing.T) (*Server, chan struct{}, chan error) {
		t.Helper()
		s, _ := eraServer(t)
		started := make(chan struct{}, 8)
		causes := make(chan error, 8)
		s.Add(Tool{Name: "session_test", Schema: Object(map[string]any{}), Run: func(ctx context.Context, _ Caller, _ map[string]any) ([]Content, error) {
			started <- struct{}{}
			<-ctx.Done()
			causes <- context.Cause(ctx)
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return nil, fmt.Errorf("test did not finish within its build deadline (session.timeouts.build): %w", ctx.Err())
			}
			return nil, ctx.Err()
		}})
		return s, started, causes
	}

	// Token expiry: context cause is errTaskCredentialExpired and task ends cancelled naming the credential.
	s, started, causes := newTestServer(t)
	logged := logTo(s)
	soon := time.Now().Add(80 * time.Millisecond)
	alice := agentTok("t_a", "alice", identity.Developer)
	alice.P.Token.Expires = &soon
	id := startTaskCall(t, s, alice, "session_test")["taskId"].(string)
	<-started
	select {
	case cause := <-causes:
		if !errors.Is(cause, errTaskCredentialExpired) {
			t.Fatalf("token expiry cause = %v, want %v", cause, errTaskCredentialExpired)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("task did not end on token expiry")
	}
	res := pollUntil(t, s, alice, id)
	waitTasksDone(t, s)
	msg := fmt.Sprint(res["statusMessage"])
	if res["status"] != "cancelled" || res["result"] != nil || !strings.Contains(msg, "credential") || !strings.Contains(msg, "expired") ||
		strings.Contains(msg, "session.timeouts.build") {
		t.Fatalf("expired task state = %v, want cancelled with credential expiry", res)
	}
	if !strings.Contains(logged.String(), "task stopped: its credential expired") {
		t.Fatalf("expiry not logged:\n%s", logged.String())
	}

	// Credential revocation via watch: context cause is errTaskCredentialRevoked.
	s2, started2, causes2 := newTestServer(t)
	s2.tasks.recheck = 10 * time.Millisecond
	var holds atomic.Bool
	holds.Store(true)
	bob := *agentTok("t_b", "bob", identity.Developer)
	bob.Holds = holds.Load
	id2 := startTaskCall(t, s2, &bob, "session_test")["taskId"].(string)
	<-started2
	holds.Store(false)
	select {
	case cause := <-causes2:
		if !errors.Is(cause, errTaskCredentialRevoked) {
			t.Fatalf("revocation cause = %v, want %v", cause, errTaskCredentialRevoked)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("task did not end on credential revocation")
	}
	res2 := pollUntil(t, s2, &bob, id2)
	waitTasksDone(t, s2)
	if res2["status"] != "cancelled" || res2["result"] != nil || !strings.Contains(fmt.Sprint(res2["statusMessage"]), "credential") {
		t.Fatalf("revoked task state = %v, want cancelled with credential message", res2)
	}

	// Ordinary maxRun deadline without credential expiry still completes with the tool's own timeout error.
	s3, started3, causes3 := newTestServer(t)
	s3.tasks.maxRun = 80 * time.Millisecond
	carol := agentTok("t_c", "carol", identity.Developer)
	id3 := startTaskCall(t, s3, carol, "session_test")["taskId"].(string)
	<-started3
	select {
	case cause := <-causes3:
		if !errors.Is(cause, context.DeadlineExceeded) {
			t.Fatalf("maxRun cause = %v, want context.DeadlineExceeded", cause)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("task did not end on maxRun")
	}
	res3 := pollUntil(t, s3, carol, id3)
	waitTasksDone(t, s3)
	inner, _ := res3["result"].(map[string]any)
	txt, isErr := toolText(t, map[string]any{"result": inner})
	if res3["status"] != "completed" || !isErr || !strings.Contains(txt, "session.timeouts.build") {
		t.Fatalf("maxRun task state = %v (txt=%q, isErr=%v)", res3, txt, isErr)
	}
}
