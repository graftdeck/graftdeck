package relay

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// x86sim's real headers (11 Dec 2026, x86sim serve 0.12.6): the page must become frameable by the panel only.
const x86simCSP = "default-src 'self'; img-src 'self' blob: data:; media-src 'self' blob:; connect-src 'self' ws: wss:; style-src 'self'; script-src 'self' 'wasm-unsafe-eval'; worker-src 'self' blob:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'"

func TestReframeReplacesOnlyFrameAncestors(t *testing.T) {
	h := http.Header{}
	h.Set("X-Frame-Options", "DENY")
	h.Set("Content-Security-Policy", x86simCSP)
	Reframe(h, []string{"http://127.0.0.1:7390"})
	if h.Get("X-Frame-Options") != "" {
		t.Fatalf("X-Frame-Options kept: %q", h.Get("X-Frame-Options"))
	}
	csp := h.Get("Content-Security-Policy")
	if !strings.Contains(csp, "frame-ancestors http://127.0.0.1:7390") || strings.Contains(csp, "frame-ancestors 'none'") {
		t.Fatalf("frame-ancestors not replaced: %s", csp)
	}
	for _, keep := range []string{"script-src 'self' 'wasm-unsafe-eval'", "connect-src 'self' ws: wss:", "base-uri 'none'", "form-action 'self'"} {
		if !strings.Contains(csp, keep) {
			t.Fatalf("directive %q lost: %s", keep, csp)
		}
	}
}

func TestReframeAddsDirectiveWhenMissing(t *testing.T) {
	h := http.Header{}
	h.Set("Content-Security-Policy", "default-src 'self'")
	Reframe(h, []string{"https://panel.example"})
	if got := h.Get("Content-Security-Policy"); got != "default-src 'self'; frame-ancestors https://panel.example" {
		t.Fatalf("csp = %q", got)
	}
	h = http.Header{}
	Reframe(h, nil)
	if got := h.Get("Content-Security-Policy"); got != "frame-ancestors 'none'" {
		t.Fatalf("no origins must forbid framing, csp = %q", got)
	}
}

// The relay passes paths, queries and the Host header through, and rewrites the frame headers on the way back.
func TestRelayPassesRequestsAndReframes(t *testing.T) {
	var gotHost, gotURI string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost, gotURI = r.Host, r.URL.RequestURI()
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", x86simCSP)
		fmt.Fprint(w, "page")
	}))
	defer up.Close()
	u, _ := url.Parse(up.URL)
	rl := httptest.NewServer(New(u, []string{"http://panel.local"}))
	defer rl.Close()
	resp, err := http.Get(rl.URL + "/?t=abc&phone=device-a64-x")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != "page" || gotURI != "/?t=abc&phone=device-a64-x" {
		t.Fatalf("body %q uri %q", b, gotURI)
	}
	if want := strings.TrimPrefix(rl.URL, "http://"); gotHost != want {
		t.Fatalf("Host = %q, want the relay's own %q (x86sim compares Host with Origin)", gotHost, want)
	}
	if resp.Header.Get("X-Frame-Options") != "" || !strings.Contains(resp.Header.Get("Content-Security-Policy"), "frame-ancestors http://panel.local") {
		t.Fatalf("headers not reframed: %v", resp.Header)
	}
}

// The live screen and touch input are WebSockets: an Upgrade must reach the device server and both directions flow.
func TestRelayPassesWebSocketUpgrade(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") != "websocket" {
			http.Error(w, "no upgrade", 400)
			return
		}
		c, brw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer c.Close()
		brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		brw.Flush()
		line, _ := brw.ReadString('\n')
		brw.WriteString("echo:" + line)
		brw.Flush()
	}))
	defer up.Close()
	u, _ := url.Parse(up.URL)
	rl := httptest.NewServer(New(u, []string{"http://panel.local"}))
	defer rl.Close()
	c, err := net.Dial("tcp", strings.TrimPrefix(rl.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprintf(c, "GET /ws HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n", strings.TrimPrefix(rl.URL, "http://"))
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("status %d", resp.StatusCode)
	}
	fmt.Fprint(c, "tap 10 20\n")
	got, _ := br.ReadString('\n')
	if got != "echo:tap 10 20\n" {
		t.Fatalf("got %q", got)
	}
}

func TestRelayAnswers502WhenDeviceServerIsDown(t *testing.T) {
	u, _ := url.Parse("http://127.0.0.1:1")
	rl := httptest.NewServer(New(u, nil))
	defer rl.Close()
	resp, err := http.Get(rl.URL + "/api/phones")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status %d, want 502", resp.StatusCode)
	}
}
