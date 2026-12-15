package projects

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestGitTransportLive uses real Git and an empty smart HTTPS repo on loopback.
func TestGitTransportLive(t *testing.T) {
	if os.Getenv("GRAFTDECK_CHECK_GIT_TRANSPORT") != "1" {
		t.Skip("set GRAFTDECK_CHECK_GIT_TRANSPORT=1 to run real Git against a local TLS listener")
	}
	const host = "git.graftdeck.invalid"
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	cert := &x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: []string{host}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	var good, redirected atomic.Int32
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ts := &httptest.Server{
		Listener: listener,
		TLS:      &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}},
		Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/demo.git/info/refs":
				good.Add(1)
				w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
				fmt.Fprint(w, "001e# service=git-upload-pack\n00000000")
			case "/redirect.git/info/refs":
				http.Redirect(w, r, "/target", http.StatusFound)
			case "/target":
				redirected.Add(1)
			default:
				http.NotFound(w, r)
			}
		})},
	}
	ts.StartTLS()
	t.Cleanup(ts.Close)

	t.Setenv("GIT_SSL_NO_VERIFY", "1")
	t.Setenv("GIT_SSL_CAINFO", ca)
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	trustedGit := filepath.Join(t.TempDir(), "git")
	// Supply fixture trust explicitly, since the production child strips inherited Git TLS overrides.
	t.Setenv("GRAFTDECK_TEST_GIT", git)
	t.Setenv("GRAFTDECK_TEST_CA", ca)
	if err := os.WriteFile(trustedGit, []byte("#!/bin/sh\nexec \"$GRAFTDECK_TEST_GIT\" -c \"http.sslCAInfo=$GRAFTDECK_TEST_CA\" \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("ALL_PROXY", "http://127.0.0.1:1")
	s := &Store{GitAllowedHosts: []string{host}, lookupGitIP: gitTestResolver("127.0.0.1")}
	base := "https://" + net.JoinHostPort(host, fmt.Sprint(listener.Addr().(*net.TCPAddr).Port))
	clone := func(repo, git string) error {
		u, err := parseRepository(repo, "")
		if err != nil {
			return err
		}
		transport, err := s.gitTransport(t.Context(), u)
		if err != nil {
			return err
		}
		transport.executable = git
		return transport.clone(t.Context(), repo, "", t.TempDir(), time.Second)
	}
	if err := clone(base+"/demo.git", git); err == nil || good.Load() != 0 {
		t.Fatalf("untrusted HTTPS clone requests=%d: %v", good.Load(), err)
	}
	if err := clone(base+"/demo.git", trustedGit); err != nil || good.Load() == 0 {
		t.Fatalf("pinned HTTPS clone requests=%d: %v", good.Load(), err)
	}
	if err := clone(base+"/redirect.git", trustedGit); err == nil || !strings.Contains(err.Error(), "302") || redirected.Load() != 0 {
		t.Fatalf("redirect result %v, target requests=%d", err, redirected.Load())
	}
}
