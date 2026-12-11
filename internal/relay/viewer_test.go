package relay

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// deviceServer stands in for x86sim serve: /api/me accepts the bearer token "good", every other path is "a page".
type deviceServer struct {
	*httptest.Server
	mu    sync.Mutex
	calls []string // "METHOD request-uri" of every request that reached it
	auth  []string // the Authorization header of each /api/me
}

func newDeviceServer(t *testing.T) *deviceServer {
	t.Helper()
	d := &deviceServer{}
	d.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		d.calls = append(d.calls, r.Method+" "+r.URL.RequestURI())
		if r.URL.Path == "/api/me" {
			d.auth = append(d.auth, r.Header.Get("Authorization"))
		}
		d.mu.Unlock()
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", x86simCSP)
		if r.URL.Path == "/api/me" {
			if r.Header.Get("Authorization") != "Bearer good" {
				http.Error(w, `{"error":"a token is needed"}`, http.StatusUnauthorized)
				return
			}
			fmt.Fprint(w, `{"role":"view","phone":"device-a64-x","owner":false}`)
			return
		}
		fmt.Fprint(w, "page "+r.URL.Path)
	}))
	t.Cleanup(d.Close)
	return d
}

func (d *deviceServer) seen() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.calls...)
}

func viewerRelay(t *testing.T, d *deviceServer, v Viewer) *httptest.Server {
	t.Helper()
	u, _ := url.Parse(d.URL)
	rl := httptest.NewServer(New(u, []string{"http://panel.local"}, WithViewer(v)))
	t.Cleanup(rl.Close)
	return rl
}

// get does not follow redirects, so a test sees them.
func get(t *testing.T, u string, hdr ...string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, u, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(b)
}

// The viewer's page is served only for a link the device server still accepts; the token reaches the device server in
// a header, never in an address; the page can be framed by the panel only and loads nothing from elsewhere.
func TestViewerPageNeedsALinkTheDeviceServerAccepts(t *testing.T) {
	d := newDeviceServer(t)
	rl := viewerRelay(t, d, Viewer{Path: "/graftdeck"})

	resp, body := get(t, rl.URL+"/graftdeck/?t=good&phone=device-a64-x&theme=dark")
	if resp.StatusCode != 200 || !strings.Contains(body, `src="viewer.js"`) || !strings.Contains(body, `src="../engine.js"`) {
		t.Fatalf("the viewer page: %d %s", resp.StatusCode, body)
	}
	csp := resp.Header.Get("Content-Security-Policy")
	for _, want := range []string{"frame-ancestors http://panel.local", "script-src 'self'", "style-src 'self'", "default-src 'self'", "base-uri 'none'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("Content-Security-Policy lacks %q: %s", want, csp)
		}
	}
	if strings.Contains(csp, "unsafe") {
		t.Errorf("the viewer needs no unsafe source: %s", csp)
	}
	if resp.Header.Get("X-Frame-Options") != "" || resp.Header.Get("Referrer-Policy") != "no-referrer" || resp.Header.Get("Cache-Control") != "no-store" ||
		resp.Header.Get("X-Content-Type-Options") != "nosniff" || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		t.Errorf("headers: %v", resp.Header)
	}
	if len(d.auth) != 1 || d.auth[0] != "Bearer good" {
		t.Fatalf("the link was not confirmed with the device server: %v", d.auth)
	}
	for _, c := range d.seen() {
		if strings.Contains(c, "good") {
			t.Fatalf("the token travelled in an address to the device server: %s", c)
		}
	}

	// a token the device server refuses (expired, revoked), no token, no device: a notice, never the viewer
	for _, q := range []string{"?t=bad&phone=device-a64-x", "", "?t=good", "?phone=device-a64-x"} {
		resp, body := get(t, rl.URL+"/graftdeck/"+q)
		if resp.StatusCode != http.StatusForbidden || strings.Contains(body, "viewer.js") || strings.Contains(body, "engine.js") {
			t.Errorf("%q: %d %s", q, resp.StatusCode, body)
		}
		if resp.Header.Get("Cache-Control") != "no-store" || !strings.Contains(resp.Header.Get("Content-Security-Policy"), "frame-ancestors http://panel.local") {
			t.Errorf("%q: notice headers %v", q, resp.Header)
		}
	}
	if _, body := get(t, rl.URL+"/graftdeck/?t=bad&phone=device-a64-x"); !strings.Contains(body, "This link has expired") {
		t.Errorf("an expired link does not say so: %s", body)
	}

	// without the last slash the page's own files would resolve one level up: the relay adds it and keeps the query
	resp, _ = get(t, rl.URL+"/graftdeck?t=good&phone=device-a64-x")
	if resp.StatusCode != http.StatusTemporaryRedirect || resp.Header.Get("Location") != "/graftdeck/?t=good&phone=device-a64-x" {
		t.Fatalf("redirect: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func TestViewerSaysWhenTheDeviceServerIsDown(t *testing.T) {
	d := newDeviceServer(t)
	rl := viewerRelay(t, d, Viewer{Path: "/graftdeck", Timeout: 2 * time.Second})
	d.Close()
	resp, body := get(t, rl.URL+"/graftdeck/?t=good&phone=device-a64-x")
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(body, "does not answer") || strings.Contains(body, "good") || strings.Contains(body, "viewer.js") {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
}

// Under its path the viewer answers for its own three addresses only: nothing there reaches the device server, a
// file by name, or a path that climbs out. Its files are plain and revalidated by ETag.
func TestViewerServesOnlyItsOwnFiles(t *testing.T) {
	d := newDeviceServer(t)
	u, _ := url.Parse(d.URL)
	h := New(u, []string{"http://panel.local"}, WithViewer(Viewer{Path: "/graftdeck"}))
	serve := func(method, path string, hdr ...string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://relay.local/", nil)
		req.URL.Path = path // as it arrives, not cleaned
		for i := 0; i+1 < len(hdr); i += 2 {
			req.Header.Set(hdr[i], hdr[i+1])
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	for path, ctype := range map[string]string{"/graftdeck/viewer.js": "text/javascript", "/graftdeck/viewer.css": "text/css"} {
		w := serve("GET", path)
		if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), ctype) || w.Body.Len() == 0 || w.Header().Get("ETag") == "" {
			t.Fatalf("%s: %d %v", path, w.Code, w.Header())
		}
		if again := serve("GET", path, "If-None-Match", w.Header().Get("ETag")); again.Code != http.StatusNotModified || again.Body.Len() != 0 {
			t.Errorf("%s with its ETag: %d", path, again.Code)
		}
		if head := serve("HEAD", path); head.Code != 200 || head.Body.Len() != 0 {
			t.Errorf("HEAD %s: %d, %d bytes", path, head.Code, head.Body.Len())
		}
	}
	for _, path := range []string{"/graftdeck/index.html", "/graftdeck/notice.html", "/graftdeck/../engine.js", "/graftdeck/../api/me", "/graftdeck/viewer.js/..",
		"/graftdeck/./viewer.js", "/graftdeck//", "/graftdeck/api/me", "/graftdeck/ws/device", "/graftdeck/viewer.go", "/graftdeck/..%2fapi%2fme"} {
		if w := serve("GET", path); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d %s", path, w.Code, w.Body.String())
		}
	}
	for _, m := range []string{"POST", "PUT", "DELETE"} {
		if w := serve(m, "/graftdeck/"); w.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: %d", m, w.Code)
		}
	}
	if calls := d.seen(); len(calls) != 0 {
		t.Fatalf("requests under the viewer's path reached the device server: %v", calls)
	}
}

// With a viewer, everything outside its path is still the device server's: its pages, its scripts, its API, and a
// path that only starts like the viewer's.
func TestRelayStillPassesTheDeviceServersPages(t *testing.T) {
	d := newDeviceServer(t)
	rl := viewerRelay(t, d, Viewer{Path: "/graftdeck"})
	for _, p := range []string{"/?t=abc&phone=device-a64-x", "/engine.js", "/api/phones", "/graftdeckx", "/graftdeck-other/page"} {
		resp, body := get(t, rl.URL+p)
		want := "page " + strings.SplitN(p, "?", 2)[0]
		if resp.StatusCode != 200 || body != want {
			t.Fatalf("%s: %d %q", p, resp.StatusCode, body)
		}
		if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors http://panel.local") || !strings.Contains(csp, "'wasm-unsafe-eval'") || resp.Header.Get("X-Frame-Options") != "" {
			t.Fatalf("%s: the device server's page was not reframed: %s", p, csp)
		}
	}
	calls := d.seen()
	if len(calls) != 5 || calls[0] != "GET /?t=abc&phone=device-a64-x" {
		t.Fatalf("calls: %v", calls)
	}
}

// A path that cannot be a viewer's leaves the relay as it was: the path belongs to the device server.
func TestRelayWithoutAUsableViewerPath(t *testing.T) {
	for _, p := range []string{"", "/api", "graftdeck", "/a/b", "/Graftdeck", "/gd/"} {
		d := newDeviceServer(t)
		rl := viewerRelay(t, d, Viewer{Path: p})
		resp, body := get(t, rl.URL+"/graftdeck/?t=good&phone=x")
		if resp.StatusCode != 200 || body != "page /graftdeck/" {
			t.Errorf("viewer path %q: %d %q", p, resp.StatusCode, body)
		}
	}
}

func TestCheckViewerPath(t *testing.T) {
	for _, ok := range []string{"", "/graftdeck", "/gd", "/screen-1", "/v_2"} {
		if err := CheckViewerPath(ok); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"/", "graftdeck", "/graftdeck/", "/a/b", "/Graftdeck", "/api", "/ws", "/mcp", "/oauth", "/..", "/a b", "/a?b", "/-a", "/" + strings.Repeat("a", 80)} {
		if err := CheckViewerPath(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestViewerLink(t *testing.T) {
	for _, c := range []struct{ viewer, link, want string }{
		{"/graftdeck", "/?t=abc&phone=device-a64-x", "/graftdeck/?t=abc&phone=device-a64-x"},
		{"/gd", "?t=a%2Bb&phone=p", "/gd/?t=a%2Bb&phone=p"},
		{"/graftdeck", "/?t=abc", ""},                     // the device server's own pages (its hub): not one device
		{"/graftdeck", "/?phone=device-a64-x", ""},        // no token
		{"/graftdeck", "/hub?t=abc&phone=p", ""},          // not a share link's address
		{"", "/?t=abc&phone=device-a64-x", ""},            // no viewer
		{"/api", "/?t=abc&phone=device-a64-x", ""},        // not a viewer's path
		{"/graftdeck", "/?t=abc&phone=p%zz", ""},          // not a query
		{"/graftdeck", "http://[::1]:namedport/?t=a", ""}, // not an address
	} {
		got, ok := ViewerLink(c.viewer, c.link)
		if got != c.want || ok != (c.want != "") {
			t.Errorf("ViewerLink(%q, %q) = %q, %v; want %q", c.viewer, c.link, got, ok, c.want)
		}
	}
}
