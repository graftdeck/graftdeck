package panel

import (
	"context"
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
	u, err := s.Uploads.Get(p.Org, r.PathValue("uid"))
	if err != nil {
		return u, err
	}
	if u.Owner != p.Subject() && !p.Can(identity.PermManage) {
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
	if _, err := s.ownUpload(r); err != nil {
		writeError(w, http.StatusNotFound, err.Error())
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
	if u.Done {
		s.uploadFinished(r, p, u)
	}
	w.Header().Set("Upload-Offset", strconv.FormatInt(u.Received, 10))
	writeJSON(w, u)
}

// resolveApp turns a source into a project folder for the session, and the built app in it if it is one. An upload
// is its organization's: any member who may open sessions runs it.
func (s *Server) resolveApp(ctx context.Context, p identity.Principal, src projects.Source) (string, *projects.Unpacked, error) {
	return s.Uploads.Resolve(ctx, s.CheckoutsDir, p.Org, src, s.projectPath)
}

// appSources says which sources the Run dialog offers here.
func (s *Server) appSources(projectsAvail bool) []map[string]string {
	out := []map[string]string{{"id": "upload", "label": "Upload", "hint": "a project as .zip, or a built .app (zipped) or .ipa"}}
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
	for _, root := range []string{s.Uploads.Root, s.CheckoutsDir} {
		if root == "" {
			continue
		}
		orgs, _ := os.ReadDir(root)
		for _, o := range orgs {
			ents, _ := os.ReadDir(filepath.Join(root, o.Name()))
			for _, e := range ents {
				p := filepath.Join(root, o.Name(), e.Name())
				fi, err := e.Info()
				if err != nil || time.Since(fi.ModTime()) < s.KeepUploads || used(p, inUse) {
					continue
				}
				if os.RemoveAll(p) == nil {
					n++
				}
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
	return uploads.Append(org, r.PathValue("uid"), off, body)
}
