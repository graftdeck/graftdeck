package release

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"os"
	"strings"
	"testing"
)

// The signatures in testdata were made by ssh-keygen (OpenSSH 10.3) with test-only keys whose private halves were
// deleted after signing:
//
//	ssh-keygen -Y sign -f test -n release@graftdeck SHA256SUMS                     release/SHA256SUMS.sig (sha512)
//	ssh-keygen -Y sign -f test -n release@graftdeck -O hashalg=sha256 SHA256SUMS   sigs/sha256.sig
//	ssh-keygen -Y sign -f test -n file SHA256SUMS                                  sigs/other-namespace.sig
//	ssh-keygen -Y sign -f other -n release@graftdeck SHA256SUMS                    sigs/other-key.sig
//
// and each was checked with `ssh-keygen -Y verify` against test-only-release.pub before it was committed.

func readFile(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func testKey(t *testing.T, name string) ed25519.PublicKey {
	t.Helper()
	k, err := ParseAuthorizedKey(string(readFile(t, name)))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestVerifySignatureAcceptsSSHKeygenSignatures(t *testing.T) {
	key := testKey(t, "testdata/test-only-release.pub")
	sums := readFile(t, "testdata/release/SHA256SUMS")
	for _, sig := range []string{"testdata/release/SHA256SUMS.sig", "testdata/sigs/sha256.sig"} {
		if err := VerifySignature(key, Namespace, sums, readFile(t, sig)); err != nil {
			t.Errorf("%s: %v", sig, err)
		}
	}
	// ssh-keygen reads the armor with CRLF line breaks too (sshsig.c sshsig_dearmor)
	crlf := bytes.ReplaceAll(readFile(t, "testdata/release/SHA256SUMS.sig"), []byte("\n"), []byte("\r\n"))
	if err := VerifySignature(key, Namespace, sums, crlf); err != nil {
		t.Errorf("CRLF armor: %v", err)
	}
}

func TestVerifySignatureRefuses(t *testing.T) {
	key := testKey(t, "testdata/test-only-release.pub")
	other := testKey(t, "testdata/sigs/other-key.pub")
	sums := readFile(t, "testdata/release/SHA256SUMS")
	good := readFile(t, "testdata/release/SHA256SUMS.sig")
	tampered := bytes.Replace(sums, []byte("306c"), []byte("406c"), 1)
	for _, tc := range []struct {
		name      string
		key       ed25519.PublicKey
		namespace string
		message   []byte
		sig       []byte
		want      string
	}{
		{"a tampered file", key, Namespace, tampered, good, "does not match the file"},
		{"one byte appended to the file", key, Namespace, append(append([]byte{}, sums...), '\n'), good, "does not match the file"},
		{"the release signature in another namespace", key, "file", sums, good, `namespace "release@graftdeck", want "file"`},
		{"a signature made in another namespace", key, Namespace, sums, readFile(t, "testdata/sigs/other-namespace.sig"), `namespace "file"`},
		{"an empty namespace", key, "", sums, good, "empty signature namespace"},
		{"a signature by another key", key, Namespace, sums, readFile(t, "testdata/sigs/other-key.sig"), "different key"},
		{"the right signature checked with another key", other, Namespace, sums, good, "different key"},
		{"an empty signature", key, Namespace, sums, nil, "missing header"},
		{"no header", key, Namespace, sums, good[len(sigBegin)+1:], "missing header"},
		{"no footer", key, Namespace, sums, good[:bytes.Index(good, []byte(sigEnd))], "missing footer"},
		{"no line break after the header", key, Namespace, sums, bytes.Replace(good, []byte(sigBegin+"\n"), []byte(sigBegin), 1), "no line break"},
		{"cut short", key, Namespace, sums, cutArmor(t, good, 40), "truncated"},
		{"garbled base64", key, Namespace, sums, bytes.Replace(good, []byte("U1NIU0lH"), []byte("U1NIU0l!"), 1), "illegal base64"},
		{"a flipped signature byte", key, Namespace, sums, reArmor(t, good, func(b []byte) []byte { b[len(b)-1] ^= 1; return b }), "does not match the file"},
		{"trailing data", key, Namespace, sums, reArmor(t, good, func(b []byte) []byte { return append(b, 0) }), "trailing data"},
		{"a newer version", key, Namespace, sums, reArmor(t, good, func(b []byte) []byte { b[9] = 2; return b }), "version 2"},
		{"not SSHSIG", key, Namespace, sums, reArmor(t, good, func(b []byte) []byte { b[0] = 'X'; return b }), "not an SSHSIG blob"},
		{"too large", key, Namespace, sums, append([]byte(sigBegin+"\n"), bytes.Repeat([]byte("A"), maxArmorLen)...), "too large"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := VerifySignature(tc.key, tc.namespace, tc.message, tc.sig)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want an error with %q", err, tc.want)
			}
		})
	}
}

// Only ed25519 keys and signatures: a blob that names another key type, or carries another kind of signature, is
// refused before any check of the signature itself.
func TestVerifySignatureIsEd25519Only(t *testing.T) {
	key := testKey(t, "testdata/test-only-release.pub")
	sums := readFile(t, "testdata/release/SHA256SUMS")
	good := readFile(t, "testdata/release/SHA256SUMS.sig")
	rsaKey := reArmor(t, good, func(b []byte) []byte {
		return bytes.Replace(b, []byte("\x00\x00\x00\x0bssh-ed25519\x00\x00\x00\x20"), []byte("\x00\x00\x00\x0bssh-rsa1234\x00\x00\x00\x20"), 1)
	})
	if err := VerifySignature(key, Namespace, sums, rsaKey); err == nil || !strings.Contains(err.Error(), `key type "ssh-rsa1234"`) {
		t.Errorf("another key type: %v", err)
	}
	// the second "ssh-ed25519" is the signature's own type
	otherSig := reArmor(t, good, func(b []byte) []byte {
		i := bytes.LastIndex(b, []byte("ssh-ed25519"))
		copy(b[i:], "rsa-sha2-51")
		return b
	})
	if err := VerifySignature(key, Namespace, sums, otherSig); err == nil || !strings.Contains(err.Error(), "not an ssh-ed25519 signature") {
		t.Errorf("another signature type: %v", err)
	}
	unknownHash := reArmor(t, good, func(b []byte) []byte { return bytes.Replace(b, []byte("sha512"), []byte("md5xxx"), 1) })
	if err := VerifySignature(key, Namespace, sums, unknownHash); err == nil || !strings.Contains(err.Error(), `hash "md5xxx"`) {
		t.Errorf("another hash: %v", err)
	}
}

func TestParseAuthorizedKey(t *testing.T) {
	line := string(readFile(t, "testdata/test-only-release.pub"))
	if _, err := ParseAuthorizedKey(strings.Join(strings.Fields(line)[:2], " ")); err != nil {
		t.Errorf("without a comment: %v", err)
	}
	for in, want := range map[string]string{
		"":                                   "not a public key line",
		"ssh-ed25519":                        "not a public key line",
		"ssh-rsa AAAAB3NzaC1yc2EAAAADAQAB x": `key type "ssh-rsa"`,
		"ssh-ed25519 !!!":                    "illegal base64",
		"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAAQA=": "public key: 1 bytes",
		"ssh-ed25519 AAAAB3NzaC1yc2EAAAADAQAB":     `key type "ssh-rsa"`,
	} {
		if _, err := ParseAuthorizedKey(in); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", in, err, want)
		}
	}
}

// reArmor decodes an armored signature, changes its blob and armors it again.
func reArmor(t *testing.T, armored []byte, change func([]byte) []byte) []byte {
	t.Helper()
	blob, err := dearmor(armored)
	if err != nil {
		t.Fatal(err)
	}
	return []byte(sigBegin + "\n" + base64.StdEncoding.EncodeToString(change(blob)) + "\n" + sigEnd + "\n")
}

// cutArmor keeps the first n bytes of the blob, armored.
func cutArmor(t *testing.T, armored []byte, n int) []byte {
	t.Helper()
	return reArmor(t, armored, func(b []byte) []byte { return b[:n] })
}
