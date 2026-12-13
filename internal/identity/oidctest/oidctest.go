// Package oidctest is a stand-in for GitHub's OIDC token service in tests: an RSA key, a JWKS endpoint on httptest
// and a signer of ID tokens. It makes no network calls.
package oidctest

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"hash/fnv"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Issuer is GitHub as tests see it.
const Issuer = "https://token.actions.githubusercontent.com"

var (
	keyOnce sync.Once
	key     *rsa.PrivateKey
	other   *rsa.PrivateKey
)

// keys are made once per test binary: a 2048-bit key takes a noticeable moment.
func keys() {
	keyOnce.Do(func() {
		var err error
		if key, err = rsa.GenerateKey(rand.Reader, 2048); err != nil {
			panic(err)
		}
		if other, err = rsa.GenerateKey(rand.Reader, 2048); err != nil {
			panic(err)
		}
	})
}

// Server serves a JWKS with one key (id "k1" until SetKid) and counts the fetches.
type Server struct {
	*httptest.Server
	Fetches atomic.Int32
	kid     atomic.Value
}

// SetKid renames the served key (GitHub rotating its key).
func (s *Server) SetKid(kid string) { s.kid.Store(kid) }

func (s *Server) id() string { return s.kid.Load().(string) }

// New starts the JWKS endpoint; it closes with the test.
func New(t testing.TB) *Server {
	keys()
	s := &Server{}
	s.SetKid("k1")
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		s.Fetches.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{JWK(s.id(), &key.PublicKey)}})
	}))
	t.Cleanup(s.Close)
	return s
}

// JWK is a public key as a JSON Web Key.
func JWK(kid string, pub *rsa.PublicKey) map[string]string {
	return map[string]string{"kty": "RSA", "kid": kid, "use": "sig", "alg": "RS256",
		"n": base64.RawURLEncoding.EncodeToString(pub.N.Bytes()), "e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes())}
}

// Claims are a GitHub Actions token's claims for repository, issued now for audience, valid 5 minutes (as GitHub's).
// Like GitHub's, each has its own jti (RS256 is deterministic: without it two tokens of the same second would be the
// same token), and the repository and its owner have numeric ids, the same for the same name (ID).
func Claims(audience, repository string, now time.Time) map[string]any {
	owner := repository
	for i := range repository {
		if repository[i] == '/' {
			owner = repository[:i]
			break
		}
	}
	jti := make([]byte, 16)
	if _, err := rand.Read(jti); err != nil {
		panic(err)
	}
	return map[string]any{"iss": Issuer, "aud": audience, "sub": "repo:" + repository + ":ref:refs/heads/main",
		"jti": hex.EncodeToString(jti), "repository": repository, "repository_owner": owner,
		"repository_id": ID(repository), "repository_owner_id": ID(owner), "ref": "refs/heads/main",
		"job_workflow_ref": repository + "/.github/workflows/ci.yml@refs/heads/main", "event_name": "push",
		"run_id": "42", "sha": "abc123", "iat": now.Unix(), "nbf": now.Add(-10 * time.Minute).Unix(), "exp": now.Add(5 * time.Minute).Unix()}
}

// ID is the numeric id Claims gives a repository or owner name, as a string (GitHub's claims are strings).
func ID(name string) string {
	h := fnv.New32a()
	h.Write([]byte(name))
	return strconv.FormatUint(uint64(h.Sum32())+1, 10)
}

// Sign makes an RS256 token with kid signed by the served key.
func (s *Server) Sign(claims map[string]any) string {
	return SignWith(map[string]any{"alg": "RS256", "typ": "JWT", "kid": s.id()}, claims, false)
}

// SignWith signs header and claims with the served key (wrongKey: a key the JWKS does not have).
func SignWith(header, claims map[string]any, wrongKey bool) string {
	keys()
	h, _ := json.Marshal(header)
	c, _ := json.Marshal(claims)
	in := base64.RawURLEncoding.EncodeToString(h) + "." + base64.RawURLEncoding.EncodeToString(c)
	k := key
	if wrongKey {
		k = other
	}
	sum := sha256.Sum256([]byte(in))
	sig, err := rsa.SignPKCS1v15(rand.Reader, k, crypto.SHA256, sum[:])
	if err != nil {
		panic(err)
	}
	return in + "." + base64.RawURLEncoding.EncodeToString(sig)
}

// Unsigned is a token with alg "none" and an empty signature.
func Unsigned(claims map[string]any) string {
	h, _ := json.Marshal(map[string]any{"alg": "none", "typ": "JWT", "kid": "k1"})
	c, _ := json.Marshal(claims)
	return base64.RawURLEncoding.EncodeToString(h) + "." + base64.RawURLEncoding.EncodeToString(c) + "."
}
