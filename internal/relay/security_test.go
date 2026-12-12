package relay

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

type relayTransport func(*http.Request) (*http.Response, error)

func (f relayTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRelayErrorLogAndClearSiteData(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	defer slog.SetDefault(old)
	transport := http.DefaultTransport
	defer func() { http.DefaultTransport = transport }()
	http.DefaultTransport = relayTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/ok" {
			return nil, errors.New("device offline")
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Clear-Site-Data": {`"*"`}}, Body: io.NopCloser(strings.NewReader("ok"))}, nil
	})
	u, _ := url.Parse("http://engine.test")
	h := New(u, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/ok", nil))
	if w.Header().Get("Clear-Site-Data") != "" {
		t.Error("upstream can erase panel state")
	}
	p := "/" + strings.Repeat("x", 4000)
	for _, path := range []string{p, "/other", p, p} {
		w = httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 502 {
			t.Fatal(w.Code)
		}
	}
	if strings.Count(buf.String(), "relay.error") != 2 || strings.Contains(buf.String(), p) {
		t.Errorf("logged %d errors, longest path unbounded: %v", strings.Count(buf.String(), "relay.error"), strings.Contains(buf.String(), p))
	}
}

func TestReframeAllPoliciesAndWhitespace(t *testing.T) {
	h := http.Header{}
	h.Add("Content-Security-Policy", "default-src 'self'; FRAME-Ancestors\t*")
	h.Add("Content-Security-Policy", "img-src data:; frame-ancestors\nold; frame-ancestors\fother")
	Reframe(h, []string{"https://panel.test"})
	got := h.Values("Content-Security-Policy")
	if len(got) != 2 || got[0] != "default-src 'self'; frame-ancestors https://panel.test" || strings.Count(got[1], "frame-ancestors https://panel.test") != 2 || !strings.Contains(got[1], "img-src data:") {
		t.Fatalf("policies %q", got)
	}
}

func TestFrameAncestorsAcceptOnlyValidSources(t *testing.T) {
	u, err := url.Parse("http://engine.test")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		origins []string
		want    string
	}{
		{"mixed", []string{"http://127.0.0.1:7392", "http://[::1]:7392", "http://localhost:7392", "https://test.example; img-src *"}, "frame-ancestors http://127.0.0.1:7392 http://localhost:7392"},
		{"ipv6-only", []string{"https://[2001:db8::4]"}, "frame-ancestors 'none'"},
		{"same-origin", []string{"'self'", "http://[::1]:7392"}, "frame-ancestors 'self'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := http.Header{}
			Reframe(h, tc.origins)
			if got := h.Get("Content-Security-Policy"); got != tc.want {
				t.Errorf("proxied CSP = %q, want %q", got, tc.want)
			}
			v, err := newViewer(u, tc.origins, Viewer{Path: "/viewer"}, slog.Default())
			if err != nil {
				t.Fatal(err)
			}
			v.headers(h)
			if got := h.Get("Content-Security-Policy"); !strings.Contains(got, "; "+tc.want+";") {
				t.Errorf("viewer CSP = %q, want directive %q", got, tc.want)
			}
		})
	}
}
