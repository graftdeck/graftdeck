package mcp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"runtime/debug"
	"sync"
	"time"
)

// A 2026-07-28 client that declares the tasks extension (io.modelcontextprotocol/tasks in its request's
// clientCapabilities) gets a long tool call back at once as a task: the work goes on without the request, and the
// client polls tasks/get until the result is there. Spec: modelcontextprotocol/ext-tasks
// specification/2026-07-28/tasks.md. The server alone decides which calls become tasks; a client that did not
// declare the extension on the request never gets one.

const tasksExtension = "io.modelcontextprotocol/tasks"

// taskTools are the calls that become tasks: those that block for minutes (a build, install and launch; a test run;
// a device's boot; copying a saved state). Every other call answers in its request as before.
var taskTools = map[string]bool{"session_run": true, "session_test": true, "session_wait": true, "state_save": true}

// maxCallerTasks: one principal's tasks still working. A task outlives its request, so a client could otherwise
// start builds without end; past this, a call runs in its request as before (and stops when that closes).
const maxCallerTasks = 8

// Bounds of the table (variables for tests): tasks one principal keeps, working or finished, and tasks in all. A new
// task only ever pushes out its own principal's oldest finished one, so no token can flush another's unread results
// (a task is made before the tool checks its arguments, so finished tasks are cheap to make); when the caller has
// none to give up, the call runs in its request.
var (
	maxCallerKept = 32
	maxTasks      = 1000
)

const (
	// The defaults of taskStore's durations.
	defaultTaskKeep   = time.Hour
	defaultTaskPoll   = 5 * time.Second
	defaultTaskMaxRun = 3 * time.Hour
)

// taskStore keeps tasks in memory: a restart forgets them, and tasks/get then says the task is not found, which the
// spec allows for a task the server no longer has (tasks.md "Error Handling").
type taskStore struct {
	mu    sync.Mutex
	tasks map[string]*task
	// keep: how long a finished task's answer stays readable. poll: the polling interval suggested to clients.
	// maxRun: the longest a task's work may run (a run's own steps end long before: build 45 min, install 20 min).
	// Zero: the defaults; tests shorten them.
	keep, poll, maxRun time.Duration
}

type task struct {
	id, owner, tool string
	created         time.Time
	updated, ended  time.Time // ended: when it became completed, failed or cancelled (zero while working)
	status, message string
	result          json.RawMessage // completed: the tools/call result
	failure         *rpcError       // failed: the JSON-RPC error
	cancel          context.CancelFunc
	done            chan struct{} // closed when the work has returned
}

func (ts *taskStore) durations() (keep, poll, maxRun time.Duration) {
	keep, poll, maxRun = ts.keep, ts.poll, ts.maxRun
	if keep <= 0 {
		keep = defaultTaskKeep
	}
	if poll <= 0 {
		poll = defaultTaskPoll
	}
	if maxRun <= 0 {
		maxRun = defaultTaskMaxRun
	}
	return
}

func (t *task) working() bool {
	select {
	case <-t.done:
		return false
	default:
		return true
	}
}

// sweep drops tasks kept past their time. Called with ts.mu held.
func (ts *taskStore) sweep(now time.Time) {
	keep, _, _ := ts.durations()
	for id, t := range ts.tasks {
		if !t.ended.IsZero() && now.Sub(t.ended) > keep {
			t.cancel() // a cancelled task's work may still be ending
			delete(ts.tasks, id)
		}
	}
}

// startTask starts a long call as a task when the caller may make it and there is room; nil: the call runs in its
// request. The work runs on a context of its own: the request's ends with the request (and carries its progress
// stream), while the task goes on until it ends, is cancelled with tasks/cancel, or runs past maxRun.
func (s *Server) startTask(ctx context.Context, c Caller, name string, args map[string]any) map[string]any {
	if !taskTools[name] {
		return nil
	}
	if _, ok := s.find(ctx, c, name); !ok { // an unknown or forbidden tool answers at once, in the request
		return nil
	}
	ts := &s.tasks
	_, _, maxRun := ts.durations()
	now := time.Now()
	owner := c.key()
	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.sweep(now)
	if ts.tasks == nil {
		ts.tasks = map[string]*task{}
	}
	kept, working := 0, 0
	var oldest *task // the caller's oldest finished task
	for _, t := range ts.tasks {
		if t.owner != owner {
			continue
		}
		kept++
		if t.working() {
			working++
		} else if oldest == nil || t.ended.Before(oldest.ended) {
			oldest = t
		}
	}
	if working >= maxCallerTasks {
		return nil
	}
	if kept >= maxCallerKept || len(ts.tasks) >= maxTasks {
		if oldest == nil {
			return nil
		}
		delete(ts.tasks, oldest.id)
	}
	b := make([]byte, 16) // task ids must not be guessable (tasks.md "Security Considerations")
	_, _ = rand.Read(b)
	t := &task{id: hex.EncodeToString(b), owner: owner, tool: name, created: now, updated: now, status: "working",
		message: name + " is running; tasks/get returns its result when it ends", done: make(chan struct{})}
	var work context.Context
	work, t.cancel = context.WithTimeout(withProgressSink(context.WithoutCancel(ctx), nil), maxRun)
	ts.tasks[t.id] = t
	s.log.Info("tool started as a task", "event", "mcp.task", "tool", name, "client", c.Client, "agent", c.Name(), "org", c.P.Org, "transport", c.Transport)
	go func() {
		defer close(t.done)
		defer t.cancel()
		result, failure := s.runTask(work, c, name, args)
		ts.finish(t, result, failure)
	}()
	return ts.view(t, now)
}

// runTask runs the call. A tool's error is a completed task whose result has isError, as in a request; only a call
// that broke off (a panic, which in a request net/http would have contained) fails the task with a JSON-RPC error
// (tasks.md "Task Execution Errors").
func (s *Server) runTask(ctx context.Context, c Caller, name string, args map[string]any) (result json.RawMessage, failure *rpcError) {
	defer func() {
		if r := recover(); r != nil {
			s.log.Error("task stopped by a panic", "event", "mcp.task", "tool", name, "agent", c.Name(), "org", c.P.Org,
				"panic", fmt.Sprint(r), "stack", string(debug.Stack()))
			result, failure = nil, &rpcError{Code: codeInternal, Message: "internal error: " + name + " stopped unexpectedly (Graftdeck's log has the details)"}
		}
	}()
	b, err := json.Marshal(s.decorate(s.call(ctx, c, name, args), "complete"))
	if err != nil {
		return nil, &rpcError{Code: codeInternal, Message: "internal error: the result of " + name + " could not be encoded"}
	}
	return b, nil
}

func (ts *taskStore) finish(t *task, result json.RawMessage, failure *rpcError) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if !t.ended.IsZero() {
		return // cancelled meanwhile: a terminal status never changes
	}
	now := time.Now()
	t.updated, t.ended = now, now
	if failure != nil {
		t.status, t.message, t.failure = "failed", failure.Message, failure
		return
	}
	t.status, t.message, t.result = "completed", "", result
}

// view is the task as tasks/get shows it. ttlMs counts from its creation (tasks.md): while it works the end is not
// known, so the TTL grows with it, and a finished task is kept for keep after it ended.
func (ts *taskStore) view(t *task, now time.Time) map[string]any {
	keep, poll, _ := ts.durations()
	end := now
	if !t.ended.IsZero() {
		end = t.ended
	}
	stamp := func(at time.Time) string { return at.UTC().Format("2006-01-02T15:04:05.000Z") }
	v := map[string]any{"taskId": t.id, "status": t.status, "createdAt": stamp(t.created), "lastUpdatedAt": stamp(t.updated),
		"ttlMs": (end.Sub(t.created) + keep).Milliseconds(), "pollIntervalMs": poll.Milliseconds()}
	if t.message != "" {
		v["statusMessage"] = t.message
	}
	switch t.status {
	case "completed":
		v["result"] = t.result
	case "failed":
		v["error"] = t.failure
	}
	return v
}

// taskRequest answers tasks/get, tasks/update and tasks/cancel. A task is only ever found by the principal that
// started it, with the rights it had then (Caller.key: kind, subject, organization, role): for anyone else, and after
// it expired, the answer is the same as for an id that never existed, so ids of others' tasks are not revealed.
func (s *Server) taskRequest(c Caller, req request) (map[string]any, *rpcError) {
	var p struct {
		TaskID string `json:"taskId"`
	}
	if json.Unmarshal(req.Params, &p) != nil || p.TaskID == "" {
		return nil, &rpcError{Code: codeInvalidParams, Message: "invalid params: taskId is required"}
	}
	ts := &s.tasks
	now := time.Now()
	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.sweep(now)
	t := ts.tasks[p.TaskID]
	if t == nil || t.owner != c.key() {
		return nil, &rpcError{Code: codeInvalidParams, Message: "Failed to retrieve task: task not found or expired"}
	}
	switch req.Method {
	case "tasks/get":
		return ts.view(t, now), nil
	case "tasks/cancel":
		// Cooperative (tasks.md "Task Cancellation"): the work's context ends now and the task is cancelled; a test
		// run stops and keeps what it had, as when a request's caller goes away.
		if t.ended.IsZero() {
			t.status, t.message, t.updated, t.ended = "cancelled", "cancelled by the client", now, now
			t.cancel()
			s.log.Info("task cancelled", "event", "mcp.task", "tool", t.tool, "agent", c.Name(), "org", c.P.Org, "transport", c.Transport)
		}
	}
	// tasks/update: Graftdeck's tasks never ask for input, so no key is outstanding and responses are ignored
	// (tasks.md "Task Update Requests"); the answer is the empty acknowledgement.
	return map[string]any{}, nil
}
