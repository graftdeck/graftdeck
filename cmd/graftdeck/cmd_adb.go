package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
)

// cmdADB opens a local port that tunnels to a session's Android device through the panel, so the developer's own adb
// (Android Studio, `adb reverse`, an Appium or Maestro suite) uses the device as if it were plugged in. Each connection
// of the local adb becomes one tunnel request, authorized like any device input of that session.
func cmdADB(cfg config.Config, args []string) error {
	if len(args) < 1 || strings.HasPrefix(args[0], "-") {
		return errors.New("usage: adb SESSION [-url PANEL] [-token-file FILE] [-listen 127.0.0.1:PORT] [-insecure]")
	}
	id := args[0]
	fs := flag.NewFlagSet("adb", flag.ContinueOnError)
	panelURL := fs.String("url", firstNonEmpty(os.Getenv("GRAFTDECK_URL"), cfg.Panel.PublicURL), "the panel's address (GRAFTDECK_URL)")
	tokenFile := fs.String("token-file", "", "a file holding an agent or personal token (default: GRAFTDECK_TOKEN)")
	listen := fs.String("listen", "127.0.0.1:0", "local address for adb to connect to")
	insecure := fs.Bool("insecure", false, "allow http to another machine (the token and the device's traffic cross the network unencrypted)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	token := strings.TrimSpace(os.Getenv("GRAFTDECK_TOKEN"))
	if *tokenFile != "" {
		b, err := os.ReadFile(*tokenFile)
		if err != nil {
			return err
		}
		token = strings.TrimSpace(string(b))
	}
	if token == "" {
		return errors.New("a token is needed: set GRAFTDECK_TOKEN or pass -token-file (make one on the panel's AI agents page)")
	}
	tunnel, err := adbTunnelURL(*panelURL, id, *insecure)
	if err != nil {
		return err
	}
	l, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	defer l.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	// one check before printing the address: a session that cannot be reached is said at once, not at adb's first try
	probe, err := openADBTunnel(ctx, tunnel, token)
	if err != nil {
		return err
	}
	probe.Close()
	fmt.Printf("adb tunnel to session %s on %s\nrun: adb connect %s\n(Ctrl-C to stop)\n", id, l.Addr(), l.Addr())
	go func() { <-ctx.Done(); l.Close() }()
	// a refusal (the session closed, the token was revoked) ends the command: adb would otherwise reconnect forever
	var ended error
	var endOnce sync.Once
	end := func(err error) { endOnce.Do(func() { ended = err; stop() }) }
	for {
		local, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return ended
			}
			return err
		}
		go func() {
			defer local.Close()
			remote, err := openADBTunnel(ctx, tunnel, token)
			if err != nil {
				var refused *adbRefusedError
				if errors.As(err, &refused) && refused.code >= 400 && refused.code < 500 && refused.code != http.StatusTooManyRequests {
					end(fmt.Errorf("the tunnel ended: %w", err))
					return
				}
				fmt.Fprintln(os.Stderr, "adb tunnel:", err)
				return
			}
			defer remote.Close()
			var once sync.Once
			done := make(chan struct{})
			go func() { _, _ = io.Copy(remote, local); once.Do(func() { close(done) }) }()
			go func() { _, _ = io.Copy(local, remote); once.Do(func() { close(done) }) }()
			<-done
		}()
	}
}

func adbTunnelURL(base, id string, insecure bool) (string, error) {
	u, err := url.Parse(strings.TrimRight(base, "/"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("the panel's address %q is not an http(s) URL: pass -url or set GRAFTDECK_URL", base)
	}
	if u.Scheme == "http" && !insecure {
		if host := u.Hostname(); host != "127.0.0.1" && host != "localhost" && host != "::1" {
			return "", errors.New("the tunnel carries a token and the device: use the panel's https address (or this machine's), or -insecure on a network you trust")
		}
	}
	return u.String() + "/api/sessions/" + url.PathEscape(id) + "/adb", nil
}

// adbTunnelClient bounds connecting and the panel's answer, not the tunnel's life, and stays on HTTP/1.1: an Upgrade
// has no place in HTTP/2.
var adbTunnelClient = &http.Client{Transport: &http.Transport{
	Proxy:                 http.ProxyFromEnvironment,
	DialContext:           (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
	TLSHandshakeTimeout:   10 * time.Second,
	ResponseHeaderTimeout: 30 * time.Second,
	TLSNextProto:          map[string]func(string, *tls.Conn) http.RoundTripper{},
}}

// openADBTunnel asks the panel for one tunnel; after its 101 answer the body is the connection to the device's adbd.
func openADBTunnel(ctx context.Context, tunnel, token string) (io.ReadWriteCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tunnel, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "graftdeck-adb")
	resp, err := adbTunnelClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		defer resp.Body.Close()
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, &adbRefusedError{code: resp.StatusCode, status: resp.Status, msg: strings.TrimSpace(string(msg))}
	}
	rwc, ok := resp.Body.(io.ReadWriteCloser)
	if !ok {
		resp.Body.Close()
		return nil, errors.New("the panel's answer is not a tunnel")
	}
	return rwc, nil
}

// adbRefusedError is the panel's answer when it gave no tunnel.
type adbRefusedError struct {
	code        int
	status, msg string
}

func (e *adbRefusedError) Error() string {
	return fmt.Sprintf("the panel answered %s: %s", e.status, e.msg)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
