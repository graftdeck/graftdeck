package panel

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/identity"
)

const inspectorOrigin = "https://inspector.appiumpro.com"

func TestWebDriverCORSPreflight(t *testing.T) {
	f := fixture(t)
	withoutCORS := f.h
	f.WebDriverCORSOrigins = []string{"http://localhost:4020", inspectorOrigin}
	withCORS := f.Handler()
	for _, tc := range []struct {
		method, path string
	}{
		{http.MethodPost, "/wd/hub/session"},
		{http.MethodPost, "/session"},
		{http.MethodGet, "/wd/hub/status"},
		{http.MethodGet, "/status"},
		{http.MethodDelete, "/session/id"},
		{http.MethodGet, "/wd/hub/session/id/source"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodOptions, tc.path, nil)
			r.Header.Set("Origin", inspectorOrigin)
			r.Header.Set("Access-Control-Request-Method", tc.method)
			r.Header.Set("Access-Control-Request-Headers", "authorization,content-type")
			w := httptest.NewRecorder()
			withCORS.ServeHTTP(w, r)
			if w.Code != http.StatusNoContent || w.Body.Len() != 0 {
				t.Fatalf("preflight = %d, body %q", w.Code, w.Body.String())
			}
			for header, want := range map[string]string{
				"Access-Control-Allow-Origin":  inspectorOrigin,
				"Access-Control-Allow-Methods": "GET, POST, DELETE",
				"Access-Control-Allow-Headers": "authorization, content-type",
				"Access-Control-Max-Age":       "600",
				"Vary":                         "Origin",
			} {
				if got := w.Header().Get(header); got != want {
					t.Errorf("%s = %q, want %q", header, got, want)
				}
			}
			if w.Header().Values("Access-Control-Allow-Credentials") != nil || w.Header().Get("WWW-Authenticate") != "" {
				t.Fatalf("unexpected preflight credentials or auth challenge: %v", w.Header())
			}
		})
	}
	for _, tc := range []struct {
		name    string
		h       http.Handler
		origins []string
	}{
		{"disabled", withoutCORS, []string{inspectorOrigin}},
		{"unlisted", withCORS, []string{inspectorOrigin + ".example.test"}},
		{"ambiguous", withCORS, []string{inspectorOrigin, "https://other.test"}},
		{"absent", withCORS, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodOptions, "/wd/hub/session", nil)
			for _, origin := range tc.origins {
				r.Header.Add("Origin", origin)
			}
			r.Header.Set("Access-Control-Request-Method", http.MethodPost)
			w := httptest.NewRecorder()
			tc.h.ServeHTTP(w, r)
			if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "DELETE, GET, HEAD, POST" {
				t.Fatalf("preflight = %d, headers %v", w.Code, w.Header())
			}
			assertWebDriverCORSResponse(t, w.Header(), "")
		})
	}
}

func TestWebDriverCORSResponseAndScope(t *testing.T) {
	f := fixture(t)
	f.WebDriverCORSOrigins = []string{inspectorOrigin}
	f.MCP = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	f.h = f.Handler()
	raw, _, err := f.Identity.CreateToken(identity.Agent, f.org, f.owner.ID, "Inspector", identity.Developer, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, path, origin string
		code                 int
		allowed              string
	}{
		{http.MethodGet, "/status", inspectorOrigin, http.StatusOK, inspectorOrigin},
		{http.MethodGet, "/wd/hub/status", inspectorOrigin, http.StatusOK, inspectorOrigin},
		{http.MethodGet, "/wd/hub/status", "http://inspector.appiumpro.com", http.StatusOK, ""},
		{http.MethodGet, "/status", "https://inspector.appiumpro.com:8443", http.StatusOK, ""},
		{http.MethodGet, "/api/automation", inspectorOrigin, http.StatusOK, ""},
		{http.MethodOptions, "/api/automation", inspectorOrigin, http.StatusMethodNotAllowed, ""},
		{http.MethodPost, "/mcp", inspectorOrigin, http.StatusNoContent, ""},
		{http.MethodOptions, "/mcp", inspectorOrigin, http.StatusMethodNotAllowed, ""},
		{http.MethodGet, "/wd/hub/unknown", inspectorOrigin, http.StatusNotFound, ""},
		{http.MethodOptions, "/wd/hub/unknown", inspectorOrigin, http.StatusMethodNotAllowed, ""},
		{http.MethodOptions, "/session/../mcp", inspectorOrigin, http.StatusTemporaryRedirect, ""},
	} {
		t.Run(tc.method+" "+tc.path+" "+tc.origin, func(t *testing.T) {
			r := f.req(tc.method, tc.path, raw, "")
			r.Header.Set("Origin", tc.origin)
			if tc.method == http.MethodOptions {
				r.Header.Del("Authorization")
				r.Header.Set("Access-Control-Request-Method", http.MethodPost)
			}
			w := httptest.NewRecorder()
			f.h.ServeHTTP(w, r)
			if w.Code != tc.code {
				t.Fatalf("status = %d, want %d, body %s", w.Code, tc.code, w.Body)
			}
			assertWebDriverCORSResponse(t, w.Header(), tc.allowed)
		})
	}
}

func TestWebDriverCORSCookieCannotAuthorize(t *testing.T) {
	f := fixture(t)
	f.WebDriverCORSOrigins = []string{inspectorOrigin}
	f.h = f.Handler()
	if w := f.call(http.MethodGet, "/api/automation", f.cookie, ""); w.Code != http.StatusOK {
		t.Fatalf("test cookie cannot authorize a panel request: %d %s", w.Code, w.Body)
	}
	for _, path := range []string{"/status", "/wd/hub/status"} {
		r := f.req(http.MethodGet, path, f.cookie, "")
		r.Header.Set("Origin", inspectorOrigin)
		w := httptest.NewRecorder()
		f.h.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%s with only a valid panel cookie = %d, want 401", path, w.Code)
		}
		assertWebDriverCORSResponse(t, w.Header(), inspectorOrigin)
	}
}

func assertWebDriverCORSResponse(t *testing.T, h http.Header, origin string) {
	t.Helper()
	vary := ""
	if origin != "" {
		vary = "Origin"
	}
	if h.Get("Access-Control-Allow-Origin") != origin || h.Get("Vary") != vary || h.Values("Access-Control-Allow-Credentials") != nil {
		t.Fatalf("response CORS headers = %v, want origin %q and Vary %q without credentials", h, origin, vary)
	}
}
