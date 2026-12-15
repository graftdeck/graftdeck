package mcp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"github.com/graftdeck/graftdeck/internal/store"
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
	// Bytes of finished tasks' answers kept, one principal's and in all, on the same terms. An answer is small (a
	// build's first errors and log tail, a test run's counts and failures), but a tool's error can quote an argument
	// the caller made as long as its request (32 MiB on /mcp), and every answer stays in memory for keep: one that
	// does not fit is kept as a short error instead.
	maxCallerBytes = 16 << 20
	maxTaskBytes   = 128 << 20
)

const (
	// The defaults of taskStore's durations.
	defaultTaskKeep   = time.Hour
	defaultTaskPoll   = 5 * time.Second
	defaultTaskMaxRun = 3 * time.Hour
	// as often as the panel's live streams recheck theirs (config.DefaultStreamRecheck)
	defaultTaskRecheck = 30 * time.Second
)

// taskStore keeps tasks in memory: a restart forgets them, and tasks/get then says the task is not found, which the
// spec allows for a task the server no longer has (tasks.md "Error Handling").
type taskStore struct {
	mu    sync.Mutex
	tasks map[string]*task
	bytes int // the size of the answers in tasks
	// keep: how long a finished task's answer stays readable. poll: the polling interval suggested to clients.
	// maxRun: the longest a task's work may run (a run's own steps end long before: build 45 min, install 20 min).
	// recheck: how often a working task asks whether its caller's credential still holds (Caller.Holds).
	// Zero: the defaults; tests shorten them.
	keep, poll, maxRun, recheck time.Duration
}

// Cancellation causes for a task's context: credential expiry and revocation are reported as such, never as a
// tool's own build timeout.
var (
	errTaskCredentialExpired = errors.New("stopped: the credential that started it expired")
	errTaskCredentialRevoked = errors.New("stopped: the credential that started it was revoked or expired, or lost its rights")
)

type task struct {
	id, owner, tool string
	created         time.Time
	updated, ended  time.Time // ended: when it became completed, failed or cancelled (zero while working)
	status, message string
	result          json.RawMessage // completed: the tools/call result
	size            int             // len(result), counted in taskStore.bytes
	failure         *rpcError       // failed: the JSON-RPC error
	cancel          context.CancelCauseFunc
	done            chan struct{} // closed when the work has returned
}

func (ts *taskStore) durations() (keep, poll, maxRun, recheck time.Duration) {
	keep, poll, maxRun, recheck = ts.keep, ts.poll, ts.maxRun, ts.recheck
	if keep <= 0 {
		keep = defaultTaskKeep
	}
	if poll <= 0 {
		poll = defaultTaskPoll
	}
	if maxRun <= 0 {
		maxRun = defaultTaskMaxRun
	}
	if recheck <= 0 {
		recheck = defaultTaskRecheck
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
	keep, _, _, _ := ts.durations()
	for _, t := range ts.tasks {
		if !t.ended.IsZero() && now.Sub(t.ended) > keep {
			t.cancel(nil) // a cancelled task's work may still be ending
			ts.drop(t)
		}
	}
}

// drop removes a task from the table. Called with ts.mu held.
func (ts *taskStore) drop(t *task) {
	delete(ts.tasks, t.id)
	ts.bytes -= t.size
}

// startTask starts a long call as a task when the caller may make it and there is room; nil: the call runs in its
// request. The work runs on a context of its own: the request's ends with the request (and carries its progress
// stream), while the task goes on until it ends, is cancelled with tasks/cancel, runs past maxRun, or its caller's
// credential lapses: its expiry is the work's deadline too, and a revoked one stops it (watch).
func (s *Server) startTask(ctx context.Context, c Caller, name string, args map[string]any) map[string]any {
	if !taskTools[name] {
		return nil
	}
	// A session id that cannot be one fails at once, in the request: a task would only keep the error that quotes it.
	if v, ok := args["session"]; ok {
		if id, _ := v.(string); !store.ValidID(id) {
			return nil
		}
	}
	if _, ok := s.find(ctx, c, name); !ok { // an unknown or forbidden tool answers at once, in the request
		return nil
	}
	ts := &s.tasks
	_, _, maxRun, _ := ts.durations()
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
		ts.drop(oldest)
	}
	b := make([]byte, 16) // task ids must not be guessable (tasks.md "Security Considerations")
	_, _ = rand.Read(b)
	t := &task{id: hex.EncodeToString(b), owner: owner, tool: name, created: now, updated: now, status: "working",
		message: name + " is running; tasks/get returns its result when it ends", done: make(chan struct{})}
	deadline := now.Add(maxRun)
	var deadlineCause error
	if end := c.P.Lapses(); !end.IsZero() && end.Before(deadline) {
		deadline = end
		deadlineCause = errTaskCredentialExpired
	}
	dlCtx, dlCancel := context.WithDeadlineCause(withProgressSink(context.WithoutCancel(ctx), nil), deadline, deadlineCause)
	work, cancel := context.WithCancelCause(dlCtx)
	t.cancel = func(cause error) {
		cancel(cause)
		dlCancel()
	}
	ts.tasks[t.id] = t
	s.log.Info("tool started as a task", "event", "mcp.task", "tool", name, "client", c.Client, "agent", c.Name(), "org", c.P.Org, "transport", c.Transport)
	go func() {
		defer close(t.done)
		defer t.cancel(nil)
		result, failure := s.runTask(work, c, name, args)
		cause := context.Cause(work)
		if ts.finish(t, result, failure, cause, s.tooLarge) && errors.Is(cause, errTaskCredentialExpired) {
			s.log.Warn("task stopped: its credential expired", "event", "mcp.task", "tool", name, "agent", c.Name(), "org", c.P.Org, "transport", c.Transport)
		}
	}()
	if c.Holds != nil {
		go s.watch(t, work, c)
	}
	return ts.view(t, now)
}

// watch stops a task once its caller's credential no longer holds (revoked, expired, its user disabled or its role
// lowered), asking every recheck: the work must not go on with rights its caller has lost, and the lost credential
// could not cancel it any more. It ends with the work.
func (s *Server) watch(t *task, work context.Context, c Caller) {
	_, _, _, every := s.tasks.durations()
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-work.Done():
			return
		case <-tick.C:
		}
		if c.Holds() {
			continue
		}
		// The line is written before the stop takes effect, so whoever sees the work end also finds it in the log.
		s.tasks.mu.Lock()
		if t.ended.IsZero() {
			s.log.Warn("task stopped: its credential no longer holds", "event", "mcp.task", "tool", t.tool, "agent", c.Name(), "org", c.P.Org, "transport", c.Transport)
			t.stop(time.Now(), errTaskCredentialRevoked.Error(), errTaskCredentialRevoked)
		}
		s.tasks.mu.Unlock()
		return
	}
}

// stop ends a working task as cancelled, cooperatively (tasks.md "Task Cancellation"): the work's context ends now,
// and a test run stops and keeps what it had, as when a request's caller goes away. False when it had already ended.
// Called with the store's mu held.
func (t *task) stop(now time.Time, message string, cause error) bool {
	if !t.ended.IsZero() {
		return false
	}
	t.status, t.message, t.updated, t.ended = "cancelled", message, now, now
	t.cancel(cause)
	return true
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

func tooLargeMessage(name string, size int) string {
	return fmt.Sprintf("the answer of %s was %d bytes, more than Graftdeck keeps for a task; session_get lists the session's logs and test results, and session_log reads them", name, size)
}

// tooLarge stands for an answer larger than a task may keep.
func (s *Server) tooLarge(msg string) json.RawMessage {
	b, _ := json.Marshal(s.decorate(map[string]any{"isError": true, "content": []Content{Text(msg)}}, "complete"))
	return b
}

// finish records the work's end; false when the task had already ended (cancelled meanwhile). A failure's message is
// Graftdeck's own (runTask or an oversized fallback that does not fit either), so only results count in bytes.
func (ts *taskStore) finish(t *task, result json.RawMessage, failure *rpcError, cause error, tooLarge func(msg string) json.RawMessage) bool {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if !t.ended.IsZero() {
		return false // cancelled meanwhile: a terminal status never changes
	}
	now := time.Now()
	t.updated, t.ended = now, now
	if errors.Is(cause, errTaskCredentialExpired) || errors.Is(cause, errTaskCredentialRevoked) {
		t.status, t.message = "cancelled", cause.Error()
		return true
	}
	if failure != nil {
		t.status, t.message, t.failure = "failed", failure.Message, failure
		return true
	}
	if !ts.room(t, len(result)) {
		msg := tooLargeMessage(t.tool, len(result))
		fallback := tooLarge(msg)
		if !ts.room(t, len(fallback)) {
			t.status, t.message, t.failure = "failed", msg, &rpcError{Code: codeInternal, Message: msg}
			return true
		}
		result = fallback
	}
	t.status, t.message, t.result, t.size = "completed", "", result, len(result)
	ts.bytes += t.size
	return true
}

// room makes room for size bytes of t's answer within the byte bounds: only its owner's oldest answers give way,
// never another principal's (as for the counts). False, with nothing removed, when even all of them would not do.
// Called with ts.mu held.
func (ts *taskStore) room(t *task, size int) bool {
	var own []*task
	ownBytes := 0
	for _, x := range ts.tasks {
		if x.owner == t.owner && x.size > 0 {
			own = append(own, x)
			ownBytes += x.size
		}
	}
	if size > maxCallerBytes || ts.bytes-ownBytes+size > maxTaskBytes {
		return false
	}
	slices.SortFunc(own, func(a, b *task) int { return a.ended.Compare(b.ended) })
	for _, x := range own {
		if ownBytes+size <= maxCallerBytes && ts.bytes+size <= maxTaskBytes {
			break
		}
		ownBytes -= x.size
		ts.drop(x)
	}
	return true
}

// view is the task as tasks/get shows it. ttlMs counts from its creation (tasks.md): while it works the end is not
// known, so the TTL grows with it, and a finished task is kept for keep after it ended.
func (ts *taskStore) view(t *task, now time.Time) map[string]any {
	keep, poll, _, _ := ts.durations()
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
func (s *Server) taskRequest(c Caller, req request, validatedID string, hasValidated bool) (map[string]any, *rpcError) {
	taskID := validatedID
	if !hasValidated {
		id, ok, problem := mirroredValue(req.Params, "taskId")
		if problem != "" {
			return nil, &rpcError{Code: codeInvalidParams, Message: "invalid params: " + problem}
		}
		if ok {
			taskID = id
		}
	}
	if taskID == "" {
		return nil, &rpcError{Code: codeInvalidParams, Message: "invalid params: taskId is required"}
	}
	ts := &s.tasks
	now := time.Now()
	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.sweep(now)
	t := ts.tasks[taskID]
	if t == nil || t.owner != c.key() {
		return nil, &rpcError{Code: codeInvalidParams, Message: "Failed to retrieve task: task not found or expired"}
	}
	switch req.Method {
	case "tasks/get":
		return ts.view(t, now), nil
	case "tasks/cancel":
		if t.stop(now, "cancelled by the client", nil) {
			s.log.Info("task cancelled", "event", "mcp.task", "tool", t.tool, "agent", c.Name(), "org", c.P.Org, "transport", c.Transport)
		}
	}
	// tasks/update: Graftdeck's tasks never ask for input, so no key is outstanding and responses are ignored
	// (tasks.md "Task Update Requests"); the answer is the empty acknowledgement.
	return map[string]any{}, nil
}
