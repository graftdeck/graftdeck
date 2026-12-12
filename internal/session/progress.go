package session

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/store"
)

// Step is one stage of opening a simulator and running an app in it, for the screen that shows a person where things
// stand: the device starting, the project being copied, the build, the install and the launch.
type Step struct {
	ID    string `json:"id"`    // device | copy | build | install | launch
	State string `json:"state"` // todo | now | done | failed | skipped
	MS    int64  `json:"ms"`    // how long it took; for the step in progress, how long it has been going
	Note  string `json:"note"`  // what a person should know: why it failed, what it waits for
}

// Step ids and states.
const (
	StepDevice, StepCopy, StepBuild, StepInstall, StepLaunch = "device", "copy", "build", "install", "launch"
	StepTodo, StepNow, StepDone, StepFailed, StepSkipped     = "todo", "now", "done", "failed", "skipped"
)

// StatAutoRun marks a session opened with "run it as soon as the device is up": its build, install and launch are
// expected from the start, not only once a run begins.
const StatAutoRun = "autorun"

// Progress reads a session's steps from its events. An empty simulator has only the device step; a session with a
// project also has copy, and build, install and launch once a run was asked for. While someone works on the session
// (it is being opened, or a run holds its operation lock) the first step not done yet is the one in progress.
func (m *Manager) Progress(id string) ([]Step, error) {
	s, err := m.Store.Get(id)
	if err != nil {
		return nil, err
	}
	ev, err := m.events(id)
	if err != nil {
		return nil, err
	}
	op, since := m.runningOp(id)
	var runSince time.Time
	if op == "run" {
		runSince = since
	}
	return progress(s, ev, s.State == store.Preparing || op == "run", runSince, time.Now()), nil
}

// runningOp reads which operation holds the session's lock (store.Begin writes "<op> (pid N) since <time>" next to
// it, in whichever process runs it: the panel's job or an agent's call). A note left by a process that died is not
// an operation.
func (m *Manager) runningOp(id string) (op string, since time.Time) {
	b, err := os.ReadFile(filepath.Join(m.Store.Dir(id), ".op.lock.info"))
	if err != nil {
		return "", time.Time{}
	}
	var pid int
	var at string
	if n, _ := fmt.Sscanf(strings.TrimSpace(string(b)), "%s (pid %d) since %s", &op, &pid, &at); n != 3 {
		return "", time.Time{}
	}
	host, _ := os.Hostname()
	if store.WorkerGone(fmt.Sprintf("%s:%d", host, pid)) {
		return "", time.Time{}
	}
	since, _ = time.Parse(time.RFC3339, at)
	return op, since
}

// progress derives the steps: busy says someone works on the session now; runSince is when a running run began
// (zero: none), so the steps of an earlier run do not show as this one's.
func progress(s *store.Session, ev []Entry, busy bool, runSince, now time.Time) []Step {
	st := map[string]*Step{}
	for _, id := range []string{StepDevice, StepCopy, StepBuild, StepInstall, StepLaunch} {
		st[id] = &Step{ID: id, State: StepTodo}
	}
	set := func(id, state string, ms int64, note string) { st[id].State, st[id].MS, st[id].Note = state, ms, note }
	ok := func(e Entry) bool { return e.OK == nil || *e.OK }
	field := func(e Entry, k string) string {
		if v, found := e.Fields[k]; found && v != nil {
			return fmt.Sprint(v)
		}
		return ""
	}
	flag := func(e Entry, k string) bool { b, _ := e.Fields[k].(bool); return b }
	runAsked, _ := s.Stats[StatAutoRun].(bool)
	last := s.Created // when the step in progress began: the last thing that happened
	for _, e := range ev {
		run := false // an event of a run (not of opening the device)
		switch e.Event {
		case "device.created":
			set(StepDevice, StepNow, 0, "")
		case "device.booted":
			set(StepDevice, StepDone, e.MS, "")
		case "session.failed":
			switch field(e, "step") {
			case "create", "boot":
				set(StepDevice, StepFailed, st[StepDevice].MS, short(field(e, "err")))
			case "sync":
				set(StepCopy, StepFailed, st[StepCopy].MS, short(field(e, "err")))
			}
		case "project.synced":
			// a copy after a build, install or launch begins a new run: its steps start over
			if st[StepBuild].State != StepTodo || st[StepInstall].State != StepTodo || st[StepLaunch].State != StepTodo {
				for _, id := range []string{StepBuild, StepInstall, StepLaunch} {
					set(id, StepTodo, 0, "")
				}
			}
			if ok(e) {
				set(StepCopy, StepDone, e.MS, "")
			} else {
				set(StepCopy, StepFailed, e.MS, short(field(e, "err")))
			}
		case "build.start":
			run = true
			set(StepBuild, StepNow, 0, "")
		case "build.end":
			run = true
			switch {
			case flag(e, "prebuilt"):
				set(StepBuild, StepSkipped, 0, "")
			case ok(e):
				set(StepBuild, StepDone, e.MS, "")
			case field(e, "first_error") != "": // the log's first error says why; the engine's error says where
				set(StepBuild, StepFailed, e.MS, short(field(e, "first_error")))
			default:
				set(StepBuild, StepFailed, e.MS, short(field(e, "err")))
			}
		case "app.install":
			run = true
			switch {
			case flag(e, "skipped"):
				set(StepInstall, StepSkipped, 0, "")
			case ok(e):
				set(StepInstall, StepDone, e.MS, "")
			default:
				set(StepInstall, StepFailed, e.MS, short(field(e, "err")))
			}
		case "app.launch":
			run = true
			switch {
			case ok(e):
				set(StepLaunch, StepDone, e.MS, "")
			case flag(e, "crashed"):
				set(StepLaunch, StepFailed, e.MS, "The app closed right after it opened: "+field(e, "reason"))
			default:
				set(StepLaunch, StepFailed, e.MS, short(field(e, "err")))
			}
		default:
			continue
		}
		runAsked = runAsked || run
		if !e.Time.IsZero() {
			last = e.Time
		}
	}
	// a run that is going on now: what an earlier run left is not its progress
	if !runSince.IsZero() {
		runAsked = true
		stale := true
		for _, e := range ev {
			switch e.Event {
			case "project.synced", "build.start", "build.end", "app.install", "app.launch":
				if !e.Time.Before(runSince) {
					stale = false
				}
			}
		}
		if stale && s.Project != "" && st[StepDevice].State == StepDone {
			for _, id := range []string{StepCopy, StepBuild, StepInstall, StepLaunch} {
				set(id, StepTodo, 0, "")
			}
			last = runSince
		}
	}
	if s.State == store.Lost && st[StepDevice].State == StepDone {
		set(StepDevice, StepFailed, st[StepDevice].MS, "The device stopped under the session.")
	}
	ids := []string{StepDevice}
	if s.Project != "" {
		ids = append(ids, StepCopy)
		if runAsked {
			ids = append(ids, StepBuild, StepInstall, StepLaunch)
		}
	}
	out := make([]Step, 0, len(ids))
	for _, id := range ids {
		out = append(out, *st[id])
	}
	// while a job works on the session, the first step not done yet is the one in progress
	working := busy && (s.State == store.Preparing || s.State == store.Ready)
	for i := range out {
		switch out[i].State {
		case StepNow:
			if !working { // its job ended without saying how (the panel stopped meanwhile)
				out[i].State = StepTodo
				continue
			}
		case StepTodo:
			if !working {
				continue
			}
			out[i].State = StepNow
		case StepFailed:
			return out // nothing after a failed step is in progress
		default:
			continue
		}
		if d := now.Sub(last); d > 0 {
			out[i].MS = d.Milliseconds()
		}
		break
	}
	return out
}

// short keeps the first line of an error, cut to a sentence a card can show.
func short(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return s
}
