// Package logx is Graftdeck's structured logging: JSON lines (log/slog) with fixed field names so the panel and humans
// can search them. Every record carries component; session records also carry session_id and actor.
//
// Field contract (stable, see docs/LOGGING.md): ts, level, msg, component, session_id, actor, event, duration_ms, err.
package logx

import (
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

var (
	mu       sync.Mutex
	base     *slog.Logger
	baseFile io.Writer
)

const DefaultMaxBytes = 10 << 20
const DefaultKeepFiles = 3

// Init sets the process-wide logger: stderr plus <logsDir>/graftdeck.jsonl (appended).
func Init(logsDir, level, format string) error {
	return InitRotation(logsDir, level, format, DefaultMaxBytes, DefaultKeepFiles)
}

func InitRotation(logsDir, level, format string, maxBytes, keepFiles int) error {
	mu.Lock()
	defer mu.Unlock()
	if maxBytes <= 0 || keepFiles <= 0 {
		return errors.New("log size and retention must be positive")
	}
	var file io.Writer
	var w io.Writer = os.Stderr
	if logsDir != "" {
		if err := os.MkdirAll(logsDir, 0o700); err != nil {
			return err
		}
		f, err := os.OpenFile(filepath.Join(logsDir, "graftdeck.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
		file = &rotatingLog{path: f.Name(), maxBytes: int64(maxBytes), keep: keepFiles}
		w = io.MultiWriter(file, stderrFiltered{})
	}
	baseFile = file
	base = slog.New(handler(w, level, format))
	slog.SetDefault(base)
	return nil
}

type rotatingLog struct {
	path     string
	maxBytes int64
	keep     int
}

func (l *rotatingLog) Write(p []byte) (int, error) {
	// The CLI and the service share the log. Lock its directory across renames.
	dir, err := os.Open(filepath.Dir(l.path))
	if err != nil {
		return 0, err
	}
	defer dir.Close()
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX); err != nil {
		return 0, err
	}
	fi, err := os.Stat(l.path)
	if err != nil && !os.IsNotExist(err) {
		return 0, err
	}
	if fi != nil && fi.Size() > 0 && fi.Size() > l.maxBytes-int64(len(p)) {
		if err := l.rotate(dir); err != nil {
			return 0, err
		}
	}
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return 0, err
	}
	n, err := f.Write(p)
	return n, errors.Join(err, f.Close())
}

func (l *rotatingLog) rotate(dir *os.File) error {
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return err
	}
	var copies []int
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		suffix, ok := strings.CutPrefix(entry.Name(), filepath.Base(l.path)+".")
		if !ok {
			continue
		}
		n, err := strconv.Atoi(suffix)
		if err == nil && n > 0 && strconv.Itoa(n) == suffix {
			copies = append(copies, n)
		}
	}
	slices.Sort(copies)
	for _, n := range slices.Backward(copies) {
		p := l.path + "." + strconv.Itoa(n)
		if n >= l.keep {
			err = os.Remove(p)
		} else {
			err = os.Rename(p, l.path+"."+strconv.Itoa(n+1))
		}
		if err != nil {
			return err
		}
	}
	return os.Rename(l.path, l.path+".1")
}

// stderrFiltered keeps the terminal quiet: only warnings and errors reach stderr when a file is also written.
type stderrFiltered struct{}

func (stderrFiltered) Write(p []byte) (int, error) {
	s := string(p)
	if strings.Contains(s, `"level":"WARN"`) || strings.Contains(s, `"level":"ERROR"`) {
		return os.Stderr.Write(p)
	}
	return len(p), nil
}

func handler(w io.Writer, level, format string) slog.Handler {
	opts := &slog.HandlerOptions{Level: parseLevel(level), ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey {
			return slog.String("ts", a.Value.Time().UTC().Format(time.RFC3339Nano))
		}
		return a
	}}
	if format == "text" {
		return slog.NewTextHandler(w, opts)
	}
	return slog.NewJSONHandler(w, opts)
}

func parseLevel(s string) slog.Level {
	switch strings.ToLower(s) {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	}
	return slog.LevelInfo
}

// For returns a logger tagged with a component.
func For(component string) *slog.Logger {
	mu.Lock()
	l := base
	mu.Unlock()
	if l == nil {
		l = slog.Default()
	}
	return l.With("component", component)
}

// Session returns a logger that writes to the process log and to the session's own events.jsonl, tagged with
// session_id and actor, so a session's history can be read on its own after it closes.
func Session(component, sessionID, actor, sessionDir string) (*slog.Logger, func(), error) {
	f, err := os.OpenFile(filepath.Join(sessionDir, "events.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, nil, err
	}
	mu.Lock()
	var w io.Writer = f
	if baseFile != nil {
		w = io.MultiWriter(f, baseFile)
	}
	mu.Unlock()
	l := slog.New(handler(w, "debug", "json")).With("component", component, "session_id", sessionID, "actor", actor)
	return l, func() { f.Close() }, nil
}

// Since is a helper for duration_ms fields.
func Since(t time.Time) slog.Attr { return slog.Int64("duration_ms", time.Since(t).Milliseconds()) }
