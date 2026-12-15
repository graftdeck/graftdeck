package projects

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
)

var (
	gitRefPattern = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,200}$`)
	gitVersion    = regexp.MustCompile(`^git version ([0-9]+)\.([0-9]+)\.`)
	gitSharedIP   = netip.MustParsePrefix("100.64.0.0/10")
	gitSpecialIPs = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("240.0.0.0/4"),
		netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("192.0.0.0/24"),
		netip.MustParsePrefix("::/96"), netip.MustParsePrefix("fec0::/10"),
		netip.MustParsePrefix("64:ff9b::/96"), netip.MustParsePrefix("64:ff9b:1::/48"),
		netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("2001::/32"),
		netip.MustParsePrefix("100::/64"),
	}
)

// Clone fetches a repository with the default network policy into dst/<its name>.
func Clone(ctx context.Context, repo, ref, dst string) error {
	u, err := parseRepository(repo, ref)
	if err != nil {
		return err
	}
	transport, err := (&Store{}).gitTransport(ctx, u)
	if err != nil {
		return err
	}
	return transport.clone(ctx, repo, ref, dst, DefaultLimits.CloneSizeCheck)
}

func parseRepository(repo, ref string) (*url.URL, error) {
	u, err := url.Parse(repo)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return nil, errors.New("a repository address starts with https://")
	}
	if ref != "" && (!gitRefPattern.MatchString(ref) || strings.HasPrefix(ref, "-")) {
		return nil, fmt.Errorf("%q is not a branch or tag name", ref)
	}
	host := config.GitDNSName(u.Hostname())
	if ip, err := netip.ParseAddr(u.Hostname()); err == nil && ip.Zone() == "" {
		host = ip.String()
	}
	if host == "" {
		return nil, errors.New("a repository host must be a DNS name or an IP address in standard notation")
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return nil, errors.New("a repository port must be between 1 and 65535")
		}
		u.Host = net.JoinHostPort(host, strconv.FormatUint(n, 10))
	} else if strings.Contains(host, ":") {
		u.Host = "[" + host + "]"
	} else {
		u.Host = host
	}
	return u, nil
}

type gitTransport struct {
	executable string
	url        *url.URL
	resolve    string // empty for a literal IP, which needs no DNS override
}

func (s *Store) gitTransport(ctx context.Context, u *url.URL) (gitTransport, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	host := u.Hostname()
	ip, literalErr := netip.ParseAddr(host)
	addrs := []netip.Addr{ip}
	if literalErr != nil {
		lookup := s.lookupGitIP
		if lookup == nil {
			lookup = net.DefaultResolver.LookupNetIP
		}
		var err error
		addrs, err = lookup(ctx, "ip", host)
		if err != nil {
			return gitTransport{}, fmt.Errorf("resolving git repository host %s: %w", host, err)
		}
		if len(addrs) == 0 {
			return gitTransport{}, fmt.Errorf("git repository host %s has no IP addresses", host)
		}
	}
	for _, addr := range addrs {
		if !addr.IsValid() || addr.Zone() != "" {
			return gitTransport{}, fmt.Errorf("git repository host %s has an invalid or scoped IP address", host)
		}
		addr = addr.Unmap()
		if class := restrictedGitIP(addr); class != "" && !s.allowsGitAddress(host, addr) {
			return gitTransport{}, fmt.Errorf("git repository host %s resolves to %s address %s; configure %s to allow it", host, class, addr, config.GitAllowedHostsKey)
		}
	}

	executable, err := exec.LookPath("git")
	if err != nil {
		return gitTransport{}, errors.New("git is not installed on the machine Graftdeck runs on")
	}
	transport := gitTransport{executable: executable, url: u}
	if literalErr != nil {
		// http.curloptResolve came in Git 2.37; older versions silently ignore an unknown -c key.
		version, err := exec.CommandContext(ctx, executable, "version").Output()
		if err != nil {
			return gitTransport{}, fmt.Errorf("checking git version for repository address pinning: %w", err)
		}
		parts := gitVersion.FindStringSubmatch(string(version))
		if len(parts) == 0 {
			return gitTransport{}, errors.New("git 2.37 or newer is required to pin repository host addresses")
		}
		major, _ := strconv.Atoi(parts[1])
		minor, _ := strconv.Atoi(parts[2])
		if major < 2 || major == 2 && minor < 37 {
			return gitTransport{}, errors.New("git 2.37 or newer is required to pin repository host addresses")
		}
		port := u.Port()
		if port == "" {
			port = "443"
		}
		address := addrs[0].Unmap()
		pin := address.String()
		if address.Is6() {
			pin = "[" + pin + "]"
		}
		transport.resolve = host + ":" + port + ":" + pin
	}
	return transport, nil
}

func restrictedGitIP(addr netip.Addr) string {
	switch {
	case addr.IsLoopback():
		return "loopback"
	case addr.IsPrivate():
		return "private"
	case addr.IsLinkLocalUnicast():
		return "link-local"
	case addr.IsUnspecified():
		return "unspecified"
	case addr.IsMulticast():
		return "multicast"
	case gitSharedIP.Contains(addr):
		return "CGNAT"
	}
	for _, prefix := range gitSpecialIPs {
		if prefix.Contains(addr) {
			return "reserved or tunneled"
		}
	}
	return ""
}

func (s *Store) allowsGitAddress(host string, addr netip.Addr) bool {
	for _, allowed := range s.GitAllowedHosts {
		if config.GitDNSName(allowed) == host {
			return true
		}
		if prefix, ok := config.GitAllowedPrefix(allowed); ok && prefix.Contains(addr) {
			return true
		}
	}
	return false
}

func (g gitTransport) clone(ctx context.Context, repo, ref, dst string, wait time.Duration) error {
	// Clone outside any enclosing worktree. Inherited Git config can rewrite URLs,
	// set URL-specific proxies, or change libcurl's resolution and redirect rules.
	dir, err := os.MkdirTemp("", "graftdeck-git-")
	if err != nil {
		return err
	}
	defer os.Remove(dir)
	checkout, err := filepath.Abs(filepath.Join(dst, RepoName(repo)))
	if err != nil {
		return err
	}
	args := []string{"-c", "http.proxy=", "-c", "http.followRedirects=false", "-c", "http.sslVerify=true"}
	if g.resolve != "" {
		args = append(args, "-c", "http.curloptResolve="+g.resolve)
	}
	args = append(args, "clone", "--template=", "--depth", "1", "--single-branch")
	if ref != "" {
		args = append(args, "--branch", ref)
	}
	args = append(args, "--", g.url.String(), checkout)
	env := gitEnvironment(dir)
	cmd := exec.CommandContext(ctx, g.executable, args...)
	cmd.Dir, cmd.Env, cmd.WaitDelay = dir, env, wait
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if g.url.User != nil { // never echo credentials back
			msg = strings.ReplaceAll(msg, g.url.User.String(), "***")
		}
		if len(msg) > 400 {
			msg = msg[len(msg)-400:]
		}
		return fmt.Errorf("git clone failed: %s", msg)
	}
	reset := exec.CommandContext(ctx, g.executable, "-C", checkout, "remote", "set-url", "origin", Redact(repo))
	reset.Dir, reset.Env = dir, env
	return reset.Run()
}

func gitEnvironment(dir string) []string {
	var env []string
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		name = strings.ToUpper(name)
		if strings.HasSuffix(name, "_PROXY") || strings.HasPrefix(name, "GIT_CONFIG") || strings.HasPrefix(name, "GIT_SSL_") {
			continue
		}
		switch name {
		case "GIT_DIR", "GIT_COMMON_DIR", "GIT_WORK_TREE", "GIT_EXEC_PATH", "GIT_PROXY_COMMAND":
			continue
		}
		env = append(env, entry)
	}
	return append(env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_CEILING_DIRECTORIES="+filepath.Dir(dir), "GIT_ALLOW_PROTOCOL=https",
		"GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=/bin/false")
}
