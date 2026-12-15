package panel

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/mcp"
	"github.com/graftdeck/graftdeck/internal/store"
)

func configureAddresses(t *testing.T, s *Server, raw string) {
	t.Helper()
	cfg, err := config.Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	s.Listen, s.PublicURL, s.PublicURLDefault = cfg.Panel.Listen, cfg.Panel.PublicURL, cfg.Panel.PublicURLDefault
	s.DevicePublicURL, s.DeviceURLDefault = cfg.Panel.DevicePublicURL, cfg.Panel.DeviceURLDefault
}

func TestLocalFramesAndConsole(t *testing.T) {
	f := fixture(t)
	configureAddresses(t, f.Server, `{"panel":{"device_listen":"127.0.0.1:7391"}}`)
	f.SetDeviceViewer("/viewer")
	v := &liveFake{link: "/?phone=d&t=one"}
	f.Manager.Backends["fake"] = v
	x, err := f.Manager.Up(t.Context(), store.Actor{Org: f.org}, "fake", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"localhost", "127.0.0.1", "[::1]"} {
		origin, relay := "http://"+host+":7390", "http://"+host+":7391"
		if host == "[::1]" {
			// An IPv4-only relay has no listener on [::1].
			relay = "http://127.0.0.1:7391"
		}
		if slices.Contains(f.FrameAncestors(), origin) != (host != "[::1]") {
			t.Fatal(f.FrameAncestors())
		}
		for _, path := range []string{"/", "/api/sessions/" + x.ID + "/live", "/api/backends/fake/ui"} {
			method := "POST"
			if path == "/" {
				method = "GET"
			}
			r := f.req(method, path, f.cookie, "")
			r.Host = host + ":7390"
			r.Header.Set("Origin", origin)
			w := httptest.NewRecorder()
			f.h.ServeHTTP(w, r)
			if w.Code != 200 {
				t.Fatal(path, w.Code, w.Body.String())
			}
			if path == "/" {
				csp := w.Header().Get("Content-Security-Policy")
				for _, d := range []string{"connect-src", "frame-src"} {
					if !strings.Contains(csp, d+" 'self' "+relay+";") {
						t.Error(csp)
					}
				}
			} else if !strings.Contains(w.Body.String(), relay+"/") {
				t.Fatal(path, w.Body.String())
			}
		}
	}
	for _, raw := range []string{`{"panel":{"public_url":"http://127.0.0.1:7390"}}`, `{"panel":{"public_url":"https://panel.example"}}`, `{"panel":{"listen":"0.0.0.0:7390"}}`, `{"panel":{"listen":"192.0.2.1:7390"}}`} {
		configureAddresses(t, f.Server, raw)
		if slices.Contains(f.FrameAncestors(), "http://localhost:7390") {
			t.Fatal("widened framing", raw)
		}
	}
}

func TestFrameAncestorsOmitIPv6LiteralsFromExplicitAddresses(t *testing.T) {
	f := fixture(t)
	configureAddresses(t, f.Server, `{"panel":{"public_url":"https://[2001:db8::1]:7392","listen":"[::1]:7390"}}`)
	if got := f.FrameAncestors(); len(got) != 0 {
		t.Fatalf("IPv6-only frame ancestors: %v", got)
	}
	configureAddresses(t, f.Server, `{"panel":{"listen":"[::1]:7390"}}`)
	if got := f.FrameAncestors(); !slices.Equal(got, []string{"http://localhost:7390", "http://127.0.0.1:7390"}) {
		t.Fatalf("loopback frame ancestors: %v", got)
	}
}

func TestRequestLinkAddresses(t *testing.T) {
	f := fixture(t)
	configureAddresses(t, f.Server, "")
	token, _, err := f.Identity.CreateToken(identity.Agent, f.org, "", "admin", identity.Admin, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	ms := mcp.New("test", "test", "")
	mcp.Register(ms, mcp.Deps{Manager: f.Manager, Uploads: f.Uploads, PanelURL: f.PublicURL})
	f.MCP = ms.HTTP(MCPIdentity)
	f.h = f.Handler()
	sid := ""
	for _, tc := range []struct{ host, explicit, want string }{
		{"localhost:7390", "", "http://localhost:7390"},
		{"[::1]:7390", "", "http://[::1]:7390"},
		{"evil.example:7390", "", "http://127.0.0.1:7390"},
		{"localhost:7391", "", "http://127.0.0.1:7390"},
		{"localhost:7390", "http://127.0.0.1:7390", "http://127.0.0.1:7390"},
		{"localhost:7390", "https://deck.example", "https://deck.example"},
	} {
		configureAddresses(t, f.Server, `{"panel":{"public_url":"`+tc.explicit+`"}}`)
		for _, route := range []struct{ method, path, body, suffix string }{
			{"GET", "/api/me", "", ""},
			{"GET", "/api/automation", "", "/wd/hub"},
			{"GET", "/.well-known/oauth-authorization-server", "", "/oauth/token"},
			{"GET", "/.well-known/oauth-protected-resource/mcp", "", "/mcp"},
			{"POST", "/api/org/invites", "{}", "/#/invite/"},
			{"POST", "/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"upload_start","arguments":{"name":"App.zip","size":128}}}`, "/api/uploads/"},
			{"POST", "/mcp", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"status","arguments":{}}}`, ""},
			{"POST", "/mcp", `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"webdriver_info","arguments":{}}}`, "/wd/hub"},
		} {
			r := f.req(route.method, route.path, token, route.body)
			r.Host = tc.host
			r.Header.Set("X-Forwarded-Host", "untrusted.example")
			r.Header.Set("Mcp-Session-Id", sid)
			w := httptest.NewRecorder()
			f.h.ServeHTTP(w, r)
			if route.path == "/mcp" {
				sid = w.Header().Get("Mcp-Session-Id")
			}
			if w.Code != 200 || !strings.Contains(w.Body.String(), tc.want+route.suffix) {
				t.Fatal(tc, route.path, w.Code, w.Body.String())
			}
		}
	}
}

func TestWildcardUsesLocalDestination(t *testing.T) {
	s := &Server{}
	configureAddresses(t, s, `{"panel":{"listen":":7390"}}`)
	for _, host := range []string{"192.0.2.8:7390", "192.0.2.9:7390", "other:7390", "192.0.2.8:9000"} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Host = host
		r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP("192.0.2.8"), Port: 7390}))
		if got := s.base(r); got != "http://192.0.2.8:7390" {
			t.Fatal(host, got)
		}
	}
}
