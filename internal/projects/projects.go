// Package projects brings an app to a session: a file uploaded from a browser or an agent (in chunks that resume after
// a broken connection), a git repository, or a folder on the server. An upload is unpacked safely (no path may leave
// its folder, no links, size and file-count limits) and recognized: a project to build (Xcode project or workspace,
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
)

// Limits bound what one upload may be and become.
type Limits struct {
	MaxUpload   int64 // bytes of the uploaded file
	MaxUnpacked int64 // bytes once unpacked
	MaxFiles    int   // files once unpacked
}

var DefaultLimits = Limits{MaxUpload: 4 << 30, MaxUnpacked: 8 << 30, MaxFiles: 200_000}

type Store struct {
	Root   string
	Limits Limits
	mu     sync.Mutex // one chunk at a time
	metaMu sync.Mutex // read-modify-write of a finished upload's meta.json
	locks  sync.Map   // upload id -> *sync.Mutex: one unpack at a time per upload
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
}

// Info is what a finished upload holds.
type Info struct {
	Kind     string `json:"kind,omitempty"`      // project | app
	Title    string `json:"title,omitempty"`     // the app's name under its icon, or the project's name
	Platform string `json:"platform,omitempty"`  // a built app: simulator | device
	BundleID string `json:"bundle_id,omitempty"` // a built app's bundle id
	Error    string `json:"error,omitempty"`     // why nothing usable is in it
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

func (s *Store) save(d string, u Upload) error {
	b, _ := json.Marshal(u)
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
	var u Upload
	if err := json.Unmarshal(b, &u); err != nil {
		return u, err
	}
	if fi, err := os.Stat(filepath.Join(d, "file")); err == nil {
		u.Received = fi.Size()
	}
	if fi, err := os.Stat(d); err == nil {
		u.Active = fi.ModTime()
	}
	return u, nil
}

// update changes a finished upload's meta.json and sets its folder's time, which pruning reads, to active: now for a
// use, the time it had for anything else (remembering what an old upload holds does not make it young).
func (s *Store) update(org, id string, active time.Time, fn func(*Upload)) (Upload, error) {
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	u, err := s.Get(org, id)
	if err != nil {
		return u, err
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

// lock serializes work on one upload's unpacked folder.
func (s *Store) lock(id string) func() {
	m, _ := s.locks.LoadOrStore(id, &sync.Mutex{})
	m.(*sync.Mutex).Lock()
	return m.(*sync.Mutex).Unlock
}

// Touch records that the upload was used now, so pruning keeps it.
func (s *Store) Touch(org, id string) error {
	now := time.Now()
	_, err := s.update(org, id, now, func(u *Upload) { at := now.UTC(); u.LastUsed = &at })
	return err
}

// Inspect unpacks a finished upload once and remembers what it holds (or why it holds nothing usable).
func (s *Store) Inspect(org, id string) (Upload, error) {
	u, err := s.Get(org, id)
	if err != nil || u.Info != nil {
		return u, err
	}
	if !u.Done {
		return u, fmt.Errorf("upload %s is not complete (%d of %d bytes)", id, u.Received, u.Size)
	}
	was := u.Active
	x, xerr := s.Unpack(org, id) // one at a time per upload: a second caller waits and finds the folder
	if u, err = s.Get(org, id); err != nil || u.Info != nil {
		return u, err
	}
	info := Info{Kind: x.Kind, Title: x.Title, Platform: x.Platform, BundleID: x.BundleID}
	if xerr != nil {
		info = Info{Error: xerr.Error()}
	}
	return s.update(org, id, was, func(u *Upload) { u.Info = &info })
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
		if u.Info == nil {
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
	defer s.lock(id)()
	d, _ := s.dir(org, id)
	return os.RemoveAll(d)
}

// ErrOffset says a chunk does not start where the file ends; Want is where the next chunk must start.
type ErrOffset struct{ Want int64 }

func (e ErrOffset) Error() string { return fmt.Sprintf("this chunk must start at byte %d", e.Want) }

// Append writes a chunk that starts at offset (the bytes received so far). It returns the bytes received after it.
func (s *Store) Append(org, id string, offset int64, r io.Reader) (Upload, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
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
		u.Done = true
		if err := s.save(d, u); err != nil {
			return u, err
		}
	}
	return u, nil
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
	n := 0
	orgs, _ := os.ReadDir(s.Root)
	for _, o := range orgs {
		ups, _ := os.ReadDir(filepath.Join(s.Root, o.Name()))
		for _, u := range ups {
			if fi, err := u.Info(); err == nil && time.Since(fi.ModTime()) > age {
				if os.RemoveAll(filepath.Join(s.Root, o.Name(), u.Name())) == nil {
					n++
				}
			}
		}
	}
	return n
}

// ---------- unpacking ----------

// Unpacked is what an upload or a repository turned out to be.
type Unpacked struct {
	Dir      string `json:"dir"`                 // the folder a session syncs (the project, or the folder holding the app)
	App      string `json:"app,omitempty"`       // a built app's path relative to Dir (install as it is)
	BundleID string `json:"bundle_id,omitempty"` // the built app's bundle id
	Kind     string `json:"kind"`                // project | app
	Scheme   string `json:"scheme,omitempty"`    // a project's scheme: its workspace's or project's name, or its package's
	Title    string `json:"title,omitempty"`     // the app's name under its icon, or the project's name
	Platform string `json:"platform,omitempty"`  // a built app: simulator | device (a build for a real iPhone)
}

// Unpack opens a complete upload into its src folder (once) and recognizes it.
func (s *Store) Unpack(org, id string) (Unpacked, error) {
	file, u, err := s.File(org, id)
	if err != nil {
		return Unpacked{}, err
	}
	defer s.lock(id)()
	d, _ := s.dir(org, id)
	src := filepath.Join(d, "src")
	if _, err := os.Stat(src); err != nil {
		tmp := src + ".tmp"
		_ = os.RemoveAll(tmp)
		if err := extract(file, u.Name, tmp, s.Limits); err != nil {
			_ = os.RemoveAll(tmp)
			return Unpacked{}, err
		}
		if err := os.Rename(tmp, src); err != nil {
			return Unpacked{}, err
		}
	}
	return Recognize(src)
}

func extract(file, name, dst string, lim Limits) error {
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return err
	}
	lower := strings.ToLower(name)
	switch {
	case strings.HasSuffix(lower, ".zip"), strings.HasSuffix(lower, ".ipa"):
		return unzip(file, dst, lim)
	case strings.HasSuffix(lower, ".tar.gz"), strings.HasSuffix(lower, ".tgz"):
		f, err := os.Open(file)
		if err != nil {
			return err
		}
		defer f.Close()
		gz, err := gzip.NewReader(f)
		if err != nil {
			return fmt.Errorf("%s is not a gzip file: %w", name, err)
		}
		return untar(gz, dst, lim)
	case strings.HasSuffix(lower, ".tar"):
		f, err := os.Open(file)
		if err != nil {
			return err
		}
		defer f.Close()
		return untar(f, dst, lim)
	}
	return fmt.Errorf("%s: send a .zip, .ipa, .tar or .tar.gz", name)
}

// safeJoin refuses names that leave dst (absolute, "..", or through a link).
func safeJoin(dst, name string) (string, error) {
	name = strings.ReplaceAll(name, "\\", "/")
	if name == "" || strings.HasPrefix(name, "/") || filepath.IsAbs(name) {
		return "", fmt.Errorf("unsafe path %q in the archive", name)
	}
	p := filepath.Join(dst, filepath.FromSlash(name))
	rel, err := filepath.Rel(dst, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("unsafe path %q in the archive", name)
	}
	return p, nil
}

// skipped are archive entries never unpacked (macOS metadata).
func skipped(name string) bool {
	return strings.HasPrefix(name, "__MACOSX/") || strings.Contains(name, "/__MACOSX/") || filepath.Base(name) == ".DS_Store"
}

func unzip(file, dst string, lim Limits) error {
	zr, err := zip.OpenReader(file)
	if err != nil {
		return fmt.Errorf("not a zip file: %w", err)
	}
	defer zr.Close()
	var total int64
	files := 0
	for _, f := range zr.File {
		if skipped(f.Name) {
			continue
		}
		p, err := safeJoin(dst, f.Name)
		if err != nil {
			return err
		}
		mode := f.Mode()
		if mode&fs.ModeSymlink != 0 {
			// app bundles carry relative links (frameworks); keep those that stay inside
			if err := writeLink(f, p, dst); err != nil {
				return err
			}
			continue
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(p, 0o755); err != nil {
				return err
			}
			continue
		}
		files++
		if lim.MaxFiles > 0 && files > lim.MaxFiles {
			return fmt.Errorf("the archive has more than %d files", lim.MaxFiles)
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		perm := os.FileMode(0o644)
		if mode&0o111 != 0 {
			perm = 0o755
		}
		out, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
		if err != nil {
			rc.Close()
			return err
		}
		left := lim.MaxUnpacked - total
		n, err := io.Copy(out, io.LimitReader(rc, left+1))
		rc.Close()
		out.Close()
		total += n
		if err != nil {
			return err
		}
		if lim.MaxUnpacked > 0 && total > lim.MaxUnpacked {
			return fmt.Errorf("the archive unpacks to more than %d MB", lim.MaxUnpacked>>20)
		}
		_ = os.Chtimes(p, f.Modified, f.Modified)
	}
	return nil
}

func writeLink(f *zip.File, p, dst string) error {
	rc, err := f.Open()
	if err != nil {
		return err
	}
	b, err := io.ReadAll(io.LimitReader(rc, 4096))
	rc.Close()
	if err != nil {
		return err
	}
	return safeLink(string(b), p, dst)
}

func safeLink(target, p, dst string) error {
	if filepath.IsAbs(target) {
		return fmt.Errorf("link %s points outside the archive", p)
	}
	abs := filepath.Join(filepath.Dir(p), target)
	if rel, err := filepath.Rel(dst, abs); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("link %s points outside the archive", p)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.Symlink(target, p)
}

func untar(r io.Reader, dst string, lim Limits) error {
	tr := tar.NewReader(r)
	var total int64
	files := 0
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("not a tar file: %w", err)
		}
		if skipped(h.Name) {
			continue
		}
		p, err := safeJoin(dst, h.Name)
		if err != nil {
			return err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(p, 0o755); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if err := safeLink(h.Linkname, p, dst); err != nil {
				return err
			}
		case tar.TypeReg:
			files++
			if lim.MaxFiles > 0 && files > lim.MaxFiles {
				return fmt.Errorf("the archive has more than %d files", lim.MaxFiles)
			}
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return err
			}
			perm := os.FileMode(0o644)
			if h.Mode&0o111 != 0 {
				perm = 0o755
			}
			out, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
			if err != nil {
				return err
			}
			n, err := io.Copy(out, io.LimitReader(tr, lim.MaxUnpacked-total+1))
			out.Close()
			total += n
			if err != nil {
				return err
			}
			if lim.MaxUnpacked > 0 && total > lim.MaxUnpacked {
				return fmt.Errorf("the archive unpacks to more than %d MB", lim.MaxUnpacked>>20)
			}
			_ = os.Chtimes(p, h.ModTime, h.ModTime)
		default: // hard links, devices, fifos: never
			return fmt.Errorf("unsupported entry %q in the archive (type %c)", h.Name, h.Typeflag)
		}
	}
}

// ---------- recognizing ----------

var projectMarkers = []string{".xcodeproj", ".xcworkspace", "Package.swift", "project.yml", "Project.swift", "Podfile", "pubspec.yaml", "package.json"}

// Recognize looks into an unpacked folder: one top folder is stepped into; a built .app (or Payload/*.app) means
// install as it is; otherwise it is a project for the engine to build.
func Recognize(dir string) (Unpacked, error) {
	root := dir
	for i := 0; i < 2; i++ { // "MyApp/" inside the zip: use it
		ents, err := os.ReadDir(root)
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
	// a built app: X.app at the top, or Payload/X.app (an .ipa)
	for _, cand := range []string{root, filepath.Join(root, "Payload")} {
		ents, _ := os.ReadDir(cand)
		for _, e := range ents {
			if e.IsDir() && strings.HasSuffix(e.Name(), ".app") {
				app := filepath.Join(cand, e.Name())
				ai, err := ReadAppInfo(app)
				if err != nil {
					return Unpacked{}, fmt.Errorf("%s: %w", e.Name(), err)
				}
				rel, _ := filepath.Rel(root, app)
				return Unpacked{Dir: root, App: filepath.ToSlash(rel), BundleID: ai.BundleID, Kind: "app", Title: ai.Title, Platform: ai.Platform}, nil
			}
		}
	}
	ents, _ := os.ReadDir(root)
	for _, e := range ents {
		for _, m := range projectMarkers {
			if strings.HasSuffix(e.Name(), m) {
				scheme := DetectScheme(root)
				return Unpacked{Dir: root, Kind: "project", Scheme: scheme, Title: scheme}, nil
			}
		}
	}
	return Unpacked{}, errors.New("no app or project found: send a project folder (Xcode project, workspace or Swift package), a built .app or an .ipa")
}

// ---------- git ----------

// Clone fetches a repository (https only; a token in the address is never logged by Graftdeck) into dst/<its name>.
func Clone(ctx context.Context, repo, ref, dst string) error {
	u, err := url.Parse(repo)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return errors.New("a repository address starts with https://")
	}
	if ref != "" && !regexp.MustCompile(`^[A-Za-z0-9._/-]{1,200}$`).MatchString(ref) || strings.HasPrefix(ref, "-") {
		return fmt.Errorf("%q is not a branch or tag name", ref)
	}
	if _, err := exec.LookPath("git"); err != nil {
		return errors.New("git is not installed on the machine Graftdeck runs on")
	}
	args := []string{"clone", "--depth", "1", "--single-branch"}
	if ref != "" {
		args = append(args, "--branch", ref)
	}
	args = append(args, "--", repo, filepath.Join(dst, RepoName(repo)))
	cmd := exec.CommandContext(ctx, "git", args...)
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
	return nil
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
	switch {
	case src.Upload != "":
		if _, err := s.Get(org, src.Upload); err != nil {
			return "", nil, err
		}
		x, err := s.Unpack(org, src.Upload)
		if err != nil {
			return "", nil, err
		}
		if _, err := s.Inspect(org, src.Upload); err != nil { // remembered for the library's list
			return "", nil, err
		}
		if err := s.Touch(org, src.Upload); err != nil { // in use: pruning keeps it
			return "", nil, err
		}
		return x.Dir, &x, nil
	case src.Git != "":
		if checkouts == "" || org == "" {
			return "", nil, errors.New("git repositories are not set up here")
		}
		b := make([]byte, 6)
		_, _ = rand.Read(b)
		dst := filepath.Join(checkouts, org, time.Now().UTC().Format("20060102-150405")+"-"+hex.EncodeToString(b))
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return "", nil, err
		}
		cctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		if err := Clone(cctx, src.Git, src.GitRef, dst); err != nil {
			_ = os.RemoveAll(dst)
			return "", nil, err
		}
		x, err := Recognize(dst)
		if err != nil {
			return "", nil, err
		}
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
	ents, _ := os.ReadDir(dir)
	for _, ext := range []string{".xcworkspace", ".xcodeproj"} {
		for _, e := range ents {
			if e.IsDir() && strings.HasSuffix(e.Name(), ext) {
				return strings.TrimSuffix(e.Name(), ext)
			}
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, "Package.swift")); err == nil {
		if m := packageNameRe.FindSubmatch(b); m != nil {
			return string(m[1])
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, "project.yml")); err == nil {
		if m := yamlNameRe.FindSubmatch(b); m != nil {
			return strings.TrimSpace(string(m[1]))
		}
	}
	return filepath.Base(dir)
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
