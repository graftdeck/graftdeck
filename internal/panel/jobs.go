package panel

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
	"github.com/graftdeck/graftdeck/internal/logx"
)

// A job is a long action started from the panel (open a session, build and run, close, start a device). The request
// answers at once with the job; the page follows it in /api/jobs and in the session's timeline.
type job struct {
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

const jobLogLines = 400

// jobWriter collects a job's output, one entry per line (progress bars that redraw with \r keep only their last state).
type jobWriter struct {
	j  *jobs
	jb *job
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
func (j *jobs) output(jb *job) io.Writer { return jobWriter{j: j, jb: jb} }

// get returns a copy of one job.
func (j *jobs) get(id string) (job, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, x := range j.list {
		if x.ID == id {
			c := *x
			c.Log = append([]string(nil), x.Log...)
			return c, true
		}
	}
	return job{}, false
}

type jobs struct {
	mu   sync.Mutex
	n    int
	list []*job
}

// start runs fn in the background under its own deadline; at most 200 finished jobs are kept. It returns a copy of
// the job as it starts (the running job changes under the lock only).
func (j *jobs) start(kind, sessionID, title string, limit time.Duration, fn func(ctx context.Context, jb *job) (any, error)) job {
	j.mu.Lock()
	j.n++
	jb := &job{ID: fmt.Sprintf("j%d-%d", time.Now().Unix(), j.n), Kind: kind, Session: sessionID, Title: title, State: "running", Started: time.Now().UTC(), completed: make(chan struct{})}
	j.list = append(j.list, jb)
	if len(j.list) > 200 {
		j.list = j.list[len(j.list)-200:]
	}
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

func (j *jobs) snapshot(sessionID string) []job {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := []job{}
	for _, x := range j.list {
		if sessionID == "" || x.Session == sessionID {
			c := *x
			if x.Kind == "test" {
				c.Result = nil // the Tests pane reads the latest saved result separately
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

func (j *jobs) setSession(jb *job, id string) {
	j.mu.Lock()
	jb.Session = id
	j.mu.Unlock()
}

func (s *Server) listJobs(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, s.visibleJobs(r, s.jobs.snapshot(r.URL.Query().Get("session"))))
}

// visibleJobs keeps the jobs of sessions the caller may see (jobs without a session: instance admins only).
func (s *Server) visibleJobs(r *http.Request, all []job) []job {
	p := principalOf(r)
	out := []job{}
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
func (s *Server) jobDetail(w http.ResponseWriter, r *http.Request) {
	jb, ok := s.jobs.get(r.PathValue("jid"))
	if !ok || len(s.visibleJobs(r, []job{jb})) == 0 {
		writeError(w, http.StatusNotFound, "no such job")
		return
	}
	if r.URL.Query().Get("wait") == "1" && jb.State == "running" && jb.completed != nil {
		delay := s.Refresh
		if delay <= 0 {
			delay = config.Dur(config.Default().Panel.Refresh)
		}
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-r.Context().Done():
			return
		case <-timer.C:
		case <-jb.completed:
		}
		if latest, ok := s.jobs.get(jb.ID); ok {
			jb = latest
		}
	}
	writeJSON(w, jb)
}
