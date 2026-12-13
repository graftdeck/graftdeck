// Package vault keeps organizations' named secrets (passwords, API keys an app under test signs in with) encrypted at
// rest, for agents to type into a device without ever seeing them (device_type_secret).
//
// Values are sealed with AES-256-GCM under one key in <home>/secrets.key (32 random bytes, hex, mode 0600, made once)
// and stored in <home>/secrets.json (0600, written atomically). Each value's organization and name are the sealing's
// additional data, so a record moved to another organization or name in the file no longer opens. Values are never
// returned by the panel or the MCP server; only Value (for typing) and Values (for masking exports) read them.
package vault

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	KeyFile  = "secrets.key"
	DataFile = "secrets.json"
	// MaxValue is the longest secret (a long API key or a JWT fits); MaxPerOrg bounds one organization's secrets.
	MaxValue  = 4096
	MaxPerOrg = 200
	version   = 1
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
}

type document struct {
	Version int      `json:"version"`
	Secrets []record `json:"secrets"`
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
// replaced: a new key would make every stored secret unreadable.
func loadKey(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, err
		}
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if errors.Is(err, os.ErrExist) { // another process made it just now
			return loadKey(path)
		}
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
	if err != nil {
		return nil, err
	}
	if runtime.GOOS != "windows" {
		if fi, err := os.Stat(path); err == nil && fi.Mode().Perm()&0o077 != 0 {
			return nil, fmt.Errorf("%s can be read by other users (mode %o): chmod 600 it", path, fi.Mode().Perm())
		}
	}
	key, err := hex.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(key) != 32 {
		return nil, fmt.Errorf("%s is not a Graftdeck secrets key (64 hex digits); restore it from a backup: without it the stored secrets cannot be read", path)
	}
	return key, nil
}

func (v *Vault) reload() error {
	fi, err := os.Stat(v.Path)
	if errors.Is(err, os.ErrNotExist) {
		v.d, v.mtime, v.size = document{Version: version}, time.Time{}, 0
		return nil
	}
	if err != nil {
		return err
	}
	if fi.ModTime().Equal(v.mtime) && fi.Size() == v.size {
		return nil
	}
	b, err := os.ReadFile(v.Path)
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

func (v *Vault) save(d document) error {
	d.Version = version
	b, err := json.MarshalIndent(d, "", " ")
	if err != nil {
		return err
	}
	tmp := v.Path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, v.Path); err != nil {
		return err
	}
	v.d = d
	if fi, err := os.Stat(v.Path); err == nil {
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
	if value == "" || len(value) > MaxValue || !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
		return false, fmt.Errorf("a secret's value is 1 to %d bytes of text", MaxValue)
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
	d := document{Secrets: append([]record(nil), v.d.Secrets...)}
	n := 0
	for i, x := range d.Secrets {
		if x.Org != org {
			continue
		}
		n++
		if x.Name == name {
			rec.Created = x.Created
			d.Secrets[i] = rec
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
	d := document{}
	found := false
	for _, x := range v.d.Secrets {
		if x.Org == org && x.Name == name {
			found = true
			continue
		}
		d.Secrets = append(d.Secrets, x)
	}
	if !found {
		return ErrNotFound
	}
	return v.save(d)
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
	b, err := v.aead.Open(nil, x.Nonce, x.Sealed, aad(x.Org, x.Name))
	if err != nil {
		return "", fmt.Errorf("secret %s cannot be opened with this secrets key", x.Name)
	}
	return string(b), nil
}

// Values opens every secret of org ("": of every organization), for masking text that leaves Graftdeck. Secrets that
// do not open are left out.
func (v *Vault) Values(org string) []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.reload() != nil {
		return nil
	}
	var out []string
	for _, x := range v.d.Secrets {
		if org == "" || x.Org == org {
			if s, err := v.open(x); err == nil {
				out = append(out, s)
			}
		}
	}
	return out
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
