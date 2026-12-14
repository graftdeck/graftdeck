package release

import (
	"strings"
	"testing"
)

func TestVerifySums(t *testing.T) {
	key := string(readFile(t, "testdata/test-only-release.pub"))
	sums := readFile(t, "testdata/release/SHA256SUMS")
	if err := VerifySums(key, sums, readFile(t, "testdata/release/SHA256SUMS.sig")); err != nil {
		t.Fatal(err)
	}
	if err := VerifySums(key, sums, readFile(t, "testdata/sigs/other-key.sig")); err == nil || !strings.Contains(err.Error(), "SHA256SUMS.sig: signed by a different key") {
		t.Errorf("another key's signature: %v", err)
	}
	if err := VerifySums("ssh-rsa AAAA", sums, nil); err == nil || !strings.Contains(err.Error(), "release key") {
		t.Errorf("an RSA release key: %v", err)
	}
}

// The key this binary trusts is a release key, never one of the test keys whose signatures are in testdata (their
// private halves are gone, but a test key in release.pub would still mean the real key was never put in).
func TestEmbeddedKeyIsAnEd25519KeyAndNotATestKey(t *testing.T) {
	pub, err := ParseAuthorizedKey(PublicKey)
	if err != nil {
		t.Fatalf("release.pub: %v", err)
	}
	for _, name := range []string{"testdata/test-only-release.pub", "testdata/sigs/other-key.pub"} {
		if testKey(t, name).Equal(pub) {
			t.Errorf("release.pub is the test key %s", name)
		}
	}
	if strings.Count(strings.TrimSpace(PublicKey), "\n") != 0 {
		t.Error("release.pub holds more than one line: the installers read only its first")
	}
}

func TestSum(t *testing.T) {
	const h1 = "306c6ca7407560340797866e077e053627ad409277d1b9da58106fce4cf717cb"
	const h2 = "f0ee3fde5ed2df319338d3046b51fd3c1901e7017f38e27efcbc255800eeaffc"
	sums := []byte(h1 + "  graftdeck-linux-amd64\n" + strings.ToUpper(h2) + " *VERSION\r\n" + h2 + "  graftdeck-linux-amd64.sha256\n")
	for name, want := range map[string]string{"graftdeck-linux-amd64": h1, "VERSION": h2} {
		if got, err := Sum(sums, name); err != nil || got != want {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
	for _, tc := range []struct{ sums, name, want string }{
		{h1 + "  graftdeck-linux-amd64\n", "graftdeck-linux-arm64", "does not list graftdeck-linux-arm64"},
		{h1 + "  graftdeck-linux-amd64\n", "graftdeck-linux", "does not list"},
		{h1 + "  graftdeck-linux-amd64\n" + h2 + "  graftdeck-linux-amd64\n", "graftdeck-linux-amd64", "twice"},
		{h1[:63] + "  graftdeck-linux-amd64\n", "graftdeck-linux-amd64", "does not list"},
	} {
		if _, err := Sum([]byte(tc.sums), tc.name); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q in %q: got %v, want %q", tc.name, tc.sums, err, tc.want)
		}
	}
	if got, err := Sum([]byte(h1+"  graftdeck-linux-amd64\n"+h1+"  graftdeck-linux-amd64\n"), "graftdeck-linux-amd64"); err != nil || got != h1 {
		t.Errorf("the same line twice: %q, %v", got, err)
	}
}
