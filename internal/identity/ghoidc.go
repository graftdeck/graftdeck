package identity

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"
)

// GitHub Actions OIDC: a workflow job with `permissions: id-token: write` can ask GitHub for a signed JSON Web Token
// that names its repository, ref, environment and workflow. Graftdeck checks that token itself (RS256 against
// GitHub's published keys) and, when an organization's trust rule accepts it, hands out a short-lived agent token:
// a CI job then needs no stored Graftdeck secret.
//
// Upstream contract (github/docs content/actions/concepts/security/openid-connect.md, 14 Dec 2026): the header is
// {"typ":"JWT","alg":"RS256","x5t":…,"kid":…}; the issuer is https://token.actions.githubusercontent.com and its keys
// are at /.well-known/jwks; the example token has nbf = iat - 600 s and exp = iat + 300 s.
const (
	GitHubIssuer  = "https://token.actions.githubusercontent.com"
	GitHubJWKSURL = GitHubIssuer + "/.well-known/jwks"
)

// Bounds on what an anonymous caller and GitHub's key endpoint can make Graftdeck do.
const (
	maxJWTBytes   = 16 << 10 // a GitHub ID token is about 1–2 KB
	maxJWKSBytes  = 256 << 10
	maxJWKSKeys   = 32
	jwksTTL       = time.Hour        // how long fetched keys are trusted without asking again
	jwksMaxStale  = 24 * time.Hour   // while GitHub cannot be reached, cached keys still verify for at most this long
	jwksMinFetch  = time.Minute      // an unknown key id refetches at most this often (rotation, not a flood)
	jwksTimeout   = 10 * time.Second // one fetch
	oidcSkew      = time.Minute      // clock difference allowed on exp, nbf and iat
	minRSABits    = 2048
	maxRSABits    = 8192
	maxClaimBytes = 512 // longest repository, ref, environment or workflow value a rule compares
)

// ErrOIDC is wrapped by every refusal of a presented token (the panel answers 401 for it).
var ErrOIDC = errors.New("GitHub OIDC token refused")

// CIClaims are the claims of a verified GitHub Actions ID token that a trust rule can name, and what the audit keeps.
type CIClaims struct {
	Repository      string `json:"repository"`
	RepositoryOwner string `json:"repository_owner"`
	// GitHub's numeric repository_id and repository_owner_id: unlike the names, never given to another repository or
	// owner. Verify reads them as numbers or strings.
	RepositoryID      string `json:"-"`
	RepositoryOwnerID string `json:"-"`
	Ref               string `json:"ref"`
	Environment       string `json:"environment,omitempty"`
	JobWorkflowRef    string `json:"job_workflow_ref"`
	EventName         string `json:"event_name,omitempty"`
	RunID             string `json:"run_id,omitempty"`
	SHA               string `json:"sha,omitempty"`
	Subject           string `json:"sub,omitempty"`
	// Set by Verify. Assertion is the SHA-256 of the token's signed part: the signature covers exactly these bytes,
	// so no respelling of the token changes it (base64url decoding ignores line breaks and unused trailing bits of
	// the signature). ValidUntil is the last moment Verify accepts the token (exp plus the allowed skew). ExchangeCI
	// uses both to exchange each token once.
	Assertion  string    `json:"-"`
	ValidUntil time.Time `json:"-"`
}

// OIDCVerifier checks GitHub Actions ID tokens. The zero value verifies against GitHub; tests set JWKSURL, Client and
// Now.
type OIDCVerifier struct {
	Issuer  string       // "" = GitHubIssuer
	JWKSURL string       // "" = GitHubJWKSURL
	Client  *http.Client // nil = a client with a 10 s timeout
	Now     func() time.Time

	mu      sync.Mutex
	keys    map[string]*rsa.PublicKey
	fetched time.Time // last successful fetch
	tried   time.Time // last attempt
}

func (v *OIDCVerifier) issuer() string {
	if v.Issuer != "" {
		return v.Issuer
	}
	return GitHubIssuer
}

func (v *OIDCVerifier) now() time.Time {
	if v.Now != nil {
		return v.Now()
	}
	return time.Now()
}

func refuse(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrOIDC, fmt.Sprintf(format, a...))
}

// Verify checks raw's signature, issuer, audience and times, and returns its claims.
func (v *OIDCVerifier) Verify(ctx context.Context, raw, audience string) (CIClaims, error) {
	var c CIClaims
	if audience == "" {
		return c, errors.New("no OIDC audience is set for this Graftdeck")
	}
	if len(raw) > maxJWTBytes {
		return c, refuse("longer than %d bytes", maxJWTBytes)
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return c, refuse("not a signed JWT (three dot-separated parts)")
	}
	var head struct {
		Alg  string          `json:"alg"`
		Kid  string          `json:"kid"`
		Crit json.RawMessage `json:"crit"`
	}
	if err := decodePart(parts[0], &head); err != nil {
		return c, refuse("header: %v", err)
	}
	// Only RS256: "none" and HMAC algorithms (which would treat the public key as a shared secret) are never tried.
	if head.Alg != "RS256" {
		return c, refuse("algorithm %q (only RS256)", cut(head.Alg))
	}
	if len(head.Crit) > 0 {
		return c, refuse("critical header extensions are not supported")
	}
	if head.Kid == "" {
		return c, refuse("no key id (kid)")
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return c, refuse("signature: %v", err)
	}
	key, err := v.key(ctx, head.Kid)
	if err != nil {
		return c, err
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(key, crypto.SHA256, sum[:], sig); err != nil {
		return c, refuse("bad signature")
	}
	var claims struct {
		CIClaims
		RepositoryID      json.Number     `json:"repository_id"`
		RepositoryOwnerID json.Number     `json:"repository_owner_id"`
		Iss               string          `json:"iss"`
		Aud               json.RawMessage `json:"aud"`
		Exp               *json.Number    `json:"exp"`
		Nbf               *json.Number    `json:"nbf"`
		Iat               *json.Number    `json:"iat"`
	}
	if err := decodePart(parts[1], &claims); err != nil {
		return c, refuse("claims: %v", err)
	}
	if claims.Iss != v.issuer() {
		return c, refuse("issuer %q is not %s", cut(claims.Iss), v.issuer())
	}
	if !hasAudience(claims.Aud, audience) {
		return c, refuse("audience is not %q (request the token with that audience)", audience)
	}
	now := v.now()
	exp, err := unix(claims.Exp, true)
	if err != nil {
		return c, refuse("exp: %v", err)
	}
	if !now.Before(exp.Add(oidcSkew)) {
		return c, refuse("expired at %s", exp.UTC().Format(time.RFC3339))
	}
	if nbf, err := unix(claims.Nbf, false); err != nil {
		return c, refuse("nbf: %v", err)
	} else if !nbf.IsZero() && now.Add(oidcSkew).Before(nbf) {
		return c, refuse("not valid before %s", nbf.UTC().Format(time.RFC3339))
	}
	if iat, err := unix(claims.Iat, true); err != nil {
		return c, refuse("iat: %v", err)
	} else if now.Add(oidcSkew).Before(iat) {
		return c, refuse("issued in the future (%s)", iat.UTC().Format(time.RFC3339))
	}
	c = claims.CIClaims
	if c.Repository == "" || c.RepositoryOwner == "" {
		return CIClaims{}, refuse("no repository or repository_owner claim")
	}
	// A trust rule is pinned to these ids (ci_trust.go): a token without them is refused rather than matched by name.
	c.RepositoryID, c.RepositoryOwnerID = claims.RepositoryID.String(), claims.RepositoryOwnerID.String()
	if !githubID.MatchString(c.RepositoryID) || !githubID.MatchString(c.RepositoryOwnerID) {
		return CIClaims{}, refuse("no numeric repository_id or repository_owner_id claim")
	}
	for _, s := range []string{c.Repository, c.RepositoryOwner, c.Ref, c.Environment, c.JobWorkflowRef, c.EventName, c.RunID, c.SHA, c.Subject} {
		if len(s) > maxClaimBytes {
			return CIClaims{}, refuse("a claim is longer than %d bytes", maxClaimBytes)
		}
	}
	c.Assertion, c.ValidUntil = hex.EncodeToString(sum[:]), exp.Add(oidcSkew)
	return c, nil
}

// cut shortens a value from the token before it is quoted in an error.
func cut(s string) string {
	if len(s) > 40 {
		return strings.ToValidUTF8(s[:40], "") + "…"
	}
	return s
}

func decodePart(p string, v any) error {
	b, err := base64.RawURLEncoding.DecodeString(p)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	return dec.Decode(v)
}

// hasAudience: aud is a string, or an array of strings (RFC 7519 §4.1.3), that contains want.
func hasAudience(raw json.RawMessage, want string) bool {
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return one == want
	}
	var many []string
	if json.Unmarshal(raw, &many) == nil {
		for _, a := range many {
			if a == want {
				return true
			}
		}
	}
	return false
}

func unix(n *json.Number, required bool) (time.Time, error) {
	if n == nil {
		if required {
			return time.Time{}, errors.New("missing")
		}
		return time.Time{}, nil
	}
	f, err := n.Float64()
	if err != nil || f < 0 || f > 1<<40 {
		return time.Time{}, errors.New("not a time")
	}
	return time.Unix(int64(f), 0), nil
}

// key returns the public key with id kid: from the cache while it is fresh, else fetched again (an unknown id fetches
// at most once per jwksMinFetch, so tokens with made-up ids cannot make Graftdeck hammer GitHub). When the refetch
// fails, a cached key still verifies until jwksMaxStale after the last good fetch: GitHub's keys rotate slowly, but a
// key GitHub withdrew must not stay trusted for as long as Graftdeck cannot reach GitHub.
func (v *OIDCVerifier) key(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	now := v.now()
	k, cached := v.keys[kid]
	if cached && now.Sub(v.fetched) < jwksTTL {
		return k, nil
	}
	usable := cached && now.Sub(v.fetched) < jwksMaxStale
	if !v.tried.IsZero() && now.Sub(v.tried) < jwksMinFetch {
		if usable { // stale but the refetch just failed
			return k, nil
		}
		if cached { // the last refetch failed (else v.fetched would be recent) and the key is too old to use
			return nil, fmt.Errorf("GitHub's OIDC keys could not be read since %s (cached keys verify for %s)",
				v.fetched.UTC().Format(time.RFC3339), jwksMaxStale)
		}
		return nil, refuse("unknown key id %q", cut(kid))
	}
	v.tried = now
	keys, err := v.fetch(ctx)
	if err != nil {
		if usable {
			return k, nil
		}
		return nil, fmt.Errorf("GitHub's OIDC keys could not be read: %w", err)
	}
	v.keys, v.fetched = keys, now
	if k, ok := keys[kid]; ok {
		return k, nil
	}
	return nil, refuse("unknown key id %q", cut(kid))
}

func (v *OIDCVerifier) fetch(ctx context.Context) (map[string]*rsa.PublicKey, error) {
	u := v.JWKSURL
	if u == "" {
		u = GitHubJWKSURL
	}
	client := v.Client
	if client == nil {
		client = &http.Client{Timeout: jwksTimeout}
	}
	ctx, cancel := context.WithTimeout(ctx, jwksTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s answered %d", u, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxJWKSBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxJWKSBytes {
		return nil, fmt.Errorf("key set larger than %d bytes", maxJWKSBytes)
	}
	return parseJWKS(b)
}

// parseJWKS keeps the RSA signing keys of a JSON Web Key Set (RFC 7517); other keys are skipped.
func parseJWKS(b []byte) (map[string]*rsa.PublicKey, error) {
	var set struct {
		Keys []struct {
			Kty string `json:"kty"`
			Kid string `json:"kid"`
			Use string `json:"use"`
			Alg string `json:"alg"`
			N   string `json:"n"`
			E   string `json:"e"`
		} `json:"keys"`
	}
	if err := json.Unmarshal(b, &set); err != nil {
		return nil, err
	}
	if len(set.Keys) > maxJWKSKeys {
		return nil, fmt.Errorf("key set has %d keys (at most %d)", len(set.Keys), maxJWKSKeys)
	}
	out := map[string]*rsa.PublicKey{}
	for _, k := range set.Keys {
		if k.Kty != "RSA" || k.Kid == "" || k.Use != "" && k.Use != "sig" || k.Alg != "" && k.Alg != "RS256" {
			continue
		}
		nb, err1 := base64.RawURLEncoding.DecodeString(k.N)
		eb, err2 := base64.RawURLEncoding.DecodeString(k.E)
		if err1 != nil || err2 != nil || len(eb) == 0 || len(eb) > 4 {
			continue
		}
		n := new(big.Int).SetBytes(nb)
		e := int(new(big.Int).SetBytes(eb).Int64())
		if n.BitLen() < minRSABits || n.BitLen() > maxRSABits || e < 3 || e%2 == 0 {
			continue
		}
		out[k.Kid] = &rsa.PublicKey{N: n, E: e}
	}
	if len(out) == 0 {
		return nil, errors.New("no usable RSA signing keys in the key set")
	}
	return out, nil
}
