package panel

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

// The page must name every script and style with this process's stamp (a browser must never run an old build's script
// against a new server), and every file it names must be in the binary.
func TestIndexNamesEveryAssetWithAStampAndTheyExist(t *testing.T) {
	h := newBareEnv(t).s.Handler()
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
	if rr.Code != http.StatusOK || !strings.Contains(rr.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("index: %d %s", rr.Code, rr.Header().Get("Content-Type"))
	}
	page := rr.Body.String()
	refs := regexp.MustCompile(`(?:src|href)="([^"]+\.(?:js|css))(\?v=\d+)?"`).FindAllStringSubmatch(page, -1)
	if len(refs) < 5 {
		t.Fatalf("the page names %d scripts and styles", len(refs))
	}
	sub, _ := fs.Sub(webFS, "web")
	for _, r := range refs {
		if r[2] == "" {
			t.Errorf("%s is named without a stamp", r[1])
		}
		if _, err := fs.Stat(sub, r[1]); err != nil {
			t.Errorf("%s is named by the page but not in the binary: %v", r[1], err)
		}
		got := httptest.NewRecorder()
		h.ServeHTTP(got, httptest.NewRequest(http.MethodGet, "/"+r[1], nil))
		if got.Code != http.StatusOK {
			t.Errorf("GET /%s: %d", r[1], got.Code)
		}
	}
	// every script in js/ is loaded by the page: a file nobody loads is dead code in the binary
	all, _ := fs.Glob(sub, "js/*.js")
	for _, f := range all {
		if !strings.Contains(page, `src="`+f+`?v=`) {
			t.Errorf("%s is in the binary but the page does not load it", f)
		}
	}
}

// The page may run only this server's scripts, may frame only the device relay, and may not be framed itself; every
// answer keeps its declared content type.
func TestPageSecurityHeaders(t *testing.T) {
	e := newBareEnv(t)
	e.s.DevicePublicURL = "http://sim.example:7391/relay"
	for _, path := range []string{"/", "/js/core.js", "/app.css"} {
		rr := httptest.NewRecorder()
		e.s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
		csp := rr.Header().Get("Content-Security-Policy")
		for _, want := range []string{"script-src 'self';", "frame-src 'self' http://sim.example:7391;", "frame-ancestors 'none'", "object-src 'none'", "base-uri 'none'"} {
			if !strings.Contains(csp, want) {
				t.Errorf("%s: the policy lacks %q: %s", path, want, csp)
			}
		}
		if strings.Contains(csp, "script-src 'self' 'unsafe") || rr.Header().Get("X-Frame-Options") != "DENY" || rr.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: headers %v", path, rr.Header())
		}
	}
	rr := httptest.NewRecorder()
	e.s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/auth/state", nil))
	if rr.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("an API answer without nosniff: %v", rr.Header())
	}
	// no script or handler is written into the page itself: the policy would stop it
	sub, _ := fs.Sub(webFS, "web")
	page, _ := fs.ReadFile(sub, "index.html")
	if regexp.MustCompile(`(?i)<script(?:\s[^>]*)?>[^<]|\son[a-z]+="`).Match(page) {
		t.Error("index.html holds an inline script or an inline event handler")
	}
}

// The browser tab shows the Graftdeck mark: the page links the icon and the server answers it as an SVG image.
func TestPageServesTheLogoAsItsIcon(t *testing.T) {
	e := newBareEnv(t)
	rr := httptest.NewRecorder()
	e.s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
	if !strings.Contains(rr.Body.String(), `rel="icon" href="favicon.svg`) || !strings.Contains(rr.Body.String(), `class="mark-accent"`) {
		t.Fatal("the page links no icon or shows no logo in the sidebar")
	}
	rr = httptest.NewRecorder()
	e.s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/favicon.svg", nil))
	if rr.Code != http.StatusOK || !strings.HasPrefix(rr.Header().Get("Content-Type"), "image/svg+xml") || !strings.Contains(rr.Body.String(), "<svg") {
		t.Fatalf("favicon: %d %q", rr.Code, rr.Header().Get("Content-Type"))
	}
}
