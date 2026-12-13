package oidctest

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"strings"
	"testing"
	"time"
)

// The stand-in serves the key it signs with, under the id it puts in the header.
func TestServedKeyChecksTheSignature(t *testing.T) {
	s := New(t)
	s.SetKid("k5")
	tok := s.Sign(Claims("aud", "octo-org/app", time.Unix(1_800_000_000, 0)))
	resp, err := http.Get(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var set struct{ Keys []map[string]string }
	json.NewDecoder(resp.Body).Decode(&set)
	if len(set.Keys) != 1 || set.Keys[0]["kid"] != "k5" || s.Fetches.Load() != 1 {
		t.Fatalf("set %v", set)
	}
	n, _ := base64.RawURLEncoding.DecodeString(set.Keys[0]["n"])
	e, _ := base64.RawURLEncoding.DecodeString(set.Keys[0]["e"])
	pub := &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
	parts := strings.Split(tok, ".")
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig); err != nil {
		t.Fatal(err)
	}
	wrong := strings.Split(SignWith(map[string]any{"alg": "RS256", "kid": "k5"}, map[string]any{}, true), ".")
	sig, _ = base64.RawURLEncoding.DecodeString(wrong[2])
	sum = sha256.Sum256([]byte(wrong[0] + "." + wrong[1]))
	if rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig) == nil {
		t.Fatal("the other key verifies against the served one")
	}
	if p := strings.Split(Unsigned(map[string]any{}), "."); len(p) != 3 || p[2] != "" {
		t.Fatalf("unsigned %v", p)
	}
}
