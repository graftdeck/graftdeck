package panel

import (
	"net"
	"net/http"
	"strings"
	"testing"
)

// Client metadata is fetched only from the public internet: not from private networks, and not from 100.64.0.0/10,
// where NetBird and Tailscale peers live (a public, unauthenticated page could otherwise make the panel call them).
func TestClientMetadataIsFetchedOnlyFromPublicAddresses(t *testing.T) {
	for ip, public := range map[string]bool{"93.184.216.34": true, "2606:4700::1111": true, "100.64.0.1": false, "100.127.255.254": false,
		"10.0.0.1": false, "192.168.1.1": false, "172.16.0.1": false, "127.0.0.1": false, "::1": false, "169.254.169.254": false,
		"0.1.2.3": false, "198.18.0.1": false, "240.0.0.1": false, "fd00::1": false, "fe80::1": false, "192.0.0.8": false, "100.128.0.1": true} {
		if got := publicIP(net.ParseIP(ip)); got != public {
			t.Errorf("%s: public = %v", ip, got)
		}
	}
}

// Sign-in refuses an e-mail longer than any real one before it reaches the throttle or the audit log.
func TestSignInRefusesOversizedValues(t *testing.T) {
	e := newEnv(t)
	code, b, _ := e.send(t, nil, "POST", "/api/auth/login", map[string]any{"email": strings.Repeat("a", 300) + "@example.com", "password": "x"})
	if code != http.StatusBadRequest || !strings.Contains(string(b), "too long") {
		t.Fatalf("long e-mail: %d %s", code, b)
	}
	code, _, _ = e.send(t, nil, "POST", "/api/auth/login", map[string]any{"email": "owner@example.com", "password": strings.Repeat("p", 5000)})
	if code != http.StatusBadRequest {
		t.Fatalf("long password: %d", code)
	}
}
