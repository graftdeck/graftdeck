package panel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/projects"
	"github.com/graftdeck/graftdeck/internal/xcodes"
)

// Xcode versions and simulator runtimes, managed from the panel by the installation's admins.
//
// The Xcode library is paths.xcodes: Xcode_<version>.xip files. One gets there by an upload from the browser
// (resumable), a download from an https address, or a copy of a file already on the server. "Install on <engine>"
// then makes that engine build with it (x86sim: copies it in and builds its SDK). An engine with its own Apple Account
// can also download an Xcode itself.

const libOrg = "library" // the upload area of the Xcode library (not an organization)

func (s *Server) xcodeUploads() *projects.Store {
	return &projects.Store{Root: filepath.Join(s.XcodesDir, ".incoming"), Limits: projects.Limits{MaxUpload: s.MaxXipBytes}, KeepDuplicates: true}
}

// xipName checks a library file name: Xcode_<version>.xip.
func xipName(n string) (string, error) {
	n = filepath.Base(strings.TrimSpace(n))
	if _, ok := xcodes.VersionFromName(n); !ok {
		return "", fmt.Errorf("%q: name the file like Xcode_27.2.xip (the version is read from the name)", n)
	}
	return n, nil
}

func (s *Server) xcodeUploadStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
	}
	if err := decode(r, &req); err != nil {
		badRequest(w, "body: "+err.Error())
		return
	}
	name, err := xipName(req.Name)
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	u, err := s.xcodeUploads().Start(libOrg, principalOf(r).Subject(), name, req.Size)
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	writeJSON(w, map[string]any{"upload": u, "url": "/api/xcodes/uploads/" + u.ID, "chunk": maxChunk})
}

func (s *Server) xcodeUploadChunk(w http.ResponseWriter, r *http.Request) {
	st := s.xcodeUploads()
	if r.Method == http.MethodGet {
		u, err := st.Get(libOrg, r.PathValue("uid"))
		if err != nil {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		w.Header().Set("Upload-Offset", strconv.FormatInt(u.Received, 10))
		writeJSON(w, u)
		return
	}
	off, err := strconv.ParseInt(r.Header.Get("Upload-Offset"), 10, 64)
	if err != nil {
		badRequest(w, "Upload-Offset header is required")
		return
	}
	u, err := s.appendChunk(w, r, st, libOrg, off)
	var eo projects.ErrOffset
	if errors.As(err, &eo) {
		w.Header().Set("Upload-Offset", strconv.FormatInt(eo.Want, 10))
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	w.Header().Set("Upload-Offset", strconv.FormatInt(u.Received, 10))
	if u.Done {
		if err := s.adoptXip(st, u); err != nil {
			fail(w, err)
			return
		}
		s.audit(r, principalOf(r), "", "xcode.add", u.Name, map[string]string{"how": "upload", "bytes": strconv.FormatInt(u.Size, 10)})
	}
	writeJSON(w, u)
}

// adoptXip moves a complete upload into the library.
func (s *Server) adoptXip(st *projects.Store, u projects.Upload) error {
	file, _, err := st.File(libOrg, u.ID)
	if err != nil {
		return err
	}
	dst := filepath.Join(s.XcodesDir, u.Name)
	if err := os.Rename(file, dst); err != nil {
		return err
	}
	return os.RemoveAll(filepath.Dir(file))
}

// xcodeFetch downloads an .xip from an https address into the library (a job: gigabytes), resuming a partial file.
func (s *Server) xcodeFetch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL  string `json:"url"`
		Name string `json:"name"`
		Path string `json:"path"` // a file already on this machine (copied)
	}
	if err := decode(r, &req); err != nil {
		badRequest(w, "body: "+err.Error())
		return
	}
	name := req.Name
	if name == "" {
		if req.Path != "" {
			name = filepath.Base(req.Path)
		} else if u, err := url.Parse(req.URL); err == nil {
			name = filepath.Base(u.Path)
		}
	}
	name, err := xipName(name)
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	dst := filepath.Join(s.XcodesDir, name)
	if _, err := os.Stat(dst); err == nil {
		writeError(w, http.StatusConflict, name+" is already in the library")
		return
	}
	p := principalOf(r)
	switch {
	case req.Path != "":
		if !filepath.IsAbs(req.Path) {
			badRequest(w, "give the file's full path on this machine")
			return
		}
		jb := s.jobs.start("xcode.copy", "", "Copy "+name+" into the Xcode library", 2*time.Hour, func(ctx context.Context, jb *job) (any, error) {
			return nil, copyFile(ctx, req.Path, dst, s.jobs.output(jb))
		})
		s.audit(r, p, "", "xcode.add", name, map[string]string{"how": "path"})
		writeJSONStatus(w, http.StatusAccepted, jb)
	case req.URL != "":
		u, err := url.Parse(req.URL)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			badRequest(w, "the address must start with https://")
			return
		}
		jb := s.jobs.start("xcode.fetch", "", "Download "+name, 12*time.Hour, func(ctx context.Context, jb *job) (any, error) {
			return nil, download(ctx, s.HTTPClient, req.URL, dst, s.MaxXipBytes, s.jobs.output(jb))
		})
		s.audit(r, p, "", "xcode.add", name, map[string]string{"how": "url", "host": u.Host})
		writeJSONStatus(w, http.StatusAccepted, jb)
	default:
		badRequest(w, "url or path is required")
	}
}

func (s *Server) xcodeDelete(w http.ResponseWriter, r *http.Request) {
	name, err := xipName(r.PathValue("file"))
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	if err := os.Remove(filepath.Join(s.XcodesDir, name)); err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	s.audit(r, principalOf(r), "", "xcode.delete", name, nil)
	writeJSON(w, map[string]any{"ok": true})
}

// progressWriter reports a copy's progress every few seconds.
type progressWriter struct {
	out   io.Writer
	total int64
	done  int64
	last  time.Time
}

func (p *progressWriter) Write(b []byte) (int, error) {
	p.done += int64(len(b))
	if time.Since(p.last) > 3*time.Second {
		p.last = time.Now()
		if p.total > 0 {
			fmt.Fprintf(p.out, "%d of %d MB (%d%%)\n", p.done>>20, p.total>>20, 100*p.done/p.total)
		} else {
			fmt.Fprintf(p.out, "%d MB\n", p.done>>20)
		}
	}
	return len(b), nil
}

func copyFile(ctx context.Context, src, dst string, out io.Writer) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil || fi.IsDir() {
		return fmt.Errorf("%s is not a file", src)
	}
	tmp := dst + ".part"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	pw := &progressWriter{out: out, total: fi.Size()}
	_, err = io.Copy(io.MultiWriter(f, pw), ctxReader{ctx, in})
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	fmt.Fprintf(out, "copied %d MB\n", fi.Size()>>20)
	return os.Rename(tmp, dst)
}

// download fetches url into dst, resuming dst.part when the server allows ranges.
func download(ctx context.Context, hc *http.Client, rawURL, dst string, max int64, out io.Writer) error {
	if hc == nil {
		hc = http.DefaultClient
	}
	tmp := dst + ".part"
	var have int64
	if fi, err := os.Stat(tmp); err == nil {
		have = fi.Size()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	if have > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	flags := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	switch resp.StatusCode {
	case http.StatusPartialContent:
		flags = os.O_CREATE | os.O_WRONLY | os.O_APPEND
		fmt.Fprintf(out, "resuming at %d MB\n", have>>20)
	case http.StatusOK:
		have = 0
	default:
		return fmt.Errorf("the server answered %s", resp.Status)
	}
	total := resp.ContentLength
	if total > 0 {
		total += have
	}
	if max > 0 && total > max {
		return fmt.Errorf("the file is %d MB, more than this installation accepts (%d MB; uploads.max_xip_mb)", total>>20, max>>20)
	}
	f, err := os.OpenFile(tmp, flags, 0o644)
	if err != nil {
		return err
	}
	pw := &progressWriter{out: out, total: total, done: have}
	lim := io.Reader(resp.Body)
	if max > 0 {
		lim = io.LimitReader(resp.Body, max-have+1)
	}
	n, err := io.Copy(io.MultiWriter(f, pw), lim)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("download stopped at %d MB (start it again to resume): %w", (have+n)>>20, err)
	}
	if max > 0 && have+n > max {
		_ = os.Remove(tmp)
		return fmt.Errorf("the file is larger than this installation accepts (%d MB)", max>>20)
	}
	fmt.Fprintf(out, "downloaded %d MB\n", (have+n)>>20)
	return os.Rename(tmp, dst)
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// ---------- per engine ----------

func (s *Server) engine(w http.ResponseWriter, r *http.Request) (backend.Backend, bool) {
	b, err := s.Manager.Backend(r.PathValue("name"))
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return nil, false
	}
	return b, true
}

func (s *Server) xcodeInstall(w http.ResponseWriter, r *http.Request) {
	b, ok := s.engine(w, r)
	if !ok {
		return
	}
	in, can := b.(backend.XcodeInstaller)
	if !can {
		fail(w, backend.ErrUnsupported{Backend: b.Name(), Op: "install an Xcode from the library", Why: "install Xcode on that engine itself"})
		return
	}
	var req struct {
		File string `json:"file"`
	}
	_ = decode(r, &req)
	name, err := xipName(req.File)
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	xip := filepath.Join(s.XcodesDir, name)
	if _, err := os.Stat(xip); err != nil {
		writeError(w, http.StatusNotFound, name+" is not in the library")
		return
	}
	jb := s.jobs.start("xcode.install", "", "Install "+name+" on "+b.Name(), 6*time.Hour, func(ctx context.Context, jb *job) (any, error) {
		err := in.InstallXcode(ctx, xip, s.jobs.output(jb))
		slow.forget("toolchain/")
		return nil, err
	})
	s.audit(r, principalOf(r), "", "xcode.install", name, map[string]string{"engine": b.Name()})
	writeJSONStatus(w, http.StatusAccepted, jb)
}

func (s *Server) appleAccount(w http.ResponseWriter, r *http.Request) {
	b, ok := s.engine(w, r)
	if !ok {
		return
	}
	a, can := b.(backend.AppleAccount)
	if !can {
		writeJSON(w, map[string]any{"supported": false})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	st, err := a.AccountStatus(ctx)
	out := map[string]any{"supported": true, "status": st, "hint": a.SignInHint()}
	if err != nil {
		out["error"] = err.Error()
	}
	writeJSON(w, out)
}

func (s *Server) xcodeDownload(w http.ResponseWriter, r *http.Request) {
	b, ok := s.engine(w, r)
	if !ok {
		return
	}
	a, can := b.(backend.AppleAccount)
	if !can {
		fail(w, backend.ErrUnsupported{Backend: b.Name(), Op: "download Xcode with an Apple Account"})
		return
	}
	var req struct {
		Version string `json:"version"`
	}
	_ = decode(r, &req)
	title := "Download Xcode " + req.Version + " on " + b.Name()
	jb := s.jobs.start("xcode.download", "", strings.Replace(title, "  ", " ", 1), 12*time.Hour, func(ctx context.Context, jb *job) (any, error) {
		err := a.DownloadXcode(ctx, req.Version, s.jobs.output(jb))
		slow.forget("toolchain/")
		return nil, err
	})
	s.audit(r, principalOf(r), "", "xcode.download", req.Version, map[string]string{"engine": b.Name()})
	writeJSONStatus(w, http.StatusAccepted, jb)
}

func (s *Server) runtimes(w http.ResponseWriter, r *http.Request) {
	b, ok := s.engine(w, r)
	if !ok {
		return
	}
	rm, can := b.(backend.RuntimeManager)
	if !can {
		writeJSON(w, map[string]any{"supported": false})
		return
	}
	if r.URL.Query().Get("fresh") == "1" {
		slow.forget("runtimes/" + b.Name())
	}
	c := slow.get("runtimes/"+b.Name(), 10*time.Minute, func(ctx context.Context) (any, error) { return rm.RuntimeCatalog(ctx) })
	writeJSON(w, map[string]any{"supported": true, "catalog": c})
}

func runtimeHostMemory(ctx context.Context, b backend.Backend) backend.Host {
	var host backend.Host
	slow.mu.Lock()
	if c := slow.vals["toolchain/"+b.Name()]; c != nil && c.Err == "" && time.Since(c.At) <= 15*time.Second {
		info, _ := c.Val.(backend.ToolchainInfo)
		host = info.Host
	}
	slow.mu.Unlock()
	if host.FreeMB > 0 || host.MemoryMB > 0 {
		return host
	}
	tc, ok := b.(backend.Toolchain)
	if !ok {
		return backend.Host{}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	result := make(chan backend.Host, 1)
	// Bound the request even if a remote process holds the toolchain probe's pipes open.
	go func() {
		info, err := tc.Toolchain(ctx)
		if err != nil {
			result <- backend.Host{}
			return
		}
		result <- info.Host
	}()
	select {
	case host := <-result:
		return host
	case <-ctx.Done():
		return backend.Host{}
	}
}

func (s *Server) runtimeAction(w http.ResponseWriter, r *http.Request) {
	b, ok := s.engine(w, r)
	if !ok {
		return
	}
	rm, can := b.(backend.RuntimeManager)
	if !can {
		fail(w, backend.ErrUnsupported{Backend: b.Name(), Op: "manage simulator runtimes"})
		return
	}
	build, action := r.PathValue("build"), r.PathValue("action")
	if !backend.ValidRuntimeBuild(build) {
		badRequest(w, "invalid runtime build")
		return
	}
	var title string
	var fn func(ctx context.Context, out io.Writer) error
	var memoryUnknown bool
	switch action {
	case "fetch":
		if minGB := s.activeConfig().Backend.X86Sim.RuntimeFetchMinFreeGB; b.Name() == "x86sim" && minGB > 0 {
			host := runtimeHostMemory(r.Context(), b)
			freeGB := host.FreeMB / 1024
			// x86sim reports total and available memory together, so zero available can be a real reading.
			memoryUnknown = host.FreeMB == 0 && host.MemoryMB == 0
			if !memoryUnknown && freeGB < float64(minGB) {
				http.Error(w, fmt.Sprintf("Preparing a runtime needs about %d GB of free memory on the engine (x86sim unpacks it in parallel); "+
					"%.1f GB are free now. Close devices or set the pools to 0 in Settings and restart Graftdeck, then try again.", minGB, freeGB), http.StatusConflict)
				return
			}
		}
		title = "Download runtime " + build + " on " + b.Name()
		fn = func(ctx context.Context, out io.Writer) error { return rm.FetchRuntime(ctx, build, out) }
	case "check-delete":
		title = "What deleting runtime " + build + " would remove"
		fn = func(ctx context.Context, out io.Writer) error { return rm.DeleteRuntime(ctx, build, true, out) }
	case "delete":
		title = "Delete runtime " + build + " on " + b.Name()
		fn = func(ctx context.Context, out io.Writer) error { return rm.DeleteRuntime(ctx, build, false, out) }
	default:
		writeError(w, http.StatusNotFound, "fetch, check-delete or delete")
		return
	}
	jb := s.jobs.start("runtime."+action, "", title, 12*time.Hour, func(ctx context.Context, jb *job) (any, error) {
		out := s.jobs.output(jb)
		if memoryUnknown {
			fmt.Fprintln(out, "Warning: could not read free memory on the x86sim engine. Continuing with the runtime download.")
		}
		err := fn(ctx, out)
		slow.forget("runtimes/" + b.Name())
		slow.forget("toolchain/")
		return nil, err
	})
	if action != "check-delete" {
		s.audit(r, principalOf(r), "", "runtime."+action, build, map[string]string{"engine": b.Name()})
	}
	writeJSONStatus(w, http.StatusAccepted, jb)
}

func (s *Server) fetchImage(w http.ResponseWriter, r *http.Request) {
	b, ok := s.engine(w, r)
	if !ok {
		return
	}
	image, ok := b.(backend.ImageFetcher)
	if !ok {
		fail(w, backend.ErrUnsupported{Backend: b.Name(), Op: "fetch a VM image"})
		return
	}
	build := image.ImageBuild()
	title := "Fetch Android image " + build
	if build == "" && b.Name() == "android" {
		title = "Verify or fetch the scrcpy server (manual SDK setup)"
	}
	jb := s.jobs.start("image.fetch", "", title, image.ImageFetchTimeout(), func(ctx context.Context, jb *job) (any, error) {
		err := image.FetchImage(ctx, s.jobs.output(jb))
		slow.forget("health/" + b.Name())
		slow.forget("toolchain/" + b.Name())
		return nil, err
	})
	s.audit(r, principalOf(r), "", "image.fetch", build, map[string]string{"engine": b.Name()})
	writeJSONStatus(w, http.StatusAccepted, jb)
}
