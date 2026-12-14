package session

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
)

// foregroundPoll is how often FollowForeground asks which app is in front. A person who opens an app sees its log
// within this time; the lines the app wrote before are read back when its log starts.
var foregroundPoll = 1500 * time.Millisecond

// ForegroundApp names the app in front on the session's device.
func (m *Manager) ForegroundApp(ctx context.Context, id string) (backend.ForegroundApp, error) {
	s, b, err := m.liveBackend(id)
	if err != nil {
		return backend.ForegroundApp{}, err
	}
	fa, ok := b.(backend.ForegroundApper)
	if !ok {
		return backend.ForegroundApp{}, ErrNotSupported{b.Name(), "the app in front"}
	}
	return fa.ForegroundApp(backend.WithLeaseSession(ctx, id), backend.Device{ID: s.Endpoints["device"]})
}

// FollowForeground writes the log of whichever app is in front, however it got there (Graftdeck's launch, an agent,
// a tap on its icon), until ctx ends. When another app comes to the front, or the same app starts again (a new
// process), a line of its own says so and that app's log follows, its last lines first. Every line the engine keeps
// for the app is written, debug included. A follow the engine ends by itself (its follow limit) is started again
// while the app stays in front, without repeating the line it ended on.
func (m *Manager) FollowForeground(ctx context.Context, id string, lines int, w io.Writer) error {
	_, b, err := m.liveBackend(id)
	if err != nil {
		return err
	}
	if _, ok := b.(backend.ForegroundApper); !ok {
		return ErrNotSupported{b.Name(), "the app in front"}
	}
	if _, ok := b.(backend.AppLogger); !ok {
		return ErrNotSupported{b.Name(), "the app log"}
	}
	out := &lastLine{w: w}
	f := &foregroundFollower{m: m, id: id, out: out}
	defer f.stop()
	var cur backend.ForegroundApp
	first, failed, readErr := true, false, ""
	for {
		fg, err := m.ForegroundApp(ctx, id)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			if _, _, gone := m.liveBackend(id); gone != nil {
				return gone
			}
			// A failed look (an adb or engine hiccup) leaves the log being followed as it is; it is said once.
			if msg := err.Error(); msg != readErr {
				readErr = msg
				fmt.Fprintf(out, "── could not read the app in front: %s ──\n", msg)
			}
		} else {
			readErr = ""
			switch {
			case first || fg.ID != cur.ID || fg.PID != cur.PID:
				first, failed = false, false
				f.stop()
				cur = fg
				if fg.ID == "" {
					fmt.Fprintln(out, "── no app in front (home screen) ──")
					break
				}
				fmt.Fprintf(out, "── %s in front%s ──\n", fg.ID, pidNote(fg.PID))
				f.start(ctx, fg.ID, lines, false)
			case cur.ID != "" && !failed && !f.running():
				// The engine ended the follow. An error is said once and not retried until the app changes; its own
				// follow limit is renewed, skipping the line it ended on if that comes again.
				if err := f.err(); err != nil {
					failed = true
					fmt.Fprintf(out, "── the log of %s stopped: %s ──\n", cur.ID, err)
					break
				}
				f.start(ctx, cur.ID, 1, true)
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(foregroundPoll):
		}
	}
}

func pidNote(pid int) string {
	if pid <= 0 {
		return ""
	}
	return fmt.Sprintf(" (pid %d)", pid)
}

// foregroundFollower runs one app's log follow at a time. seen keeps the last line of the app's own log (not the
// lines FollowForeground writes between), which a follow started again skips if it comes first.
type foregroundFollower struct {
	m      *Manager
	id     string
	out    *lastLine
	seen   *lastLine
	cancel context.CancelFunc
	done   chan struct{}
	result error
}

func (f *foregroundFollower) start(ctx context.Context, bundle string, lines int, again bool) {
	fctx, cancel := context.WithCancel(ctx)
	f.cancel, f.done, f.result = cancel, make(chan struct{}), nil
	if !again || f.seen == nil {
		f.seen = &lastLine{w: f.out}
	}
	var w io.Writer = f.seen
	if again {
		w = &skipFirst{w: f.seen, line: f.seen.last()}
	}
	go func(done chan struct{}) {
		defer close(done)
		err := f.m.AppLog(fctx, f.id, bundle, lines, true, w)
		if fctx.Err() == nil {
			f.result = err
		}
	}(f.done)
}

func (f *foregroundFollower) running() bool {
	if f.done == nil {
		return false
	}
	select {
	case <-f.done:
		return false
	default:
		return true
	}
}

// err is how the last follow ended (nil when it ended on its own, at its limit). Read it only once it has ended.
func (f *foregroundFollower) err() error {
	if f.done == nil {
		return nil
	}
	<-f.done
	return f.result
}

func (f *foregroundFollower) stop() {
	if f.cancel == nil {
		return
	}
	f.cancel()
	<-f.done
	f.cancel = nil
}

// lastLine passes writes through, one at a time (the follow and FollowForeground's own lines share the stream), and
// remembers the last whole line written.
type lastLine struct {
	mu   sync.Mutex
	w    io.Writer
	tail []byte // the line being written, until its newline
	line string
}

func (l *lastLine) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n, err := l.w.Write(p)
	for b := p[:n]; len(b) > 0; {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			l.tail = append(l.tail, b...)
			break
		}
		l.line = string(append(l.tail, b[:i]...))
		l.tail = l.tail[:0]
		b = b[i+1:]
	}
	return n, err
}

func (l *lastLine) last() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.line
}

// skipFirst drops the first line written when it is line: a follow started again begins with the line the last one
// ended on.
type skipFirst struct {
	w       io.Writer
	line    string
	checked bool
	head    []byte
}

func (s *skipFirst) Write(p []byte) (int, error) {
	if s.checked {
		return s.w.Write(p)
	}
	s.head = append(s.head, p...)
	i := bytes.IndexByte(s.head, '\n')
	if i < 0 {
		return len(p), nil
	}
	s.checked = true
	rest := s.head
	if string(s.head[:i]) == s.line {
		rest = s.head[i+1:]
	}
	s.head = nil
	if len(rest) > 0 {
		if _, err := s.w.Write(rest); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}
