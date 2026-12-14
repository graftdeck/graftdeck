// Package vault keeps organizations' named secrets (passwords, API keys an app under test signs in with) encrypted at
// rest, for agents to type into a device without ever seeing them (device_type_secret).
//
// Values are sealed with AES-256-GCM under one key in <home>/secrets.key (32 random bytes, hex, mode 0600, made once)
// and stored in <home>/secrets.json (0600, written atomically). Each value's organization and name are the sealing's
// additional data, so a record moved to another organization or name in the file no longer opens. Values are never
// returned by the panel or the MCP server; only Value (for typing) and Values (for masking exports) read them. A
// replaced or deleted value is kept sealed for Values (document).
package vault

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/graftdeck/graftdeck/internal/redact"
)

const (
	KeyFile  = "secrets.key"
	DataFile = "secrets.json"
	// MinValue is the shortest secret, without spaces at either end: exports mask a stored value wherever an app's log
	// repeats it, and the masker leaves shorter text alone (redact.MinLiteral), so a PIN of 4 or 6 digits is not taken.
	// MaxValue is the longest (a long API key or a JWT fits); MaxPerOrg bounds one organization's secrets.
	MinValue  = redact.MinLiteral
	MaxValue  = 4096
	MaxPerOrg = 200
	// MaxRetired bounds the old values one organization keeps for masking exports (document); past it the oldest goes.
	// It is MaxPerOrg: replacing every secret of a full organization once keeps all their old values.
	MaxRetired = MaxPerOrg
	version    = 1
)

var (
	ErrNotFound = errors.New("no such secret")
	nameRule    = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{0,63}$`)
)

// ValidName: a letter, then up to 63 letters, digits, _ . or - (it appears in timelines and tool calls).
func ValidName(name string) error {
	if !nameRule.MatchString(name) {
		return errors.New("a secret's name starts with a letter and has at most 64 letters, digits, _ . or -")
	}
	return nil
}

type record struct {
	Org     string    `json:"org"`
	Name    string    `json:"name"`
	Nonce   []byte    `json:"nonce"`
	Sealed  []byte    `json:"sealed"`
	By      string    `json:"by"`
	Created time.Time `json:"created"`
	Updated time.Time `json:"updated"`
	Retired time.Time `json:"retired,omitzero"` // when another value replaced it, or it was deleted
}

// A secret's value that was replaced or deleted stays in Retired, sealed as it was, only for Values: an app under test
// can have printed it into a log an export holds (a session's saved app logs), and an export masks it there. No age
// bounds what an export may hold (a session is kept until retention.archive_days after it closed, a live one longer;
// a saved device state brings an app's stored data into later sessions), so an organization keeps its last
// MaxRetired old values.
type document struct {
	Version int      `json:"version"`
	Secrets []record `json:"secrets"`
	Retired []record `json:"retired,omitempty"`
}

// Info is what a list shows of a secret: never its value.
type Info struct {
	Name    string    `json:"name"`
	By      string    `json:"by"`
	Created time.Time `json:"created"`
	Updated time.Time `json:"updated"`
}

// Vault is the secrets file and its key. The serving process writes it (the panel API); `graftdeck mcp` on stdio reads
// it, reloading when the file changed.
type Vault struct {
	Path string
	Now  func() time.Time

	aead  cipher.AEAD
	mu    sync.Mutex
	d     document
	mtime time.Time
	size  int64
}

// Open opens the vault in Graftdeck's home, making its key the first time.
func Open(home string) (*Vault, error) {
	key, err := loadKey(filepath.Join(home, KeyFile))
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	v := &Vault{Path: filepath.Join(home, DataFile), Now: time.Now, aead: aead}
	v.mu.Lock()
	defer v.mu.Unlock()
	if err := v.reload(); err != nil {
		return nil, err
	}
	return v, nil
}

// loadKey reads the key, or makes it when there is no file. A file that is there but not a key is an error, never
// replaced: a new key would make every stored secret unreadable. A link there is an error too (openRegular). Two tries:
// another process can make the key between the look and the create (O_EXCL then fails), and the second look reads it.
func loadKey(path string) ([]byte, error) {
	for range 2 {
		f, fi, err := openRegular(path)
		if errors.Is(err, os.ErrNotExist) {
			key, err := makeKey(path)
			if errors.Is(err, os.ErrExist) {
				continue
			}
			return key, err
		}
		if err != nil {
			return nil, err
		}
		b, err := io.ReadAll(io.LimitReader(f, 1024))
		f.Close()
		if err != nil {
			return nil, err
		}
		if runtime.GOOS != "windows" && fi.Mode().Perm()&0o077 != 0 {
			return nil, fmt.Errorf("%s can be read by other users (mode %o): chmod 600 it", path, fi.Mode().Perm())
		}
		key, err := hex.DecodeString(strings.TrimSpace(string(b)))
		if err != nil || len(key) != 32 {
			return nil, fmt.Errorf("%s is not a Graftdeck secrets key (64 hex digits); restore it from a backup: without it the stored secrets cannot be read", path)
		}
		return key, nil
	}
	return nil, fmt.Errorf("%s came and went while Graftdeck opened it: start Graftdeck again", path)
}

// makeKey writes a new key to path, which must not exist: O_EXCL also fails on a link there, never writing through it.
func makeKey(path string) ([]byte, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY|noFollow, 0o600)
	if err != nil {
		return nil, err
	}
	_, werr := f.Write([]byte(hex.EncodeToString(key) + "\n"))
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		os.Remove(path)
		return nil, werr
	}
	return key, nil
}

// openRegular opens path to read only when it is a regular file itself. The vault's files are Graftdeck's own in its
// home: a symbolic link there (a dangling one made ReadFile answer "no such file" while O_EXCL found one, and loadKey
// called itself without end) or a file swapped in after the look is refused, never followed.
func openRegular(path string) (*os.File, os.FileInfo, error) {
	lfi, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	if !lfi.Mode().IsRegular() {
		kind := "not a regular file"
		if lfi.Mode()&os.ModeSymlink != 0 {
			kind = "a symbolic link"
		}
		return nil, nil, fmt.Errorf("%s is %s: Graftdeck does not follow links there; put the file itself there", path, kind)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|noFollow, 0)
	if err != nil {
		return nil, nil, err
	}
	fi, err := f.Stat()
	if err == nil && !os.SameFile(lfi, fi) {
		err = fmt.Errorf("%s was replaced while Graftdeck opened it", path)
	}
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, fi, nil
}

func (v *Vault) reload() error {
	f, fi, err := openRegular(v.Path)
	if errors.Is(err, os.ErrNotExist) {
		v.d, v.mtime, v.size = document{Version: version}, time.Time{}, 0
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	if fi.ModTime().Equal(v.mtime) && fi.Size() == v.size {
		return nil
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	var d document
	if err := json.Unmarshal(b, &d); err != nil {
		return fmt.Errorf("%s: %w", v.Path, err)
	}
	if d.Version > version {
		return fmt.Errorf("%s was written by a newer Graftdeck (version %d)", v.Path, d.Version)
	}
	v.d, v.mtime, v.size = d, fi.ModTime(), fi.Size()
	return nil
}

// save writes d through a new temporary file of its own (0600, O_EXCL: never a file or link another made at a fixed
// name) and renames it over the vault's file, which replaces a link there rather than writing through it.
func (v *Vault) save(d document) error {
	d.Version = version
	b, err := json.MarshalIndent(d, "", " ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(v.Path), filepath.Base(v.Path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(append(b, '\n'))
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, v.Path)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	v.d = d
	if fi, err := os.Lstat(v.Path); err == nil {
		v.mtime, v.size = fi.ModTime(), fi.Size()
	}
	return nil
}

func aad(org, name string) []byte { return []byte("graftdeck-secret\x00" + org + "\x00" + name) }

// Set stores value as org's secret name (replacing one of that name); replaced says whether one was there.
func (v *Vault) Set(org, name, value, by string) (replaced bool, err error) {
	if org == "" {
		return false, errors.New("a secret belongs to an organization")
	}
	if err := ValidName(name); err != nil {
		return false, err
	}
	if len(strings.TrimSpace(value)) < MinValue || len(value) > MaxValue || !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
		return false, fmt.Errorf("a secret's value is %d to %d bytes of text, not counting spaces at either end (exports could not mask a shorter one)", MinValue, MaxValue)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.mtime = time.Time{} // read what is on disk now
	if err := v.reload(); err != nil {
		return false, err
	}
	nonce := make([]byte, v.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return false, err
	}
	now := v.Now().UTC()
	rec := record{Org: org, Name: name, Nonce: nonce, Sealed: v.aead.Seal(nil, nonce, []byte(value), aad(org, name)), By: by, Created: now, Updated: now}
	d := document{Secrets: append([]record(nil), v.d.Secrets...), Retired: append([]record(nil), v.d.Retired...)}
	n := 0
	for i, x := range d.Secrets {
		if x.Org != org {
			continue
		}
		n++
		if x.Name == name {
			rec.Created = x.Created
			d.Secrets[i] = rec
			if old, err := v.open(x); err == nil && old != value {
				retire(&d, x, now)
			}
			return true, v.save(d)
		}
	}
	if n >= MaxPerOrg {
		return false, fmt.Errorf("an organization has at most %d secrets", MaxPerOrg)
	}
	d.Secrets = append(d.Secrets, rec)
	return false, v.save(d)
}

// Names lists an organization's secrets by name.
func (v *Vault) Names(org string) ([]Info, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if err := v.reload(); err != nil {
		return nil, err
	}
	out := []Info{}
	for _, x := range v.d.Secrets {
		if x.Org == org {
			out = append(out, Info{Name: x.Name, By: x.By, Created: x.Created, Updated: x.Updated})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Delete removes org's secret name.
func (v *Vault) Delete(org, name string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.mtime = time.Time{}
	if err := v.reload(); err != nil {
		return err
	}
	d := document{Retired: append([]record(nil), v.d.Retired...)}
	found := false
	for _, x := range v.d.Secrets {
		if x.Org == org && x.Name == name {
			found = true
			retire(&d, x, v.Now().UTC())
			continue
		}
		d.Secrets = append(d.Secrets, x)
	}
	if !found {
		return ErrNotFound
	}
	return v.save(d)
}

// retire keeps x's sealed value for masking (document), dropping the organization's oldest past MaxRetired.
func retire(d *document, x record, now time.Time) {
	x.Retired = now
	d.Retired = append(d.Retired, x)
	n := 0
	for _, r := range d.Retired {
		if r.Org == x.Org {
			n++
		}
	}
	for i := 0; n > MaxRetired && i < len(d.Retired); {
		if d.Retired[i].Org == x.Org { // appended in order: the first is the oldest
			d.Retired = slices.Delete(d.Retired, i, i+1)
			n--
			continue
		}
		i++
	}
}

// Value opens org's secret name: only for typing it into a device.
func (v *Vault) Value(org, name string) (string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if err := v.reload(); err != nil {
		return "", err
	}
	for _, x := range v.d.Secrets {
		if x.Org == org && x.Name == name {
			return v.open(x)
		}
	}
	return "", ErrNotFound
}

func (v *Vault) open(x record) (string, error) {
	if len(x.Nonce) != v.aead.NonceSize() {
		return "", fmt.Errorf("secret %s has an invalid nonce", x.Name)
	}
	b, err := v.aead.Open(nil, x.Nonce, x.Sealed, aad(x.Org, x.Name))
	if err != nil {
		return "", fmt.Errorf("secret %s cannot be opened with this secrets key", x.Name)
	}
	return string(b), nil
}

// Values opens every secret of org ("": of every organization), the replaced and deleted ones it keeps too, for
// masking text that leaves Graftdeck. An incomplete set cannot safely mask an export.
func (v *Vault) Values(org string) ([]string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if err := v.reload(); err != nil {
		return nil, err
	}
	var out []string
	seen := map[string]bool{}
	for _, x := range append(append([]record(nil), v.d.Secrets...), v.d.Retired...) {
		if org != "" && x.Org != org {
			continue
		}
		s, err := v.open(x)
		if err != nil {
			return nil, err
		}
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out, nil
}

// Forms are the ways value can be written into text: as it is, inside a JSON string (encoding/json escapes <, > and &
// as \u003c…; log/slog's JSON handler writes them as they are), and as Android's `input text` spells spaces (%s).
func Forms(value string) []string {
	if value == "" {
		return nil
	}
	out := []string{value}
	add := func(f string) {
		for _, x := range out {
			if x == f {
				return
			}
		}
		out = append(out, f)
	}
	if b, err := json.Marshal(value); err == nil {
		add(string(b[1 : len(b)-1]))
	}
	var buf strings.Builder
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if enc.Encode(value) == nil {
		b := strings.TrimSuffix(buf.String(), "\n")
		add(b[1 : len(b)-1])
	}
	add(strings.ReplaceAll(value, " ", "%s"))
	return out
}

// leakWindow is the shortest piece of a secret that counts as showing it: an engine may quote typed text shortened or
// escaped its own way (x86sim's type answer quotes it, axact.rs shown()), so a 4-byte piece is enough to hold an answer
// back.
const leakWindow = 4

// Leaks says whether text shows value: in one of its Forms, or any leakWindow bytes of it (all of a shorter value).
func Leaks(text, value string) bool {
	if value == "" {
		return false
	}
	for _, f := range Forms(value) {
		if strings.Contains(text, f) {
			return true
		}
	}
	for i := 0; i+leakWindow <= len(value); i++ {
		if strings.Contains(text, value[i:i+leakWindow]) {
			return true
		}
	}
	return false
}
