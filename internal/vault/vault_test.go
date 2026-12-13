package vault

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const secret = "hunter2-correct-horse"

func open(t *testing.T, home string) *Vault {
	t.Helper()
	v, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestValuesAreEncryptedAndComeBack(t *testing.T) {
	home := t.TempDir()
	v := open(t, home)
	if replaced, err := v.Set("o1", "LOGIN_PASSWORD", secret, "user:u1"); err != nil || replaced {
		t.Fatalf("set: %v %v", replaced, err)
	}
	if got, err := v.Value("o1", "LOGIN_PASSWORD"); err != nil || got != secret {
		t.Fatalf("value %q %v", got, err)
	}
	raw, _ := os.ReadFile(filepath.Join(home, DataFile))
	if bytes.Contains(raw, []byte(secret)) || bytes.Contains(raw, []byte("hunter2")) {
		t.Fatalf("the file holds the value in clear: %s", raw)
	}
	for _, f := range []string{KeyFile, DataFile} {
		if fi, err := os.Stat(filepath.Join(home, f)); err != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s: %v %v", f, fi.Mode(), err)
		}
	}
	// another process (graftdeck mcp on stdio) opens the same key and reads the value
	if got, err := open(t, home).Value("o1", "LOGIN_PASSWORD"); err != nil || got != secret {
		t.Fatalf("second open: %q %v", got, err)
	}
	// replacing keeps one secret of that name
	if replaced, err := v.Set("o1", "LOGIN_PASSWORD", "new-value-123", "user:u1"); err != nil || !replaced {
		t.Fatalf("replace: %v %v", replaced, err)
	}
	if got, _ := v.Value("o1", "LOGIN_PASSWORD"); got != "new-value-123" {
		t.Fatalf("after replace %q", got)
	}
}

func TestNamesOnlyAndOrganizationsApart(t *testing.T) {
	v := open(t, t.TempDir())
	v.Set("o1", "A_KEY", secret, "user:u1")
	v.Set("o2", "B_KEY", "other-org-secret", "user:u2")
	names, err := v.Names("o1")
	if err != nil || len(names) != 1 || names[0].Name != "A_KEY" || names[0].By != "user:u1" {
		t.Fatalf("names %+v %v", names, err)
	}
	b, _ := json.Marshal(names)
	if strings.Contains(string(b), secret) {
		t.Fatalf("a list holds a value: %s", b)
	}
	if _, err := v.Value("o2", "A_KEY"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another organization read the secret: %v", err)
	}
	if err := v.Delete("o2", "A_KEY"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another organization deleted the secret: %v", err)
	}
	if vals := v.Values("o1"); len(vals) != 1 || vals[0] != secret {
		t.Fatalf("values of o1: %q", vals)
	}
	if vals := v.Values(""); len(vals) != 2 {
		t.Fatalf("values of all: %q", vals)
	}
	if err := v.Delete("o1", "A_KEY"); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Value("o1", "A_KEY"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted secret: %v", err)
	}
}

// A record copied to another organization in the file does not open there: organization and name are sealed with it.
func TestARecordMovedInTheFileDoesNotOpen(t *testing.T) {
	home := t.TempDir()
	v := open(t, home)
	v.Set("o1", "A_KEY", secret, "user:u1")
	path := filepath.Join(home, DataFile)
	var d document
	b, _ := os.ReadFile(path)
	json.Unmarshal(b, &d)
	d.Secrets[0].Org = "o2"
	b, _ = json.Marshal(d)
	os.WriteFile(path, b, 0o600)
	w := open(t, home)
	if got, err := w.Value("o2", "A_KEY"); err == nil || got == secret {
		t.Fatalf("a moved record opened: %q %v", got, err)
	}
}

func TestKeyFileIsNeverReplaced(t *testing.T) {
	home := t.TempDir()
	key := filepath.Join(home, KeyFile)
	os.WriteFile(key, []byte("not a key\n"), 0o600)
	if _, err := Open(home); err == nil || !strings.Contains(err.Error(), "not a Graftdeck secrets key") {
		t.Fatalf("damaged key: %v", err)
	}
	if b, _ := os.ReadFile(key); string(b) != "not a key\n" {
		t.Fatalf("the key file was replaced: %q", b)
	}
	if runtime.GOOS != "windows" {
		os.Remove(key)
		open(t, home)
		os.Chmod(key, 0o644)
		if _, err := Open(home); err == nil || !strings.Contains(err.Error(), "chmod 600") {
			t.Fatalf("world-readable key: %v", err)
		}
	}
}

func TestInputLimits(t *testing.T) {
	v := open(t, t.TempDir())
	for _, bad := range []struct{ org, name, value string }{
		{"", "A", "x"}, {"o1", "", "x"}, {"o1", "1A", "x"}, {"o1", "A B", "x"}, {"o1", strings.Repeat("A", 65), "x"},
		{"o1", "A", ""}, {"o1", "A", strings.Repeat("x", MaxValue+1)}, {"o1", "A", "a\x00b"}, {"o1", "A", "\xff"},
	} {
		if _, err := v.Set(bad.org, bad.name, bad.value, "u"); err == nil {
			t.Errorf("accepted %q %q (%d bytes)", bad.org, bad.name, len(bad.value))
		}
	}
	for i := range MaxPerOrg {
		if _, err := v.Set("o1", "K"+strings.Repeat("x", i%10)+string(rune('a'+i%26))+string(rune('a'+i/26)), "v", "u"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := v.Set("o1", "ONE_MORE", "v", "u"); err == nil {
		t.Fatal("more than MaxPerOrg secrets")
	}
}

func TestFormsAndLeaks(t *testing.T) {
	v := `p"a&ss<w\rd9`
	forms := Forms(v)
	want := []string{v, `p\"a\u0026ss\u003cw\\rd9`, `p\"a&ss<w\\rd9`}
	if strings.Join(forms[:3], " | ") != strings.Join(want, " | ") {
		t.Fatalf("forms %q", forms)
	}
	for _, text := range []string{
		"typed " + v, `{"text":"p\"a\u0026ss\u003cw\\rd9"}`, `{"text":"p\"a&ss<w\\rd9"}`,
		`typed "p\"a&ss<…" into Password`, // shortened and escaped by the engine
	} {
		if !Leaks(text, v) {
			t.Errorf("not seen in %q", text)
		}
	}
	if !Leaks("adb input text my%spin", "my pin") {
		t.Error("Android's space form not seen")
	}
	if Leaks("cannot type: no focused text field (tap one first, or pass target)", v) {
		t.Error("an answer without the value held back")
	}
	if !Leaks("value Qz7", "Qz7") || Leaks("value Qz", "Qz7") {
		t.Error("a value shorter than the window")
	}
}
