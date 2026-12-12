package session

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/logx"
	"github.com/graftdeck/graftdeck/internal/store"
)

const (
	statAppBundles = "app_bundles"
	maxAppBundles  = 4
	appLogBytes    = 4 << 20
	appLogTimeout  = 20 * time.Second
)

func appBundles(s *store.Session) []string {
	var bundles []string
	// Keep the last built app first, including on sessions from before app_bundles.
	if last, _ := s.Stats["app"].(string); last != "" {
		bundles = append(bundles, last)
	}
	ids, _ := s.Stats[statAppBundles].([]any)
	for _, id := range ids {
		if bundle, ok := id.(string); ok && bundle != "" && !slices.Contains(bundles, bundle) {
			bundles = append(bundles, bundle)
			if len(bundles) == maxAppBundles {
				break
			}
		}
	}
	return bundles
}

func rememberApp(s *store.Session, bundle string) {
	if backend.ValidateBundleID(bundle) != nil {
		return
	}
	bundles := appBundles(s)
	bundles = slices.DeleteFunc(bundles, func(id string) bool { return id == bundle })
	s.Stats[statAppBundles] = append([]string{bundle}, bundles[:min(len(bundles), maxAppBundles-1)]...)
}

// SaveAppLogs snapshots the apps on a ready device for export without taking the operation lock.
func (m *Manager) SaveAppLogs(ctx context.Context, actor store.Actor, id, why string) {
	s, err := m.Store.Get(id)
	if err != nil || s.State != store.Ready {
		return
	}
	b, err := m.Backend(s.Backend)
	if err != nil {
		return
	}
	m.saveAppLogs(ctx, actor, s, b, backend.Device{ID: s.Endpoints["device"]}, appBundles(s), why)
}

func (m *Manager) saveAppLogs(ctx context.Context, actor store.Actor, s *store.Session, b backend.Backend, d backend.Device, bundles []string, why string) {
	al, ok := b.(backend.AppLogger)
	if !ok || len(bundles) == 0 || d.ID == "" {
		return
	}
	l, done := m.logger(s, actor)
	defer done()
	ctx, cancel := context.WithTimeout(backend.WithLeaseSession(ctx, s.ID), appLogTimeout)
	defer cancel()
	for _, bundle := range bundles {
		if err := saveAppLog(ctx, al, d, m.Store.Dir(s.ID), bundle, why); err != nil {
			l.Warn("could not save app log", "event", "app.log.save", "bundle_id", bundle, "reason", why, "err", err.Error())
		}
		if ctx.Err() != nil {
			break
		}
	}
}

// Keep the end of the output, where the backend writes the last crash report.
type appLogTail struct {
	mu        sync.Mutex
	tail      logx.Tail
	truncated bool
}

func (w *appLogTail) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.truncated = w.truncated || len(p) > w.tail.Limit-w.tail.Len()
	return w.tail.Write(p)
}

func saveAppLog(ctx context.Context, al backend.AppLogger, d backend.Device, dir, bundle, why string) error {
	if err := backend.ValidateBundleID(bundle); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	now := time.Now().UTC()
	header := fmt.Sprintf("== graftdeck app log · %s · saved %s · %s\n", bundle, now.Format(time.RFC3339), why)
	const truncated = "[Earlier app log output was truncated]\n"
	out := &appLogTail{tail: logx.Tail{Limit: appLogBytes - len(header) - len(truncated)}}
	captureErr := al.AppLog(ctx, d, bundle, 5000, false, out)
	if captureErr == nil {
		captureErr = ctx.Err()
	}
	if captureErr != nil && out.tail.Len() == 0 {
		return captureErr
	}
	if out.truncated {
		header += truncated
	}
	return errors.Join(captureErr, writeAppLog(dir, bundle, header, now, &out.tail))
}

func writeAppLog(dir, bundle, header string, now time.Time, tail *logx.Tail) error {
	f, err := os.CreateTemp(dir, ".app-log-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = io.WriteString(f, header)
	if err == nil {
		_, err = tail.WriteTo(f)
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	// Leave room for the timestamp and collision suffix on filesystems with 255-byte names.
	if len(bundle) > 230 {
		sum := sha256.Sum256([]byte(bundle))
		bundle = fmt.Sprintf("%s-%x", bundle[:213], sum[:8])
	}
	base := filepath.Join(dir, "logs", "app-"+bundle+"-"+now.Format("150405"))
	// Publish only complete files, and keep earlier captures from the same second.
	name := base + ".log"
	for i := 2; ; i++ {
		if err := os.Link(f.Name(), name); !errors.Is(err, os.ErrExist) {
			return err
		}
		name = fmt.Sprintf("%s-%d.log", base, i)
	}
}
