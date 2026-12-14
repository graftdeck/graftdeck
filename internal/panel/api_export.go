package panel

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/graftdeck/graftdeck/internal/redact"
	"github.com/graftdeck/graftdeck/internal/session"
	"github.com/graftdeck/graftdeck/internal/store"
)

// Exports: one device session's activity and logs as a zip (for anyone who may see the session) and Graftdeck's own
// log as gzipped JSON lines (for the installation's admins), to share when something goes wrong. Every text that
// leaves passes through internal/redact first. Pictures and videos stay out: they are big and can show private screens.

var (
	exportMaxBytes int64 = 256 << 20       // what one export reads at most; past it the oldest log files are left out
	exportTimeout        = 3 * time.Minute // how long one export may take; past it the archive ends with what it has
	exportTimeline       = 20 * time.Second
)

// ownLog is Graftdeck's own log file in its logs folder; rotation keeps older copies as ownLog.1 (newest) to .N.
const ownLog = "graftdeck.jsonl"

// exportFile is one file an export reads: in the archive as name.
type exportFile struct {
	name string // in the archive (session export) or the file's base name (Graftdeck's log)
	path string // on disk
	size int64
	mod  time.Time
	why  string // why it was left out
}

// masker masks an export: the pattern rules, the setup key, and the stored secrets of org ("": of every organization).
func (s *Server) masker(w http.ResponseWriter, org string) *redact.Masker {
	literals, err := s.secretLiterals(org)
	if err != nil {
		s.log.Warn("export refused because secrets could not be loaded for masking", "event", "export.vault", "err", err.Error())
		writeError(w, http.StatusServiceUnavailable, "Export unavailable: Graftdeck could not load the secrets vault for masking")
		return nil
	}
	home, _ := os.UserHomeDir()
	return redact.New(append([]string{s.SetupKey}, literals...)...).WithHomeDir(home)
}

// ownLogFiles lists Graftdeck's log files oldest first, leaving out those last written before since (they hold only
// older lines).
func (s *Server) ownLogFiles(since time.Time) []exportFile {
	ents, _ := os.ReadDir(s.LogsDir)
	var out []exportFile
	rank := map[string]int{}
	for _, e := range ents {
		n := e.Name()
		k := 0
		if n != ownLog {
			suffix, ok := strings.CutPrefix(n, ownLog+".")
			v, err := strconv.Atoi(suffix)
			if !ok || err != nil || v <= 0 || strconv.Itoa(v) != suffix {
				continue
			}
			k = v
		}
		fi, err := e.Info()
		if err != nil || !e.Type().IsRegular() || !since.IsZero() && fi.ModTime().Before(since) {
			continue
		}
		rank[n] = k
		out = append(out, exportFile{name: n, path: filepath.Join(s.LogsDir, n), size: fi.Size(), mod: fi.ModTime()})
	}
	sort.Slice(out, func(i, j int) bool { // .3, .2, .1, then the file being written
		a, b := rank[out[i].name], rank[out[j].name]
		if a == 0 || b == 0 {
			return b == 0 && a != 0
		}
		return a > b
	})
	return out
}

// capFiles keeps the newest files whose sizes fit in budget and returns the rest as left out.
func capFiles(files []exportFile, budget int64) (keep map[string]bool, left []exportFile) {
	byAge := append([]exportFile(nil), files...)
	sort.SliceStable(byAge, func(i, j int) bool { return byAge[i].mod.After(byAge[j].mod) })
	keep = map[string]bool{}
	for _, f := range byAge {
		if f.size <= budget {
			budget -= f.size
			keep[f.path] = true
			continue
		}
		f.why = fmt.Sprintf("over the %s an export reads (the oldest files go first)", sizeText(exportMaxBytes))
		left = append(left, f)
	}
	return keep, left
}

// ---------- one session ----------

// sessionExport is what a session's archive holds, decided before anything is written.
type sessionExport struct {
	events exportFile   // events.jsonl
	files  []exportFile // logs/<kind>/... in archive order
	own    []exportFile // Graftdeck's log files to take this session's lines from, oldest first
	media  []exportFile // screenshots and recordings: named in README.txt only
	left   []exportFile // left out: over the cap, or not text
}

func (s *Server) planSessionExport(x *store.Session) (*sessionExport, error) {
	dir := s.Manager.Store.Dir(x.ID)
	p := &sessionExport{events: exportFile{name: "activity.jsonl", path: filepath.Join(dir, "events.jsonl")}}
	if fi, err := os.Lstat(p.events.path); err == nil && fi.Mode().IsRegular() {
		p.events.size, p.events.mod = fi.Size(), fi.ModTime()
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	add := func(list *[]exportFile, name, path string, e fs.DirEntry) {
		if fi, err := e.Info(); err == nil && e.Type().IsRegular() {
			*list = append(*list, exportFile{name: name, path: path, size: fi.Size(), mod: fi.ModTime()})
		}
	}
	var files []exportFile
	for _, kind := range []string{"logs", "terminal", "screenshots", "recordings"} {
		ents, _ := os.ReadDir(filepath.Join(dir, kind))
		for _, e := range ents {
			list, name := &files, kind+"/"+e.Name()
			if kind == "screenshots" || kind == "recordings" {
				list, name = &p.media, kind+"/"+e.Name()
			}
			add(list, name, filepath.Join(dir, kind, e.Name()), e)
		}
	}
	// test results as the file API serves them (session.Manager.TestArtifact): junit.xml and summary.json per run;
	// the run's screenshots are pictures
	runs, _ := os.ReadDir(filepath.Join(dir, "tests"))
	for _, run := range runs {
		if !run.IsDir() || !strings.HasPrefix(run.Name(), "test-") || !store.ValidID(run.Name()) {
			continue
		}
		ents, _ := os.ReadDir(filepath.Join(dir, "tests", run.Name()))
		for _, e := range ents {
			name, path := "tests/"+run.Name()+"/"+e.Name(), filepath.Join(dir, "tests", run.Name(), e.Name())
			switch {
			case e.Name() == "junit.xml" || e.Name() == "summary.json":
				add(&files, name, path, e)
			case strings.HasPrefix(e.Name(), "screenshot-"):
				add(&p.media, name, path, e)
			}
		}
	}
	var text []exportFile
	for _, f := range files {
		if isText(f.path) {
			text = append(text, f)
			continue
		}
		f.why = "not a text file"
		p.left = append(p.left, f)
	}
	since := x.Created.Add(-time.Minute)
	own := s.ownLogFiles(since)
	keep, left := capFiles(append(append([]exportFile(nil), text...), own...), exportMaxBytes-p.events.size)
	p.left = append(p.left, left...)
	for _, f := range text {
		if keep[f.path] {
			p.files = append(p.files, f)
		}
	}
	for _, f := range own {
		if keep[f.path] {
			p.own = append(p.own, f)
		}
	}
	sort.SliceStable(p.files, func(i, j int) bool { return p.files[i].name < p.files[j].name })
	sort.SliceStable(p.media, func(i, j int) bool { return p.media[i].name < p.media[j].name })
	return p, nil
}

// isText: no NUL byte in the file's first 8 KB.
func isText(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	buf := make([]byte, 8<<10)
	n, _ := io.ReadFull(f, buf)
	return bytes.IndexByte(buf[:n], 0) < 0
}

// exportSession streams GET /api/sessions/{id}/export: a zip a stranger can read, README.txt first.
func (s *Server) exportSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	x, err := s.Manager.Store.Get(id)
	if err != nil {
		fail(w, err)
		return
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), exportTimeout)
	defer cancel()
	if x.State == store.Ready {
		s.Manager.SaveAppLogs(ctx, actor(r), id, "export")
	}
	plan, err := s.planSessionExport(x)
	if err != nil {
		fail(w, err)
		return
	}
	tctx, tcancel := context.WithTimeout(ctx, exportTimeline) // the engine's audit of agent calls can be slow
	timeline, tlErr := s.Manager.Timeline(tctx, id)
	tcancel()
	mask := s.masker(w, s.secretsOrg(x.Org))
	if mask == nil {
		return
	}

	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="graftdeck-`+id+`.zip"`)
	w.Header().Set("Cache-Control", "no-store")
	defer exportDeadline(w)()
	zw := zip.NewWriter(w)
	now := time.Now().UTC()
	entry := func(name string, mod time.Time) (io.Writer, error) {
		return zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: mod})
	}
	var read int64
	var stopped []string // what the time limit left out
	write := func(name string, mod time.Time, src io.Reader, keep func([]byte) bool) error {
		if ctx.Err() != nil {
			stopped = append(stopped, name)
			return nil
		}
		zf, err := entry(name, mod)
		if err != nil {
			return err
		}
		n, err := mask.CopyLines(ctx, zf, src, keep)
		read += n
		if errors.Is(err, context.DeadlineExceeded) && r.Context().Err() == nil {
			stopped = append(stopped, name+" (from byte "+strconv.FormatInt(n, 10)+")")
			return nil
		}
		return err
	}
	copyFile := func(name string, f exportFile, keep func([]byte) bool) error {
		h, err := os.Open(f.path)
		if errors.Is(err, fs.ErrNotExist) { // no events yet, or removed meanwhile
			return write(name, f.mod, strings.NewReader(""), keep)
		}
		if err != nil {
			return err
		}
		defer h.Close()
		return write(name, f.mod, io.LimitReader(h, f.size), keep) // what was added since planning stays out
	}
	mine := []byte(`"` + id + `"`)
	err = func() error {
		readme := s.exportReadme(x, plan, timeline, tlErr, now, mask)
		zf, err := entry("README.txt", now)
		if err == nil {
			_, err = zf.Write(readme)
		}
		if err != nil {
			return err
		}
		if err := write("activity.txt", now, bytes.NewReader(activityText(x, timeline, tlErr, mask)), nil); err != nil {
			return err
		}
		if err := copyFile("activity.jsonl", plan.events, nil); err != nil {
			return err
		}
		for _, f := range plan.files {
			if err := copyFile(f.name, f, nil); err != nil {
				return err
			}
		}
		// this session's lines of Graftdeck's own log, oldest file first, in one file
		var parts []io.Reader
		var closers []io.Closer
		defer func() {
			for _, c := range closers {
				c.Close()
			}
		}()
		for _, f := range plan.own {
			if h, err := os.Open(f.path); err == nil {
				parts, closers = append(parts, io.LimitReader(h, f.size), strings.NewReader("\n")), append(closers, h)
			}
		}
		if err := write("graftdeck.jsonl", now, io.MultiReader(parts...), func(l []byte) bool {
			if !bytes.Contains(l, mine) {
				return false
			}
			var v struct {
				Session string `json:"session_id"`
			}
			return json.Unmarshal(l, &v) == nil && v.Session == id
		}); err != nil {
			return err
		}
		if len(stopped) > 0 {
			zf, err := entry("INCOMPLETE.txt", now)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(zf, "The export reached its time limit (%s). The entries below are missing in full or in part.\n  %s\n",
				exportTimeout, mask.String(strings.Join(stopped, "\n  ")))
			return err
		}
		return nil
	}()
	if err == nil {
		err = zw.Close()
	}
	who := actor(r)
	attrs := []any{"event", "session.export", "session_id", id, "actor", who.Kind + ":" + who.Name, "files", 3 + len(plan.files),
		"left_out", len(plan.left), "bytes_read", read, "stopped", len(stopped) > 0, "duration_ms", time.Since(start).Milliseconds()}
	if err != nil {
		s.log.Warn("session export broke off", append(attrs, "err", err.Error())...)
		return
	}
	s.log.Info("session exported", attrs...)
}

// projectKind says where a session's project came from, without its path or a repository's address (which can carry
// credentials): upload, git or folder, and the name a person gave it.
func (s *Server) projectKind(x *store.Session) string {
	if x.Project == "" {
		return "none"
	}
	inside := func(root, p string) bool {
		rel, err := filepath.Rel(root, p)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}
	resolved := func(p string) string { // /var/folders is /private/var/folders on macOS
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return r
		}
		return p
	}
	under := func(root string) bool {
		return root != "" && (inside(root, x.Project) || inside(resolved(root), resolved(x.Project)))
	}
	name, _ := x.Stats["source"].(string)
	kind := "folder"
	switch {
	case s.Uploads != nil && under(s.Uploads.Root):
		kind = "upload"
		if _, built := x.Stats[session.StatPrebuiltApp]; built {
			kind = "upload of a built app"
		}
	case under(s.CheckoutsDir):
		kind = "git repository"
	default:
		name = filepath.Base(x.Project)
	}
	if name != "" {
		kind += " (" + name + ")"
	}
	return kind
}

func utc(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05 UTC") }

func sizeText(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", n)
}

func msText(ms int64) string {
	switch {
	case ms < 1000:
		return fmt.Sprintf("%d ms", ms)
	case ms < 90000:
		return fmt.Sprintf("%.1f s", float64(ms)/1000)
	}
	return fmt.Sprintf("%.1f min", float64(ms)/60000)
}

func field(f map[string]any, k string) string {
	v, ok := f[k]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

// oneLine keeps a value on its line, at most about n bytes (cut between characters). Mask before cutting: a secret cut
// in two is no longer recognised.
func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		for n > 0 && !utf8.RuneStart(s[n]) {
			n--
		}
		s = s[:n] + " …"
	}
	return s
}

// exportDeadline bounds the writing of an export's answer, so a client that stops reading cannot hold it forever (the
// panel's server has no write timeout); the returned func lifts it for the connection's next request.
func exportDeadline(w http.ResponseWriter) func() {
	rc := http.NewResponseController(w)
	if err := rc.SetWriteDeadline(time.Now().Add(exportTimeout + 30*time.Second)); err != nil {
		return func() {}
	}
	return func() { _ = rc.SetWriteDeadline(time.Time{}) }
}

// entryDetail is an activity row's why: the first error line first, then the error unless it repeats it, the reason.
func entryDetail(f map[string]any) string {
	first, err := field(f, "first_error"), field(f, "err")
	if first != "" && strings.Contains(err, first) {
		err = ""
	}
	var out []string
	for _, v := range []string{first, err, field(f, "reason")} {
		if v != "" {
			out = append(out, v)
		}
	}
	return strings.Join(out, " · ")
}

func entryResult(e session.Entry) string {
	switch {
	case e.OK != nil && *e.OK:
		return "ok"
	case e.OK != nil, e.Level == "ERROR":
		return "failed"
	}
	return "-"
}

// activityText is the session's timeline as lines a person reads: time, event, ok/failed, duration, who, why.
func activityText(x *store.Session, tl []session.Entry, tlErr error, mask *redact.Masker) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "Activity of session %s, oldest first. Times are UTC. Columns: time, event, result, duration, who, error or reason.\n", x.ID)
	if tlErr != nil {
		fmt.Fprintf(&b, "The activity could not be read: %s\n", tlErr)
	}
	for _, e := range tl {
		ev := e.Event
		if ev == "" {
			ev = e.Msg
		}
		d := "-"
		if e.MS > 0 {
			d = msText(e.MS)
		}
		who := e.Actor
		if who == "" {
			who = "-"
		}
		line := fmt.Sprintf("%s  %-26s  %-6s  %8s  %s", e.Time.UTC().Format("2006-01-02 15:04:05.000"), ev, entryResult(e), d, who)
		if why := entryDetail(e.Fields); why != "" {
			line += "  " + oneLine(mask.String(why), 4000)
		}
		b.WriteString(line + "\n")
	}
	return b.Bytes()
}

// exportReadme is README.txt: what a stranger reads first. Facts from the session are masked; the rest is ours.
func (s *Server) exportReadme(x *store.Session, p *sessionExport, tl []session.Entry, tlErr error, now time.Time, mask *redact.Masker) []byte {
	var b bytes.Buffer
	row := func(k, v string) {
		if v != "" {
			fmt.Fprintf(&b, "%-18s %s\n", k, oneLine(mask.String(v), 2000))
		}
	}
	b.WriteString("Graftdeck export of one device session\n======================================\n\n")
	b.WriteString("Masking is automatic and best-effort. Before you share this archive, look through it for credentials,\n" +
		"personal data, local paths and private project details.\n\n")
	b.WriteString("What Graftdeck recorded about one device session, to share when something went wrong. Secrets were\n" +
		"masked before the archive was made (see Masked, at the end).\n\n")
	row("Graftdeck", s.Version)
	row("Exported", utc(now))
	b.WriteString("\n")
	row("Session", x.ID)
	row("Engine", x.Backend)
	row("Device", x.Device)
	row("Runtime", x.Runtime)
	xcode := x.Xcode
	if x.XcodeBuild != "" {
		xcode += " (" + x.XcodeBuild + ")"
	}
	row("Xcode", xcode)
	app, _ := x.Stats["app"].(string)
	if app == "" {
		app, _ = x.Stats[session.StatPrebuiltBundle].(string)
	}
	for i := len(tl) - 1; i >= 0 && app == ""; i-- {
		app = field(tl[i].Fields, "bundle_id")
	}
	row("App", app)
	row("Project", s.projectKind(x))
	row("Opened by", x.Actor.Kind+": "+x.Actor.Name)
	row("Created", utc(x.Created))
	if x.Ready != nil {
		row("Ready", utc(*x.Ready))
	}
	if x.Closed != nil {
		row("Ended", utc(*x.Closed))
	} else {
		row("Ended", "not yet (the export was made while it was open)")
	}
	row("State", string(x.State))
	row("Reason", x.Reason)
	if len(x.Versions) > 0 {
		var vs []string
		for k, v := range x.Versions {
			vs = append(vs, k+" "+v)
		}
		sort.Strings(vs)
		row("Components", strings.Join(vs, ", "))
	}
	b.WriteString("\n")
	last := func(event string) *session.Entry {
		for i := len(tl) - 1; i >= 0; i-- {
			if tl[i].Event == event {
				return &tl[i]
			}
		}
		return nil
	}
	result := func(e *session.Entry) string {
		r := entryResult(*e)
		if r == "ok" {
			r = "succeeded"
		}
		if e.MS > 0 {
			r += " after " + msText(e.MS)
		}
		return r + ", " + utc(e.Time)
	}
	errLines := func(e *session.Entry) {
		row("  first error", field(e.Fields, "first_error"))
		row("  error", field(e.Fields, "err"))
	}
	switch e := last("build.end"); {
	case tlErr != nil:
		row("Activity", "could not be read: "+tlErr.Error())
	case e == nil:
		row("Last build", "none recorded")
	default:
		row("Last build", result(e))
		errLines(e)
	}
	if e := last("test.end"); e != nil {
		row("Last test run", fmt.Sprintf("%s passed, %s failed, %s skipped; %s", field(e.Fields, "passed"), field(e.Fields, "failed"), field(e.Fields, "skipped"), result(e)))
		errLines(e)
	} else if tlErr == nil {
		row("Last test run", "none recorded")
	}

	b.WriteString("\nFiles\n-----\n")
	count := func(prefix string) int {
		n := 0
		for _, f := range p.files {
			if strings.HasPrefix(f.name, prefix) {
				n++
			}
		}
		return n
	}
	fmt.Fprintf(&b, "  %-22s %s\n", "README.txt", "this summary")
	fmt.Fprintf(&b, "  %-22s %s\n", "activity.txt", "the session's timeline, oldest first: time, event, ok or failed, duration, who, error or reason")
	fmt.Fprintf(&b, "  %-22s %s\n", "activity.jsonl", "the session's events as Graftdeck recorded them, one JSON object per line")
	fmt.Fprintf(&b, "  %-22s %s (%d)\n", "logs/", "build and test logs, saved app logs and other device logs", count("logs/"))
	fmt.Fprintf(&b, "  %-22s %s (%d)\n", "terminal/", "recordings of command-line sessions", count("terminal/"))
	fmt.Fprintf(&b, "  %-22s %s (%d)\n", "tests/<run>/", "test results of each run: junit.xml and summary.json", count("tests/"))
	fmt.Fprintf(&b, "  %-22s %s\n", "graftdeck.jsonl", "the lines of Graftdeck's own log about this session")
	fmt.Fprintf(&b, "  %-22s %s\n", "INCOMPLETE.txt", "only when the export reached its time limit: what it left out")
	list := func(title string, files []exportFile, why bool) {
		if len(files) == 0 {
			return
		}
		fmt.Fprintf(&b, "\n%s\n", title)
		for _, f := range files {
			line := fmt.Sprintf("  %s  %s", f.name, sizeText(f.size))
			if why && f.why != "" {
				line += "  (" + f.why + ")"
			}
			b.WriteString(mask.String(line) + "\n")
		}
	}
	list("Not included: screenshots and recordings (big, and they can show private screens)", p.media, false)
	list("Left out", p.left, true)

	b.WriteString("\nMasked\n------\nEvery text file above passed through Graftdeck's masking.\n")
	for _, r := range redact.Rules() {
		b.WriteString("  - " + r + "\n")
	}
	return b.Bytes()
}

// ---------- Graftdeck's own log (admins) ----------

// logFilter is /api/logs's filters (text, lowest level, component, session) plus a time window.
type logFilter struct {
	text, level, component, session string
	since, until                    time.Time
}

var logRank = map[string]int{"DEBUG": 0, "INFO": 1, "WARN": 2, "ERROR": 3}

func (f logFilter) match(line []byte) bool {
	if f.text != "" && !bytes.Contains(bytes.ToLower(line), []byte(f.text)) {
		return false
	}
	var m struct {
		TS        string `json:"ts"`
		Level     string `json:"level"`
		Component string `json:"component"`
		Session   string `json:"session_id"`
	}
	if json.Unmarshal(line, &m) != nil {
		return false
	}
	if f.level != "" && logRank[m.Level] < logRank[f.level] || f.component != "" && m.Component != f.component || f.session != "" && m.Session != f.session {
		return false
	}
	if !f.since.IsZero() || !f.until.IsZero() {
		t, err := time.Parse(time.RFC3339Nano, m.TS)
		if err != nil || !f.since.IsZero() && t.Before(f.since) || !f.until.IsZero() && t.After(f.until) {
			return false
		}
	}
	return true
}

// parseWhen reads a since/until value: RFC 3339, or a date and time without a zone (UTC), or a date.
func parseWhen(v string) (time.Time, error) {
	if v == "" {
		return time.Time{}, nil
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02"} {
		if t, err := time.Parse(layout, v); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("%q is not a time: use 2026-12-12T10:00:00Z or 2026-12-12", v)
}

// exportLogs streams GET /api/logs/export: the matching lines of Graftdeck's own log, oldest first, masked, gzipped.
func (s *Server) exportLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := logFilter{text: strings.ToLower(q.Get("q")), level: strings.ToUpper(q.Get("level")), component: q.Get("component"), session: q.Get("session")}
	var err error
	if f.since, err = parseWhen(q.Get("since")); err != nil {
		badRequest(w, "since: "+err.Error())
		return
	}
	if f.until, err = parseWhen(q.Get("until")); err != nil {
		badRequest(w, "until: "+err.Error())
		return
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), exportTimeout)
	defer cancel()
	files := s.ownLogFiles(f.since)
	keep, left := capFiles(files, exportMaxBytes)
	mask := s.masker(w, "")
	if mask == nil {
		return
	}
	now := time.Now().UTC()
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", `attachment; filename="graftdeck-logs-`+now.Format("20060102-150405")+`.jsonl.gz"`)
	w.Header().Set("Cache-Control", "no-store")
	defer exportDeadline(w)()
	gz := gzip.NewWriter(w)
	var read int64
	stopped := false
	for _, lf := range files {
		if !keep[lf.path] {
			continue
		}
		if ctx.Err() != nil {
			stopped = true
			break
		}
		h, err := os.Open(lf.path)
		if err != nil {
			continue // rotated away meanwhile
		}
		n, err := mask.CopyLines(ctx, gz, io.LimitReader(h, lf.size), f.match)
		h.Close()
		read += n
		if err != nil {
			stopped = ctx.Err() != nil && r.Context().Err() == nil
			if !stopped {
				s.log.Warn("log export broke off", "event", "logs.export", "err", err.Error())
				return
			}
			break
		}
	}
	if len(left) > 0 || stopped {
		var names []string
		for _, l := range left {
			names = append(names, l.name)
		}
		msg := "the export left out older log files: it reads at most " + sizeText(exportMaxBytes)
		if stopped {
			msg = "the export stopped at its time limit (" + exportTimeout.String() + "): later lines are missing"
		}
		note, _ := json.Marshal(map[string]any{"ts": now.Format(time.RFC3339Nano), "level": "WARN", "component": "export", "event": "logs.export.cut",
			"msg": msg, "left_out": names})
		_, _ = gz.Write(append(note, '\n'))
	}
	if err := gz.Close(); err != nil {
		s.log.Warn("log export broke off", "event", "logs.export", "err", err.Error())
		return
	}
	who := actor(r)
	s.log.Info("graftdeck log exported", "event", "logs.export", "actor", who.Kind+":"+who.Name, "bytes_read", read,
		"left_out", len(left), "stopped", stopped, "duration_ms", time.Since(start).Milliseconds())
}
