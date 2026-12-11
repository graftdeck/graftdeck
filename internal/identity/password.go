package identity

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Passwords are stored as "pbkdf2-sha256$<iterations>$<salt>$<key>" (base64, no padding): PBKDF2-HMAC-SHA256 with
// 600 000 iterations, the OWASP recommendation for this function, from Go's standard library.
const (
	pwIterations = 600_000
	pwSaltLen    = 16
	pwKeyLen     = 32
	// MinPassword and MaxPassword bound a password's length in characters (NIST SP 800-63B: at least 8; we ask 10).
	MinPassword = 10
	MaxPassword = 256
)

// TestIterations, when above 0, replaces the iteration count so tests hash quickly. Never set it outside tests:
// stored hashes record their own count, so a real password is always checked with the count it was made with.
var TestIterations = 0

func iterations() int {
	if TestIterations > 0 {
		return TestIterations
	}
	return pwIterations
}

// CheckPassword says why a password is not acceptable.
func CheckPassword(pw, email string) error {
	n := utf8.RuneCountInString(pw)
	switch {
	case n < MinPassword:
		return fmt.Errorf("a password needs at least %d characters", MinPassword)
	case n > MaxPassword:
		return fmt.Errorf("a password can have at most %d characters", MaxPassword)
	case email != "" && strings.EqualFold(pw, email):
		return errors.New("the password cannot be the e-mail address")
	case strings.Trim(pw, pw[:1]) == "":
		return errors.New("the password cannot be one repeated character")
	}
	return nil
}

func HashPassword(pw string) (string, error) {
	salt := make([]byte, pwSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	it := iterations()
	key, err := pbkdf2.Key(sha256.New, pw, salt, it, pwKeyLen)
	if err != nil {
		return "", err
	}
	e := base64.RawStdEncoding
	return "pbkdf2-sha256$" + strconv.Itoa(it) + "$" + e.EncodeToString(salt) + "$" + e.EncodeToString(key), nil
}

// VerifyPassword compares in constant time; a malformed hash never matches.
func VerifyPassword(hash, pw string) bool {
	p := strings.Split(hash, "$")
	if len(p) != 4 || p[0] != "pbkdf2-sha256" {
		return false
	}
	it, err := strconv.Atoi(p[1])
	if err != nil || it < 1 || it > 10_000_000 {
		return false
	}
	e := base64.RawStdEncoding
	salt, err1 := e.DecodeString(p[2])
	want, err2 := e.DecodeString(p[3])
	if err1 != nil || err2 != nil || len(want) == 0 {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, pw, salt, it, len(want))
	return err == nil && subtle.ConstantTimeCompare(got, want) == 1
}
