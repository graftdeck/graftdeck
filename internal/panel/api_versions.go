package panel

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"

	"github.com/graftdeck/graftdeck/internal/admin"
	"github.com/graftdeck/graftdeck/internal/projects"
)

// Xcode versions and simulator runtimes, managed from the panel by the installation's admins.
//
// The Xcode library is paths.xcodes: Xcode_<version>.xip files. One gets there by an upload from the browser
// (resumable), a download from an https address, or a copy of a file already on the server. "Install on <engine>"
// then makes that engine build with it (x86sim: copies it in and builds its SDK). An engine with its own Apple Account
// can also download an Xcode itself.

const libOrg = "library" // the upload area of the Xcode library (not an organization)

func (s *Server) xcodeUploads() *projects.Store {
	return &projects.Store{Root: filepath.Join(s.XcodesDir, ".incoming"), Limits: projects.Limits{MaxUpload: s.MaxXipBytes}, KeepDuplicates: true}
}

func (s *Server) xcodeUploadStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
	}
	if err := decode(r, &req); err != nil {
		badRequest(w, "body: "+err.Error())
		return
	}
	name, err := admin.XipName(req.Name)
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	u, err := s.xcodeUploads().Start(libOrg, principalOf(r).Subject(), name, req.Size)
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	writeJSON(w, map[string]any{"upload": u, "url": "/api/xcodes/uploads/" + u.ID, "chunk": maxChunk})
}

func (s *Server) xcodeUploadChunk(w http.ResponseWriter, r *http.Request) {
	st := s.xcodeUploads()
	if r.Method == http.MethodGet {
		u, err := st.Get(libOrg, r.PathValue("uid"))
		if err != nil {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		w.Header().Set("Upload-Offset", strconv.FormatInt(u.Received, 10))
		writeJSON(w, u)
		return
	}
	off, err := strconv.ParseInt(r.Header.Get("Upload-Offset"), 10, 64)
	if err != nil {
		badRequest(w, "Upload-Offset header is required")
		return
	}
	u, err := s.appendChunk(w, r, st, libOrg, off)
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
	w.Header().Set("Upload-Offset", strconv.FormatInt(u.Received, 10))
	if u.Done {
		if err := s.adoptXip(st, u); err != nil {
			fail(w, err)
			return
		}
		s.audit(r, principalOf(r), "", "xcode.add", u.Name, map[string]string{"how": "upload", "bytes": strconv.FormatInt(u.Size, 10)})
	}
	writeJSON(w, u)
}

// adoptXip moves a complete upload into the library.
func (s *Server) adoptXip(st *projects.Store, u projects.Upload) error {
	file, _, err := st.File(libOrg, u.ID)
	if err != nil {
		return err
	}
	dst := filepath.Join(s.XcodesDir, u.Name)
	if err := os.Rename(file, dst); err != nil {
		return err
	}
	return os.RemoveAll(filepath.Dir(file))
}

// xcodeFetch downloads an .xip from an https address into the library (a job: gigabytes), resuming a partial file.
