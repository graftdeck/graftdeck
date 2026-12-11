package panel

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"sync"
	"time"

	"graftdeck/internal/logx"
)

// A job is a long action started from the panel (open a session, build and run, close, start a device). The request
// answers at once with the job; the page follows it in /api/jobs and in the session's timeline.
type job struct {
	ID      string     `json:"id"`
	Kind    string     `json:"kind"`
	Session string     `json:"session_id,omitempty"`
	Title   string     `json:"title"`
	State   string     `json:"state"` // running | done | failed
	Started time.Time  `json:"started"`
	Ended   *time.Time `json:"ended,omitempty"`
	Err     string     `json:"error,omitempty"`
	Result  any        `json:"result,omitempty"`
}

type jobs struct {
	mu   sync.Mutex
	n    int
	list []*job
}

// start runs fn in the background under its own deadline; at most 200 finished jobs are kept.
func (j *jobs) start(kind, sessionID, title string, limit time.Duration, fn func(ctx context.Context, jb *job) (any, error)) *job {
	j.mu.Lock()
	j.n++
	jb := &job{ID: fmt.Sprintf("j%d-%d", time.Now().Unix(), j.n), Kind: kind, Session: sessionID, Title: title, State: "running", Started: time.Now().UTC()}
	j.list = append(j.list, jb)
	if len(j.list) > 200 {
		j.list = j.list[len(j.list)-200:]
	}
	j.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		defer cancel()
		res, err := fn(ctx, jb)
		j.mu.Lock()
		defer j.mu.Unlock()
		now := time.Now().UTC()
		jb.Ended, jb.Result = &now, res
		if err != nil {
			jb.State, jb.Err = "failed", err.Error()
			logx.For("panel").Warn("job failed", "event", "panel.job", "kind", kind, "session_id", jb.Session, "err", err.Error(), logx.Since(jb.Started))
		} else {
			jb.State = "done"
			logx.For("panel").Info("job done", "event", "panel.job", "kind", kind, "session_id", jb.Session, logx.Since(jb.Started))
		}
	}()
	return jb
}

func (j *jobs) snapshot(sessionID string) []job {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := []job{}
	for _, x := range j.list {
		if sessionID == "" || x.Session == sessionID {
			out = append(out, *x)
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
