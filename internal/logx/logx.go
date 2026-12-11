// Package logx is Graftdeck's structured logging: JSON lines (log/slog) with fixed field names so the panel and humans
// can search them. Every record carries component; session records also carry session_id and actor.
//
// Field contract (stable, see docs/LOGGING.md): ts, level, msg, component, session_id, actor, event, duration_ms, err.
package logx

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var (
	mu       sync.Mutex
	base     *slog.Logger
	baseFile *os.File
)

// Init sets the process-wide logger: stderr plus <logsDir>/graftdeck.jsonl (appended).
func Init(logsDir, level, format string) error {
	mu.Lock()
	defer mu.Unlock()
	var w io.Writer = os.Stderr
	if logsDir != "" {
		if err := os.MkdirAll(logsDir, 0o700); err != nil {
			return err
		}
		f, err := os.OpenFile(filepath.Join(logsDir, "graftdeck.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		baseFile = f
		w = io.MultiWriter(f, stderrFiltered{})
	}
	base = slog.New(handler(w, level, format))
	slog.SetDefault(base)
	return nil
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
	l := base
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
