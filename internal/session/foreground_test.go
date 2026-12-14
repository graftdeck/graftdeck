package session

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
)

// frontBackend says which app is in front as the test sets it, and follows a log until ctx ends or end gets a value:
// nil ends it as an engine's follow limit does, an error fails it.
type frontBackend struct {
	*fakeBackend
	mu       sync.Mutex
	front    backend.ForegroundApp
	frontErr error
	follows  []string
	end      chan error
}

func (b *frontBackend) set(app backend.ForegroundApp, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.front, b.frontErr = app, err
}

func (b *frontBackend) ForegroundApp(_ context.Context, d backend.Device) (backend.ForegroundApp, error) {
	if !strings.HasPrefix(d.ID, "dev-") {
		return backend.ForegroundApp{}, fmt.Errorf("asked device %q", d.ID)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.front, b.frontErr
}

func (b *frontBackend) AppLog(ctx context.Context, _ backend.Device, bundle string, lines int, follow bool, w io.Writer) error {
	b.mu.Lock()
	b.follows = append(b.follows, fmt.Sprintf("%s %d %t", bundle, lines, follow))
	b.mu.Unlock()
	if lines == 1 { // started again: the engine gives the line it ended on first
		fmt.Fprintf(w, "%s last\n%s after restart\n", bundle, bundle)
	} else {
		fmt.Fprintf(w, "%s history\n%s last\n", bundle, bundle)
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-b.end:
		return err
	}
}

func (b *frontBackend) calls() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.follows...)
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func waitOutput(t *testing.T, out *syncBuffer, want string, times int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for strings.Count(out.String(), want) < times {
		if time.Now().After(deadline) {
			t.Fatalf("never got %q %d times in:\n%s", want, times, out.String())
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestFollowForegroundFollowsWhicheverAppIsInFront(t *testing.T) {
	old := foregroundPoll
	foregroundPoll = 5 * time.Millisecond
	t.Cleanup(func() { foregroundPoll = old })
	b := &frontBackend{fakeBackend: &fakeBackend{}, end: make(chan error)}
	m := newTestManager(t, b)
	s := up(t, m)
	ctx, cancel := context.WithCancel(t.Context())
	out := &syncBuffer{}
	done := make(chan error, 1)
	go func() { done <- m.FollowForeground(ctx, s.ID, 400, out) }()

	waitOutput(t, out, "── no app in front (home screen) ──\n", 1)
	// opened by a tap: its earlier lines first, then it is followed
	b.set(backend.ForegroundApp{ID: "lab.a", PID: 10}, nil)
	waitOutput(t, out, "── lab.a in front (pid 10) ──\nlab.a history\nlab.a last\n", 1)
	// the same app started again: a new process, followed anew
	b.set(backend.ForegroundApp{ID: "lab.a", PID: 11}, nil)
	waitOutput(t, out, "── lab.a in front (pid 11) ──\nlab.a history\n", 1)
	b.set(backend.ForegroundApp{ID: "lab.b", PID: 20}, nil)
	waitOutput(t, out, "── lab.b in front (pid 20) ──\nlab.b history\nlab.b last\n", 1)
	// a look that fails leaves the log as it is and is said once
	b.set(backend.ForegroundApp{ID: "lab.b", PID: 20}, errors.New("adb hiccup"))
	waitOutput(t, out, "── could not read the app in front: adb hiccup ──\n", 1)
	time.Sleep(30 * time.Millisecond)
	if got := strings.Count(out.String(), "adb hiccup"); got != 1 {
		t.Fatalf("the failed look was said %d times", got)
	}
	b.set(backend.ForegroundApp{ID: "lab.b", PID: 20}, nil)
	// the engine's follow limit: followed again from the app's last line (not the line said in between), which is
	// not repeated
	b.end <- nil
	waitOutput(t, out, "lab.b after restart\n", 1)
	if got := strings.Count(out.String(), "lab.b last\n"); got != 1 {
		t.Fatalf("the line the follow ended on came %d times:\n%s", got, out.String())
	}
	// a follow that fails is said once and not retried until the app changes
	b.end <- errors.New("x86sim logs: no such phone")
	waitOutput(t, out, "── the log of lab.b stopped: x86sim logs: no such phone ──\n", 1)
	time.Sleep(30 * time.Millisecond)
	before := len(b.calls())
	b.set(backend.ForegroundApp{}, nil)
	waitOutput(t, out, "── no app in front (home screen) ──\n", 2)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ended with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("did not end with its context")
	}
	want := []string{"lab.a 400 true", "lab.a 400 true", "lab.b 400 true", "lab.b 1 true"}
	if got := b.calls(); strings.Join(got, ",") != strings.Join(want, ",") || before != len(want) {
		t.Fatalf("follows %v (before the home screen: %d), want %v", got, before, want)
	}
}

func TestFollowForegroundNeedsAnEngineThatKnowsTheAppInFront(t *testing.T) {
	b := &appLogBackend{fakeBackend: &fakeBackend{}}
	m := newTestManager(t, b)
	s := up(t, m)
	var nope ErrNotSupported
	if err := m.FollowForeground(t.Context(), s.ID, 10, io.Discard); !errors.As(err, &nope) || nope.What != "the app in front" {
		t.Fatalf("follow: %v", err)
	}
	if _, err := m.ForegroundApp(t.Context(), s.ID); !errors.As(err, &nope) {
		t.Fatalf("foreground app: %v", err)
	}
}

func TestSkipFirstDropsOnlyARepeatedFirstLine(t *testing.T) {
	for _, tc := range []struct{ skip, in, want string }{
		{"last", "last\nnew\n", "new\n"},
		{"last", "other\nnew\n", "other\nnew\n"},
		{"last", "la", ""}, // no whole line yet: held
	} {
		var b bytes.Buffer
		w := &skipFirst{w: &b, line: tc.skip}
		for _, c := range tc.in { // one byte at a time, as a stream may deliver it
			if _, err := w.Write([]byte(string(c))); err != nil {
				t.Fatal(err)
			}
		}
		if b.String() != tc.want {
			t.Errorf("skip %q of %q: %q, want %q", tc.skip, tc.in, b.String(), tc.want)
		}
	}
}
