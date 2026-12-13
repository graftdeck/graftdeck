package session

import (
	"context"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/logx"
	"github.com/graftdeck/graftdeck/internal/store"
)

// ADBEndpoint is where a tunnel from a developer's adb reaches the session's device. It takes no operation lock: a
// tunnel stays open for as long as the developer works, beside runs and tests; whoever holds it keeps the tunnel
// open only while the session stays ready (ADBTunnelOpen).
func (m *Manager) ADBEndpoint(ctx context.Context, actor store.Actor, id string) (string, error) {
	s, err := m.live(id)
	if err != nil {
		return "", err
	}
	b, err := m.Backend(s.Backend)
	if err != nil {
		return "", err
	}
	t, ok := b.(backend.ADBTunneler)
	if !ok {
		return "", ErrNotSupported{b.Name(), "adb tunnels"}
	}
	ctx, cancel := context.WithTimeout(backend.WithLeaseSession(ctx, id), 30*time.Second)
	defer cancel()
	addr, err := t.ADBEndpoint(ctx, backend.Device{ID: s.Endpoints["device"]})
	l := logx.For("session").With("session_id", id, "actor", actorString(actor))
	if err != nil {
		l.Warn("adb tunnel refused", "event", "adb.tunnel", "ok", false, "err", err.Error())
		return "", err
	}
	l.Info("adb tunnel opened", "event", "adb.tunnel", "ok", true)
	m.touch(id, nil)
	return addr, nil
}

// ConfirmADBEndpoint asks the engine again, after the panel connected to addr, whether the session's lease still
// points there: a device released and handed on while the connection was being made is not reached.
func (m *Manager) ConfirmADBEndpoint(ctx context.Context, id, addr string) error {
	s, err := m.live(id)
	if err != nil {
		return err
	}
	b, err := m.Backend(s.Backend)
	if err != nil {
		return err
	}
	t, ok := b.(backend.ADBTunneler)
	if !ok {
		return ErrNotSupported{b.Name(), "adb tunnels"}
	}
	ctx, cancel := context.WithTimeout(backend.WithLeaseSession(ctx, id), 30*time.Second)
	defer cancel()
	again, err := t.ADBEndpoint(ctx, backend.Device{ID: s.Endpoints["device"]})
	if err != nil {
		return err
	}
	if again != addr {
		return fmt.Errorf("session %s's device moved while the tunnel was being opened", id)
	}
	return nil
}

// ADBTunnelOpen says whether a tunnel to the session's device may stay open: the session is still ready. A close
// starts its release before the device is reset, so the tunnel ends before the device can be anyone else's.
func (m *Manager) ADBTunnelOpen(id string) bool {
	_, err := m.live(id)
	return err == nil
}

// adbTunnels are the sessions' open adb tunnels in this process. A release closes them before the engine resets or
// frees the device (releasePendingAs), so a connection made under the old lease never reaches the device's next
// session; the once-a-second ADBTunnelOpen check covers a release by another process.
type adbTunnels struct {
	mu   sync.Mutex
	open map[string]map[*io.Closer]struct{}
}

// TrackADBTunnel registers a tunnel's connection before it carries anything. It registers first and then checks that
// the session is still ready, so a release that marked the session releasing either is seen here (refused) or finds
// the connection registered and closes it.
func (m *Manager) TrackADBTunnel(id string, c io.Closer) (untrack func(), err error) {
	key := &c
	m.tunnels.mu.Lock()
	if m.tunnels.open == nil {
		m.tunnels.open = map[string]map[*io.Closer]struct{}{}
	}
	if m.tunnels.open[id] == nil {
		m.tunnels.open[id] = map[*io.Closer]struct{}{}
	}
	m.tunnels.open[id][key] = struct{}{}
	m.tunnels.mu.Unlock()
	untrack = func() {
		m.tunnels.mu.Lock()
		delete(m.tunnels.open[id], key)
		if len(m.tunnels.open[id]) == 0 {
			delete(m.tunnels.open, id)
		}
		m.tunnels.mu.Unlock()
	}
	if _, err := m.live(id); err != nil {
		untrack()
		return nil, err
	}
	return untrack, nil
}

// closeADBTunnels ends every tunnel of a session that is being released.
func (m *Manager) closeADBTunnels(id string) int {
	m.tunnels.mu.Lock()
	open := m.tunnels.open[id]
	delete(m.tunnels.open, id)
	m.tunnels.mu.Unlock()
	for c := range open {
		_ = (*c).Close()
	}
	return len(open)
}
