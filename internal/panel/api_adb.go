package panel

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// adbUpgrade is the protocol a tunnel asks for (`Upgrade: graftdeck-adb`); after 101 the connection carries adb's own
// protocol between the developer's adb and the device's adbd.
const adbUpgrade = "graftdeck-adb"

// adbTunnelCheck is how often an open tunnel checks that its session is still ready: a close marks the session
// releasing before its device is reset (13-16 s for a Cuttlefish snapshot restore), so the tunnel ends first.
var adbTunnelCheck = time.Second

// adbTunnel relays one adb connection to the session's device (`graftdeck adb SESSION` opens one per connection of the
// developer's adb). It needs the right to drive the session, like device input.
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
	client, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		device.Close()
		writeError(w, http.StatusInternalServerError, "this connection cannot carry a tunnel (HTTP/1.1 is needed)")
		return
	}
	if _, err := io.WriteString(client, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: "+adbUpgrade+"\r\nConnection: Upgrade\r\n\r\n"); err != nil {
		client.Close()
		device.Close()
		return
	}
	relayADB(client, rw.Reader, device, func() bool { return s.Manager.ADBTunnelOpen(id) })
}

// relayADB copies both ways until either side ends or open says the session no longer is; buffered holds what the
// client sent after its request.
func relayADB(client net.Conn, buffered *bufio.Reader, device net.Conn, open func() bool) {
	var once sync.Once
	stop := make(chan struct{})
	end := func() {
		once.Do(func() {
			close(stop)
			client.Close()
			device.Close()
		})
	}
	go func() {
		t := time.NewTicker(adbTunnelCheck)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				if !open() {
					end()
					return
				}
			}
		}
	}()
	go func() {
		_, _ = io.Copy(device, buffered)
		end()
	}()
	_, _ = io.Copy(client, device)
	end()
}
