package admin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/xcodes"
)

// XipName checks a library file name: Xcode_<version>.xip.
func XipName(n string) (string, error) {
	n = filepath.Base(strings.TrimSpace(n))
	if _, ok := xcodes.VersionFromName(n); !ok {
		return "", fmt.Errorf("%q: name the file like Xcode_27.2.xip (the version is read from the name)", n)
	}
	return n, nil
}

func (s *Service) XcodeAdd(r Request) Result {
	var req struct {
		URL  string `json:"url"`
		Name string `json:"name"`
		Path string `json:"path"` // a file already on this machine (copied)
	}
	if err := r.decode(&req); err != nil {
		return badRequest("body: " + err.Error())
	}
	name := req.Name
	if name == "" {
		if req.Path != "" {
			name = filepath.Base(req.Path)
		} else if u, err := url.Parse(req.URL); err == nil {
			name = filepath.Base(u.Path)
		}
	}
	name, err := XipName(name)
	if err != nil {
		return badRequest(err.Error())
	}
	dst := filepath.Join(s.XcodesDir, name)
	if _, err := os.Stat(dst); err == nil {
		return problem(http.StatusConflict, name+" is already in the library")
	}
	switch {
	case req.Path != "":
		if !filepath.IsAbs(req.Path) {
			return badRequest("give the file's full path on this machine")
		}
		jb := s.Jobs.Start("xcode.copy", "", "Copy "+name+" into the Xcode library", 2*time.Hour, func(ctx context.Context, jb *Job) (any, error) {
			return nil, copyFile(ctx, req.Path, dst, s.Jobs.Output(jb))
		})
		s.audit(r, "", "xcode.add", name, map[string]string{"how": "path"})
		return withStatus(http.StatusAccepted, jb)
	case req.URL != "":
		u, err := url.Parse(req.URL)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return badRequest("the address must start with https://")
		}
		jb := s.Jobs.Start("xcode.fetch", "", "Download "+name, 12*time.Hour, func(ctx context.Context, jb *Job) (any, error) {
			return nil, download(ctx, s.HTTPClient, req.URL, dst, s.MaxXipBytes, s.Jobs.Output(jb))
		})
		s.audit(r, "", "xcode.add", name, map[string]string{"how": "url", "host": u.Host})
		return withStatus(http.StatusAccepted, jb)
	default:
		return badRequest("url or path is required")
	}
}

func (s *Service) XcodeDelete(r Request) Result {
	name, err := XipName(r.PathValue("file"))
	if err != nil {
		return badRequest(err.Error())
	}
	if err := os.Remove(filepath.Join(s.XcodesDir, name)); err != nil {
		return problem(http.StatusNotFound, err.Error())
	}
	s.audit(r, "", "xcode.delete", name, nil)
	return success(map[string]any{"ok": true})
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
	// The address must be https, and so must every redirect: a redirect to http would fetch the .xip in the clear.
	httpsOnly := *hc
	next := hc.CheckRedirect
	httpsOnly.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "https" {
			return fmt.Errorf("refused a redirect to %s: Xcode downloads stay on https", req.URL.Redacted())
		}
		if next != nil {
			return next(req, via)
		}
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
	hc = &httpsOnly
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

func (s *Service) XcodeInstall(r Request) Result {
	b, err := s.Manager.Backend(r.PathValue("name"))
	if err != nil {
		return problem(http.StatusNotFound, err.Error())
	}
	in, can := b.(backend.XcodeInstaller)
	if !can {
		return Failure(backend.ErrUnsupported{Backend: b.Name(), Op: "install an Xcode from the library", Why: "install Xcode on that engine itself"})
	}
	var req struct {
		File string `json:"file"`
	}
	_ = r.decode(&req)
	name, err := XipName(req.File)
	if err != nil {
		return badRequest(err.Error())
	}
	xip := filepath.Join(s.XcodesDir, name)
	if _, err := os.Stat(xip); err != nil {
		return problem(http.StatusNotFound, name+" is not in the library")
	}
	jb := s.Jobs.Start("xcode.install", "", "Install "+name+" on "+b.Name(), 6*time.Hour, func(ctx context.Context, jb *Job) (any, error) {
		err := in.InstallXcode(ctx, xip, s.Jobs.Output(jb))
		s.Cache.Forget("toolchain/")
		return nil, err
	})
	s.audit(r, "", "xcode.install", name, map[string]string{"engine": b.Name()})
	return withStatus(http.StatusAccepted, jb)
}

func (s *Service) AppleAccount(r Request) Result {
	b, err := s.Manager.Backend(r.PathValue("name"))
	if err != nil {
		return problem(http.StatusNotFound, err.Error())
	}
	a, can := b.(backend.AppleAccount)
	if !can {
		return success(map[string]any{"supported": false})
	}
	ctx, cancel := context.WithTimeout(r.Context, 2*time.Minute)
	defer cancel()
	st, err := a.AccountStatus(ctx)
	out := map[string]any{"supported": true, "status": st, "hint": a.SignInHint()}
	if err != nil {
		out["error"] = err.Error()
	}
	return success(out)
}

func (s *Service) XcodeDownload(r Request) Result {
	b, err := s.Manager.Backend(r.PathValue("name"))
	if err != nil {
		return problem(http.StatusNotFound, err.Error())
	}
	a, can := b.(backend.AppleAccount)
	if !can {
		return Failure(backend.ErrUnsupported{Backend: b.Name(), Op: "download Xcode with an Apple Account"})
	}
	var req struct {
		Version string `json:"version"`
	}
	_ = r.decode(&req)
	title := "Download Xcode " + req.Version + " on " + b.Name()
	jb := s.Jobs.Start("xcode.download", "", strings.Replace(title, "  ", " ", 1), 12*time.Hour, func(ctx context.Context, jb *Job) (any, error) {
		err := a.DownloadXcode(ctx, req.Version, s.Jobs.Output(jb))
		s.Cache.Forget("toolchain/")
		return nil, err
	})
	s.audit(r, "", "xcode.download", req.Version, map[string]string{"engine": b.Name()})
	return withStatus(http.StatusAccepted, jb)
}

func (s *Service) Runtimes(r Request) Result {
	b, err := s.Manager.Backend(r.PathValue("name"))
	if err != nil {
		return problem(http.StatusNotFound, err.Error())
	}
	rm, can := b.(backend.RuntimeManager)
	if !can {
		return success(map[string]any{"supported": false})
	}
	if r.Query.Get("fresh") == "1" {
		s.Cache.Forget("runtimes/" + b.Name())
	}
	c := s.Cache.Get("runtimes/"+b.Name(), 10*time.Minute, func(ctx context.Context) (any, error) { return rm.RuntimeCatalog(ctx) })
	return success(map[string]any{"supported": true, "catalog": c})
}

func (s *Service) runtimeHostMemory(ctx context.Context, b backend.Backend) backend.Host {
	var host backend.Host
	if c, ok := s.Cache.Lookup("toolchain/" + b.Name()); ok && c.Err == "" && time.Since(c.At) <= 15*time.Second {
		info, _ := c.Val.(backend.ToolchainInfo)
		host = info.Host
	}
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

func (s *Service) RuntimeAction(r Request) Result {
	b, err := s.Manager.Backend(r.PathValue("name"))
	if err != nil {
		return problem(http.StatusNotFound, err.Error())
	}
	rm, can := b.(backend.RuntimeManager)
	if !can {
		return Failure(backend.ErrUnsupported{Backend: b.Name(), Op: "manage simulator runtimes"})
	}
	build, action := r.PathValue("build"), r.PathValue("action")
	if !backend.ValidRuntimeBuild(build) {
		return badRequest("invalid runtime build")
	}
	var title string
	var fn func(ctx context.Context, out io.Writer) error
	var memoryUnknown bool
	switch action {
	case "fetch":
		if minGB := s.activeConfig().Backend.X86Sim.RuntimeFetchMinFreeGB; b.Name() == "x86sim" && minGB > 0 {
			host := s.runtimeHostMemory(r.Context, b)
			freeGB := host.FreeMB / 1024
			// x86sim reports total and available memory together, so zero available can be a real reading.
			memoryUnknown = host.FreeMB == 0 && host.MemoryMB == 0
			if !memoryUnknown && freeGB < float64(minGB) {
				return plainProblem(fmt.Sprintf("Preparing a runtime needs about %d GB of free memory on the engine (x86sim unpacks it in parallel); "+
					"%.1f GB are free now. Close devices or set the pools to 0 in Settings and restart Graftdeck, then try again.", minGB, freeGB), http.StatusConflict)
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
		return problem(http.StatusNotFound, "fetch, check-delete or delete")
	}
	jb := s.Jobs.Start("runtime."+action, "", title, 12*time.Hour, func(ctx context.Context, jb *Job) (any, error) {
		out := s.Jobs.Output(jb)
		if memoryUnknown {
			fmt.Fprintln(out, "Warning: could not read free memory on the x86sim engine. Continuing with the runtime download.")
		}
		err := fn(ctx, out)
		s.Cache.Forget("runtimes/" + b.Name())
		s.Cache.Forget("toolchain/")
		return nil, err
	})
	if action != "check-delete" {
		s.audit(r, "", "runtime."+action, build, map[string]string{"engine": b.Name()})
	}
	return withStatus(http.StatusAccepted, jb)
}

func (s *Service) FetchImage(r Request) Result {
	b, err := s.Manager.Backend(r.PathValue("name"))
	if err != nil {
		return problem(http.StatusNotFound, err.Error())
	}
	image, ok := b.(backend.ImageFetcher)
	if !ok {
		return Failure(backend.ErrUnsupported{Backend: b.Name(), Op: "fetch a VM image"})
	}
	build := image.ImageBuild()
	title := "Fetch Android image " + build
	if build == "" && b.Name() == "android" {
		title = "Verify or fetch the scrcpy server (manual SDK setup)"
	}
	jb := s.Jobs.Start("image.fetch", "", title, image.ImageFetchTimeout(), func(ctx context.Context, jb *Job) (any, error) {
		err := image.FetchImage(ctx, s.Jobs.Output(jb))
		s.Cache.Forget("health/" + b.Name())
		s.Cache.Forget("toolchain/" + b.Name())
		return nil, err
	})
	s.audit(r, "", "image.fetch", build, map[string]string{"engine": b.Name()})
	return withStatus(http.StatusAccepted, jb)
}
