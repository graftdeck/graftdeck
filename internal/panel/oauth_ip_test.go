package panel

import (
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/graftdeck/graftdeck/internal/identity"
)

func TestOAuthLoopbackRedirectOnlyVariesPort(t *testing.T) {
	ids, err := identity.Open(filepath.Join(t.TempDir(), "identity.json"))
	if err != nil {
		t.Fatal(err)
	}
	client, err := ids.RegisterClient("CLI", []string{"http://localhost:8123/callback?mode=cli"})
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Identity: ids, PublicURL: "https://panel.example"}
	const callback = "http://localhost:9000/callback?mode=cli"
	// A missing challenge sends an error only to a matching callback.
	for _, uri := range []string{callback, callback + "#part", "http://user@localhost:9000/callback?mode=cli",
		"http://localhost:9000/%63allback?mode=cli", "http://localhost:9000/callback?mode=other"} {
		q := url.Values{"client_id": {client.ID}, "response_type": {"code"}, "redirect_uri": {uri}}
		w := httptest.NewRecorder()
		s.oauthAuthorize(w, httptest.NewRequest("GET", "/oauth/authorize?"+q.Encode(), nil))
		location := w.Header().Get("Location")
		if uri == callback {
			if w.Code != http.StatusFound || !strings.HasPrefix(location, callback+"&error=invalid_request&") {
				t.Errorf("matching callback: %d %q", w.Code, location)
			}
		} else if w.Code != http.StatusBadRequest || location != "" {
			t.Errorf("unregistered callback %q: %d %q", uri, w.Code, location)
		}
	}
}

// Client metadata is fetched only from the public internet: not from private networks, and not from 100.64.0.0/10,
// where NetBird and Tailscale peers live (a public, unauthenticated page could otherwise make the panel call them).
func TestClientMetadataIsFetchedOnlyFromPublicAddresses(t *testing.T) {
	for ip, public := range map[string]bool{"93.184.216.34": true, "2606:4700::1111": true, "100.64.0.1": false, "100.127.255.254": false,
		"10.0.0.1": false, "192.168.1.1": false, "172.16.0.1": false, "127.0.0.1": false, "::1": false, "169.254.169.254": false,
		"0.1.2.3": false, "198.18.0.1": false, "240.0.0.1": false, "fd00::1": false, "fe80::1": false, "192.0.0.8": false, "100.128.0.1": true,
		// IPv6 that reaches IPv4 or is not a plain public address: NAT64 to 10.0.0.1, 6to4 and Teredo, discard, documentation, site-local
		"64:ff9b::a00:1": false, "64:ff9b:1::1": false, "2002:a00:1::1": false, "2001:0:4136:e378::1": false, "100::1": false,
		"2001:db8::1": false, "fec0::1": false, "::ffff:10.0.0.1": false, "::ffff:93.184.216.34": true, "2a00:1450:4001::1": true} {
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
