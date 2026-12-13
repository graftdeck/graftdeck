package identity_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/identity/oidctest"
)

const aud = "https://graftdeck.example"

func verifier(t *testing.T) (*identity.OIDCVerifier, *oidctest.Server, *time.Time) {
	t.Helper()
	gh := oidctest.New(t)
	now := time.Unix(1_800_000_000, 0)
	v := &identity.OIDCVerifier{JWKSURL: gh.URL, Client: &http.Client{Timeout: 5 * time.Second}, Now: func() time.Time { return now }}
	return v, gh, &now
}

func TestOIDCAcceptsGitHubsToken(t *testing.T) {
	v, gh, now := verifier(t)
	c, err := v.Verify(context.Background(), gh.Sign(oidctest.Claims(aud, "octo-org/app", *now)), aud)
	if err != nil {
		t.Fatal(err)
	}
	if c.Repository != "octo-org/app" || c.RepositoryOwner != "octo-org" || c.Ref != "refs/heads/main" || c.RunID != "42" ||
		c.JobWorkflowRef != "octo-org/app/.github/workflows/ci.yml@refs/heads/main" ||
		c.RepositoryID != oidctest.ID("octo-org/app") || c.RepositoryOwnerID != oidctest.ID("octo-org") ||
		len(c.Assertion) != 64 || !c.ValidUntil.Equal(now.Add(5*time.Minute+time.Minute)) {
		t.Fatalf("claims %+v", c)
	}
	// aud as an array (RFC 7519) that holds this installation's audience
	claims := oidctest.Claims(aud, "octo-org/app", *now)
	claims["aud"] = []string{"https://other.example", aud}
	if _, err := v.Verify(context.Background(), gh.Sign(claims), aud); err != nil {
		t.Fatalf("aud array: %v", err)
	}
	// ids as JSON numbers, as GitHub's REST API gives them
	claims = oidctest.Claims(aud, "octo-org/app", *now)
	claims["repository_id"], claims["repository_owner_id"] = 74, 65
	if c, err := v.Verify(context.Background(), gh.Sign(claims), aud); err != nil || c.RepositoryID != "74" || c.RepositoryOwnerID != "65" {
		t.Fatalf("numeric ids: %+v %v", c, err)
	}
}

// The digest that makes a token usable once is the signed part's: the same token spelled another way (base64url
// decoding skips line breaks) still verifies, and has the same digest; another token has another.
func TestOIDCAssertionDigestIgnoresSpelling(t *testing.T) {
	v, gh, now := verifier(t)
	token := gh.Sign(oidctest.Claims(aud, "octo-org/app", *now))
	parts := strings.Split(token, ".")
	respelled := parts[0] + "." + parts[1] + "." + parts[2][:20] + "\n" + parts[2][20:]
	a, err := v.Verify(context.Background(), token, aud)
	if err != nil {
		t.Fatal(err)
	}
	b, err := v.Verify(context.Background(), respelled, aud)
	if err != nil {
		t.Fatalf("respelled token: %v", err)
	}
	if a.Assertion != b.Assertion {
		t.Fatalf("a respelled token has another digest: %s, %s", a.Assertion, b.Assertion)
	}
	c, err := v.Verify(context.Background(), gh.Sign(oidctest.Claims(aud, "octo-org/app", *now)), aud)
	if err != nil || c.Assertion == a.Assertion {
		t.Fatalf("another token of the same second: %s %v", c.Assertion, err)
	}
}

func TestOIDCRefusals(t *testing.T) {
	v, gh, now := verifier(t)
	good := func() map[string]any { return oidctest.Claims(aud, "octo-org/app", *now) }
	with := func(k string, val any) map[string]any {
		c := good()
		if val == nil {
			delete(c, k)
		} else {
			c[k] = val
		}
		return c
	}
	payload := strings.Split(gh.Sign(good()), ".")
	tampered := strings.Split(gh.Sign(with("repository", "evil/app")), ".")
	cases := map[string]struct {
		token string
		want  string
	}{
		"wrong audience":       {gh.Sign(with("aud", "https://other.example")), "audience"},
		"audience array":       {gh.Sign(with("aud", []string{"https://other.example"})), "audience"},
		"wrong issuer":         {gh.Sign(with("iss", "https://evil.example")), "issuer"},
		"expired":              {gh.Sign(with("exp", now.Add(-2*time.Minute).Unix())), "expired"},
		"no exp":               {gh.Sign(with("exp", nil)), "exp"},
		"not yet valid":        {gh.Sign(with("nbf", now.Add(5*time.Minute).Unix())), "not valid before"},
		"issued in the future": {gh.Sign(with("iat", now.Add(5*time.Minute).Unix())), "future"},
		"alg none":             {oidctest.Unsigned(good()), "algorithm"},
		"alg HS256":            {oidctest.SignWith(map[string]any{"alg": "HS256", "kid": "k1"}, good(), false), "algorithm"},
		"unknown kid":          {oidctest.SignWith(map[string]any{"alg": "RS256", "kid": "k9"}, good(), false), "unknown key id"},
		"another key":          {oidctest.SignWith(map[string]any{"alg": "RS256", "kid": "k1"}, good(), true), "bad signature"},
		"payload swapped":      {payload[0] + "." + tampered[1] + "." + payload[2], "bad signature"},
		"no kid":               {oidctest.SignWith(map[string]any{"alg": "RS256"}, good(), false), "kid"},
		"two parts":            {payload[0] + "." + payload[1], "three"},
		"crit header":          {oidctest.SignWith(map[string]any{"alg": "RS256", "kid": "k1", "crit": []string{"x"}}, good(), false), "critical"},
		"no repository":        {gh.Sign(with("repository", nil)), "repository"},
		"no repository_id":     {gh.Sign(with("repository_id", nil)), "repository_id"},
		"no owner id":          {gh.Sign(with("repository_owner_id", nil)), "repository_owner_id"},
		"repository_id 0":      {gh.Sign(with("repository_id", "0")), "repository_id"},
		"too long":             {strings.Repeat("a", 17<<10), "longer"},
	}
	for name, tc := range cases {
		_, err := v.Verify(context.Background(), tc.token, aud)
		if !errors.Is(err, identity.ErrOIDC) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want a refusal naming %q", name, err, tc.want)
		}
	}
}

// Made-up key ids do not make Graftdeck ask GitHub for keys on every request.
func TestOIDCKeyFetchesAreBounded(t *testing.T) {
	v, gh, now := verifier(t)
	unknown := oidctest.SignWith(map[string]any{"alg": "RS256", "kid": "k9"}, oidctest.Claims(aud, "octo-org/app", *now), false)
	for range 5 {
		if _, err := v.Verify(context.Background(), unknown, aud); err == nil {
			t.Fatal("unknown key accepted")
		}
	}
	if n := gh.Fetches.Load(); n != 1 {
		t.Fatalf("%d key fetches for 5 unknown ids within a minute, want 1", n)
	}
	// the known key comes from the cache
	if _, err := v.Verify(context.Background(), gh.Sign(oidctest.Claims(aud, "octo-org/app", *now)), aud); err != nil {
		t.Fatal(err)
	}
	// GitHub rotated its key: after the minute, an unknown id fetches again and finds it
	*now = now.Add(2 * time.Minute)
	gh.SetKid("k2")
	if _, err := v.Verify(context.Background(), gh.Sign(oidctest.Claims(aud, "octo-org/app", *now)), aud); err != nil {
		t.Fatalf("rotated key: %v", err)
	}
	if n := gh.Fetches.Load(); n != 2 {
		t.Fatalf("%d fetches after a rotation, want 2", n)
	}
}

// While GitHub's key endpoint is down, the cached key keeps verifying for a day after the last good fetch, then no
// longer: a key GitHub withdrew is not trusted for as long as Graftdeck cannot reach GitHub.
func TestOIDCStaleKeysExpire(t *testing.T) {
	v, gh, now := verifier(t)
	sign := func() string { return gh.Sign(oidctest.Claims(aud, "octo-org/app", *now)) }
	if _, err := v.Verify(context.Background(), sign(), aud); err != nil {
		t.Fatal(err)
	}
	gh.Close()
	*now = now.Add(2 * time.Hour) // past the hour a fetch is fresh: the refetch fails, the cached key is used
	if _, err := v.Verify(context.Background(), sign(), aud); err != nil {
		t.Fatalf("2 h after the last fetch: %v", err)
	}
	*now = now.Add(22*time.Hour + 30*time.Minute)
	for _, when := range []string{"after a failed refetch", "within the minute after it"} {
		_, err := v.Verify(context.Background(), sign(), aud)
		if err == nil || errors.Is(err, identity.ErrOIDC) || !strings.Contains(err.Error(), "could not be read") {
			t.Fatalf("24.5 h after the last fetch, %s: %v, want the keys reported unreadable", when, err)
		}
		*now = now.Add(10 * time.Second)
	}
}

// A key endpoint that is down is a server problem (not the caller's token): it is not reported as a refusal.
func TestOIDCKeyEndpointDown(t *testing.T) {
	v, gh, now := verifier(t)
	token := gh.Sign(oidctest.Claims(aud, "octo-org/app", *now))
	gh.Close()
	_, err := v.Verify(context.Background(), token, aud)
	if err == nil || errors.Is(err, identity.ErrOIDC) || !strings.Contains(err.Error(), "could not be read") {
		t.Fatalf("down: %v", err)
	}
}
