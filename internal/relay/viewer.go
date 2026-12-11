package relay

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Viewer is Graftdeck's own page for one device's screen: the screen alone, scaled to the frame, with a slim bar of
// device buttons, instead of x86sim's whole device page (its header, Restart/Stop, tools and statistics). The relay
// serves it under Path on its own origin, because the page loads x86sim's screen engine (/engine.js) and opens its
// socket (/ws/<device>), and x86sim allows both only from its own origin. The address is
// <relay><Path>/?t=<link token>&phone=<device>[&theme=light|dark]: the same query a share link of x86sim carries.
type Viewer struct {
	Path    string        // where the relay serves the page, e.g. /graftdeck ("" = no viewer: links open x86sim's page)
	Timeout time.Duration // longest wait for the device server to confirm a link (0: DefaultViewerTimeout)
}

// DefaultViewerTimeout is how long the relay waits for the device server to confirm a link when none is configured.
const DefaultViewerTimeout = 15 * time.Second

//go:embed viewer/index.html viewer/notice.html viewer/viewer.css viewer/viewer.js
var viewerFS embed.FS

var viewerPathRe = regexp.MustCompile(`^/[a-z0-9][a-z0-9_-]{0,63}$`)

// reserved are x86sim serve's own first path segments: a viewer there would hide them.
var reserved = map[string]bool{"/api": true, "/ws": true, "/mcp": true, "/oauth": true}

// CheckViewerPath says whether p can be a viewer's path: empty (no viewer), or one segment of lower-case letters,
// digits, "-" and "_" that x86sim does not use itself.
func CheckViewerPath(p string) error {
	if p == "" {
		return nil
	}
	if !viewerPathRe.MatchString(p) {
		return fmt.Errorf("%q must be one path segment such as /graftdeck (lower-case letters, digits, - and _)", p)
	}
	if reserved[p] {
		return fmt.Errorf("%q is a path of the device server itself", p)
	}
	return nil
}

// ViewerLink turns a share link's path ("/?t=<token>&phone=<device>", as the backend returns it) into the viewer's
// address under viewerPath. ok is false when there is no viewer or the link is not for one device (the device server's
// own pages, e.g. its hub): the caller then uses the link as it is.
func ViewerLink(viewerPath, linkPath string) (string, bool) {
	if viewerPath == "" || CheckViewerPath(viewerPath) != nil {
		return "", false
	}
	u, err := url.Parse(linkPath)
	if err != nil || (u.Path != "" && u.Path != "/") {
		return "", false
	}
	q := u.Query()
	if q.Get("t") == "" || q.Get("phone") == "" {
		return "", false
	}
	return viewerPath + "/?" + u.RawQuery, true
}

type viewer struct {
	path      string
	timeout   time.Duration
	target    *url.URL
	ancestors []string
	files     map[string]viewerFile
	hc        *http.Client
	log       *slog.Logger
}

type viewerFile struct {
	body  []byte
	ctype string
	etag  string
}

func newViewer(target *url.URL, ancestors []string, v Viewer, l *slog.Logger) (*viewer, error) {
	if err := CheckViewerPath(v.Path); err != nil {
		return nil, err
	}
	if v.Timeout <= 0 {
		v.Timeout = DefaultViewerTimeout
	}
	vw := &viewer{path: v.Path, timeout: v.Timeout, target: target, ancestors: ancestors, files: map[string]viewerFile{},
		hc: &http.Client{Timeout: v.Timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, log: l}
	for name, ctype := range map[string]string{"index.html": "text/html; charset=utf-8", "notice.html": "text/html; charset=utf-8",
		"viewer.css": "text/css; charset=utf-8", "viewer.js": "text/javascript; charset=utf-8"} {
		b, err := viewerFS.ReadFile("viewer/" + name)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(b)
		vw.files[name] = viewerFile{body: b, ctype: ctype, etag: `"` + hex.EncodeToString(sum[:8]) + `"`}
	}
	return vw, nil
}

// owns: the request is for the viewer, never for the device server (whatever follows the path).
func (v *viewer) owns(p string) bool { return p == v.path || strings.HasPrefix(p, v.path+"/") }

func (v *viewer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	v.headers(w.Header())
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "the viewer only answers GET", http.StatusMethodNotAllowed)
		return
	}
	// Only these exact addresses exist: nothing under the viewer's path reaches the device server or a file by name.
	switch strings.TrimPrefix(r.URL.Path, v.path) {
	case "": // the page's own files are named relative to "<path>/"
		to := v.path + "/"
		if r.URL.RawQuery != "" {
			to += "?" + r.URL.RawQuery
		}
		w.Header().Set("Location", to)
		w.WriteHeader(http.StatusTemporaryRedirect)
	case "/":
		v.page(w, r)
	case "/viewer.css":
		v.file(w, r, "viewer.css", http.StatusOK, "no-cache")
	case "/viewer.js":
		v.file(w, r, "viewer.js", http.StatusOK, "no-cache")
	default:
		http.Error(w, "not found", http.StatusNotFound)
	}
}

// page serves the viewer for a link the device server still accepts; anything else gets a notice instead of a screen.
func (v *viewer) page(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("t") == "" || q.Get("phone") == "" {
		v.notice(w, r, http.StatusForbidden, "This address needs a link", "Open the simulator from the panel.")
		return
	}
	switch err := v.check(r.Context(), q.Get("t")); {
	case err == nil:
		v.file(w, r, "index.html", http.StatusOK, "no-store")
	case errors.Is(err, errLinkRefused):
		v.notice(w, r, http.StatusForbidden, "This link has expired", "Open the simulator again from the panel.")
	default:
		v.log.Warn("the device server did not confirm a viewer link", "event", "relay.viewer.check", "err", err.Error())
		v.notice(w, r, http.StatusBadGateway, "The device server does not answer", "Try again in a moment.")
	}
}

var errLinkRefused = errors.New("the device server refuses this link")

// check asks the device server whether it still accepts the link's token (the token goes in a header, not in a URL).
func (v *viewer) check(ctx context.Context, token string) error {
	ctx, cancel := context.WithTimeout(ctx, v.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(v.target.String(), "/")+"/api/me", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := v.hc.Do(req)
	if err != nil {
		// never the request's URL or header in a log line
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("asking the device server: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	switch {
	case resp.StatusCode == http.StatusOK:
		return nil
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return errLinkRefused
	}
	return fmt.Errorf("the device server answered %d", resp.StatusCode)
}

func (v *viewer) notice(w http.ResponseWriter, r *http.Request, status int, title, text string) {
	f := v.files["notice.html"]
	body := strings.NewReplacer("{{title}}", html.EscapeString(title), "{{text}}", html.EscapeString(text)).Replace(string(f.body))
	w.Header().Set("Content-Type", f.ctype)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = io.WriteString(w, body)
	}
}

func (v *viewer) file(w http.ResponseWriter, r *http.Request, name string, status int, cache string) {
	f := v.files[name]
	h := w.Header()
	h.Set("Content-Type", f.ctype)
	h.Set("Cache-Control", cache)
	if cache != "no-store" {
		h.Set("ETag", f.etag)
		if r.Header.Get("If-None-Match") == f.etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write(f.body)
	}
}

// headers: the page runs only its own files and x86sim's engine from this origin, talks only to this origin, and
// can be framed only by the panel. No referrer: the link's token is in the address.
func (v *viewer) headers(h http.Header) {
	fa := "frame-ancestors 'none'"
	if len(v.ancestors) > 0 {
		fa = "frame-ancestors " + strings.Join(v.ancestors, " ")
	}
	h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' blob: data:; media-src 'self' blob:; connect-src 'self' ws: wss:; "+
		"style-src 'self'; script-src 'self'; worker-src 'self' blob:; "+fa+"; base-uri 'none'; form-action 'none'")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
}
