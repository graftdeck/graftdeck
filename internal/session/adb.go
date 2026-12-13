package session

import (
	"context"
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

// ADBTunnelOpen says whether a tunnel to the session's device may stay open: the session is still ready. A close
// starts its release before the device is reset, so the tunnel ends before the device can be anyone else's.
func (m *Manager) ADBTunnelOpen(id string) bool {
	_, err := m.live(id)
	return err == nil
}
