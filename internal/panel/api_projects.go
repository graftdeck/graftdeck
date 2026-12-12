package panel

import (
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"graftdeck/internal/config"
	"graftdeck/internal/identity"
	"graftdeck/internal/projects"
)

// Uploads: a browser or an agent sends a file in chunks (resumable, like tus): POST /api/uploads {name, size} gives
// an id; PUT /api/uploads/{uid} with "Upload-Offset: <bytes already sent>" appends a chunk; GET tells where to resume.

const maxChunk = 64 << 20

func (s *Server) startUpload(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r)
	var req struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
	}
	if err := decode(r, &req); err != nil {
		badRequest(w, "body: "+err.Error())
		return
	}
	u, err := s.Uploads.Start(p.Org, p.Subject(), req.Name, req.Size)
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	writeJSON(w, map[string]any{"upload": u, "url": "/api/uploads/" + u.ID, "chunk": maxChunk})
}

// ownUpload reads an upload of the caller's organization that the caller started (admins: any of the organization):
// only they may send its chunks. Running a finished upload is open to the whole organization (resolveApp).
func (s *Server) ownUpload(r *http.Request) (projects.Upload, error) {
	p := principalOf(r)
	u, owner, err := s.Uploads.Status(p.Org, r.PathValue("uid"))
	if err != nil {
		return u, err
	}
	if owner != p.Subject() && !p.Can(identity.PermManage) {
		return u, errors.New("this upload is someone else's")
	}
	return u, nil
}

func (s *Server) uploadState(w http.ResponseWriter, r *http.Request) {
	u, err := s.ownUpload(r)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	w.Header().Set("Upload-Offset", strconv.FormatInt(u.Received, 10))
	writeJSON(w, u)
}

func (s *Server) uploadChunk(w http.ResponseWriter, r *http.Request) {
	current, err := s.ownUpload(r)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	if current.ID != r.PathValue("uid") {
		w.Header().Set("Upload-Offset", strconv.FormatInt(current.Received, 10))
		writeJSON(w, current)
		return
	}
	off, err := strconv.ParseInt(r.Header.Get("Upload-Offset"), 10, 64)
	if err != nil {
		badRequest(w, "Upload-Offset header is required (bytes already sent)")
		return
	}
	p := principalOf(r)
	u, err := s.appendChunk(w, r, s.Uploads, p.Org, off)
	var eo projects.ErrOffset
	if errors.As(err, &eo) {
		w.Header().Set("Upload-Offset", strconv.FormatInt(eo.Want, 10))
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	if u.Done && u.ID == r.PathValue("uid") {
		s.uploadFinished(r, p, u)
	}
	w.Header().Set("Upload-Offset", strconv.FormatInt(u.Received, 10))
	writeJSON(w, u)
}

// appPlatform is an advisory preview. Opening a session still validates and resolves the source itself.
func (s *Server) appPlatform(w http.ResponseWriter, r *http.Request) {
	var src projects.Source
	if err := decode(r, &src); err != nil {
		badRequest(w, "body: "+err.Error())
		return
	}
	org := principalOf(r).Org
	var platform string
	switch {
	case src.Upload != "" && s.Uploads != nil:
		if u, _, err := s.Uploads.Status(org, src.Upload); err == nil && u.Done {
			if u, err = s.Uploads.Inspect(org, u.ID); err == nil && u.Info != nil {
				platform = u.Info.Platform
			}
		}
	case src.Git != "":
		if _, x, err := s.Uploads.Resolve(r.Context(), s.CheckoutsDir, org, src, s.projectPath); err == nil && x != nil {
			platform = x.Platform
			x.RemoveCheckout()
		}
	case src.Project != "":
		if dir, err := s.projectPath(src.Project); err == nil {
			if x, err := projects.Recognize(dir); err == nil {
				platform = x.Platform
			}
		}
	}
	writeJSON(w, map[string]string{"platform": platform})
}

// appSources says which sources the Run dialog offers here.
func (s *Server) appSources(projectsAvail bool) []map[string]string {
	out := []map[string]string{{"id": "upload", "label": "Upload", "hint": "a project as .zip, a built .app (zipped), .ipa or .apk"}}
	if _, err := exec.LookPath("git"); err == nil {
		out = append(out, map[string]string{"id": "git", "label": "Git repository", "hint": "an https address, public or with a token in it"})
	}
	if projectsAvail {
		out = append(out, map[string]string{"id": "server", "label": "On the server", "hint": "a folder already on this machine"})
	}
	return out
}

// pruneUploads removes uploads and git checkouts older than KeepUploads that no live session uses.
func (s *Server) pruneUploads() int {
	if s.KeepUploads <= 0 {
		return 0
	}
	inUse := map[string]bool{}
	if l, err := s.Manager.Store.List(true); err == nil {
		for _, x := range l {
			if x.Project != "" {
				inUse[x.Project] = true
			}
		}
	}
	n := 0
	if s.Uploads != nil && s.Uploads.Root != "" {
		n += s.Uploads.PruneUnused(s.KeepUploads, func(p string) bool { return used(p, inUse) })
	}
	if s.CheckoutsDir == "" {
		return n
	}
	orgs, _ := os.ReadDir(s.CheckoutsDir)
	for _, o := range orgs {
		ents, _ := os.ReadDir(filepath.Join(s.CheckoutsDir, o.Name()))
		for _, e := range ents {
			p := filepath.Join(s.CheckoutsDir, o.Name(), e.Name())
			fi, err := e.Info()
			if err == nil && time.Since(fi.ModTime()) >= s.KeepUploads && !used(p, inUse) && os.RemoveAll(p) == nil {
				n++
			}
		}
	}
	return n
}

// used: a live session's project is this folder or inside it.
func used(dir string, inUse map[string]bool) bool {
	for p := range inUse {
		if p == dir || strings.HasPrefix(p, dir+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

type chunkReader struct {
	body       io.Reader
	controller *http.ResponseController
	idle       time.Duration
	deadline   time.Time
}

func (r *chunkReader) Read(p []byte) (int, error) {
	if r.deadline.IsZero() {
		r.deadline = time.Now().Add(r.idle)
		if err := r.controller.SetReadDeadline(r.deadline); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return 0, err
		}
	}
	n, err := r.body.Read(p)
	if n > 0 {
		r.deadline = time.Time{}
	}
	return n, err
}

func (s *Server) appendChunk(w http.ResponseWriter, r *http.Request, uploads *projects.Store, org string, off int64) (projects.Upload, error) {
	idle := s.ChunkIdle
	if idle <= 0 {
		idle = config.Dur(config.DefaultChunkIdle)
	}
	ctl := http.NewResponseController(w)
	defer ctl.SetReadDeadline(time.Time{})
	body := &chunkReader{body: http.MaxBytesReader(w, r.Body, maxChunk), controller: ctl, idle: idle}
	return uploads.AppendContext(r.Context(), org, r.PathValue("uid"), off, body)
}
