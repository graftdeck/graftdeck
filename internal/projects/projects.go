// Package projects brings an app to a session: a file uploaded from a browser or an agent (in chunks that resume after
// a broken connection), a git repository, or a folder on the server. An upload is unpacked safely (no path may leave
// its folder, relative links only, size and file-count limits) and recognized: a project to build (Xcode project or workspace,
// Swift package, …) or an app already built (.app, or an .ipa's Payload/*.app) to install as it is.
//
// Layout: <root>/<org>/<upload id>/ holds "file" (the upload), "meta.json" and, once unpacked, "src/".
package projects

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
)

// Limits bound what one upload may be and become.
type Limits struct {
	CloneSizeCheck              time.Duration
	InspectBytes, CheckoutBytes int64
	MaxClones                   int
	MaxUpload                   int64 // bytes of the uploaded file
	MaxUnpacked                 int64 // unpacked bytes, including tar headers and padding
	MaxFiles                    int   // archive entries, including directories and skipped metadata
}

var DefaultLimits = Limits{
	MaxUpload: 4 << 30, MaxUnpacked: 8 << 30, MaxFiles: 200_000,
	CloneSizeCheck: config.Dur(config.DefaultCloneSizeCheck), InspectBytes: config.DefaultInspectBytes,
	CheckoutBytes: config.DefaultCheckoutBytes, MaxClones: config.DefaultMaxClones,
}

type Store struct {
	Root           string
	Limits         Limits
	KeepDuplicates bool // the Xcode library adopts files by their announced name
	clones         chan struct{}
	cloneOnce      sync.Once
	metaMu         sync.Mutex // read-modify-write of a finished upload's meta.json
}

// Upload is one file being received or received.
type Upload struct {
	ID       string    `json:"id"`
	Org      string    `json:"org"`
	Owner    string    `json:"owner"`
	Name     string    `json:"name"`
	Size     int64     `json:"size"`     // announced total
	Received int64     `json:"received"` // bytes on disk
	Created  time.Time `json:"created"`
	Done     bool      `json:"done"`
	// LastUsed: when a session last started from it (the library keeps what people still use).
	LastUsed *time.Time `json:"last_used,omitempty"`
	// Info: what the finished upload turned out to be, remembered so a list does not unpack it again.
	Info *Info `json:"info,omitempty"`
	// Active is when the upload was last written or used (its folder's time): what pruning goes by. Not stored.
	Active time.Time `json:"-"`
	digest string
}

// Info is what a finished upload holds.
type Info struct {
	Kind            string `json:"kind,omitempty"`  // project | app
	Title           string `json:"title,omitempty"` // the app's name under its icon, or the project's name
	Version         string `json:"version,omitempty"`
	Platform        string `json:"platform,omitempty"`  // ios | simulator | device | android, or unknown
	BundleID        string `json:"bundle_id,omitempty"` // a built app's bundle id
	Error           string `json:"error,omitempty"`     // why nothing usable is in it
	PlatformChecked bool   `json:"platform_checked,omitempty"`
}

var nameRe = regexp.MustCompile(`[^A-Za-z0-9._ -]+`)

func cleanFileName(n string) string {
	n = filepath.Base(strings.ReplaceAll(n, "\\", "/"))
	n = strings.TrimSpace(nameRe.ReplaceAllString(n, "_"))
	if n == "" || n == "." || n == ".." {
		n = "upload"
	}
	if len(n) > 120 {
		n = n[len(n)-120:]
	}
	return n
}

func newID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "up_" + hex.EncodeToString(b)
}

var idRe = regexp.MustCompile(`^up_[0-9a-f]{16}$`)

func (s *Store) dir(org, id string) (string, error) {
	if !idRe.MatchString(id) || org == "" || strings.ContainsAny(org, "/\\.") {
		return "", fmt.Errorf("no upload %s", id)
	}
	return filepath.Join(s.Root, org, id), nil
}

// Start announces an upload of size bytes.
func (s *Store) Start(org, owner, name string, size int64) (Upload, error) {
	if size <= 0 {
		return Upload{}, errors.New("an upload needs its size")
	}
	if s.Limits.MaxUpload > 0 && size > s.Limits.MaxUpload {
		return Upload{}, fmt.Errorf("%s is larger than this installation accepts (%d MB)", name, s.Limits.MaxUpload>>20)
	}
	u := Upload{ID: newID(), Org: org, Owner: owner, Name: cleanFileName(name), Size: size, Created: time.Now().UTC()}
	d, err := s.dir(org, u.ID)
	if err != nil {
		return u, err
	}
	if err := os.MkdirAll(d, 0o700); err != nil {
		return u, err
	}
	if err := os.WriteFile(filepath.Join(d, "file"), nil, 0o600); err != nil {
		return u, err
	}
	return u, s.save(d, u)
}

type uploadMeta struct {
	Upload
	Digest string `json:"sha256,omitempty"`
}

func (s *Store) save(d string, u Upload) error {
	b, _ := json.Marshal(uploadMeta{Upload: u, Digest: u.digest})
	tmp := filepath.Join(d, "meta.json.tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(d, "meta.json"))
}

// Get reads an upload of org.
func (s *Store) Get(org, id string) (Upload, error) {
	d, err := s.dir(org, id)
	if err != nil {
		return Upload{}, err
	}
	b, err := os.ReadFile(filepath.Join(d, "meta.json"))
	if err != nil {
		return Upload{}, fmt.Errorf("no upload %s", id)
	}
	var meta uploadMeta
	if err := json.Unmarshal(b, &meta); err != nil {
		return Upload{}, err
	}
	u := meta.Upload
	u.digest = meta.Digest
	u.Received = 0
	if fi, err := os.Stat(filepath.Join(d, "file")); err == nil {
		u.Received = fi.Size()
	}
	if fi, err := os.Stat(d); err == nil {
		u.Active = fi.ModTime()
	}
	return u, nil
}

// update keeps the current folder time unless the upload has just been used or uploaded again.
func (s *Store) update(org, id string, active time.Time, fn func(*Upload)) (Upload, error) {
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	u, err := s.Get(org, id)
	if err != nil {
		return u, err
	}
	if active.IsZero() {
		active = u.Active
	}
	fn(&u)
	d, _ := s.dir(org, id)
	if err := s.save(d, u); err != nil {
		return u, err
	}
	_ = os.Chtimes(d, active, active)
	u.Active = active
	return u, nil
}

// Requests can open the same upload through different Store values.
var uploadWriters sync.Map

func (s *Store) lock(ctx context.Context, id string) (func(), error) {
	key := filepath.Join(s.Root, id)
	done := make(chan struct{})
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		wait, busy := uploadWriters.LoadOrStore(key, done)
		if !busy {
			return func() {
				uploadWriters.Delete(key)
				close(done)
			}, nil
		}
		select {
		case <-wait.(chan struct{}):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// Status follows a completed duplicate's receipt. Its original owner can resume even if another member owns
// the library entry. The receipt also lets agents use the ID they got when they announced their upload.
func (s *Store) Status(org, id string) (u Upload, owner string, err error) {
	u, err = s.Get(org, id)
	if err == nil {
		return u, u.Owner, nil
	}
	dir, pathErr := s.dir(org, id)
	if pathErr != nil {
		return u, "", err
	}
	b, readErr := os.ReadFile(dir + ".json")
	var receipt uploadReceipt
	if readErr != nil || json.Unmarshal(b, &receipt) != nil {
		return u, "", err
	}
	u, err = s.Get(org, receipt.ID)
	return u, receipt.Owner, err
}

type uploadReceipt struct {
	ID    string `json:"id"`
	Owner string `json:"owner"`
}

// Touch records that the upload was used now, so pruning keeps it.
func (s *Store) Touch(org, id string) error {
	now := time.Now()
	_, err := s.update(org, id, now, func(u *Upload) { at := now.UTC(); u.LastUsed = &at })
	return err
}

func (u Upload) needsInspection() bool {
	// An APK stored before the engine was available has this old format error cached.
	return u.Info == nil || strings.EqualFold(filepath.Ext(u.Name), ".apk") &&
		u.Info.Error == u.Name+": send a .zip, .ipa, .tar or .tar.gz" ||
		u.Info.Kind == "project" && u.Info.Platform == "" && !u.Info.PlatformChecked
}

// Inspect unpacks a finished upload once and remembers what it holds (or why it holds nothing usable).
func (s *Store) Inspect(org, id string) (Upload, error) {
	u, err := s.Get(org, id)
	if err != nil || !u.needsInspection() {
		return u, err
	}
	if !u.Done {
		return u, fmt.Errorf("upload %s is not complete (%d of %d bytes)", id, u.Received, u.Size)
	}
	x, xerr := s.Unpack(org, id)
	if u, err = s.Get(org, id); err != nil || !u.needsInspection() {
		return u, err
	}
	info := Info{Kind: x.Kind, Title: x.Title, Version: x.Version, Platform: x.Platform, BundleID: x.BundleID,
		PlatformChecked: x.Kind == "project" && x.Platform == ""}
	if xerr != nil {
		info = Info{Error: xerr.Error()}
	}
	return s.update(org, id, time.Time{}, func(u *Upload) { u.Info = &info })
}

// InspectionFailed records an unexpected failure so a list won't retry the same upload.
func (s *Store) InspectionFailed(u Upload) error {
	_, err := s.update(u.Org, u.ID, time.Time{}, func(x *Upload) { x.Info = &Info{Error: "upload inspection panicked"} })
	return err
}

// List returns the finished uploads of an organization, newest first, each with what it holds.
func (s *Store) List(org string) ([]Upload, error) {
	if org == "" || strings.ContainsAny(org, "/\\.") {
		return nil, fmt.Errorf("no organization %q", org)
	}
	ents, err := os.ReadDir(filepath.Join(s.Root, org))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	out := []Upload{}
	for _, e := range ents {
		if !e.IsDir() || !idRe.MatchString(e.Name()) {
			continue
		}
		u, err := s.Get(org, e.Name())
		if err != nil || !u.Done {
			continue
		}
		if u.needsInspection() {
			if u, err = s.Inspect(org, e.Name()); err != nil {
				continue
			}
		}
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
	return out, nil
}

// Dir is the folder of an upload (its file, meta.json and unpacked src).
func (s *Store) Dir(org, id string) (string, error) { return s.dir(org, id) }

// Delete removes an upload with everything unpacked from it.
func (s *Store) Delete(org, id string) error {
	if _, err := s.Get(org, id); err != nil {
		return err
	}
	unlock, _ := s.lock(context.Background(), id)
	defer unlock()
	unlockOrg, _ := s.lock(context.Background(), "finish-"+org)
	defer unlockOrg()
	d, _ := s.dir(org, id)
	return os.RemoveAll(d)
}

// ErrOffset says a chunk does not start where the file ends; Want is where the next chunk must start.
type ErrOffset struct{ Want int64 }

func (e ErrOffset) Error() string { return fmt.Sprintf("this chunk must start at byte %d", e.Want) }

// Append writes a chunk that starts at offset (the bytes received so far). It returns the bytes received after it.
func (s *Store) Append(org, id string, offset int64, r io.Reader) (Upload, error) {
	return s.AppendContext(context.Background(), org, id, offset, r)
}

// AppendContext also lets a retry leave the writer queue when its client disconnects.
func (s *Store) AppendContext(ctx context.Context, org, id string, offset int64, r io.Reader) (Upload, error) {
	unlock, err := s.lock(ctx, id)
	if err != nil {
		return Upload{}, err
	}
	defer unlock()
	u, err := s.Get(org, id)
	if err != nil {
		return u, err
	}
	if u.Done {
		return u, errors.New("this upload is complete")
	}
	if offset != u.Received {
		return u, ErrOffset{Want: u.Received}
	}
	d, _ := s.dir(org, id)
	f, err := os.OpenFile(filepath.Join(d, "file"), os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return u, err
	}
	n, err := io.Copy(f, io.LimitReader(r, u.Size-u.Received+1))
	cerr := f.Close()
	u.Received += n
	if u.Received > u.Size {
		_ = os.Truncate(filepath.Join(d, "file"), u.Size)
		u.Received = u.Size
		return u, fmt.Errorf("more bytes than announced (%d)", u.Size)
	}
	if err != nil {
		return u, err
	}
	if cerr != nil {
		return u, cerr
	}
	if u.Received == u.Size {
		if !s.KeepDuplicates {
			return s.finishApp(ctx, d, u)
		}
		return s.complete(d, u)
	}
	return u, nil
}

func (s *Store) complete(dir string, u Upload) (Upload, error) {
	u.Done, u.Active = true, time.Now()
	return u, s.save(dir, u)
}

func (s *Store) finishApp(ctx context.Context, dir string, u Upload) (Upload, error) {
	var err error
	u.digest, err = fileDigest(ctx, dir, u.Size)
	if err != nil {
		return u, err
	}
	// Check and publish under one organization lock so simultaneous uploads of the same bytes and format converge.
	unlock, err := s.lock(ctx, "finish-"+u.Org)
	if err != nil {
		return u, err
	}
	defer unlock()
	entries, err := os.ReadDir(filepath.Dir(dir))
	if err != nil {
		return u, err
	}
	format := extractionFormat(u.Name)
	for _, entry := range entries {
		if !entry.IsDir() || !idRe.MatchString(entry.Name()) || entry.Name() == u.ID {
			continue
		}
		prior, err := s.Get(u.Org, entry.Name())
		if err != nil || !prior.Done || prior.Size != u.Size || prior.Received != u.Size || extractionFormat(prior.Name) != format {
			continue
		}
		digest := prior.digest
		if digest == "" {
			// Old metadata has no hash. Compare it on demand without rewriting the rest of the library.
			digest, err = fileDigest(ctx, filepath.Join(filepath.Dir(dir), prior.ID), u.Size)
			if err != nil {
				return u, err
			}
		}
		if digest == u.digest {
			return s.reuseApp(dir, u, prior)
		}
	}
	return s.complete(dir, u)
}

func fileDigest(ctx context.Context, dir string, size int64) (string, error) {
	f, err := os.Open(filepath.Join(dir, "file"))
	if err != nil {
		return "", err
	}
	defer f.Close()
	hash := sha256.New()
	buf := make([]byte, 32*1024)
	for size > 0 {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, err := io.ReadFull(f, buf[:min(int64(len(buf)), size)])
		if err != nil {
			return "", err
		}
		hash.Write(buf[:n])
		size -= int64(n)
	}
	return hex.EncodeToString(hash.Sum(nil)), ctx.Err()
}

func (s *Store) reuseApp(dir string, u, prior Upload) (Upload, error) {
	now := time.Now()
	prior, err := s.update(prior.Org, prior.ID, now, func(x *Upload) {
		x.Created, x.digest = now.UTC(), u.digest
	})
	if err != nil {
		return u, err
	}
	// Keep only a receipt outside the duplicate's folder, so a lost final response can be recovered by GET.
	b, _ := json.Marshal(uploadReceipt{ID: prior.ID, Owner: u.Owner})
	tmp := filepath.Join(dir, "receipt.tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return u, err
	}
	if err := os.Rename(tmp, dir+".json"); err != nil {
		return u, err
	}
	if err := os.RemoveAll(dir); err != nil {
		return u, err
	}
	return prior, nil
}

// File is the path of a complete upload's file.
func (s *Store) File(org, id string) (string, Upload, error) {
	u, err := s.Get(org, id)
	if err != nil {
		return "", u, err
	}
	if !u.Done {
		return "", u, fmt.Errorf("upload %s is not complete (%d of %d bytes)", id, u.Received, u.Size)
	}
	d, _ := s.dir(org, id)
	return filepath.Join(d, "file"), u, nil
}

// Prune removes uploads older than age.
func (s *Store) Prune(age time.Duration) int {
	return s.PruneUnused(age, nil)
}

// PruneUnused shares the completion lock so it sees a duplicate upload's refreshed retention time.
func (s *Store) PruneUnused(age time.Duration, inUse func(string) bool) int {
	n := 0
	orgs, _ := os.ReadDir(s.Root)
	for _, o := range orgs {
		unlock, _ := s.lock(context.Background(), "finish-"+o.Name())
		ups, _ := os.ReadDir(filepath.Join(s.Root, o.Name()))
		for _, u := range ups {
			dir := filepath.Join(s.Root, o.Name(), u.Name())
			if fi, err := u.Info(); err == nil && time.Since(fi.ModTime()) > age {
				if (inUse == nil || !inUse(dir)) && os.RemoveAll(dir) == nil {
					n++
				}
			}
		}
		unlock()
	}
	return n
}

// ---------- unpacking ----------

// Unpacked is what an upload or a repository turned out to be.
type Unpacked struct {
	checkout string
	Dir      string `json:"dir"`                 // the folder a session syncs (the project, or the folder holding the app)
	App      string `json:"app,omitempty"`       // a built app's path relative to Dir (install as it is)
	BundleID string `json:"bundle_id,omitempty"` // the built app's bundle id
	Kind     string `json:"kind"`                // project | app
	Scheme   string `json:"scheme,omitempty"`    // a project's scheme: its workspace's or project's name, or its package's
	Title    string `json:"title,omitempty"`     // the app's name under its icon, or the project's name
	Version  string `json:"version,omitempty"`
	Platform string `json:"platform,omitempty"` // ios | simulator | device | android, or unknown
}

// Unpack opens a complete upload into its src folder (once) and recognizes it.
func (s *Store) Unpack(org, id string) (Unpacked, error) {
	d, err := s.dir(org, id)
	if err != nil {
		return Unpacked{}, err
	}
	unlock, _ := s.lock(context.Background(), id)
	defer unlock()
	file, u, err := s.File(org, id)
	if err != nil {
		return Unpacked{}, err
	}
	src := filepath.Join(d, "src")
	if _, err := os.Stat(src); err != nil {
		// Extract beside the upload so inspection cannot make an old upload look newly used.
		tmp, err := os.MkdirTemp(filepath.Dir(d), ".unpack-"+id+"-")
		if err != nil {
			return Unpacked{}, err
		}
		defer os.RemoveAll(tmp)
		if err := extract(file, u.Name, tmp, s.Limits); err != nil {
			return Unpacked{}, err
		}
		if err := s.publishSource(d, tmp, src); err != nil {
			return Unpacked{}, err
		}
	}
	return recognize(src, s.Limits.InspectBytes)
}

func (s *Store) publishSource(dir, tmp, src string) error {
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	fi, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if err := os.Rename(tmp, src); err != nil {
		return err
	}
	return os.Chtimes(dir, fi.ModTime(), fi.ModTime())
}

func extractionFormat(name string) string {
	lower := strings.ToLower(name)
	switch {
	case strings.HasSuffix(lower, ".tar.gz"), strings.HasSuffix(lower, ".tgz"):
		return ".tar.gz"
	case strings.HasSuffix(lower, ".ipa"):
		return ".zip"
	default:
		return filepath.Ext(lower)
	}
}

func extract(file, name, dst string, lim Limits) error {
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dst)
	if err != nil {
		return err
	}
	defer root.Close()
	switch extractionFormat(name) {
	case ".apk":
		return os.Link(file, filepath.Join(dst, name))
	case ".zip":
		return unzip(file, root, lim)
	case ".tar.gz":
		f, err := os.Open(file)
		if err != nil {
			return err
		}
		defer f.Close()
		gz, err := gzip.NewReader(f)
		if err != nil {
			return fmt.Errorf("%s is not a gzip file: %w", name, err)
		}
		defer gz.Close()
		return untar(gz, root, lim)
	case ".tar":
		f, err := os.Open(file)
		if err != nil {
			return err
		}
		defer f.Close()
		return untar(f, root, lim)
	}
	return fmt.Errorf("%s: send an .apk, .zip, .ipa, .tar or .tar.gz", name)
}

func archivePath(name string) (string, error) {
	name = strings.ReplaceAll(name, "\\", "/")
	if !filepath.IsLocal(name) {
		return "", fmt.Errorf("unsafe path %q in the archive", name)
	}
	return filepath.Clean(name), nil
}

// skipped are archive entries never unpacked (macOS metadata).
func skipped(name string) bool {
	return strings.HasPrefix(name, "__MACOSX/") || strings.Contains(name, "/__MACOSX/") || filepath.Base(name) == ".DS_Store"
}

// Resolve links after all entries exist. Framework links can precede their targets.
type links []string

func (l *links) add(root *os.Root, p, target string) error {
	if filepath.IsAbs(target) || !filepath.IsLocal(filepath.Join(filepath.Dir(p), target)) {
		return fmt.Errorf("link %s points outside the archive", p)
	}
	if err := root.MkdirAll(filepath.Dir(p), 0755); err != nil {
		return err
	}
	if err := root.Symlink(target, p); err != nil {
		return err
	}
	*l = append(*l, p)
	return nil
}

func (l links) check(root *os.Root) error {
	for _, p := range l {
		if _, err := root.Stat(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("link %s points outside the archive or is broken: %w", p, err)
		}
	}
	return nil
}

func (lim Limits) sizeError() error {
	return fmt.Errorf("the archive unpacks to more than %d MB", lim.MaxUnpacked>>20)
}

func unzip(file string, root *os.Root, lim Limits) error {
	zr, err := zip.OpenReader(file)
	if err != nil {
		return fmt.Errorf("not a zip file: %w", err)
	}
	defer zr.Close()
	if lim.MaxFiles > 0 && len(zr.File) > lim.MaxFiles {
		return fmt.Errorf("the archive has more than %d files", lim.MaxFiles)
	}
	left := lim.MaxUnpacked
	var l links
	for _, f := range zr.File {
		if lim.MaxUnpacked > 0 {
			if f.UncompressedSize64 > uint64(left) {
				return lim.sizeError()
			}
			left -= int64(f.UncompressedSize64)
		}
		if skipped(f.Name) {
			continue
		}
		p, err := archivePath(f.Name)
		if err != nil {
			return err
		}
		if f.FileInfo().IsDir() {
			if err := root.MkdirAll(p, 0755); err != nil {
				return err
			}
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		if f.Mode()&fs.ModeSymlink != 0 {
			var b []byte
			b, err = io.ReadAll(io.LimitReader(rc, 4097))
			if err == nil && len(b) > 4096 {
				err = fmt.Errorf("link %s too long", p)
			}
			if err == nil {
				err = l.add(root, p, string(b))
			}
		} else {
			err = writeEntry(root, p, f.Mode(), f.Modified, rc)
		}
		rc.Close()
		if err != nil {
			return err
		}
	}
	return l.check(root)
}

func writeEntry(root *os.Root, p string, mode fs.FileMode, modified time.Time, r io.Reader) error {
	if err := root.MkdirAll(filepath.Dir(p), 0755); err != nil {
		return err
	}
	perm := os.FileMode(0644)
	if mode&0111 != 0 {
		perm = 0755
	}
	out, err := root.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, r)
	cerr := out.Close()
	if err != nil {
		return err
	}
	if cerr != nil {
		return cerr
	}
	_ = root.Chtimes(p, modified, modified)
	return nil
}

func untar(r io.Reader, root *os.Root, lim Limits) error {
	var budget *io.LimitedReader
	if lim.MaxUnpacked > 0 {
		budget = &io.LimitedReader{R: r, N: lim.MaxUnpacked + 1}
		r = budget
	}
	tr := tar.NewReader(r)
	var l links
	left := lim.MaxUnpacked
	for files := 1; ; files++ {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			_, err = io.Copy(io.Discard, r) // include padding and trailing gzip members
			if budget != nil && budget.N == 0 {
				return lim.sizeError()
			}
			if err != nil {
				return err
			}
			return l.check(root)
		}
		if budget != nil && budget.N == 0 {
			return lim.sizeError()
		}
		if err != nil {
			return fmt.Errorf("not a tar file: %w", err)
		}
		if lim.MaxFiles > 0 && files > lim.MaxFiles {
			return fmt.Errorf("the archive has more than %d files", lim.MaxFiles)
		}
		if budget != nil { // sparse files can expand beyond the tar stream
			if h.Size > left {
				return lim.sizeError()
			}
			left -= h.Size
		}
		if skipped(h.Name) {
			continue
		}
		p, err := archivePath(h.Name)
		if err != nil {
			return err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			err = root.MkdirAll(p, 0755)
		case tar.TypeSymlink:
			err = l.add(root, p, h.Linkname)
		case tar.TypeReg:
			err = writeEntry(root, p, h.FileInfo().Mode(), h.ModTime, tr)
		default:
			return fmt.Errorf("unsupported entry %q in the archive (type %c)", h.Name, h.Typeflag)
		}
		if err != nil {
			return err
		}
	}
}

// ---------- recognizing ----------

// Recognize looks into an unpacked folder: one top folder is stepped into; a built .app (or Payload/*.app) means
// install as it is; otherwise it is a project for the engine to build.
func Recognize(dir string) (Unpacked, error) {
	return recognize(dir, DefaultLimits.InspectBytes)
}

func recognize(dir string, limit int64) (Unpacked, error) {
	tree, err := os.OpenRoot(dir)
	if err != nil {
		return Unpacked{}, err
	}
	defer tree.Close()
	root := "."
	for i := 0; i < 2; i++ { // "MyApp/" inside the zip: use it
		ents, err := fs.ReadDir(tree.FS(), root)
		if err != nil {
			return Unpacked{}, err
		}
		var vis []fs.DirEntry
		for _, e := range ents {
			if !strings.HasPrefix(e.Name(), ".") {
				vis = append(vis, e)
			}
		}
		// one top folder is the archive's wrapper, unless it is the thing itself (X.app, Payload, X.xcodeproj)
		if len(vis) == 1 && vis[0].IsDir() && !strings.HasSuffix(vis[0].Name(), ".app") && vis[0].Name() != "Payload" &&
			!strings.HasSuffix(vis[0].Name(), ".xcodeproj") && !strings.HasSuffix(vis[0].Name(), ".xcworkspace") {
			root = filepath.Join(root, vis[0].Name())
			continue
		}
		break
	}
	entries, err := fs.ReadDir(tree.FS(), root)
	if err != nil {
		return Unpacked{}, err
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.Type().IsRegular() && strings.EqualFold(filepath.Ext(name), ".apk") {
			f, err := tree.Open(filepath.Join(root, name))
			if err != nil {
				return Unpacked{}, err
			}
			info, err := readAPK(f, limit)
			f.Close()
			if err != nil {
				return Unpacked{}, fmt.Errorf("%s: %w", name, err)
			}
			if info.Title == "" {
				info.Title = safeAPKTitle(name)
			}
			return Unpacked{Dir: filepath.Join(dir, root), App: name, BundleID: info.BundleID,
				Kind: "app", Title: info.Title, Version: info.Version, Platform: info.Platform}, nil
		}
	}
	// a built app: X.app at the top, or Payload/X.app (an .ipa)
	for _, cand := range []string{root, filepath.Join(root, "Payload")} {
		if fi, err := tree.Stat(cand); err != nil || !fi.IsDir() {
			continue
		}
		ents, _ := fs.ReadDir(tree.FS(), cand)
		for _, e := range ents {
			if e.IsDir() && strings.HasSuffix(e.Name(), ".app") {
				app := filepath.Join(cand, e.Name())
				ai, err := readAppInfo(tree, app, limit)
				if err != nil {
					return Unpacked{}, fmt.Errorf("%s: %w", e.Name(), err)
				}
				rel, _ := filepath.Rel(root, app)
				return Unpacked{Dir: filepath.Join(dir, root), App: filepath.ToSlash(rel), BundleID: ai.BundleID, Kind: "app", Title: ai.Title, Platform: ai.Platform}, nil
			}
		}
	}
	project := filepath.Join(dir, root)
	var android, ios, generic bool
	for _, entry := range entries {
		name := entry.Name()
		switch name {
		case "gradlew", "gradlew.bat", "build.gradle", "build.gradle.kts", "settings.gradle", "settings.gradle.kts":
			android = android || entry.Type().IsRegular()
		case "Package.swift", "project.yml", "Project.swift", "Podfile":
			ios = true
		case "pubspec.yaml", "package.json":
			generic = true
		}
		ios = ios || entry.IsDir() && (strings.HasSuffix(name, ".xcodeproj") || strings.HasSuffix(name, ".xcworkspace"))
	}
	if android && !ios {
		return Unpacked{Dir: project, Kind: "project", Title: filepath.Base(project), Platform: "android"}, nil
	}
	if ios || generic {
		platform := ""
		if ios && !android {
			platform = "ios"
		}
		scheme := detectScheme(tree, root, limit)
		return Unpacked{Dir: project, Kind: "project", Scheme: scheme, Title: scheme, Platform: platform}, nil
	}
	return Unpacked{}, errors.New("no app or project found: send a project folder (Xcode project, workspace or Swift package), a built .app, an .ipa or an .apk")
}

// ---------- git ----------

// Clone fetches a repository (https only; a token in the address is never logged by Graftdeck) into dst/<its name>.
func Clone(ctx context.Context, repo, ref, dst string) error {
	return clone(ctx, repo, ref, dst, DefaultLimits.CloneSizeCheck)
}

func checkRepository(repo, ref string) error {
	u, err := url.Parse(repo)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return errors.New("a repository address starts with https://")
	}
	if ref != "" && !regexp.MustCompile(`^[A-Za-z0-9._/-]{1,200}$`).MatchString(ref) || strings.HasPrefix(ref, "-") {
		return fmt.Errorf("%q is not a branch or tag name", ref)
	}
	if _, err := exec.LookPath("git"); err != nil {
		return errors.New("git is not installed on the machine Graftdeck runs on")
	}
	return nil
}

func clone(ctx context.Context, repo, ref, dst string, wait time.Duration) error {
	if err := checkRepository(repo, ref); err != nil {
		return err
	}
	u, _ := url.Parse(repo)
	args := []string{"clone", "--depth", "1", "--single-branch"}
	if ref != "" {
		args = append(args, "--branch", ref)
	}
	args = append(args, "--", repo, filepath.Join(dst, RepoName(repo)))
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.WaitDelay = wait
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=/bin/false")
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if u.User != nil { // never echo credentials back
			msg = strings.ReplaceAll(msg, u.User.String(), "***")
		}
		if len(msg) > 400 {
			msg = msg[len(msg)-400:]
		}
		return fmt.Errorf("git clone failed: %s", msg)
	}
	return exec.CommandContext(ctx, "git", "-C", filepath.Join(dst, RepoName(repo)), "remote", "set-url", "origin", Redact(repo)).Run()
}

// Redact hides credentials in a repository address (for logs and the session's record).
func Redact(repo string) string {
	u, err := url.Parse(repo)
	if err != nil {
		return "(address)"
	}
	if u.User != nil {
		u.User = url.User("***")
	}
	return u.String()
}

// Source is where a new session's app comes from: a folder on the server, an upload, or a git repository.
type Source struct {
	Project string `json:"project"` // a folder under the projects folder
	Upload  string `json:"upload"`  // an upload id
	Git     string `json:"git"`     // https repository
	GitRef  string `json:"git_ref"` // branch or tag
}

// Resolve turns a source into the folder a session syncs and, when it holds a built app, what that app is.
// An upload is its organization's: every member who may open sessions may run it (the organization is the trust
// boundary; only changing or deleting it is its owner's). serverPath checks a folder on the server.
func (s *Store) Resolve(ctx context.Context, checkouts, org string, src Source, serverPath func(string) (string, error)) (string, *Unpacked, error) {
	return s.ResolveForSession(ctx, checkouts, org, src, serverPath, nil)
}

// ResolveForSession calls reserve only once a validated clone can actually start.
// Rejected or canceled waiters never create a session or occupy a session slot.
func (s *Store) ResolveForSession(ctx context.Context, checkouts, org string, src Source, serverPath func(string) (string, error), reserve func() error) (string, *Unpacked, error) {
	if s == nil && (src.Upload != "" || src.Git != "") {
		return "", nil, errors.New("uploads and git repositories are not available on this server")
	}
	switch {
	case src.Upload != "":
		u, _, err := s.Status(org, src.Upload)
		if err != nil {
			return "", nil, err
		}
		x, err := s.Unpack(org, u.ID)
		if err != nil {
			return "", nil, err
		}
		if _, err := s.Inspect(org, u.ID); err != nil { // remembered for the library's list
			return "", nil, err
		}
		if err := s.Touch(org, u.ID); err != nil { // in use: pruning keeps it
			return "", nil, err
		}
		return x.Dir, &x, nil
	case src.Git != "":
		if checkouts == "" || org == "" {
			return "", nil, errors.New("git repositories are not set up here")
		}
		if err := checkRepository(src.Git, src.GitRef); err != nil {
			return "", nil, err
		}
		s.cloneOnce.Do(func() {
			n := s.Limits.MaxClones
			if n <= 0 {
				n = DefaultLimits.MaxClones
			}
			s.clones = make(chan struct{}, n)
		})
		select {
		case s.clones <- struct{}{}:
			defer func() { <-s.clones }()
		case <-ctx.Done():
			return "", nil, ctx.Err()
		case <-time.After(5 * time.Second):
			return "", nil, errors.New("concurrent clone limit reached, retry shortly")
		}
		if err := ctx.Err(); err != nil {
			return "", nil, err
		}
		if reserve != nil {
			if err := reserve(); err != nil {
				return "", nil, err
			}
		}
		b := make([]byte, 6)
		_, _ = rand.Read(b)
		dst := filepath.Join(checkouts, org, time.Now().UTC().Format("20060102-150405")+"-"+hex.EncodeToString(b))
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return "", nil, err
		}
		cctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		if err := os.Mkdir(dst, 0700); err != nil {
			return "", nil, err
		}
		keep := false
		defer func() {
			if !keep {
				_ = os.RemoveAll(dst)
			}
		}()
		if err := s.clone(cctx, src, dst); err != nil {
			return "", nil, err
		}
		if err := checkoutSize(dst, s.Limits.CheckoutBytes); err != nil {
			return "", nil, err
		}
		x, err := recognize(filepath.Join(dst, RepoName(src.Git)), s.Limits.InspectBytes)
		if err != nil {
			return "", nil, err
		}
		x.checkout = dst
		keep = true
		return x.Dir, &x, nil
	case src.Project != "":
		d, err := serverPath(src.Project)
		return d, nil, err
	}
	return "", nil, nil
}

var (
	packageNameRe = regexp.MustCompile(`(?s)Package\s*\(\s*name\s*:\s*"([^"]+)"`)
	yamlNameRe    = regexp.MustCompile(`(?m)^name:\s*["']?([A-Za-z0-9 ._-]+?)["']?\s*$`)
)

// DetectScheme names what to build in a project folder: its workspace (.xcworkspace), else its project (.xcodeproj),
// else its Swift package's or XcodeGen spec's name, else the folder's name. The folder's own name is not enough: an
// upload unpacks into "src" and a git checkout into its repository's name.
func DetectScheme(dir string) string {
	tree, err := os.OpenRoot(dir)
	if err != nil {
		return filepath.Base(dir)
	}
	defer tree.Close()
	return detectScheme(tree, ".", DefaultLimits.InspectBytes)
}

func detectScheme(tree *os.Root, dir string, limit int64) string {
	ents, _ := fs.ReadDir(tree.FS(), dir)
	for _, ext := range []string{".xcworkspace", ".xcodeproj"} {
		for _, e := range ents {
			if e.IsDir() && strings.HasSuffix(e.Name(), ext) {
				return strings.TrimSuffix(e.Name(), ext)
			}
		}
	}
	if b, err := readRegular(tree, filepath.Join(dir, "Package.swift"), limit); err == nil {
		if m := packageNameRe.FindSubmatch(b); m != nil {
			return string(m[1])
		}
	}
	if b, err := readRegular(tree, filepath.Join(dir, "project.yml"), limit); err == nil {
		if m := yamlNameRe.FindSubmatch(b); m != nil {
			return strings.TrimSpace(string(m[1]))
		}
	}
	return filepath.Base(filepath.Join(tree.Name(), dir))
}

// RepoName is the folder a repository is cloned into: its name without .git, safe for a path.
func RepoName(repo string) string {
	u, err := url.Parse(repo)
	if err != nil {
		return "repo"
	}
	p := strings.TrimRight(u.Path, "/")
	if p == "" {
		return "repo"
	}
	n := cleanFileName(strings.TrimSuffix(filepath.Base(p), ".git"))
	if n == "upload" || n == "" {
		return "repo"
	}
	return n
}

func checkoutSize(dir string, left int64) error {
	if left <= 0 {
		left = DefaultLimits.CheckoutBytes
	}
	return filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		fi, err := e.Info()
		if err != nil {
			return err
		}
		if fi.Size() > left {
			return errors.New("checkout size limit exceeded")
		}
		left -= fi.Size()
		return nil
	})
}

// ServerPath checks the real folder, including links in its parents.
func ServerPath(root, p string) (string, error) {
	if p == "" {
		return "", nil
	}
	base, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(base, p)
	}
	real, err := filepath.EvalSymlinks(base)
	if err != nil {
		return "", err
	}
	dir, err := filepath.EvalSymlinks(p)
	if errors.Is(err, os.ErrNotExist) {
		if rel, e := filepath.Rel(base, p); e == nil && filepath.IsLocal(rel) {
			return "", fmt.Errorf("project %s does not exist in the projects folder (paths.projects)", p)
		}
	}
	if err == nil {
		rel, err := filepath.Rel(real, dir)
		if err == nil && rel != "." && filepath.IsLocal(rel) {
			return filepath.Join(base, rel), nil
		}
	}
	return "", fmt.Errorf("project %s is not inside the projects folder %s (paths.projects)", p, base)
}

func (x *Unpacked) RemoveCheckout() {
	if x != nil && x.checkout != "" {
		_ = os.RemoveAll(x.checkout)
	}
}

// Check the growing checkout as well as the finished one.
func (s *Store) clone(ctx context.Context, src Source, dst string) error {
	interval := s.Limits.CloneSizeCheck
	if interval <= 0 {
		interval = DefaultLimits.CloneSizeCheck
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- clone(ctx, src.Git, src.GitRef, dst, interval) }()
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case err := <-done:
			return err
		case <-tick.C:
			if err := checkoutSize(dst, s.Limits.CheckoutBytes); err != nil && !errors.Is(err, os.ErrNotExist) {
				cancel()
				<-done
				return err
			}
		}
	}
}
