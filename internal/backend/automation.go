package backend

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/store"
)

const automationCleanupTimeout = 15 * time.Second

func automationCacheKey(cfg config.Automation) (string, error) {
	pin, err := cfg.SHA512()
	if err != nil {
		return "", err
	}
	if !filepath.IsLocal(cfg.Version) || filepath.Base(cfg.Version) != cfg.Version {
		return "", errors.New("invalid automation package version")
	}
	return cfg.Version + "-" + hex.EncodeToString(pin), nil
}

func lockAutomation(ctx context.Context, path string) (func(), error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		unlock, busy, err := store.TryLockFile(path)
		if err != nil || !busy {
			return unlock, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Cache directories are private and published only after all required files have
// been extracted from a verified tarball. A changed pin gets a separate key.
func cacheAutomationPackage(ctx context.Context, root string, cfg config.Automation, transport http.RoundTripper,
	keep func(string) bool, required ...string) (string, error) {
	key, err := automationCacheKey(cfg)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", err
	}
	unlock, err := lockAutomation(ctx, filepath.Join(root, key+".lock"))
	if err != nil {
		return "", err
	}
	defer unlock()
	cached := filepath.Join(root, key)
	if _, err := os.Stat(cached); err == nil {
		return cached, automationPackageFiles(cached, required)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	stage, err := os.MkdirTemp(root, ".npm-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	archive, err := os.Create(filepath.Join(stage, "download.tgz"))
	if err != nil {
		return "", err
	}
	defer archive.Close()
	if err := downloadAutomationPackage(ctx, archive, cfg, transport); err != nil {
		return "", err
	}
	if _, err := archive.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	files := filepath.Join(stage, "files")
	if err := os.Mkdir(files, 0o700); err != nil {
		return "", err
	}
	if err := extractAutomationPackage(ctx, archive, files, cfg.MaxBytes, keep); err != nil {
		return "", err
	}
	if err := automationPackageFiles(files, required); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return cached, os.Rename(files, cached)
}

func automationPackageFiles(dir string, files []string) error {
	for _, name := range files {
		info, err := os.Lstat(filepath.Join(dir, name))
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return fmt.Errorf("automation package is missing a regular, nonempty %s", name)
		}
	}
	return nil
}

func downloadAutomationPackage(ctx context.Context, dst io.Writer, cfg config.Automation, transport http.RoundTripper) error {
	ctx, cancel := context.WithTimeout(ctx, config.Dur(cfg.DownloadTimeout))
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.DownloadURL(), nil)
	if err != nil {
		return err
	}
	client := &http.Client{Transport: transport, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 || req.URL.Scheme != "https" || req.URL.User != nil {
			return errors.New("invalid automation package redirect")
		}
		return nil
	}}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("automation download returned status %d", resp.StatusCode)
	}
	hash := sha512.New()
	n, err := io.Copy(io.MultiWriter(dst, hash), io.LimitReader(resp.Body, cfg.MaxBytes+1))
	if err != nil {
		return err
	}
	if n == 0 || n > cfg.MaxBytes {
		return errors.New("automation package download size is out of bounds")
	}
	pin, err := cfg.SHA512()
	if err != nil {
		return err
	}
	if !bytes.Equal(hash.Sum(nil), pin) {
		return errors.New("automation package SHA-512 integrity mismatch")
	}
	return nil
}

func extractAutomationPackage(ctx context.Context, archive io.Reader, dir string, maxBytes int64, keep func(string) bool) error {
	const maxEntries, maxPathDepth = 20000, 32
	const maxHeaderBytes = 32 << 10
	gz, err := gzip.NewReader(archive)
	if err != nil {
		return err
	}
	defer gz.Close()
	expanded := &io.LimitedReader{R: gz, N: maxBytes + 1}
	record := &io.LimitedReader{R: expanded}
	tr := tar.NewReader(record)
	for entries := 0; ; entries++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		// Next reads the previous entry's padding, all per-file PAX/GNU metadata,
		// and the next header. File bodies are drained separately below.
		record.N = maxHeaderBytes + 1
		h, err := tr.Next()
		if expanded.N == 0 {
			return errors.New("expanded automation package exceeds size limit")
		}
		if record.N == 0 {
			return fmt.Errorf("automation archive headers exceed %d bytes for one entry", maxHeaderBytes)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if entries >= maxEntries {
			return fmt.Errorf("automation archive exceeds %d entries", maxEntries)
		}
		name := strings.TrimSuffix(h.Name, "/")
		if !filepath.IsLocal(name) || strings.ContainsAny(name, "\\\x00\r\n") || strings.Contains("/"+name+"/", "/../") {
			return fmt.Errorf("unsafe automation archive path %q", h.Name)
		}
		if strings.Count(name, "/") >= maxPathDepth {
			return fmt.Errorf("automation archive path exceeds %d levels", maxPathDepth)
		}
		if h.Typeflag != tar.TypeDir && h.Typeflag != tar.TypeReg {
			return fmt.Errorf("unsupported automation archive entry %q (type %d)", h.Name, h.Typeflag)
		}
		for key := range h.PAXRecords {
			if strings.HasPrefix(key, "GNU.sparse.") {
				return fmt.Errorf("unsupported sparse automation archive entry %q", h.Name)
			}
		}
		rel, ok := strings.CutPrefix(name, "package/")
		if ok && !filepath.IsLocal(rel) {
			return fmt.Errorf("unsafe automation archive path %q", h.Name)
		}
		record.N = expanded.N
		if !ok || h.Typeflag == tar.TypeDir || !keep(rel) {
			_, err := io.Copy(io.Discard, tr)
			if expanded.N == 0 {
				return errors.New("expanded automation package exceeds size limit")
			}
			if err != nil {
				return err
			}
			continue
		}
		if h.Size >= expanded.N {
			return errors.New("expanded automation package exceeds size limit")
		}
		dst := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600|os.FileMode(h.Mode)&0o100)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, tr)
		if err := errors.Join(err, f.Close()); err != nil {
			return err
		}
	}
	// Read through the gzip trailer to verify its checksum and bound padding as well.
	_, err = io.Copy(io.Discard, expanded)
	if expanded.N == 0 {
		return errors.New("expanded automation package exceeds size limit")
	}
	return err
}

func validateAutomationPort(port int) error {
	if port < 0 || port > 65535 {
		return errors.New("automation host port must be between 0 and 65535")
	}
	return nil
}

func automationURL(port int) string {
	return "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
}

type automationProcess struct {
	cancel context.CancelFunc
	done   chan struct{}
	err    error // published by closing done
}

func runAutomationProcess(ctx context.Context, run func(context.Context) error) *automationProcess {
	life, cancel := context.WithCancel(context.WithoutCancel(ctx))
	p := &automationProcess{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(p.done)
		p.err = run(life)
	}()
	return p
}

func (p *automationProcess) stopped() error {
	if p.err == nil {
		return errors.New("automation process exited before readiness")
	}
	return fmt.Errorf("automation process exited before readiness: %w", p.err)
}

func (p *automationProcess) stopper(cleanup func(context.Context) error) func(context.Context) error {
	var once sync.Once
	done := make(chan struct{})
	var err error
	return func(ctx context.Context) error {
		once.Do(func() {
			p.cancel()
			clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), automationCleanupTimeout)
			go func() {
				defer close(done)
				defer cancel()
				grace := time.NewTimer(3 * time.Second)
				select {
				case <-p.done:
				case <-grace.C:
					err = errors.New("automation command did not exit after cancellation")
				}
				grace.Stop()
				err = errors.Join(err, cleanup(clean))
			}()
		})
		select {
		case <-done:
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func stopAutomationAfterFailure(ctx context.Context, stop func(context.Context) error, failure error) error {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), automationCleanupTimeout)
	defer cancel()
	return errors.Join(failure, stop(cleanup))
}

// waitAutomation polls each base's /status until one says ready and answers that base (UiAutomator2 servers have
// answered at the root and, in other versions, under /wd/hub: the first that answers is the one to proxy to).
func waitAutomation(ctx context.Context, p *automationProcess, transport http.RoundTripper, bases ...string) (string, error) {
	client := &http.Client{Transport: transport, CheckRedirect: refuseRedirect, Timeout: time.Second}
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return "", fmt.Errorf("waiting for %s/status: %w", bases[0], err)
		}
		select {
		case <-p.done:
			return "", p.stopped()
		default:
		}
		for _, base := range bases {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/status", nil)
			if err != nil {
				return "", err
			}
			if resp, err := client.Do(req); err == nil {
				var status struct {
					Value struct {
						Ready bool `json:"ready"`
					} `json:"value"`
				}
				decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&status)
				resp.Body.Close()
				if ctx.Err() == nil && resp.StatusCode == http.StatusOK && decodeErr == nil && status.Value.Ready {
					select {
					case <-p.done:
						return "", p.stopped()
					default:
						return base, nil
					}
				}
			}
		}
		select {
		case <-ctx.Done():
		case <-p.done:
			return "", p.stopped()
		case <-ticker.C:
		}
	}
}
