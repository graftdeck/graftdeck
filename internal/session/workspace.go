package session

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/logx"
	"github.com/graftdeck/graftdeck/internal/projects"
	"github.com/graftdeck/graftdeck/internal/store"
)

const statProjectSource = "project_source_key"
const statWorkspaceBuild = "workspace_build_key"

type projectWorkspaces interface {
	SyncProject(ctx context.Context, sessionID, key, localDir string) (dir string, existing bool, err error)
	RemoveProjectWorkspace(ctx context.Context, key string) error
}

func workspaceDigest(parts ...string) string {
	data, _ := json.Marshal(parts)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

// Only the digest is persisted. A repository URL can carry credentials.
//
// Uploads of the same project by the same owner share one workspace (the project's name, its scheme or top folder,
// says which project it is), so a new upload of changed code rebuilds incrementally in the same DerivedData: keyed by
// upload, every upload built from scratch (about 4.5 minutes for an app with Firebase on the test PC, 12 Dec 2026) and
// left its own DerivedData behind (49 GB after five uploads of one app).
func projectSourceKey(src projects.Source, owner, project string, app *projects.Unpacked) string {
	name, kind := filepath.Base(filepath.Clean(project)), ""
	if app != nil {
		kind = app.Kind
		if app.Title != "" {
			name = app.Title
		}
	}
	switch {
	case src.Upload != "" && owner != "" && project != "":
		return workspaceDigest("upload-project", owner, kind, name)
	case src.Upload != "":
		return workspaceDigest("upload", src.Upload)
	case src.Git != "":
		return workspaceDigest("git", src.Git, src.GitRef)
	default:
		return ""
	}
}

func (m *Manager) projectKey(s *store.Session) (string, error) {
	source, _ := s.Stats[statProjectSource].(string)
	if source == "" {
		project, err := filepath.EvalSymlinks(s.Project)
		if err != nil {
			return "", err
		}
		project, err = filepath.Abs(project)
		if err != nil {
			return "", err
		}
		source = workspaceDigest("folder", project)
	}
	root, err := filepath.EvalSymlinks(m.Store.Root)
	if err != nil {
		return "", err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return "", err
	}
	return workspaceDigest(root, s.Backend, s.Org, source), nil
}

func (m *Manager) projectRecords(backendName string) string {
	return filepath.Join(m.Store.Root, ".project-workspaces", backendName)
}

type projectWorkspace struct {
	key, record string
	unlock      func()
	saved       projectWorkspaceRecord
	existing    bool
}

type projectWorkspaceRecord struct {
	Owner string
	Build string
}

func (p *projectWorkspace) saveBuild(build string) error {
	p.saved.Build = build
	data, err := json.Marshal(p.saved)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p.record), ".workspace-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), p.record)
}

func (m *Manager) takeProject(s *store.Session, b backend.Backend, l *slog.Logger) (projectWorkspace, error) {
	if _, ok := b.(projectWorkspaces); !ok || s.Project == "" || s.Stats[StatPrebuiltApp] != nil || s.Org == "" {
		return projectWorkspace{}, nil
	}
	key, err := m.projectKey(s)
	if err != nil {
		return projectWorkspace{}, err
	}
	dir := m.projectRecords(b.Name())
	if err := os.MkdirAll(dir, 0700); err != nil {
		return projectWorkspace{}, err
	}
	unlock, busy, err := store.TryLockFile(filepath.Join(dir, key+".lock"))
	if err != nil {
		return projectWorkspace{}, err
	}
	if busy {
		l.Info("project workspace busy: using session copy", "event", "project.workspace_fallback", "reason", "project_lock_busy")
		return projectWorkspace{}, nil
	}
	workspace := projectWorkspace{key: key, record: filepath.Join(dir, key+".build"), unlock: unlock}
	data, err := os.ReadFile(workspace.record)
	if err == nil {
		err = json.Unmarshal(data, &workspace.saved)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		unlock()
		return projectWorkspace{}, err
	}
	if owner := workspace.saved.Owner; owner != "" && owner != s.ID {
		if other, err := m.Store.Get(owner); err == nil && other.State.Live() {
			unlock()
			l.Info("project workspace belongs to another live session: using session copy", "event", "project.workspace_fallback", "reason", "project_session_active")
			return projectWorkspace{}, nil
		}
	}
	workspace.saved.Owner = s.ID
	if err := workspace.saveBuild(workspace.saved.Build); err != nil {
		unlock()
		return projectWorkspace{}, err
	}
	return workspace, nil
}

func (p projectWorkspace) finish(l *slog.Logger) {
	if p.unlock != nil {
		defer p.unlock()
		now := time.Now()
		if err := os.Chtimes(p.record, now, now); err != nil {
			l.Warn("could not record workspace use", "event", "project.workspace_touch", "err", err.Error())
		}
	}
}

func (m *Manager) pruneProjectWorkspaces(ctx context.Context) error {
	keep := m.ProjectKeep
	if keep <= 0 {
		keep = config.Dur(config.DefaultProjectKeep)
	}
	cutoff := time.Now().Add(-keep)
	var failures []error
	for name, b := range m.Backends {
		workspaces, ok := b.(projectWorkspaces)
		if !ok {
			continue
		}
		root := m.projectRecords(name)
		entries, err := os.ReadDir(root)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				failures = append(failures, err)
			}
			continue
		}
		for _, entry := range entries {
			if ctx.Err() != nil {
				return errors.Join(append(failures, ctx.Err())...)
			}
			key, ok := strings.CutSuffix(entry.Name(), ".build")
			if !ok || !entry.Type().IsRegular() {
				continue
			}
			if err := m.pruneProject(ctx, workspaces, root, key, cutoff); err != nil {
				failures = append(failures, err)
			}
		}
	}
	return errors.Join(failures...)
}

func (m *Manager) pruneProject(ctx context.Context, b projectWorkspaces, root, key string, cutoff time.Time) error {
	record := filepath.Join(root, key+".build")
	info, err := os.Stat(record)
	if errors.Is(err, os.ErrNotExist) || (err == nil && !info.ModTime().Before(cutoff)) {
		return nil
	}
	if err != nil {
		return err
	}
	// Keep the lock inode so a different process can never hold a lock on a deleted file.
	unlock, busy, err := store.TryLockFile(filepath.Join(root, key+".lock"))
	if err != nil || busy {
		return err
	}
	defer unlock()
	info, err = os.Stat(record)
	if errors.Is(err, os.ErrNotExist) || (err == nil && !info.ModTime().Before(cutoff)) {
		return nil
	}
	if err != nil {
		return err
	}
	rctx, cancel := step(ctx, m.Timeouts.Sync)
	defer cancel()
	if err := b.RemoveProjectWorkspace(rctx, key); err != nil {
		return err
	}
	if err := os.Remove(record); err != nil {
		return err
	}
	logx.For("session").Info("removed idle project workspace", "event", "project.workspace_pruned", "project_key", key)
	return nil
}

const statInstalledApp = "installed_app_key"

func (m *Manager) rememberInstall(s *store.Session, key string) error {
	_, err := m.Store.Update(s.ID, func(x *store.Session) error {
		if x.State != store.Ready || x.Endpoints["device"] != s.Endpoints["device"] {
			return errors.New("session device changed during run")
		}
		if key == "" {
			delete(x.Stats, statInstalledApp)
		} else {
			x.Stats[statInstalledApp] = key
		}
		return nil
	})
	return err
}

// statNoPool: the session asked for a device of its own (a state is saved from one); x86sim cannot stop a pooled one.
const statNoPool = "no_pool"
