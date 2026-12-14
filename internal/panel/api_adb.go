package panel

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/graftdeck/graftdeck/internal/identity"
)

// adbUpgrade is the protocol a tunnel asks for (`Upgrade: graftdeck-adb`); after 101 the connection carries adb's own
// protocol between the developer's adb and the device's adbd.
const adbUpgrade = "graftdeck-adb"

// adbTunnelCheck is how often an open tunnel checks that its session is still ready: a close marks the session
// releasing before its device is reset (13-16 s for a Cuttlefish snapshot restore), so the tunnel ends first.
var adbTunnelCheck = time.Second

// adbCredentialCheck is how often an open tunnel authenticates its request again: resolving a browser sign-in renews
// it in identity.json, which is too much once a second for every tunnel.
var adbCredentialCheck = 15 * time.Second

// adbTunnel relays one adb connection to the session's device (`graftdeck adb SESSION` opens one per connection of the
// developer's adb). It needs the right to drive the session, like device input, and keeps needing it: the tunnel ends
// within adbCredentialCheck when the caller's token or sign-in is revoked or expires or its role may no longer drive the
// session, and before the session's device is released.
func (s *Server) adbTunnel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !strings.EqualFold(r.Header.Get("Upgrade"), adbUpgrade) {
		writeError(w, http.StatusUpgradeRequired, "send Upgrade: "+adbUpgrade+" (graftdeck adb SESSION does)")
		return
	}
	addr, err := s.Manager.ADBEndpoint(r.Context(), actor(r), id)
	if err != nil {
		fail(w, err)
		return
	}
	device, err := net.DialTimeout("tcp", addr, 10*time.Second)
	if err != nil {
		writeError(w, http.StatusBadGateway, "the device's adb does not answer")
		return
	}
	// the lease is checked again now that the connection is made: the device may have been released meanwhile
	if err := s.Manager.ConfirmADBEndpoint(r.Context(), id, addr); err != nil {
		device.Close()
		fail(w, err)
		return
	}
	client, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		device.Close()
		writeError(w, http.StatusInternalServerError, "this connection cannot carry a tunnel (HTTP/1.1 is needed)")
		return
	}
	t := &adbConn{client: client, device: device}
	untrack, err := s.Manager.TrackADBTunnel(id, t)
	if err != nil {
		_, _ = io.WriteString(client, "HTTP/1.1 409 Conflict\r\nContent-Type: text/plain\r\nConnection: close\r\n\r\n"+err.Error()+"\n")
		t.Close()
		return
	}
	defer untrack()
	if _, err := io.WriteString(client, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: "+adbUpgrade+"\r\nConnection: Upgrade\r\n\r\n"); err != nil {
		t.Close()
		return
	}
	var checked time.Time
	allowed := true
	relayADB(t, rw.Reader, func() bool {
		if !s.Manager.ADBTunnelOpen(id) {
			return false
		}
		if time.Since(checked) >= adbCredentialCheck {
			checked, allowed = time.Now(), s.mayStillDrive(r, id)
		}
		return allowed
	})
}

// mayStillDrive authenticates the tunnel's request again: a revoked or expired token or sign-in, a role that lost
// the right to use devices, or a session it may no longer drive ends the tunnel.
func (s *Server) mayStillDrive(r *http.Request, id string) bool {
	p, _, err := s.resolve(r)
	if err != nil || p.Kind == "" || !p.Can(identity.PermUse) {
		return false
	}
	x, err := s.Manager.Store.Get(id)
	return err == nil && p.CanSession(s.sessionOrg(x.Org), x.Owner, true)
}

// adbConn is one tunnel: closing it ends both sides once.
type adbConn struct {
	client, device net.Conn
	once           sync.Once
}

func (t *adbConn) Close() error {
	t.once.Do(func() {
		t.client.Close()
		t.device.Close()
	})
	return nil
}

// relayADB copies both ways until either side ends or open says the tunnel may no longer stay; buffered holds what the
// client sent after its request.
func relayADB(t *adbConn, buffered *bufio.Reader, open func() bool) {
	stop := make(chan struct{})
	var once sync.Once
	end := func() {
		once.Do(func() { close(stop) })
		t.Close()
	}
	go func() {
		tick := time.NewTicker(adbTunnelCheck)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				if !open() {
					end()
					return
				}
			}
		}
	}()
	go func() {
		_, _ = io.Copy(t.device, buffered)
		end()
	}()
	_, _ = io.Copy(t.client, t.device)
	end()
}
