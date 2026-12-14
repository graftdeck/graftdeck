package panel

import (
	"context"
	"io"
	"net/http"
	"time"

	"github.com/graftdeck/graftdeck/internal/admin"
)

type job = admin.Job

type jobs struct{ admin.Jobs }

func (j *jobs) start(kind, sessionID, title string, limit time.Duration, fn func(context.Context, *job) (any, error)) job {
	return j.Start(kind, sessionID, title, limit, fn)
}

func (j *jobs) get(id string) (job, bool)       { return j.Get(id) }
func (j *jobs) output(jb *job) io.Writer        { return j.Output(jb) }
func (j *jobs) snapshot(sessionID string) []job { return j.Snapshot(sessionID) }

func (s *Server) listJobs(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, s.visibleJobs(r, s.jobs.snapshot(r.URL.Query().Get("session"))))
}

func (s *Server) visibleJobs(r *http.Request, all []job) []job {
	return s.adminService().VisibleJobs(principalOf(r), all)
}
