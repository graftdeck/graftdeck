package panel

import (
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/projects"
)

// The library of what an organization uploaded (docs/UI.md "Apps"): every member who may open sessions sees it and
// runs from it (POST /api/sessions with "upload"); deleting is the uploader's or a manager's. An upload is unpacked
// and recognized once, when it completes; the list reads what was remembered.

// appItem is one upload as the Apps page shows it.
type appItem struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`     // the uploaded file's name
	Title     string     `json:"title"`    // the app's name under its icon, or the project's name
	Kind      string     `json:"kind"`     // project | app ("" when nothing usable is in it)
	Platform  string     `json:"platform"` // ios | simulator | device | android, or unknown
	Version   string     `json:"version,omitempty"`
	BundleID  string     `json:"bundle_id"`           // a built app's bundle id
	Size      int64      `json:"size"`                // bytes of the uploaded file
	Created   time.Time  `json:"created"`             // when it was uploaded
	LastUsed  *time.Time `json:"last_used,omitempty"` // when a session last started from it
	Expires   *time.Time `json:"expires,omitempty"`   // when it is removed unless used before (absent: kept)
	OwnerName string     `json:"owner_name"`          // who uploaded it
	Mine      bool       `json:"mine"`
	CanDelete bool       `json:"can_delete"`
	Error     string     `json:"error,omitempty"` // why it cannot run
}

// ownerName turns an upload's owner ("user:<id>", "token:<id>", "local") into a name for a list.
func (s *Server) ownerName(owner string) string {
	kind, id, _ := strings.Cut(owner, ":")
	switch kind {
	case "user":
		if u, err := s.Identity.User(id); err == nil {
			if u.Name != "" {
				return u.Name
			}
			return u.Email
		}
		return "a former member"
	case "token":
		if t, err := s.Identity.Token(id); err == nil {
			return t.Label
		}
		return "an agent"
	case "local":
		return "this machine"
	}
	return ""
}

func (s *Server) appItem(p identity.Principal, u projects.Upload) appItem {
	it := appItem{ID: u.ID, Name: u.Name, Title: u.Name, Size: u.Size, Created: u.Created, LastUsed: u.LastUsed, OwnerName: s.ownerName(u.Owner),
		Mine: u.Owner != "" && u.Owner == p.Subject()}
	it.CanDelete = it.Mine || p.Can(identity.PermManage)
	if i := u.Info; i != nil {
		it.Kind, it.Platform, it.BundleID, it.Version, it.Error = i.Kind, i.Platform, i.BundleID, i.Version, i.Error
		if i.Title != "" {
			it.Title = i.Title
		}
	}
	if s.KeepUploads > 0 && !u.Active.IsZero() {
		e := u.Active.Add(s.KeepUploads).UTC()
		it.Expires = &e
	}
	return it
}

// appLibrary lists the finished uploads of the caller's organization, newest first.
func (s *Server) appLibrary(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r)
	out := []appItem{}
	var maxMB int64
	if s.Uploads != nil {
		l, err := s.Uploads.List(p.Org)
		if err != nil {
			fail(w, err)
			return
		}
		for _, u := range l {
			out = append(out, s.appItem(p, u))
		}
		maxMB = s.Uploads.Limits.MaxUpload >> 20
	}
	writeJSON(w, map[string]any{"apps": out, "keep_days": int(s.KeepUploads / (24 * time.Hour)), "max_mb": maxMB})
}

// uploadUsers names the live sessions that run from an upload's folder.
func (s *Server) uploadUsers(dir string) []string {
	var ids []string
	live, err := s.Manager.Store.List(true)
	if err != nil {
		return nil
	}
	for _, x := range live {
		if x.Project == dir || strings.HasPrefix(x.Project, dir+string(filepath.Separator)) {
			ids = append(ids, x.ID)
		}
	}
	return ids
}

// appDelete removes an upload: its uploader or a manager, and only while no live session runs from it.
func (s *Server) appDelete(w http.ResponseWriter, r *http.Request) {
	p, id := principalOf(r), r.PathValue("id")
	if s.Uploads == nil {
		writeError(w, http.StatusNotFound, "uploads are not set up here")
		return
	}
	u, err := s.Uploads.Get(p.Org, id)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	if u.Owner != p.Subject() && !p.Can(identity.PermManage) {
		writeError(w, http.StatusForbidden, "only "+nameOr(s.ownerName(u.Owner), "its uploader")+" or an admin of the organization can delete this")
		return
	}
	dir, _ := s.Uploads.Dir(p.Org, id)
	if using := s.uploadUsers(dir); len(using) > 0 {
		writeError(w, http.StatusConflict, "a simulator is running from it (session "+strings.Join(using, ", ")+"): close it first")
		return
	}
	if err := s.Uploads.Delete(p.Org, id); err != nil {
		fail(w, err)
		return
	}
	s.audit(r, p, p.Org, "app.delete", u.Name, map[string]string{"upload": u.ID})
	writeJSON(w, map[string]any{"deleted": u.ID})
}

// uploadFinished runs when an upload's last chunk arrived: it is unpacked and recognized in the background, so the
// library's next list has it (a list that comes first waits for the same unpack instead of starting another).
func (s *Server) uploadFinished(r *http.Request, p identity.Principal, u projects.Upload) {
	s.audit(r, p, p.Org, "app.add", u.Name, map[string]string{"upload": u.ID})
	go s.inspectUpload(u, s.Uploads.Inspect)
}

func (s *Server) inspectUpload(u projects.Upload, inspect func(string, string) (projects.Upload, error)) {
	defer func() {
		if recover() != nil {
			err := s.Uploads.InspectionFailed(u)
			s.log.Error("upload inspection panicked", "event", "upload.inspect", "upload", u.ID, "save_error", err)
		}
	}()
	if x, err := inspect(u.Org, u.ID); err != nil {
		s.log.Warn("upload not inspected", "event", "upload.inspect", "upload", u.ID, "err", err.Error())
	} else if x.Info != nil && x.Info.Error != "" {
		s.log.Info("upload holds nothing usable", "event", "upload.inspect", "upload", u.ID, "name", u.Name, "reason", x.Info.Error)
	}
}
