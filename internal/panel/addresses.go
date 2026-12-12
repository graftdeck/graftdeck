package panel

import (
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/graftdeck/graftdeck/internal/relay"
)

var loopbackHosts = []string{"localhost", "127.0.0.1", "::1"}

func loopback(host string) bool {
	return strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback()
}

func (s *Server) localAliases() bool {
	host, _, err := net.SplitHostPort(s.Listen)
	return err == nil && s.PublicURLDefault && loopback(host) && s.PublicURL == "http://"+s.Listen
}

// FrameAncestors is computed from configuration only, never from a request.
func (s *Server) FrameAncestors() []string {
	origins := []string{s.PublicURL}
	if listen := "http://" + s.Listen; listen != s.PublicURL {
		origins = append(origins, listen)
	}
	if s.localAliases() {
		_, port, _ := net.SplitHostPort(s.Listen)
		for _, host := range loopbackHosts {
			if addr := net.JoinHostPort(host, port); addr != s.Listen {
				origins = append(origins, "http://"+addr)
			}
		}
	}
	return relay.FrameAncestorSources(origins)
}

// base uses an explicit public URL even when it looks identical to the default.
// For a wildcard listener accept the actual destination IP, never an arbitrary
// DNS name or a forwarding header supplied by the client.
func (s *Server) base(r *http.Request) string {
	if !s.PublicURLDefault {
		return s.PublicURL
	}
	listen, port, err := net.SplitHostPort(s.Listen)
	if err != nil {
		return s.PublicURL
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	origin := func(host string) string {
		if scheme == "http" && port == "80" || scheme == "https" && port == "443" {
			return scheme + "://" + strings.TrimSuffix(net.JoinHostPort(host, ""), ":")
		}
		return scheme + "://" + net.JoinHostPort(host, port)
	}
	matches := func(host string) bool {
		return strings.EqualFold(r.Host, net.JoinHostPort(host, port)) || strings.EqualFold(scheme+"://"+r.Host, origin(host))
	}
	wildcard := listen == "" || net.ParseIP(listen).IsUnspecified()
	if !wildcard && matches(listen) {
		return origin(listen)
	}
	if s.localAliases() || wildcard {
		for _, host := range loopbackHosts {
			if matches(host) {
				return origin(host)
			}
		}
	}
	// A wildcard bind address itself is not a usable destination. The socket
	// provides a trusted fallback even if the request's Host is unrecognised.
	if local, ok := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr); ok && wildcard && local.IP != nil && !local.IP.IsUnspecified() {
		return origin(local.IP.String())
	}
	return s.PublicURL
}

// Follow the panel's loopback spelling only for a derived local relay.
func (s *Server) deviceBase(r *http.Request) string {
	if !s.localAliases() || !s.DeviceURLDefault {
		return s.DevicePublicURL
	}
	relay, err := url.Parse(s.DevicePublicURL)
	if err != nil || relay.Port() == "" || !loopback(relay.Hostname()) {
		return s.DevicePublicURL
	}
	panel, err := url.Parse(s.base(r))
	// localhost can resolve either family. Never replace a numeric relay
	// address with a different IP where the relay may not be listening.
	if err != nil || panel.Hostname() != "localhost" || relay.Hostname() != "127.0.0.1" && relay.Hostname() != "::1" {
		return s.DevicePublicURL
	}
	relay.Host = net.JoinHostPort(panel.Hostname(), relay.Port())
	return relay.String()
}
