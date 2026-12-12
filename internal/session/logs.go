package session

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Log opens one of a session's logs for reading: a build log (build-HHMMSS.log) or a test log (test-<run>.log), by
// its name in the session's logs folder. An empty name opens the newest build or test log.
func (m *Manager) Log(id, name string) (*os.File, error) {
	dir := filepath.Join(m.Store.Dir(id), "logs")
	if name == "" {
		ents, err := os.ReadDir(dir)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		var newest time.Time
		for _, e := range ents {
			n := e.Name()
			if !e.Type().IsRegular() || !strings.HasSuffix(n, ".log") || !strings.HasPrefix(n, "build-") && !strings.HasPrefix(n, "test-") {
				continue
			}
			if info, err := e.Info(); err == nil && (name == "" || info.ModTime().After(newest)) {
				name, newest = n, info.ModTime()
			}
		}
		if name == "" {
			return nil, fmt.Errorf("session %s has no build or test log yet", id)
		}
	}
	missing := fmt.Errorf("no log %q in session %s (session_get lists its logs)", name, id)
	if name != filepath.Base(name) || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return nil, missing
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.Open(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, missing
	}
	if err != nil {
		return nil, err
	}
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		f.Close()
		return nil, missing
	}
	return f, nil
}

// withErrorLines puts a log's first error lines (logx.ErrorLines) before the error that ended a build or test run, so
// what callers show of it (the panel's Activity and step note, an agent's answer) starts with why the run failed, not
// with the engine's exit code and the last bytes of its log. errors.Is and errors.As still see err.
func withErrorLines(lines []string, err error) error {
	if len(lines) == 0 || err == nil {
		return err
	}
	return fmt.Errorf("%s\n%w", strings.Join(lines, "\n"), err)
}
