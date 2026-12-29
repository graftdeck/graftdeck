package admin

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/logx"
)

// A Job tracks a long action started from the panel or MCP. The request returns the job
// immediately and callers can follow its state and output.
type Job struct {
	ID        string     `json:"id"`
	Kind      string     `json:"kind"`
	Session   string     `json:"session_id,omitempty"`
	Title     string     `json:"title"`
	State     string     `json:"state"` // running | done | failed
	Started   time.Time  `json:"started"`
	Ended     *time.Time `json:"ended,omitempty"`
	Err       string     `json:"error,omitempty"`
	Result    any        `json:"result,omitempty"`
	Log       []string   `json:"log,omitempty"` // the last lines a long job wrote (downloads, installs)
	partial   string
	completed chan struct{}
}

// Done closes when the job finishes.
func (j Job) Done() <-chan struct{} { return j.completed }

const jobLogLines = 400

// jobWriter collects a job's output, one entry per line (progress bars that redraw with \r keep only their last state).
type jobWriter struct {
	j  *Jobs
	jb *Job
}

func (w jobWriter) Write(p []byte) (int, error) {
	w.j.mu.Lock()
	defer w.j.mu.Unlock()
	s := w.jb.partial + string(p)
	lines := strings.Split(s, "\n")
	w.jb.partial = lines[len(lines)-1]
	for _, l := range lines[:len(lines)-1] {
		if k := strings.LastIndex(strings.TrimRight(l, "\r"), "\r"); k >= 0 { // a redrawn progress line: its last state
			l = l[k+1:]
		}
		if l = strings.TrimRight(l, "\r"); strings.TrimSpace(l) != "" {
			w.jb.Log = append(w.jb.Log, l)
		}
	}
	if len(w.jb.Log) > jobLogLines {
		w.jb.Log = w.jb.Log[len(w.jb.Log)-jobLogLines:]
	}
	return len(p), nil
}

// output is where a job writes what a person should see.
func (j *Jobs) Output(jb *Job) io.Writer { return jobWriter{j: j, jb: jb} }

// Show gives a running job a result to be read while it works. The result locks itself: it is read (as JSON) at any time.
func (j *Jobs) Show(jb *Job, result any) {
	j.mu.Lock()
	defer j.mu.Unlock()
	jb.Result = result
}

// get returns a copy of one job.
func (j *Jobs) Get(id string) (Job, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, x := range j.list {
		if x.ID == id {
			c := *x
			c.Log = append([]string(nil), x.Log...)
			return c, true
		}
	}
	return Job{}, false
}

type Jobs struct {
	mu   sync.Mutex
	n    int
	list []*Job
}

// start runs fn in the background under its own deadline; at most 200 finished jobs are kept. It returns a copy of
// the job as it starts (the running job changes under the lock only).
func (j *Jobs) Start(kind, sessionID, title string, limit time.Duration, fn func(ctx context.Context, jb *Job) (any, error)) Job {
	j.mu.Lock()
	j.n++
	jb := &Job{ID: fmt.Sprintf("j%d-%d", time.Now().Unix(), j.n), Kind: kind, Session: sessionID, Title: title, State: "running", Started: time.Now().UTC(), completed: make(chan struct{})}
	j.list = append(j.list, jb)
	j.trim()
	first := *jb
	j.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		defer cancel()
		res, err := fn(ctx, jb)
		j.mu.Lock()
		defer j.mu.Unlock()
		now := time.Now().UTC()
		jb.Ended, jb.Result = &now, res
		defer close(jb.completed)
		if err != nil {
			jb.State, jb.Err = "failed", err.Error()
			logx.For("panel").Warn("job failed", "event", "panel.job", "kind", kind, "session_id", jb.Session, "err", err.Error(), logx.Since(jb.Started))
		} else {
			jb.State = "done"
			logx.For("panel").Info("job done", "event", "panel.job", "kind", kind, "session_id", jb.Session, logx.Since(jb.Started))
		}
	}()
	return first
}

// maxFinishedJobs is how many finished jobs are kept. A running job is never dropped: an agent that starts many jobs
// (a review found that repeated previews could push a running install out of the list) must not hide one still going.
const maxFinishedJobs = 200

// trim drops the oldest finished jobs beyond maxFinishedJobs. Callers hold j.mu.
func (j *Jobs) trim() {
	finished := 0
	for _, x := range j.list {
		if x.State != "running" {
			finished++
		}
	}
	if finished <= maxFinishedJobs {
		return
	}
	drop := finished - maxFinishedJobs
	kept := j.list[:0]
	for _, x := range j.list {
		if drop > 0 && x.State != "running" {
			drop--
			continue
		}
		kept = append(kept, x)
	}
	j.list = kept
}

func (j *Jobs) Snapshot(sessionID string) []Job {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := []Job{}
	for _, x := range j.list {
		if sessionID == "" || x.Session == sessionID {
			c := *x
			if x.Kind == "test" || x.Kind == "together" {
				c.Result = nil // the Tests pane reads the latest saved result separately; a joint run's is in /api/jobs/{jid}
			}
			if n := len(x.Log); n > 0 { // the list carries the last line only; /api/jobs/{jid} has them all
				c.Log = []string{x.Log[n-1]}
			}
			out = append(out, c)
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Started.After(out[b].Started) })
	return out
}

// visibleJobs keeps the jobs of sessions the caller may see (jobs without a session: instance admins only).
func (s *Service) VisibleJobs(p identity.Principal, all []Job) []Job {
	out := []Job{}
	for _, j := range all {
		if j.Session == "" {
			if p.InstanceAdmin {
				out = append(out, j)
			}
			continue
		}
		if x, err := s.Manager.Store.Get(j.Session); err == nil && p.CanSession(s.sessionOrg(x.Org), x.Owner, false) {
			out = append(out, j)
		}
	}
	return out
}

// jobDetail is one job with its whole log, for whoever may see it.
func (s *Service) JobDetail(r Request) Result {
	jb, ok := s.Jobs.Get(r.PathValue("jid"))
	if !ok || len(s.VisibleJobs(r.Principal, []Job{jb})) == 0 {
		return problem(http.StatusNotFound, "no such job")
	}
	if r.Query.Get("wait") == "1" && jb.State == "running" && jb.completed != nil {
		delay := s.Refresh
		if delay <= 0 {
			delay = config.Dur(config.Default().Panel.Refresh)
		}
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-r.Context.Done():
			return Result{}
		case <-timer.C:
		case <-jb.completed:
		}
		if latest, ok := s.Jobs.Get(jb.ID); ok {
			jb = latest
		}
		// Seen again after the wait: a caller who lost the session (or its organization) meanwhile gets nothing.
		if len(s.VisibleJobs(r.Principal, []Job{jb})) == 0 {
			return problem(http.StatusNotFound, "no such job")
		}
	}
	return success(jb)
}
