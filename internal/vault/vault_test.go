package vault

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/graftdeck/graftdeck/internal/redact"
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
	if vals, err := v.Values("o1"); err != nil || len(vals) != 1 || vals[0] != secret {
		t.Fatalf("values of o1: %q, %v", vals, err)
	}
	if vals, err := v.Values(""); err != nil || len(vals) != 2 {
		t.Fatalf("values of all: %q, %v", vals, err)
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
	const ok = "value-123"
	for _, bad := range []struct{ org, name, value string }{
		{"", "A", ok}, {"o1", "", ok}, {"o1", "1A", ok}, {"o1", "A B", ok}, {"o1", strings.Repeat("A", 65), ok},
		{"o1", "A", ""}, {"o1", "A", strings.Repeat("x", MaxValue+1)}, {"o1", "A", "abcd\x00efgh"}, {"o1", "A", "abcdefg\xff"},
		// shorter than an export masks (redact.MinLiteral), also with spaces around it
		{"o1", "A", "1234567"}, {"o1", "A", "  1234567  "}, {"o1", "A", "x"},
	} {
		if _, err := v.Set(bad.org, bad.name, bad.value, "u"); err == nil {
			t.Errorf("accepted %q %q (%d bytes)", bad.org, bad.name, len(bad.value))
		}
	}
	if _, err := v.Set("o1", "A", "12345678", "u"); err != nil {
		t.Fatalf("a value of MinValue bytes: %v", err)
	}
	if got := redact.New(strings.Repeat("x", MinValue)).String(strings.Repeat("x", MinValue)); got != redact.Mask {
		t.Fatalf("the masker leaves a value of MinValue bytes: %q", got)
	}
	v.Delete("o1", "A")
	for i := range MaxPerOrg {
		if _, err := v.Set("o1", "K"+strings.Repeat("x", i%10)+string(rune('a'+i%26))+string(rune('a'+i/26)), ok, "u"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := v.Set("o1", "ONE_MORE", ok, "u"); err == nil || !strings.Contains(err.Error(), "at most") {
		t.Fatalf("more than MaxPerOrg secrets: %v", err)
	}
}

// A value that was replaced or deleted is still masked in exports (an app's saved log can hold it), but never typed,
// listed or counted, and kept sealed like the others.
func TestReplacedAndDeletedValuesAreKeptForMasking(t *testing.T) {
	home := t.TempDir()
	v := open(t, home)
	v.Set("o1", "LOGIN", "first-password", "u")
	v.Set("o1", "LOGIN", "second-password", "u")
	v.Set("o1", "LOGIN", "second-password", "u") // the same value again retires nothing
	v.Set("o2", "LOGIN", "other-org-value", "u")
	if got, _ := v.Value("o1", "LOGIN"); got != "second-password" {
		t.Fatalf("value %q", got)
	}
	if vals, err := v.Values("o1"); err != nil || strings.Join(vals, ",") != "second-password,first-password" {
		t.Fatalf("values after a replace: %q, %v", vals, err)
	}
	if err := v.Delete("o1", "LOGIN"); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Value("o1", "LOGIN"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a deleted secret is typed: %v", err)
	}
	if names, _ := v.Names("o1"); len(names) != 0 {
		t.Fatalf("names %+v", names)
	}
	// another process reads the same file
	if vals, err := open(t, home).Values("o1"); err != nil || strings.Join(vals, ",") != "first-password,second-password" {
		t.Fatalf("values after a delete: %q, %v", vals, err)
	}
	raw, _ := os.ReadFile(filepath.Join(home, DataFile))
	if bytes.Contains(raw, []byte("password")) || bytes.Count(raw, []byte(`"retired":`)) != 3 { // the list and its two records
		t.Fatalf("the file: %s", raw)
	}
	// an organization keeps its last MaxRetired old values; other organizations' are not touched
	for i := range MaxRetired + 5 {
		if _, err := v.Set("o1", "ROTATED", fmt.Sprintf("rotation-%03d", i), "u"); err != nil {
			t.Fatal(err)
		}
	}
	values, err := v.Values("o1")
	if err != nil {
		t.Fatal(err)
	}
	vals := strings.Join(values, ",")
	other, err := v.Values("o2")
	if err != nil || len(other) != 1 {
		t.Fatalf("other organization's values after rotations: %q, %v", other, err)
	}
	// the current value and the last MaxRetired old ones: the two passwords and rotations 0 to 3 went
	if strings.Count(vals, "rotation-") != MaxRetired+1 || strings.Contains(vals, "password") || strings.Contains(vals, "rotation-003") || !strings.Contains(vals, "rotation-004") ||
		!strings.Contains(vals, fmt.Sprintf("rotation-%03d", MaxRetired+4)) {
		t.Fatalf("values after %d rotations: %s", MaxRetired+5, vals)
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

// The vault's files are never reached through a link: a dangling secrets.key link is an error (it once made loadKey
// call itself until the stack ran out), and a link at a temporary file's name is not written through.
func TestLinksAreNotFollowed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("making links needs a privilege on Windows")
	}
	home := t.TempDir()
	key := filepath.Join(home, KeyFile)
	if err := os.Symlink(filepath.Join(t.TempDir(), "missing"), key); err != nil {
		t.Fatal(err)
	}
	// the unbounded recursion this guards against ends in a fatal stack overflow: keep it small
	defer debug.SetMaxStack(debug.SetMaxStack(8 << 20))
	if _, err := Open(home); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("dangling key link: %v", err)
	}
	// a link to a real key is refused too, and left as it was
	other := t.TempDir()
	open(t, other)
	os.Remove(key)
	os.Symlink(filepath.Join(other, KeyFile), key)
	if _, err := Open(home); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("key link: %v", err)
	}
	if fi, err := os.Lstat(key); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link was replaced: %v %v", fi, err)
	}

	// links at the names a write could use, pointing at a file outside: it keeps its content
	home = t.TempDir()
	v := open(t, home)
	victim := filepath.Join(t.TempDir(), "victim")
	os.WriteFile(victim, []byte("keep me\n"), 0o600)
	for _, name := range []string{DataFile + ".tmp", DataFile + ".1.tmp"} {
		os.Symlink(victim, filepath.Join(home, name))
	}
	if _, err := v.Set("o1", "A_KEY", secret, "u"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "keep me\n" {
		t.Fatalf("a write went through a link: %q", b)
	}
	if got, err := open(t, home).Value("o1", "A_KEY"); err != nil || got != secret {
		t.Fatalf("after the write: %q %v", got, err)
	}
	ents, _ := os.ReadDir(home)
	if len(ents) != 4 { // key, data and the two links: no temporary file left behind
		t.Fatalf("files in the home: %v", ents)
	}
	// a data file that is a link is refused, not read through
	os.Remove(filepath.Join(home, DataFile))
	os.Symlink(victim, filepath.Join(home, DataFile))
	if _, err := Open(home); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("data file link: %v", err)
	}
}
