package panel

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/graftdeck/graftdeck/internal/admin"
	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/projects"
	"github.com/graftdeck/graftdeck/internal/session"
	"github.com/graftdeck/graftdeck/internal/store"
)

var caps = admin.Caps

func (s *Server) sessions(w http.ResponseWriter, r *http.Request) {
	all, err := s.Manager.Store.List(r.URL.Query().Get("live") == "1")
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, s.visibleSessions(r, all))
}

// visibleSessions keeps the sessions of the caller's organization (an instance admin's list too: they open another
// organization's sessions by switching into it), each with whether the caller may drive it.
func (s *Server) visibleSessions(r *http.Request, all []*store.Session) []map[string]any {
	p := principalOf(r)
	out := []map[string]any{}
	for _, x := range all {
		org := s.sessionOrg(x.Org)
		if org != "" && org != p.Org || !p.CanSession(org, x.Owner, false) {
			continue
		}
		b, _ := json.Marshal(x)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		m["can_drive"] = p.CanSession(org, x.Owner, true)
		m["mine"] = x.Owner != "" && x.Owner == p.Subject()
		if x.State == store.Preparing || x.State == store.Ready { // a card shows the step a live session is on
			m["progress"] = s.sessionProgress(r.Context(), x)
		}
		out = append(out, m)
	}
	return out
}

// projectPath resolves a project the page names: a folder under projects (by name or absolute path inside it).
func (s *Server) projectPath(p string) (string, error) {
	return projects.ServerPath(s.ProjectsDir, p)
}

func (s *Server) createSession(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Backend string `json:"backend"`
		Device  string `json:"device"`
		Runtime string `json:"runtime"`
		State   string `json:"state"`
		Pool    *bool  `json:"pool"`
		Ready   bool   `json:"ready"`
		projects.Source
		Run    bool   `json:"run"` // build and run the project once the device is up
		Scheme string `json:"scheme"`
	}
	if err := decode(r, &req); err != nil {
		badRequest(w, "body: "+err.Error())
		return
	}
	who := actor(r)
	target := backend.Target{Device: req.Device, Runtime: req.Runtime, NoPool: req.Pool != nil && !*req.Pool}
	if ((req.Ready || target.NoPool) && req.State != "") || (req.Ready && target.NoPool) {
		badRequest(w, "choose either a ready device, a saved state, or a device of its own")
		return
	}
	if req.Ready || target.NoPool {
		b, err := s.Manager.Backend(req.Backend)
		if err != nil {
			badRequest(w, err.Error())
			return
		}
		if target.NoPool && b.Name() != "x86sim" {
			badRequest(w, "a device of its own is available on x86sim")
			return
		}
		if req.Ready {
			p, ok := b.(backend.Pooler)
			if !ok {
				writeError(w, http.StatusConflict, "This engine has no ready devices.")
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), s.poolTimeout())
			pool, err := p.PoolStatus(ctx)
			timedOut := ctx.Err() != nil
			cancel()
			if err != nil || timedOut || pool.Size < 1 || pool.Ready < 1 || pool.Model == "" {
				writeError(w, http.StatusConflict, "No ready device is available. Refresh Devices to try again.")
				return
			}
			target.Device, target.Runtime = pool.Model, pool.Runtime
		}
	}
	resolve := func(reserve func() error) (string, *projects.Unpacked, error) {
		return s.Uploads.ResolveForSession(r.Context(), s.CheckoutsDir, who.Org, req.Source, s.projectPath, reserve)
	}
	var sess *store.Session
	var built *projects.Unpacked
	var err error
	if req.State != "" {
		sess, built, err = s.Manager.PrepareSavedSource(who, req.Backend, target, req.State, resolve, req.Source)
	} else {
		if target.Device == "" {
			target.Device = s.Manager.DeviceDefault(req.Backend, s.DefaultDev)
		}
		sess, built, err = s.Manager.PrepareSource(who, req.Backend, target, resolve, req.Source)
	}
	if err != nil {
		var admission session.AdmissionError
		var limit store.LimitError
		var stopping store.HostedStoppingError
		switch {
		case errors.Is(err, backend.ErrSavedStateNotFound):
			fail(w, err)
		case errors.As(err, &limit), errors.As(err, &stopping):
			writeError(w, http.StatusConflict, err.Error())
		case errors.As(err, &admission):
			s.log.Error("session admission failed", "event", "session.admission", "err", err.Error())
			msg := "cannot verify or save session records, contact the installation administrator"
			if principalOf(r).InstanceAdmin {
				msg = err.Error()
			}
			writeError(w, http.StatusInternalServerError, msg)
		case strings.Contains(err.Error(), "limit"):
			writeError(w, http.StatusConflict, err.Error())
		default:
			badRequest(w, err.Error())
		}
		return
	}
	if r.Context().Err() != nil {
		built.RemoveCheckout()
		_ = s.Manager.Down(context.WithoutCancel(r.Context()), who, sess.ID, "open caller disconnected")
		return
	}
	title := fmt.Sprintf("Open %s on %s", sess.Device, sess.Backend)
	project := sess.Project
	if req.Run && project != "" { // its build, install and launch are expected from the start (the steps a person sees)
		_ = s.Manager.SetStat(sess.ID, session.StatAutoRun, true)
	}
	// what the session runs, as a person named it (an upload unpacks into "src")
	src := ""
	switch {
	case req.Upload != "":
		if u, _, err := s.Uploads.Status(principalOf(r).Org, req.Upload); err == nil {
			src = u.Name
		}
	case req.Git != "":
		src = projects.RepoName(req.Git)
	}
	if src != "" {
		_ = s.Manager.SetStat(sess.ID, "source", src)
	}
	jb := s.jobs.start("up", sess.ID, title, 2*time.Hour, func(ctx context.Context, jb *job) (any, error) {
		x, err := s.Manager.Start(ctx, who, sess.ID)
		if err != nil {
			built.RemoveCheckout()
			return x, err
		}
		if !req.Run || project == "" {
			return x, err
		}
		return s.Manager.Run(ctx, who, sess.ID, req.Scheme, nil)
	})
	writeJSONStatus(w, http.StatusAccepted, jb)
}

func nameOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

var fileKinds = []string{"logs", "screenshots", "recordings", "terminal"}

func (s *Server) session(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	x, err := s.Manager.Store.Get(id)
	if err != nil {
		fail(w, err)
		return
	}
	dir := s.Manager.Store.Dir(id)
	files := map[string][]map[string]any{}
	for _, kind := range fileKinds {
		ents, _ := os.ReadDir(filepath.Join(dir, kind))
		out := []map[string]any{} // an empty folder is [] in JSON, not null (the page reads .length)
		for _, e := range ents {
			if fi, err := e.Info(); err == nil && !e.IsDir() {
				out = append(out, map[string]any{"name": e.Name(), "bytes": fi.Size(), "time": fi.ModTime().UTC()})
			}
		}
		sort.Slice(out, func(i, j int) bool { return out[i]["name"].(string) > out[j]["name"].(string) })
		files[kind] = out
	}
	p := principalOf(r)
	org := s.sessionOrg(x.Org)
	resp := map[string]any{"session": x, "files": files, "jobs": s.jobs.snapshot(id), "caps": map[string]bool{},
		"can_drive": p.CanSession(org, x.Owner, true), "mine": x.Owner != "" && x.Owner == p.Subject()}
	x.Control = x.Held(time.Now()) // an expired hold is none
	resp["control_mine"] = x.Control != nil && x.Control.By == p.Subject()
	if b, err := s.Manager.Backend(x.Backend); err == nil {
		resp["caps"] = caps(b)
	}
	if p := s.Manager.SessionPreparing(r.Context(), x); p != nil {
		resp["preparing"] = p
	}
	resp["progress"] = s.sessionProgress(r.Context(), x)
	writeJSON(w, resp)
}

// events returns the session's events.jsonl as a JSON array; with ?follow=1 it streams new lines (SSE).
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	p := filepath.Join(s.Manager.Store.Dir(r.PathValue("id")), "events.jsonl")
	f, err := os.Open(p)
	if err != nil {
		fail(w, err)
		return
	}
	defer f.Close()
	if r.URL.Query().Get("follow") != "1" {
		out := []json.RawMessage{}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			if json.Valid(sc.Bytes()) {
				out = append(out, append(json.RawMessage(nil), sc.Bytes()...))
			}
		}
		writeJSON(w, out)
		return
	}
	ctx, cancel := s.streamContext(r)
	defer cancel()
	sse(w)
	fl, _ := w.(http.Flusher)
	rd := bufio.NewReader(f)
	for {
		if ctx.Err() != nil {
			return
		}
		line, err := rd.ReadBytes('\n')
		if len(line) > 0 {
			_, _ = w.Write([]byte("data: " + strings.TrimSpace(string(line)) + "\n\n"))
			if fl != nil {
				fl.Flush()
			}
		}
		if errors.Is(err, io.EOF) {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
		} else if err != nil {
			return
		}
	}
}

func sse(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
}

func (s *Server) timeline(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	tl, err := s.Manager.Timeline(ctx, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, tl)
}

func (s *Server) file(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	ok := false
	for _, k := range fileKinds {
		ok = ok || k == kind
	}
	if !ok {
		http.Error(w, "no such kind", http.StatusNotFound)
		return
	}
	name := filepath.Base(r.PathValue("name"))
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", "attachment; filename="+strconv.Quote(name))
	}
	typ := "text/plain; charset=utf-8"
	if kind == "screenshots" {
		switch strings.ToLower(filepath.Ext(name)) {
		case ".png":
			typ = "image/png"
		case ".jpg", ".jpeg":
			typ = "image/jpeg"
		}
	} else if kind == "recordings" && strings.EqualFold(filepath.Ext(name), ".mp4") {
		typ = "video/mp4"
	}
	w.Header().Set("Content-Type", typ)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeFile(w, r, filepath.Join(s.Manager.Store.Dir(r.PathValue("id")), kind, name))
}

func (s *Server) run(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Scheme string `json:"scheme"`
	}
	if err := decode(r, &req); err != nil {
		badRequest(w, "body: "+err.Error())
		return
	}
	who := actor(r)
	jb := s.jobs.start("run", id, "Build and run", 2*time.Hour, func(ctx context.Context, _ *job) (any, error) {
		return s.Manager.Run(ctx, who, id, req.Scheme, nil)
	})
	writeJSONStatus(w, http.StatusAccepted, jb)
}

func (s *Server) screenshot(w http.ResponseWriter, r *http.Request) {
	p, err := s.Manager.Screenshot(r.Context(), actor(r), r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, map[string]string{"file": filepath.Base(p)})
}

// takeOver gives the device to the signed-in person; handBack lets agents act on it again.
func (s *Server) takeOver(w http.ResponseWriter, r *http.Request) {
	s.control(w, r, s.Manager.TakeOver)
}
func (s *Server) handBack(w http.ResponseWriter, r *http.Request) {
	s.control(w, r, s.Manager.HandBack)
}

func (s *Server) control(w http.ResponseWriter, r *http.Request, do func(context.Context, store.Actor, string) (*store.Session, error)) {
	x, err := do(r.Context(), actor(r), r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, map[string]any{"control": x.Held(time.Now())})
}

func (s *Server) down(w http.ResponseWriter, r *http.Request) {
	id, who := r.PathValue("id"), actor(r)
	jb := s.jobs.start("down", id, "Close the session", 15*time.Minute, func(ctx context.Context, _ *job) (any, error) {
		return nil, s.Manager.Down(ctx, who, id, "closed from the panel by "+who.Name)
	})
	writeJSONStatus(w, http.StatusAccepted, jb)
}

func (s *Server) live(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	// drivers get touch and keys; whoever may only watch gets a watch-only link
	p := principalOf(r)
	x, err := s.Manager.Store.Get(r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	b, err := s.Manager.Backend(x.Backend)
	if err != nil {
		fail(w, err)
		return
	}
	local, native := b.(backend.SessionLiveRelay)
	base := s.deviceBase(r)
	if native {
		base = cmp.Or(local.LiveRelayBase(), s.base(r))
	} else if base == "" {
		fail(w, backend.ErrUnsupported{Backend: "panel", Op: "show a live screen", Why: "panel.device_listen is not set (the relay to the device UI)"})
		return
	}
	share := r.URL.Query().Get("role") == "view"
	control := !share && p.CanSession(s.sessionOrg(x.Org), x.Owner, true)
	query := r.URL.Query()
	renew, retire := query.Get("renew"), query.Get("retire")
	// one set of links per browser sign-in: the same account watching in two browsers does not cut the other off
	viewer := p.Subject()
	if c, err := r.Cookie(s.cookieFor(r)); err == nil && c.Value != "" {
		viewer = session.ViewerIn(viewer, c.Value)
	}
	if renew != "" && renew != "a" && renew != "b" || retire != "" && retire != "a" && retire != "b" ||
		share && (renew != "" || retire != "") || renew != "" && retire != "" {
		badRequest(w, "invalid live frame request")
		return
	}
	if retire != "" {
		if err := s.Manager.RetireFrame(ctx, x.ID, viewer, retire); err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
		return
	}
	var l backend.LiveLink
	if renew != "" {
		l, err = s.Manager.PanelFrame(ctx, actor(r), x.ID, viewer, control, renew)
	} else {
		l, err = s.Manager.PanelLink(ctx, actor(r), x.ID, viewer, control, share)
	}
	if err != nil {
		fail(w, err)
		return
	}
	// A demotion can race the engine request.
	current, _, authErr := s.resolve(r)
	if authErr != nil || current.Subject() != p.Subject() || !current.CanSession(s.sessionOrg(x.Org), x.Owner, control) || !current.Role.AtLeast(p.Role) {
		if p.User != nil {
			s.revokeViewer(r, s.sessionOrg(x.Org), p.User.ID)
		}
		writeError(w, http.StatusForbidden, "screen access changed")
		return
	}
	var u string
	if native {
		u, err = backend.RelayURL(base, l.Path)
	} else {
		u, err = s.viewerURL(base, l.Path)
	}
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, map[string]any{"url": u, "expires": l.Expires, "ttl_seconds": time.Until(l.Expires).Seconds(),
		"viewer": native || s.deviceViewerLink(l.Path) != l.Path, "control": control})
}

func (s *Server) apps(w http.ResponseWriter, r *http.Request) {
	apps, err := s.Manager.Apps(r.Context(), r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	if apps == nil {
		apps = []backend.App{}
	}
	writeJSON(w, apps)
}

func (s *Server) appAction(w http.ResponseWriter, r *http.Request) {
	if err := s.Manager.AppAction(r.Context(), actor(r), r.PathValue("id"), r.PathValue("action"), r.PathValue("bundle")); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, map[string]string{"ok": r.PathValue("action")})
}

// sseLines turns written bytes into one SSE message per line, flushed at once.
type sseLines struct {
	mu          sync.Mutex
	w           http.ResponseWriter
	buf         bytes.Buffer
	controller  *http.ResponseController
	timeout     time.Duration
	deadlines   sync.Mutex
	interrupted bool
}

// Interrupt must be able to run while Write holds mu. Serialize only
// deadline changes so a new write cannot undo a concurrent cancellation.
func (x *sseLines) Interrupt() {
	x.deadlines.Lock()
	defer x.deadlines.Unlock()
	x.interrupted = true
	_ = x.controller.SetWriteDeadline(time.Now())
}

func (x *sseLines) deadline(until time.Time) error {
	x.deadlines.Lock()
	defer x.deadlines.Unlock()
	if x.interrupted {
		return context.Canceled
	}
	err := x.controller.SetWriteDeadline(until)
	if errors.Is(err, http.ErrNotSupported) {
		return nil
	}
	return err
}

func (x *sseLines) send(data []byte) error {
	if err := x.deadline(time.Now().Add(x.timeout)); err != nil {
		return err
	}
	if _, err := x.w.Write(data); err != nil {
		return err
	}
	return nil
}

func (x *sseLines) flush() error {
	if err := x.deadline(time.Now().Add(x.timeout)); err != nil {
		return err
	}
	if err := x.controller.Flush(); err != nil {
		return err
	}
	return x.deadline(time.Time{})
}

func (x *sseLines) Write(p []byte) (int, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.buf.Write(p)
	for {
		i := bytes.IndexByte(x.buf.Bytes(), '\n')
		if i < 0 {
			break
		}
		line := strings.TrimRight(string(x.buf.Next(i+1)), "\r\n")
		b, _ := json.Marshal(line)
		if err := x.send([]byte("data: " + string(b) + "\n\n")); err != nil {
			return 0, err
		}
	}
	return len(p), x.flush()
}

// appLog streams the app's log as server-sent events, one JSON string per line; "event: end" closes it.
func (s *Server) appLog(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	lines, _ := strconv.Atoi(q.Get("lines"))
	if lines <= 0 || lines > 5000 {
		lines = 300
	}
	bundle := q.Get("bundle")
	foreground := bundle == "" && q.Get("foreground") == "1"
	if bundle == "" && !foreground {
		badRequest(w, "bundle (or foreground=1) is required")
		return
	}
	sse(w)
	timeout := s.StreamRecheck
	if timeout <= 0 {
		timeout = config.Dur(config.DefaultStreamRecheck)
	}
	// statusWriter's Flush method hides the underlying connection error.
	base := w
	if wrapped, ok := w.(*statusWriter); ok {
		base = wrapped.Unwrap()
	}
	out := &sseLines{w: w, controller: http.NewResponseController(base), timeout: timeout}
	ctx, cancel := s.streamContext(r)
	defer cancel()
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { out.Interrupt(); close(done) })
	defer func() {
		if !stop() {
			<-done
		}
	}()
	var err error
	if foreground {
		// whichever app is in front, followed until the client goes; each switch is a line of its own
		err = s.Manager.FollowForeground(ctx, r.PathValue("id"), lines, out)
	} else {
		err = s.Manager.AppLog(ctx, r.PathValue("id"), bundle, lines, q.Get("follow") == "1", out)
	}
	msg := "end"
	if err != nil {
		msg = err.Error()
	}
	b, _ := json.Marshal(msg)
	if err := out.send(fmt.Appendf(nil, "event: end\ndata: %s\n\n", b)); err == nil {
		_ = out.flush()
	}
}

// foregroundApp answers which app is in front on the session's device: {app: {id, pid, name}}, id empty on the home
// screen.
func (s *Server) foregroundApp(w http.ResponseWriter, r *http.Request) {
	app, err := s.Manager.ForegroundApp(r.Context(), r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, map[string]any{"app": app})
}

func (s *Server) record(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	switch r.PathValue("what") {
	case "start":
		var req struct {
			MaxSecs int `json:"max_secs"`
		}
		_ = decode(r, &req)
		if req.MaxSecs <= 0 || req.MaxSecs > 300 {
			req.MaxSecs = 300
		}
		if err := s.Manager.RecordStart(r.Context(), actor(r), id, req.MaxSecs); err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, map[string]string{"ok": "recording"})
	case "stop":
		p, err := s.Manager.RecordStop(r.Context(), actor(r), id)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, map[string]string{"file": filepath.Base(p)})
	default:
		http.Error(w, "start or stop", http.StatusNotFound)
	}
}

// exec runs one shell command in the session's backend (panel.allow_exec, off by default); the command and its exit
// code are recorded in the session's timeline.
func (s *Server) exec(w http.ResponseWriter, r *http.Request) {
	if !principalOf(r).InstanceAdmin {
		writeError(w, http.StatusForbidden, "the command box is for the installation's admins")
		return
	}
	if !s.AllowExec {
		http.Error(w, `{"error":"the command box is off (panel.allow_exec)"}`, http.StatusForbidden)
		return
	}
	var req struct {
		Cmd string `json:"cmd"`
	}
	if err := decode(r, &req); err != nil || strings.TrimSpace(req.Cmd) == "" {
		badRequest(w, "cmd is required")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	var buf bytes.Buffer
	code, err := s.Manager.Exec(ctx, actor(r), r.PathValue("id"), req.Cmd, &limitWriter{w: &buf, n: 1 << 20})
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, map[string]any{"exit": code, "output": buf.String()})
}

type limitWriter struct {
	w io.Writer
	n int
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if l.n <= 0 {
		return len(p), nil
	}
	if len(p) > l.n {
		l.w.Write(p[:l.n])
		l.n = 0
		return len(p), nil
	}
	l.n -= len(p)
	return l.w.Write(p)
}
