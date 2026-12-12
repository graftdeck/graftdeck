package session

import (
	"context"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/logx"
	"github.com/graftdeck/graftdeck/internal/store"
)

// Preparing reports image progress that any member can see. A zero total means the engine has not counted parts yet.
type Preparing struct {
	State       string `json:"state"`
	ChunksDone  int    `json:"chunks_done"`
	ChunksTotal int    `json:"chunks_total"`
}

type pretranslationEntry struct {
	mu      sync.Mutex
	status  backend.Pretranslation
	checked time.Time
	err     error
}

const pretransFresh = 2 * time.Second
const pretransTimeout = 20 * time.Second

// Pretranslation shares the existing Engines probe and its freshness window with session readers and agents.
func (m *Manager) Pretranslation(ctx context.Context, name string) (backend.Pretranslation, time.Time, error) {
	b, err := m.Backend(name)
	if err != nil {
		return backend.Pretranslation{}, time.Time{}, err
	}
	pt, ok := b.(backend.Pretranslator)
	if !ok {
		return backend.Pretranslation{}, time.Time{}, nil
	}
	value, _ := m.pretranslations.LoadOrStore(name, &pretranslationEntry{})
	e := value.(*pretranslationEntry)
	e.mu.Lock()
	defer e.mu.Unlock()
	if time.Since(e.checked) < pretransFresh {
		return e.status, e.checked, e.err
	}
	// A browser disconnect must not turn a shared sample into an engine failure.
	probe, cancel := context.WithTimeout(context.WithoutCancel(ctx), pretransTimeout)
	start := time.Now()
	p, err := pt.Pretranslation(probe)
	if err == nil {
		err = probe.Err()
	}
	timedOut := probe.Err() == context.DeadlineExceeded
	cancel()
	if err != nil && e.err == nil {
		// Only the first failure after a good read is logged. The engine's error goes to Graftdeck's own log
		// (installation admins), never to a session's events or an answer.
		logx.For("session").Warn("could not read pre-translation status", "event", "pretranslation.status", "backend", name,
			"timeout", timedOut, logx.Since(start), "probe_timeout_ms", pretransTimeout.Milliseconds(), "err", firstBytes(err.Error(), 600))
	}
	e.status, e.checked, e.err = p, time.Now(), err
	return e.status, e.checked, e.err
}

// InvalidatePretranslation makes the next read sample the engine after a start or stop.
func (m *Manager) InvalidatePretranslation(name string) {
	if value, ok := m.pretranslations.Load(name); ok {
		e := value.(*pretranslationEntry)
		e.mu.Lock()
		e.checked = time.Time{}
		e.mu.Unlock()
	}
}

// EnginePreparing exposes only the state and counts that explain a slow device.
func (m *Manager) EnginePreparing(ctx context.Context, name string) *Preparing {
	p, _, err := m.Pretranslation(ctx, name)
	if err != nil {
		return nil
	}
	active := p.State == "running" || p.State == "paused"
	progress := p.ChunksTotal > 0 && p.ChunksDone >= 0 && p.ChunksDone <= p.ChunksTotal
	incomplete := p.Total > 0 && p.UpToDate >= 0 && p.UpToDate < p.Total && (p.Stale > aotStaleTolerated(p.Total) || p.Missing > 0)
	// The idle hub can retain the final progress of a completed run alongside stale inventory counts.
	if !active && (p.State != "idle" || !incomplete || progress && p.ChunksDone == p.ChunksTotal) {
		return nil
	}
	if active && progress {
		return &Preparing{p.State, p.ChunksDone, p.ChunksTotal}
	}
	if incomplete {
		return &Preparing{p.State, p.UpToDate, p.Total}
	}
	return &Preparing{State: p.State}
}

// SessionPreparing adds current engine progress to a session detail while a device is opening or in use.
func (m *Manager) SessionPreparing(ctx context.Context, x *store.Session) *Preparing {
	if x.State != store.Preparing && x.State != store.Ready {
		return nil
	}
	return m.EnginePreparing(ctx, x.Backend)
}

// aotStaleTolerated is how many stale chunks still count as a prepared image. x86sim refreshes a few chunks by itself
// after every simulator stops (its hot set is retrained), so an idle engine kept 1-6 of 1421 chunks stale for minutes
// (Windows 11 test PC, 12 Dec 2026) and "preparing" never ended. Missing chunks always count.
func aotStaleTolerated(total int) int { return max(15, total/100) }

// firstBytes keeps an engine's error short enough for one log line (it can carry a command's whole output).
func firstBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}
