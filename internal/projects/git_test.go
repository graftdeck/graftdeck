package projects

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/graftdeck/graftdeck/internal/config"
)

func gitTestResolver(ips ...string) func(context.Context, string, string) ([]netip.Addr, error) {
	return func(context.Context, string, string) ([]netip.Addr, error) {
		var addrs []netip.Addr
		for _, ip := range ips {
			addrs = append(addrs, netip.MustParseAddr(ip))
		}
		return addrs, nil
	}
}

func TestGitRefusesRestrictedAddressesBeforeReservation(t *testing.T) {
	fakeGit(t)
	trace := filepath.Join(t.TempDir(), "git-args")
	t.Setenv("GIT_TEST_ARGS", trace)
	for _, tc := range []struct {
		ip, class string
	}{
		{"127.0.0.2", "loopback"}, {"::1", "loopback"}, {"::ffff:127.0.0.1", "loopback"},
		{"10.0.0.1", "private"}, {"172.16.0.1", "private"}, {"192.168.1.1", "private"}, {"fd00::1", "private"},
		{"169.254.169.254", "link-local"}, {"fe80::1", "link-local"},
		{"100.127.255.254", "CGNAT"}, {"::ffff:100.64.0.1", "CGNAT"},
		{"0.0.0.0", "unspecified"}, {"::", "unspecified"},
		{"224.0.0.1", "multicast"}, {"ff05::1", "multicast"},
		{"255.255.255.255", "reserved"}, {"64:ff9b::a9fe:a9fe", "tunneled"},
	} {
		t.Run(tc.ip, func(t *testing.T) {
			// A public answer followed by a restricted answer must still be refused.
			s := &Store{lookupGitIP: gitTestResolver("8.8.8.8", tc.ip)}
			_, _, err := s.ResolveForSession(t.Context(), t.TempDir(), "o",
				Source{Git: "https://alice:samplepassword@git.example.test/app"}, nil,
				func() error { t.Error("reserved before validating git addresses"); return nil })
			if err == nil || !strings.Contains(err.Error(), tc.class) || !strings.Contains(err.Error(), config.GitAllowedHostsKey) ||
				strings.Contains(err.Error(), "samplepassword") {
				t.Fatalf("git refusal = %v, want %s and config key without credentials", err, tc.class)
			}
		})
	}
	if _, err := os.Stat(trace); !os.IsNotExist(err) {
		t.Fatalf("git ran for a refused address: %v", err)
	}
}

func TestGitPinsAddressAndEnforcesHTTPS(t *testing.T) {
	fakeGit(t)
	trace := filepath.Join(t.TempDir(), "git-args")
	t.Setenv("GIT_TEST_ARGS", trace)
	for _, key := range []string{"http_proxy", "HTTPS_PROXY", "AlL_pRoXy", "GIT_CONFIG_COUNT", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_SYSTEM", "GIT_DIR",
		"GIT_SSL_NO_VERIFY", "git_ssl_no_verify", "GIT_SSL_CAINFO", "GIT_SSL_CAPATH", "GIT_SSL_VERSION"} {
		t.Setenv(key, "test-override")
	}
	calls := 0
	s := &Store{lookupGitIP: func(_ context.Context, network, host string) ([]netip.Addr, error) {
		calls++
		if network != "ip" || host != "git.example.test" {
			t.Fatalf("lookup %s %s", network, host)
		}
		return []netip.Addr{netip.MustParseAddr("2606:4700::1111"), netip.MustParseAddr("8.8.8.8")}, nil
	}}
	repo := "https://alice:samplepassword@Git.EXAMPLE.test.:08443/app.git"
	dir, _, err := s.Resolve(t.Context(), t.TempDir(), "o", Source{Git: repo, GitRef: "main"}, nil)
	if err != nil || calls != 1 {
		t.Fatalf("resolve = %q, %v, lookups = %d", dir, err, calls)
	}
	args, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"-c\nhttp.curloptResolve=git.example.test:8443:[2606:4700::1111]\n",
		"-c\nhttp.followRedirects=false\n", "-c\nhttp.sslVerify=true\n", "-c\nhttp.proxy=\n", "--depth\n1\n",
		"--branch\nmain\n--\nhttps://alice:samplepassword@git.example.test:8443/app.git\n",
	} {
		if !strings.Contains(string(args), want) {
			t.Errorf("missing git args %q", want)
		}
	}
	env, err := os.ReadFile(trace + ".env")
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range strings.Fields(string(env)) {
		if strings.HasSuffix(strings.ToUpper(key), "_PROXY") || key == "GIT_CONFIG_COUNT" ||
			strings.HasPrefix(strings.ToUpper(key), "GIT_SSL_") || key == "GIT_CONFIG_PARAMETERS" || key == "GIT_CONFIG_SYSTEM" || key == "GIT_DIR" {
			t.Errorf("git inherited %s", key)
		}
	}
	origin, err := os.ReadFile(filepath.Join(dir, ".git", "config"))
	if err != nil || strings.TrimSpace(string(origin)) != Redact(repo) {
		t.Fatalf("redacted origin: %q, %v", origin, err)
	}
	t.Setenv("GIT_TEST_FAIL", "1")
	_, _, err = s.Resolve(t.Context(), t.TempDir(), "o", Source{Git: repo}, nil)
	if err == nil || !strings.Contains(err.Error(), "***@git.example.test") || strings.Contains(err.Error(), "samplepassword") {
		t.Fatalf("redacted clone error: %v", err)
	}
}

func TestGitAllowlistAndResolverFailures(t *testing.T) {
	fakeGit(t)
	for _, tc := range []struct {
		name, host, allow, pin, wantErr string
		addrs                           []string
	}{
		{"exact name", "git.example.test", "Git.Example.TEST.", "git.example.test:443:10.0.0.1", "", []string{"::ffff:10.0.0.1"}},
		{"CIDR", "git.example.test", "100.64.0.0/10", "git.example.test:443:100.64.1.2", "", []string{"100.64.1.2"}},
		{"mapped CIDR", "git.example.test", "::ffff:10.0.0.0/104", "git.example.test:443:10.2.0.1", "", []string{"10.2.0.1"}},
		{"literal allowed", "[fd00::1]", "fd00::/8", "", "", nil},
		{"literal refused", "[::ffff:127.0.0.1]", "", "", "loopback", nil},
		{"exact names only", "sub.git.example.test", "git.example.test", "", "private", []string{"10.0.0.1"}},
		{"CIDR must cover each restricted result", "git.example.test", "10.0.0.0/8", "", "loopback", []string{"10.0.0.1", "127.0.0.1"}},
		{"empty DNS response", "git.example.test", "", "", "no IP addresses", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Store{GitAllowedHosts: []string{tc.allow}, lookupGitIP: gitTestResolver(tc.addrs...)}
			u, err := parseRepository("https://"+tc.host+"/app", "")
			if err != nil {
				t.Fatal(err)
			}
			got, err := s.gitTransport(t.Context(), u)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("got %v, want %q", err, tc.wantErr)
				}
			} else if err != nil || got.resolve != tc.pin {
				t.Fatalf("pin = %q, %v, want %q", got.resolve, err, tc.pin)
			}
		})
	}
	for _, host := range []string{"127.1", "0177.0.0.1", "0x7f000001", "2130706433", "[fe80::1%25en0]"} {
		if _, err := parseRepository("https://"+host+"/app", ""); err == nil {
			t.Errorf("accepted ambiguous or scoped address %s", host)
		}
	}
	u, err := parseRepository("https://git.example.test/app", "")
	if err != nil {
		t.Fatal(err)
	}
	lookupErr := errors.New("resolver unavailable")
	s := &Store{lookupGitIP: func(context.Context, string, string) ([]netip.Addr, error) { return nil, lookupErr }}
	if _, err := s.gitTransport(t.Context(), u); !errors.Is(err, lookupErr) {
		t.Fatalf("resolver error = %v", err)
	}
	s.lookupGitIP = gitTestResolver("8.8.8.8")
	t.Setenv("FAKE_GIT_VERSION", "2.36.9")
	if _, err := s.gitTransport(t.Context(), u); err == nil || !strings.Contains(err.Error(), "git 2.37") {
		t.Fatalf("old git accepted: %v", err)
	}
}
