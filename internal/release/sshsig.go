package release

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
)

// An SSH signature as `ssh-keygen -Y sign` writes it, checked the way `ssh-keygen -Y verify` checks it, for ed25519
// keys only. The format is OpenSSH's PROTOCOL.sshsig (openssh/openssh-portable, revision 1.5 of 2026/10/10); where the
// document leaves a detail open, OpenSSH's own sshsig.c (revision 1.45) decides, and the comments below name it.

const (
	sigBegin    = "-----BEGIN SSH SIGNATURE-----"
	sigEnd      = "-----END SSH SIGNATURE-----"
	sigMagic    = "SSHSIG"
	sigVersion  = 1
	keyEd25519  = "ssh-ed25519"
	maxArmorLen = 16 << 10 // an ed25519 signature is about 300 bytes armored
)

// ParseAuthorizedKey reads an ed25519 public key written as one authorized_keys line ("ssh-ed25519 BASE64 [comment]"),
// the form ssh-keygen writes to a .pub file.
func ParseAuthorizedKey(line string) (ed25519.PublicKey, error) {
	f := strings.Fields(line)
	if len(f) < 2 {
		return nil, errors.New("not a public key line (ssh-ed25519 BASE64 [comment])")
	}
	if f[0] != keyEd25519 {
		return nil, fmt.Errorf("key type %q: only %s keys sign releases", f[0], keyEd25519)
	}
	blob, err := base64.StdEncoding.DecodeString(f[1])
	if err != nil {
		return nil, fmt.Errorf("public key: %w", err)
	}
	return parseKeyBlob(blob)
}

// parseKeyBlob reads RFC 8709's ssh-ed25519 public key encoding: string "ssh-ed25519", string key (32 bytes).
func parseKeyBlob(blob []byte) (ed25519.PublicKey, error) {
	r := wire{b: blob}
	typ, key := r.string(), r.string()
	switch {
	case r.err != nil || len(r.b) != 0:
		return nil, errors.New("public key: bad encoding")
	case string(typ) != keyEd25519:
		return nil, fmt.Errorf("key type %q: only %s keys sign releases", typ, keyEd25519)
	case len(key) != ed25519.PublicKeySize:
		return nil, fmt.Errorf("public key: %d bytes, want %d", len(key), ed25519.PublicKeySize)
	}
	return ed25519.PublicKey(key), nil
}

// VerifySignature checks that armored (an "SSH SIGNATURE" block) is pub's signature of message in namespace. Only
// the key the caller trusts counts: the key the signature names must be that key, so a signature by any other key,
// however well-formed, is refused.
func VerifySignature(pub ed25519.PublicKey, namespace string, message, armored []byte) error {
	if namespace == "" {
		return errors.New("empty signature namespace") // PROTOCOL.sshsig §2: the namespace MUST NOT be empty
	}
	blob, err := dearmor(armored)
	if err != nil {
		return err
	}
	// PROTOCOL.sshsig §2: MAGIC_PREAMBLE, uint32 SIG_VERSION, string publickey, string namespace, string reserved,
	// string hash_algorithm, string signature.
	if !bytes.HasPrefix(blob, []byte(sigMagic)) {
		return errors.New("signature: not an SSHSIG blob")
	}
	r := wire{b: blob[len(sigMagic):]}
	version := r.uint32()
	keyBlob, ns, _, hashAlg, sig := r.string(), r.string(), r.string(), r.string(), r.string()
	if r.err != nil {
		return errors.New("signature: truncated")
	}
	// sshsig.c sshsig_wrap_verify refuses trailing data; reserved is ignored (PROTOCOL.sshsig §2).
	if len(r.b) != 0 {
		return errors.New("signature: trailing data")
	}
	// PROTOCOL.sshsig §2: verifiers MUST reject versions greater than those they support. sshsig.c accepts any lower
	// one, but 1 is the only version there has been.
	if version != sigVersion {
		return fmt.Errorf("signature version %d, want %d", version, sigVersion)
	}
	signer, err := parseKeyBlob(keyBlob)
	if err != nil {
		return fmt.Errorf("signature: %w", err)
	}
	if !signer.Equal(pub) {
		return errors.New("signed by a different key")
	}
	if string(ns) != namespace {
		return fmt.Errorf("signature namespace %q, want %q", ns, namespace)
	}
	var h []byte
	switch string(hashAlg) {
	case "sha512": // ssh-keygen's default (sshsig.c HASHALG_DEFAULT)
		s := sha512.Sum512(message)
		h = s[:]
	case "sha256":
		s := sha256.Sum256(message)
		h = s[:]
	default:
		return fmt.Errorf("signature hash %q: want sha512 or sha256", hashAlg) // PROTOCOL.sshsig §2
	}
	// The signature field: string "ssh-ed25519", string signature (64 bytes), nothing after (RFC 8709 §6).
	sr := wire{b: sig}
	sigType, raw := sr.string(), sr.string()
	if sr.err != nil || len(sr.b) != 0 || string(sigType) != keyEd25519 || len(raw) != ed25519.SignatureSize {
		return errors.New("signature: not an ssh-ed25519 signature")
	}
	// PROTOCOL.sshsig §3, the signed data: MAGIC_PREAMBLE, string namespace, string reserved, string hash_algorithm,
	// string H(message). sshsig.c signs and verifies with reserved empty, whatever the blob's reserved holds.
	var signed bytes.Buffer
	signed.WriteString(sigMagic)
	for _, s := range [][]byte{[]byte(namespace), nil, hashAlg, h} {
		putString(&signed, s)
	}
	if !ed25519.Verify(pub, signed.Bytes(), raw) {
		return errors.New("the signature does not match the file")
	}
	return nil
}

// dearmor takes the blob out of an armored signature (PROTOCOL.sshsig §1). Like sshsig.c sshsig_dearmor, it wants the
// header first, ended by LF or CRLF, and a footer after a LF, takes the base64 between them across line breaks, and
// ignores what follows the footer.
func dearmor(armored []byte) ([]byte, error) {
	if len(armored) > maxArmorLen {
		return nil, errors.New("signature: too large")
	}
	s := string(armored)
	rest, ok := strings.CutPrefix(s, sigBegin)
	if !ok {
		return nil, errors.New("signature: missing header")
	}
	if rest, ok = strings.CutPrefix(rest, "\n"); !ok {
		if rest, ok = strings.CutPrefix(rest, "\r\n"); !ok {
			return nil, errors.New("signature: no line break after the header")
		}
	}
	body, _, ok := strings.Cut(rest, "\n"+sigEnd)
	if !ok {
		return nil, errors.New("signature: missing footer")
	}
	body = strings.NewReplacer("\r", "", "\n", "").Replace(body)
	blob, err := base64.StdEncoding.DecodeString(body)
	if err != nil {
		return nil, fmt.Errorf("signature: %w", err)
	}
	return blob, nil
}

// wire reads RFC 4251 §5 values; the first error sticks.
type wire struct {
	b   []byte
	err error
}

func (w *wire) uint32() uint32 {
	if w.err != nil || len(w.b) < 4 {
		w.err = errors.New("short")
		return 0
	}
	v := binary.BigEndian.Uint32(w.b)
	w.b = w.b[4:]
	return v
}

func (w *wire) string() []byte {
	n := w.uint32()
	if w.err != nil || uint64(n) > uint64(len(w.b)) {
		w.err = errors.New("short")
		return nil
	}
	s := w.b[:n]
	w.b = w.b[n:]
	return s
}

func putString(b *bytes.Buffer, s []byte) {
	_ = binary.Write(b, binary.BigEndian, uint32(len(s)))
	b.Write(s)
}
