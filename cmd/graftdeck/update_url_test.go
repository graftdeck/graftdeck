package main

import "testing"

// Releases come over https, or from this machine itself: over plain http whoever is on the path could replace both
// the binary and its checksum (they share an address).
func TestUpdateAddressMustBeHTTPSOrThisMachine(t *testing.T) {
	for u, ok := range map[string]bool{"https://releases.example.com/graftdeck": true, "http://127.0.0.1:8080/r": true, "http://localhost/r": true,
		"http://[::1]:9/r": true, "http://releases.example.com/graftdeck": false, "http://192.168.1.5/r": false, "ftp://x/r": false, "releases": false} {
		if err := updateURLOK(u); (err == nil) != ok {
			t.Errorf("%s: %v", u, err)
		}
	}
}
