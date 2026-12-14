// Package release proves that release files come from Graftdeck: every release's SHA256SUMS is signed with the release
// key (`ssh-keygen -Y sign`, namespace Namespace; scripts/release.sh), and SHA256SUMS lists the SHA-256 of every
// file. A checksum fetched from the same place as the file only catches a damaged download; the signature also
// catches a forged one, since only the holder of the release key can make it.
package release

import (
	_ "embed"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Namespace is the SSHSIG namespace releases are signed in. A signature made for anything else (git commits sign in
// "git", files in "file") never passes as a release signature.
const Namespace = "release@graftdeck"

// PublicKey is the release key that this binary and the installers trust (scripts/release.sh stamps the same file into
// install.sh and install.ps1). Replacing release.pub is the whole of a key change.
//
//go:embed release.pub
var PublicKey string

// VerifySums checks that sig (SHA256SUMS.sig) is key's signature of sums (SHA256SUMS) in Namespace.
func VerifySums(key string, sums, sig []byte) error {
	pub, err := ParseAuthorizedKey(key)
	if err != nil {
		return fmt.Errorf("release key: %w", err)
	}
	if err := VerifySignature(pub, Namespace, sums, sig); err != nil {
		return fmt.Errorf("SHA256SUMS.sig: %w", err)
	}
	return nil
}

// sumLine is one line of `sha256sum` output: the hash, a space, a space or "*" (binary mode), the file name.
var sumLine = regexp.MustCompile(`^([0-9a-fA-F]{64}) [ *](.+)$`)

// Sum returns the SHA-256 (lower-case hex) that sums lists for the file name.
func Sum(sums []byte, name string) (string, error) {
	found := ""
	for _, line := range strings.Split(string(sums), "\n") {
		m := sumLine.FindStringSubmatch(strings.TrimSuffix(line, "\r"))
		if m == nil || m[2] != name {
			continue
		}
		if found != "" && found != strings.ToLower(m[1]) {
			return "", fmt.Errorf("SHA256SUMS lists %s twice with different checksums", name)
		}
		found = strings.ToLower(m[1])
	}
	if found == "" {
		return "", errors.New("SHA256SUMS does not list " + name)
	}
	return found, nil
}
