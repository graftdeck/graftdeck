package identity

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestValidRedirectRequiresHTTPSOrHTTPLoopback(t *testing.T) {
	for _, tc := range []struct {
		name, uri string
		valid     bool
	}{
		{"https with query", "https://client.example/callback?source=mcp", true},
		{"localhost", "http://localhost:9876/callback", true},
		{"ipv4 loopback", "http://127.0.0.1:9876/callback", true},
		{"ipv6 loopback", "http://[::1]:9876/callback", true},
		{"remote http", "http://client.example/callback", false},
		{"localhost lookalike", "http://localhost.example/callback", false},
		{"relative", "/callback", false},
		{"missing scheme", "//client.example/callback", false},
		{"fragment", "https://client.example/callback#fragment", false},
		{"malformed", "https://%XX/callback", false},
		{"custom scheme", "app://localhost/callback", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidRedirect(tc.uri); (err == nil) != tc.valid {
				t.Fatalf("ValidRedirect(%q) = %v, want valid=%t", tc.uri, err, tc.valid)
			}
		})
	}
}

func TestRegisteredClientKeepsCallbackAddressesAndConsentLabel(t *testing.T) {
	s := newStore(t)
	redirects := []string{"https://client.example/callback?origin=mcp", "http://[::1]:9876/callback"}
	c, err := s.RegisterClient("  Example\t Agent  ", redirects)
	if err != nil || !strings.HasPrefix(c.ID, "gdc_") {
		t.Fatalf("register client: %+v, %v", c, err)
	}
	unnamed, err := s.RegisterClient(" \t ", redirects[:1])
	if err != nil || unnamed.ID == c.ID {
		t.Fatalf("register unnamed client: %+v, %v", unnamed, err)
	}
	reopened, err := Open(s.Path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := reopened.Client(c.ID)
	if err != nil || ClientLabel(got) != "Example Agent" || !reflect.DeepEqual(got.RedirectURIs, redirects) {
		t.Fatalf("stored client: %+v, %v", got, err)
	}
	got, err = reopened.Client(unnamed.ID)
	if err != nil || ClientLabel(got) != "MCP client" {
		t.Fatalf("default consent label: %+v, %v", got, err)
	}
	// Existing records can have surrounding whitespace in their names.
	if got := ClientLabel(Client{Name: "  Legacy client\t"}); got != "Legacy client" {
		t.Fatalf("legacy label = %q", got)
	}
	if _, err := reopened.Client("gdc_missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown client: %v", err)
	}
}

func TestRegisterClientRejectsInvalidRedirectLists(t *testing.T) {
	s := newStore(t)
	tooMany := make([]string, 11)
	for i := range tooMany {
		tooMany[i] = "https://client.example/callback"
	}
	for _, tc := range []struct {
		name      string
		redirects []string
		want      string
	}{
		{"empty", nil, "1 to 10"},
		{"too many", tooMany, "1 to 10"},
		{"one unsafe callback", []string{"https://client.example/callback", "http://remote.example/callback"}, "must be https"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := s.RegisterClient("Example", tc.redirects)
			if err == nil || !strings.Contains(err.Error(), tc.want) || c.ID != "" {
				t.Fatalf("invalid registration: %+v, %v", c, err)
			}
		})
	}
}

func TestClientCapacityPreservesUsedRegistrations(t *testing.T) {
	now := time.Now().UTC()
	redirects := []string{"https://client.example/callback"}
	for _, tc := range []struct {
		name        string
		unused      []int
		wantEvicted int
	}{
		{"oldest unused is evicted", []int{3, 8}, 8},
		{"full of used clients", nil, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStore(t)
			// Seed a full on-disk registry without making a thousand writes.
			clients := make([]Client, MaxClients)
			for i := range clients {
				clients[i] = Client{ID: fmt.Sprintf("gdc_existing_%d", i), Name: "Existing client",
					RedirectURIs: redirects, Created: now.Add(-time.Duration(i+1) * time.Hour), LastUsed: &now}
			}
			for _, i := range tc.unused {
				clients[i].LastUsed = nil
			}
			raw, err := json.Marshal(Data{Version: dataVersion, Clients: clients})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(s.Path, raw, 0600); err != nil {
				t.Fatal(err)
			}

			added, err := s.RegisterClient("New client", redirects)
			if tc.wantEvicted == -1 {
				if err == nil || !strings.Contains(err.Error(), "too many registered clients") || added.ID != "" {
					t.Fatalf("full registry accepted a new client: %+v, %v", added, err)
				}
			} else {
				if err != nil || added.ID == "" {
					t.Fatalf("registration should use the evicted slot: %+v, %v", added, err)
				}
				if got, err := s.Client(added.ID); err != nil || got.Name != "New client" {
					t.Fatalf("new client not found: %+v, %v", got, err)
				}
			}
			for i, original := range clients {
				_, err := s.Client(original.ID)
				if i == tc.wantEvicted {
					if !errors.Is(err, ErrNotFound) {
						t.Fatalf("oldest unused client still registered: %v", err)
					}
				} else if err != nil {
					t.Fatalf("registration %q was lost: %v", original.ID, err)
				}
			}
		})
	}
}
