package relay

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// Browsers send a host's cookies to every port of it, so the relay gets the panel's sign-in cookie. It must not reach
// the device server, the device server must not set a cookie with the panel's name, and a failed relay must not tell
// an unauthenticated visitor where the device server is.
func TestRelayKeepsThePanelsCookiesAndTheDeviceServersAddressToItself(t *testing.T) {
	var gotCookie string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCookie = r.Header.Get("Cookie")
		http.SetCookie(w, &http.Cookie{Name: "graftdeck_session_7390", Value: "planted"})
		http.SetCookie(w, &http.Cookie{Name: "x86sim", Value: "own"})
		io.WriteString(w, "ok")
	}))
	u, _ := url.Parse(up.URL)
	rl := httptest.NewServer(New(u, []string{"http://panel.local"}))
	defer rl.Close()
	req, _ := http.NewRequest("GET", rl.URL+"/", nil)
	req.Header.Set("Cookie", "graftdeck_session_7390=SECRET; x86sim=keep; graftdeck_theme=dark")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if strings.Contains(gotCookie, "SECRET") || strings.Contains(gotCookie, "graftdeck_") || !strings.Contains(gotCookie, "x86sim=keep") {
		t.Fatalf("cookies the device server got: %q", gotCookie)
	}
	set := strings.Join(resp.Header.Values("Set-Cookie"), " | ")
	if strings.Contains(set, "graftdeck_session") || !strings.Contains(set, "x86sim=own") {
		t.Fatalf("cookies passed back to the browser: %q", set)
	}

	up.Close() // the device server is gone: the answer names no address
	resp, err = http.Get(rl.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway || strings.Contains(string(b), u.Host) || strings.Contains(string(b), "127.0.0.1") {
		t.Fatalf("failed relay: %d %q", resp.StatusCode, b)
	}
}
