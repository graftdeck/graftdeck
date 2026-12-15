package config

import (
	"net/netip"
	"regexp"
	"strings"
)

const GitAllowedHostsKey = "uploads.git_allowed_hosts"

var (
	gitDNSLabel = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	// libcurl accepts IPv4 spellings that netip does not (short, octal, and hex).
	gitNumericHost = regexp.MustCompile(`^(?:[0-9]+|0x[0-9a-f]*)(?:\.(?:[0-9]+|0x[0-9a-f]*)){0,3}$`)
)

// GitDNSName returns a canonical ASCII DNS name, or an empty string for an invalid name.
func GitDNSName(host string) string {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if len(host) > 253 || gitNumericHost.MatchString(host) {
		return ""
	}
	for label := range strings.SplitSeq(host, ".") {
		if !gitDNSLabel.MatchString(label) {
			return ""
		}
	}
	return host
}

// GitAllowedPrefix normalizes mapped IPv4 CIDRs so they match IPv4 answers in either form.
func GitAllowedPrefix(value string) (netip.Prefix, bool) {
	prefix, err := netip.ParsePrefix(value)
	if err != nil {
		return netip.Prefix{}, false
	}
	if prefix.Addr().Is4In6() && prefix.Bits() >= 96 {
		prefix = netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96)
	}
	return prefix, true
}
