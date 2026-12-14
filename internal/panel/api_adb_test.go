package panel

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/session"
	"github.com/graftdeck/graftdeck/internal/store"
)

type adbTestBackend struct {
	fake
	addr string
}

func (b *adbTestBackend) ADBEndpoint(context.Context, backend.Device) (string, error) {
	return b.addr, nil
}

// A developer's adb reaches the session's device through POST /api/sessions/{id}/adb with Upgrade: graftdeck-adb:
// only whoever may drive the session gets a tunnel, and the tunnel ends once the session is no longer ready.
func TestADBTunnel(t *testing.T) {
	adbd, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer adbd.Close()
	go func() {
		for {
			c, err := adbd.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); _, _ = io.Copy(c, c) }()
		}
	}()
	check, creds := adbTunnelCheck, adbCredentialCheck
	adbTunnelCheck, adbCredentialCheck = 20*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { adbTunnelCheck, adbCredentialCheck = check, creds })

	dir := t.TempDir()
	st, err := store.New(filepath.Join(dir, "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	ids, err := identity.Open(filepath.Join(dir, "identity.json"))
	if err != nil {
		t.Fatal(err)
	}
	user, org, err := ids.Setup("owner@example.com", "Owner", "a test password", "Team")
	if err != nil {
		t.Fatal(err)
	}
	other, err := ids.CreateOrg("Other", user.ID)
	if err != nil {
		t.Fatal(err)
	}
	token := func(org string, role identity.Role) (string, string) {
		raw, tok, err := ids.CreateToken(identity.Agent, org, user.ID, string(role), role, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return raw, "token:" + tok.ID
	}
	owner, subject := token(org.ID, identity.Developer)
	second, secondTok, err := ids.CreateToken(identity.Agent, org.ID, user.ID, "second", identity.Admin, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	viewer, _ := token(org.ID, identity.Viewer)
	foreign, _ := token(other.ID, identity.Developer)
	m := &session.Manager{Store: st, Default: "fake", Backends: map[string]backend.Backend{"fake": &adbTestBackend{addr: adbd.Addr().String()}}}
	s := &Server{Manager: m, Identity: ids, PublicURL: "https://panel.example", Refresh: time.Second}
	x, err := m.Up(t.Context(), store.Actor{Org: org.ID, Owner: subject}, "", backend.Target{}, dir)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	open := func(tok string, upgrade bool) (net.Conn, *bufio.Reader, int) {
		t.Helper()
		c, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		head := fmt.Sprintf("POST /api/sessions/%s/adb HTTP/1.1\r\nHost: panel\r\nAuthorization: Bearer %s\r\nContent-Length: 0\r\n", x.ID, tok)
		if upgrade {
			head += "Connection: Upgrade\r\nUpgrade: graftdeck-adb\r\n"
		}
		if _, err := io.WriteString(c, head+"\r\n"); err != nil {
			t.Fatal(err)
		}
		r := bufio.NewReader(c)
		resp, err := http.ReadResponse(r, nil)
		if err != nil {
			t.Fatal(err)
		}
		return c, r, resp.StatusCode
	}
	for _, tc := range []struct {
		name    string
		tok     string
		upgrade bool
		want    int
	}{
		{"no upgrade", owner, false, http.StatusUpgradeRequired},
		{"viewer", viewer, true, http.StatusForbidden},
		{"other organization", foreign, true, http.StatusNotFound},
	} {
		c, _, code := open(tc.tok, tc.upgrade)
		c.Close()
		if code != tc.want {
			t.Errorf("%s: %d, want %d", tc.name, code, tc.want)
		}
	}

	c, r, code := open(owner, true)
	defer c.Close()
	if code != http.StatusSwitchingProtocols {
		t.Fatalf("owner: %d", code)
	}
	if _, err := io.WriteString(c, "CNXN host::\n"); err != nil {
		t.Fatal(err)
	}
	line, err := r.ReadString('\n')
	if err != nil || line != "CNXN host::\n" {
		t.Fatalf("through the tunnel: %q, %v", line, err)
	}
	// a token revoked while its tunnel is open ends the tunnel
	c2, r2, code := open(second, true)
	defer c2.Close()
	if code != http.StatusSwitchingProtocols {
		t.Fatalf("second token: %d", code)
	}
	if err := ids.RevokeToken(secondTok.ID); err != nil {
		t.Fatal(err)
	}
	c2.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := r2.ReadByte(); err == nil || strings.Contains(err.Error(), "timeout") {
		t.Fatalf("the tunnel stayed open after its token was revoked: %v", err)
	}
	// the owner's own tunnel is not affected by another token's revocation
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(c, "still\n"); err != nil {
		t.Fatal(err)
	}
	if line, err := r.ReadString('\n'); err != nil || line != "still\n" {
		t.Fatalf("the other tunnel ended too: %q, %v", line, err)
	}

	if _, err := m.Store.Update(x.ID, func(s *store.Session) error { s.State = store.Releasing; return nil }); err != nil {
		t.Fatal(err)
	}
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := r.ReadByte(); err == nil || strings.Contains(err.Error(), "timeout") {
		t.Fatalf("the tunnel stayed open after the session left ready: %v", err)
	}
}
