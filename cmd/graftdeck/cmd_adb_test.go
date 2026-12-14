package main

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
)

func TestADBTunnelURL(t *testing.T) {
	for _, tc := range []struct {
		base, want, err string
		insecure        bool
	}{
		{"https://panel.example/", "https://panel.example/api/sessions/s%2F1/adb", "", false},
		{"http://127.0.0.1:7390", "http://127.0.0.1:7390/api/sessions/s%2F1/adb", "", false},
		{"http://panel.example", "", "https", false},
		{"http://panel.example", "http://panel.example/api/sessions/s%2F1/adb", "", true},
		{"ftp://panel.example", "", "not an http(s) URL", true},
		{"", "", "not an http(s) URL", false},
	} {
		got, err := adbTunnelURL(tc.base, "s/1", tc.insecure)
		if got != tc.want || (tc.err == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.err) {
			t.Errorf("%q: %q, %v", tc.base, got, err)
		}
	}
}

// The client sends the token and the upgrade, and after 101 the body is the tunnel; any other answer is an error
// that says what the panel said.
func TestOpenADBTunnel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" || r.Header.Get("Upgrade") != "graftdeck-adb" || r.Method != http.MethodPost {
			http.Error(w, "refused", http.StatusForbidden)
			return
		}
		c, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer c.Close()
		io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: graftdeck-adb\r\nConnection: Upgrade\r\n\r\n")
		line, _ := rw.ReadString('\n')
		io.WriteString(c, "echo "+line)
	}))
	defer srv.Close()
	tunnel, err := openADBTunnel(t.Context(), srv.URL+"/api/sessions/x/adb", "tok")
	if err != nil {
		t.Fatal(err)
	}
	defer tunnel.Close()
	io.WriteString(tunnel, "hello\n")
	if line, err := bufio.NewReader(tunnel).ReadString('\n'); err != nil || line != "echo hello\n" {
		t.Fatalf("through the tunnel: %q, %v", line, err)
	}
	if _, err := openADBTunnel(t.Context(), srv.URL+"/api/sessions/x/adb", "wrong"); err == nil || !strings.Contains(err.Error(), "403") || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("refused tunnel: %v", err)
	}
}

// Once the panel refuses a tunnel (here: the session closed after the first one), `graftdeck adb` ends with that
// answer instead of printing it for every reconnect of adb.
func TestCmdADBEndsWhenThePanelRefuses(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) > 1 {
			http.Error(w, `{"error":"session s1 is closed, not ready"}`, http.StatusBadRequest)
			return
		}
		c, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: graftdeck-adb\r\nConnection: Upgrade\r\n\r\n")
		c.Close()
	}))
	defer srv.Close()
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := free.Addr().String()
	free.Close()
	t.Setenv("GRAFTDECK_TOKEN", "tok")
	done := make(chan error, 1)
	go func() { done <- cmdADB(config.Config{}, []string{"s1", "-url", srv.URL, "-listen", addr}) }()
	var c net.Conn
	for i := 0; i < 100; i++ {
		if c, err = net.Dial("tcp", addr); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "ended") || !strings.Contains(err.Error(), "closed, not ready") {
			t.Fatalf("cmdADB: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("graftdeck adb kept running after the panel refused the tunnel")
	}
}

// Over HTTPS (any panel not on this machine) the upgrade works the same: the client stays on HTTP/1.1 through TLS.
func TestOpenADBTunnelOverTLS(t *testing.T) {
	// the server offers HTTP/2 as a TLS panel behind a modern proxy does; an upgrade has no place in HTTP/2
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") != "graftdeck-adb" || r.ProtoMajor != 1 {
			http.Error(w, "refused", http.StatusBadRequest)
			return
		}
		c, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer c.Close()
		io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: graftdeck-adb\r\nConnection: Upgrade\r\n\r\n")
		line, _ := rw.ReadString('\n')
		io.WriteString(c, "tls "+line)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	old := adbTunnelClient
	tr := old.Transport.(*http.Transport).Clone()
	tr.TLSClientConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig
	adbTunnelClient = &http.Client{Transport: tr}
	t.Cleanup(func() { adbTunnelClient = old })
	url, err := adbTunnelURL(srv.URL, "s1", false)
	if err != nil || !strings.HasPrefix(url, "https://") {
		t.Fatalf("%q, %v", url, err)
	}
	tunnel, err := openADBTunnel(t.Context(), url, "tok")
	if err != nil {
		t.Fatal(err)
	}
	defer tunnel.Close()
	io.WriteString(tunnel, "hello\n")
	if line, err := bufio.NewReader(tunnel).ReadString('\n'); err != nil || line != "tls hello\n" {
		t.Fatalf("through the TLS tunnel: %q, %v", line, err)
	}
}
