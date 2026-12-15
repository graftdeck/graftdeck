package panel

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"path"
	"strconv"

	"github.com/graftdeck/graftdeck/internal/session"
)

const maestroTestJob = "Run Maestro flow"

func (s *Server) runTest(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var options session.TestOptions
	if err := decode(r, &options); err != nil {
		badRequest(w, "body: "+err.Error())
		return
	}
	who := actor(r)
	title := "Run tests"
	if options.Flow != "" {
		title = maestroTestJob
	}
	job := s.jobs.start("test", id, title, s.Manager.TestTimeout(), func(ctx context.Context, j *job) (any, error) {
		return s.Manager.Test(ctx, who, id, options, s.jobs.output(j))
	})
	writeJSONStatus(w, http.StatusAccepted, job)
}

func (s *Server) testResult(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	result, err := s.Manager.LatestTest(id)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		fail(w, err)
		return
	}
	var latest *job
	for j := range s.testJobs(id) {
		if detail, ok := s.jobs.get(j.ID); ok {
			detail.Result = nil // this endpoint serves the durable summary beside the job
			latest = &detail
		}
		break
	}
	writeJSON(w, map[string]any{"result": result, "job": latest})
}

func (s *Server) testJobs(id string) func(func(job) bool) {
	return func(yield func(job) bool) {
		for _, j := range s.jobs.snapshot(id) {
			if j.Kind == "test" && !yield(j) {
				return
			}
		}
	}
}

func (s *Server) testArtifact(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("file")
	f, err := s.Manager.TestArtifact(r.PathValue("id"), r.PathValue("run"), name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	switch path.Ext(name) {
	case ".png":
		w.Header().Set("Content-Type", "image/png")
	case ".jpeg":
		w.Header().Set("Content-Type", "image/jpeg")
	case ".mp4":
		w.Header().Set("Content-Type", "video/mp4")
	case ".xml":
		w.Header().Set("Content-Type", "application/xml")
		w.Header().Set("Content-Disposition", "attachment; filename="+strconv.Quote(name))
	case ".json":
		w.Header().Set("Content-Type", "application/json")
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	http.ServeContent(w, r, name, info.ModTime(), f)
}
