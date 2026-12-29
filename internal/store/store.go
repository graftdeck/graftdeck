// Package store keeps sessions on disk, one directory each, so a closed session stays readable (its record, events,
// logs, terminal recordings and screenshots) until retention removes it. No database: a directory per session is easy
// to back up, inspect with standard tools and ship to the panel.
//
//	<sessions>/<id>/session.json   the record (rewritten atomically on every change)
//	<sessions>/<id>/events.jsonl   structured events (logx.Session)
//	<sessions>/<id>/logs/          build, simulator, x86sim logs copied at close
//	<sessions>/<id>/terminal/      terminal recordings (agent shells)
//	<sessions>/<id>/screenshots/
package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

type State string

const (
	Preparing State = "preparing"
	Ready     State = "ready"
	Releasing State = "release_pending"
	Closing   State = "closing"
	Lost      State = "lost" // the device stopped under a live session (crash, out of memory, stopped by hand)
	Closed    State = "closed"
	Failed    State = "failed"
)

// Actor says who opened a session: an agent, a person or CI, plus a free-form name.
type Actor struct {
	Kind string `json:"kind"` // agent | human | ci
	Name string `json:"name"`
	// Org and Owner say whose a new session is (set by Prepare from the actor that opens it): the organization and
	// the owner (user:<id>, token:<id> or local). Empty on sessions from before organizations existed.
	Org   string `json:"org,omitempty"`
	Owner string `json:"owner,omitempty"`
}

type Session struct {
	ID            string            `json:"id"`
	Actor         Actor             `json:"actor"`
	Org           string            `json:"org,omitempty"`   // the organization it belongs to
	Owner         string            `json:"owner,omitempty"` // who may drive it besides the organization's admins
	Xcode         string            `json:"xcode"`
	XcodeBuild    string            `json:"xcode_build,omitempty"`
	Runtime       string            `json:"runtime,omitempty"` // simulator runtime build
	Device        string            `json:"device"`
	Project       string            `json:"project,omitempty"`
	Backend       string            `json:"backend"`  // x86sim | xnulinux | tart
	Versions      map[string]string `json:"versions"` // component -> version used (reproducibility)
	State         State             `json:"state"`
	Reason        string            `json:"reason,omitempty"` // why it closed / failed
	Container     string            `json:"container,omitempty"`
	PendingDevice string            `json:"pending_device,omitempty"`
	AfterRelease  State             `json:"after_release,omitempty"`
	// Worker is the process (host:pid) doing a long step (opening, closing); a session preparing or closing whose
	// worker died (Graftdeck restarted, killed) is finished at once by housekeeping instead of waiting for idle_timeout.
	Worker           string            `json:"worker,omitempty"`
	Endpoints        map[string]string `json:"endpoints,omitempty"` // mcp, hub (tokens never stored here)
	Created          time.Time         `json:"created"`
	Ready            *time.Time        `json:"ready,omitempty"`
	LastActive       time.Time         `json:"last_active"`
	Closed           *time.Time        `json:"closed,omitempty"`
	Stats            map[string]any    `json:"stats,omitempty"` // peak cpu/mem, builds, tool calls...
	RoomWait         time.Duration     `json:"room_wait_ns,omitempty"`
	RoomWaitUsed     time.Duration     `json:"room_wait_used_ns,omitempty"` // time spent reserving an immediately admitted session
	AdmissionPending bool              `json:"admission_pending,omitempty"`
	DeviceQueued     *time.Time        `json:"device_queued,omitempty"`
	Waiting          *RoomWaiting      `json:"waiting,omitempty"`
	Control          *Control          `json:"control,omitempty"` // the person who took the device over from agents (read it with Held)
}

// Control is a person's hold on a session's device: agents look but do not act until it ends.
type Control struct {
	By    string    `json:"by"` // the person's subject (user:<id>)
	Name  string    `json:"name"`
	Since time.Time `json:"since"`
	Until time.Time `json:"until"` // it ends by itself then
}

// Held is the hold in force at now, nil when nobody has the device.
func (s *Session) Held(now time.Time) *Control {
	if s.Control == nil || !s.State.Live() || !now.Before(s.Control.Until) {
		return nil
	}
	return s.Control
}

type RoomWaiting struct {
	For    string    `json:"for"`
	Ahead  *int      `json:"ahead,omitempty"` // absent when x86sim cannot give a position
	Since  time.Time `json:"since"`
	Reason string    `json:"reason"`
}

// Live is true for a session that still holds a device (it can be closed, and its device is released then).
func (st State) Live() bool { return st != Closed && st != Failed }

type Store struct{ Root string }

func New(root string) (*Store, error) {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	return &Store{Root: root}, nil
}

// NewID returns a sortable, unique session id: UTC time plus 12 random bytes.
func NewID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return time.Now().UTC().Format("20060102-150405") + "-" + hex.EncodeToString(b)
}

// idRe is what a session id may look like: one name inside the sessions folder, with no path separator and no leading
// dot, so an id can never name a folder outside it. Ids come from request paths and agents' arguments: an id like
// "../uploads/<org>/<upload>/src" once made a member's own upload pass for a session record (security scan, 11 Dec 2026).
var idRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// maxIDBytes is the longest id idRe accepts.
const maxIDBytes = 64

// ValidID says whether id can be a session id.
func ValidID(id string) bool { return idRe.MatchString(id) }

// errNoSession is the answer for an id that is not a session, whatever the reason, so the answer tells nothing more.
// The id is the caller's and can be as long as a request (32 MiB on /mcp): the answer quotes at most as much of it as
// an id can hold, since tool errors are logged and a task keeps its answer for an hour (MCP review, 14 Dec 2026).
func errNoSession(id string) error {
	if len(id) > maxIDBytes {
		id = strings.ToValidUTF8(id[:maxIDBytes], "") + "…"
	}
	return fmt.Errorf("no session %q", id)
}

// Dir is a session's folder. An id that cannot be one maps to a name Create never makes, so every read there fails.
func (s *Store) Dir(id string) string {
	if !ValidID(id) {
		return filepath.Join(s.Root, ".invalid")
	}
	return filepath.Join(s.Root, id)
}

// Create makes the session directory and writes the first record.
func (s *Store) Create(x *Session) error {
	return s.create(context.Background(), x)
}

func (s *Store) create(ctx context.Context, x *Session) error {
	if !ValidID(x.ID) {
		return fmt.Errorf("session id %q: not a valid id", x.ID)
	}
	// Assemble privately so neither a reader nor a crash can expose half a record.
	d, err := os.MkdirTemp(s.Root, ".creating-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(d)
	for _, sub := range []string{"logs", "terminal", "screenshots"} {
		if err := os.Mkdir(filepath.Join(d, sub), 0700); err != nil {
			return err
		}
	}
	for {
		if err := contextError(ctx); err != nil {
			return err
		}
		dst := s.Dir(x.ID)
		if _, err := os.Lstat(dst); err == nil {
			x.ID = NewID()
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := saveRecord(ctx, d, x); err != nil {
			return err
		}
		if err := contextError(ctx); err != nil {
			return err
		}
		if err := os.Rename(d, dst); err != nil {
			if _, statErr := os.Lstat(dst); statErr == nil {
				x.ID = NewID()
				continue
			}
			return err
		}
		return nil
	}
}

type LimitError string

func (e LimitError) Error() string { return string(e) }

// Reserve counts and creates under one lock across the panel, CLI and MCP.
func (s *Store) Reserve(x *Session, max int, admit func(Actor) error) error {
	return s.ReserveWaiting(context.Background(), x, max, admit, false)
}

// ReserveWaiting records a limit-blocked session without counting it as admitted.
func (s *Store) ReserveWaiting(ctx context.Context, x *Session, max int, admit func(Actor) error, wait bool) error {
	started := time.Now()
	unlock, err := lockFileContext(ctx, filepath.Join(s.Root, ".record.lock"))
	if err != nil {
		return err
	}
	defer unlock()
	why, ahead, err := s.admissionRoom(x, max, admit)
	if err != nil {
		return err
	}
	if why != "" {
		if !wait {
			return LimitError(why)
		}
		x.AdmissionPending = true
		x.Waiting = &RoomWaiting{For: "organization limit", Ahead: &ahead, Since: started.UTC(), Reason: why}
	}
	if err := s.hostedStopping(x.Backend); err != nil {
		return err
	}
	if why == "" && wait {
		x.RoomWaitUsed = time.Since(started)
	}
	return s.create(ctx, x)
}

// Promote retries admission in queue order and claims a slot atomically with other callers' reservations.
func (s *Store) Promote(ctx context.Context, id string, max int, admit func(Actor) error) (*Session, error) {
	unlock, err := lockFileContext(ctx, filepath.Join(s.Root, ".record.lock"))
	if err != nil {
		return nil, err
	}
	defer unlock()
	var blocked LimitError
	x, err := s.UpdateContext(ctx, id, func(x *Session) error {
		if x.State != Preparing || !x.AdmissionPending || x.Waiting == nil {
			return fmt.Errorf("session no longer queued for admission")
		}
		if err := s.hostedStopping(x.Backend); err != nil {
			return err
		}
		why, ahead, err := s.admissionRoom(x, max, admit)
		if err != nil {
			return err
		}
		if why != "" {
			blocked = LimitError(why)
			if x.Waiting.Reason == why && x.Waiting.Ahead != nil && *x.Waiting.Ahead == ahead {
				return blocked
			}
			x.Waiting.Reason, x.Waiting.Ahead = why, &ahead
			return nil
		}
		x.AdmissionPending, x.Waiting = false, nil
		if x.Backend == "android" {
			// A later promotion must see this waiter even if its worker pauses before trying the engine.
			now := time.Now().UTC()
			x.DeviceQueued = &now
		}
		return nil
	})
	if err == nil && blocked != "" {
		err = blocked
	}
	return x, err
}

// EnqueueDevice orders device requests across the server and CLI before either probes the engine.
func (s *Store) EnqueueDevice(ctx context.Context, id string) (*Session, error) {
	unlock, err := lockFileContext(ctx, filepath.Join(s.Root, ".record.lock"))
	if err != nil {
		return nil, err
	}
	defer unlock()
	return s.UpdateContext(ctx, id, func(x *Session) error {
		if x.State != Preparing || x.AdmissionPending {
			return fmt.Errorf("session is no longer preparing for a device")
		}
		if x.DeviceQueued == nil {
			now := time.Now().UTC()
			x.DeviceQueued = &now
		}
		return nil
	})
}

// ArrivedBefore gives both room queues the same order when more than one request can proceed.
func (x *Session) ArrivedBefore(other *Session) bool {
	if x.Created.Equal(other.Created) {
		return x.ID < other.ID
	}
	return x.Created.Before(other.Created)
}

func (s *Store) admissionRoom(x *Session, max int, admit func(Actor) error) (string, int, error) {
	if max <= 0 && admit == nil {
		return "", 0, nil
	}
	all, err := s.list(true, true)
	if err != nil {
		return "", 0, err
	}
	count := 0
	for _, other := range all {
		if !other.AdmissionPending {
			count++
		}
	}
	var limit LimitError
	if admit != nil {
		if err := admit(x.Actor); err != nil && !errors.As(err, &limit) {
			return "", 0, err
		}
	}
	full := max > 0 && count >= max
	ahead := 0
	for _, other := range all {
		if !other.AdmissionPending || other.Waiting == nil || other.State != Preparing || other.ID == x.ID || WorkerGone(other.Worker) ||
			other.pastRoomDeadline() || !other.ArrivedBefore(x) {
			continue
		}
		// An older request in another organization only competes for the installation's slots if it can pass its own limit.
		if other.Org == x.Org || (limit == "" && max > 0 && (admit == nil || admit(other.Actor) == nil)) {
			ahead++
		}
	}
	switch {
	case limit != "":
		return limit.Error(), ahead, nil
	case full:
		return fmt.Sprintf("installation limit of %d live sessions reached", max), ahead, nil
	case ahead > 0:
		return "earlier sessions are waiting for a live session slot", ahead, nil
	}
	return "", 0, nil
}

// Save writes session.json atomically (temp file + rename).
func (s *Store) Save(x *Session) error {
	return s.save(context.Background(), x)
}

func (s *Store) save(ctx context.Context, x *Session) error {
	if !ValidID(x.ID) {
		return fmt.Errorf("session id %q: not a valid id", x.ID)
	}
	return saveRecord(ctx, s.Dir(x.ID), x)
}

func saveRecord(ctx context.Context, dir string, x *Session) error {
	if err := contextError(ctx); err != nil {
		return err
	}
	b, err := json.MarshalIndent(x, "", "  ")
	if err != nil {
		return err
	}
	p := filepath.Join(dir, "session.json")
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := contextError(ctx); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, p)
}

func (s *Store) Get(id string) (*Session, error) {
	if !ValidID(id) {
		return nil, errNoSession(id)
	}
	b, err := os.ReadFile(filepath.Join(s.Dir(id), "session.json"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, errNoSession(id)
		}
		return nil, err
	}
	var x Session
	if err := json.Unmarshal(b, &x); err != nil {
		return nil, fmt.Errorf("session %s: %w", id, err)
	}
	if x.ID != id { // a record is only ever the one of its own folder: Save writes under the ID inside it
		return nil, errNoSession(id)
	}
	x.normalize()
	return &x, nil
}

// normalize makes the maps usable after a load (omitempty drops empty maps from the file).
func (x *Session) normalize() {
	if x.Endpoints == nil {
		x.Endpoints = map[string]string{}
	}
	if x.Stats == nil {
		x.Stats = map[string]any{}
	}
	if x.Versions == nil {
		x.Versions = map[string]string{}
	}
}

// Stale returns sessions still preparing/closing whose process died (its worker on this host is gone) or that have
// not moved for maxAge (a worker on another host, a host restart).
func (s *Store) Stale(maxAge time.Duration) ([]*Session, error) {
	all, err := s.List(true)
	if err != nil {
		return nil, err
	}
	var out []*Session
	for _, x := range all {
		if x.State != Preparing && x.State != Closing {
			continue
		}
		if WorkerGone(x.Worker) {
			out = append(out, x)
			continue
		}
		if x.Waiting != nil {
			if !x.pastRoomDeadline() {
				continue
			}
			// Past its own room deadline: a live worker would have failed it by now. One whose process died before it
			// recorded itself (an empty worker, killed between Prepare and Start) held the queue's head until the idle
			// timeout, two hours by default (a review of the room queue, 14 Dec 2026).
			out = append(out, x)
			continue
		}
		if time.Since(x.LastActive) > maxAge {
			out = append(out, x)
		}
	}
	return out, nil
}

// pastRoomDeadline: the session waited for room longer than it may (with a minute's grace for the worker's own
// deadline to fire first).
func (x *Session) pastRoomDeadline() bool {
	return x.Waiting != nil && time.Since(x.Waiting.Since) > x.RoomWait+time.Minute
}

// ThisWorker names the current process as a session's worker.
func ThisWorker() string {
	h, _ := os.Hostname()
	return fmt.Sprintf("%s:%d", h, os.Getpid())
}

// WorkerGone is true when w names a process on this host that no longer runs.
func WorkerGone(w string) bool {
	host, pidStr, ok := strings.Cut(w, ":")
	if !ok {
		return false
	}
	if h, _ := os.Hostname(); h != host {
		return false
	}
	pid, err := strconv.Atoi(pidStr)
	if err != nil || pid <= 0 {
		return false
	}
	return !alive(pid)
}

// List returns sessions newest first; live only when liveOnly.
func (s *Store) List(liveOnly bool) ([]*Session, error) {
	return s.list(liveOnly, false)
}

// RecentIDs returns up to limit session directory names, newest sortable ID first.
// It does not open session records. NewID orders IDs by creation time to the second.
func (s *Store) RecentIDs(limit int) ([]string, error) {
	entries, err := os.ReadDir(s.Root)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, min(len(entries), limit))
	for _, e := range slices.Backward(entries) { // ReadDir sorts by name
		if len(ids) == limit {
			break
		}
		if e.IsDir() && ValidID(e.Name()) {
			ids = append(ids, e.Name())
		}
	}
	return ids, nil
}

func (s *Store) LiveForAdmission() ([]*Session, error) {
	live, err := s.list(true, true)
	return slices.DeleteFunc(live, func(x *Session) bool { return x.AdmissionPending }), err
}

func (s *Store) list(liveOnly, strict bool) ([]*Session, error) {
	ents, err := os.ReadDir(s.Root)
	if err != nil {
		return nil, err
	}
	var out []*Session
	for _, e := range ents {
		if !e.IsDir() || !ValidID(e.Name()) {
			continue
		}
		x, err := s.Get(e.Name())
		if err != nil && strict {
			return nil, fmt.Errorf("cannot verify session directory %q for admission: %w", e.Name(), err)
		}
		if err != nil {
			continue
		}
		if liveOnly && !x.State.Live() {
			continue
		}
		out = append(out, x)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
	return out, nil
}

// Prune removes closed/failed sessions older than maxAge; returns how many it removed.
func (s *Store) Prune(maxAge time.Duration) (int, error) {
	all, err := s.List(false)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, x := range all {
		if x.Closed != nil && time.Since(*x.Closed) > maxAge {
			if err := os.RemoveAll(s.Dir(x.ID)); err != nil {
				return n, err
			}
			n++
		}
	}
	return n, nil
}

// Update re-reads the session, applies fn and saves it, all under the session's record lock, so two processes (the
// panel and an agent's CLI) changing the same session never write over each other's change.
func (s *Store) Update(id string, fn func(*Session) error) (*Session, error) {
	return s.UpdateContext(context.Background(), id, fn)
}

// UpdateContext bounds lock acquisition and checks the context before publishing a record.
func (s *Store) UpdateContext(ctx context.Context, id string, fn func(*Session) error) (*Session, error) {
	if !ValidID(id) {
		return nil, errNoSession(id)
	}
	unlock, err := lockFileContext(ctx, filepath.Join(s.Dir(id), ".record.lock"))
	if err != nil {
		return nil, err
	}
	defer unlock()
	x, err := s.Get(id)
	if err != nil {
		return nil, err
	}
	if err := fn(x); err != nil {
		return x, err
	}
	return x, s.save(ctx, x)
}

// ErrBusy says another operation holds the session (its name and since when are in the message).
type ErrBusy struct{ ID, Holder string }

func (e ErrBusy) Error() string { return fmt.Sprintf("session %s is busy: %s", e.ID, e.Holder) }

// Begin takes the session's operation lock for op (build, screenshot, app actions...): one operation at a time per
// session, across processes. It does not wait: a second caller gets ErrBusy naming the running operation.
func (s *Store) Begin(id, op string) (func(), error) {
	if !ValidID(id) {
		return nil, errNoSession(id)
	}
	p := filepath.Join(s.Dir(id), ".op.lock")
	unlock, err := lockFile(p, false)
	if err != nil {
		if errors.Is(err, errLocked) {
			b, _ := os.ReadFile(p + ".info")
			return nil, ErrBusy{ID: id, Holder: strings.TrimSpace(string(b))}
		}
		return nil, err
	}
	_ = os.WriteFile(p+".info", []byte(fmt.Sprintf("%s (pid %d) since %s", op, os.Getpid(), time.Now().UTC().Format(time.RFC3339))), 0o600)
	return func() { _ = os.Remove(p + ".info"); unlock() }, nil
}

// BeginRelease excludes a second engine release across processes without blocking
// record updates or waiting for a stuck build to give up its operation lock.
func (s *Store) BeginRelease(id string) (func(), error) {
	if !ValidID(id) {
		return nil, errNoSession(id)
	}
	unlock, err := lockFile(filepath.Join(s.Dir(id), ".release.lock"), false)
	if errors.Is(err, errLocked) {
		return nil, ErrBusy{ID: id, Holder: "release"}
	}
	return unlock, err
}

// TryLockFile takes a process-scoped advisory lock on a private state file.
func TryLockFile(path string) (unlock func(), busy bool, err error) {
	unlock, err = lockFile(path, false)
	if errors.Is(err, errLocked) {
		return nil, true, nil
	}
	return unlock, false, err
}

// RoomPoll is the retry interval when another request holds room or its record lock.
const RoomPoll = 250 * time.Millisecond

func lockFileContext(ctx context.Context, path string) (func(), error) {
	if ctx.Done() == nil {
		return lockFile(path, true)
	}
	var retry *time.Timer
	for {
		if err := contextError(ctx); err != nil {
			return nil, err
		}
		unlock, busy, err := TryLockFile(path)
		if err != nil {
			return nil, err
		}
		if !busy {
			if err := contextError(ctx); err != nil {
				unlock()
				return nil, err
			}
			return unlock, nil
		}
		interval := RoomPoll
		if deadline, ok := ctx.Deadline(); ok {
			// Leave time to retry even when the entire remaining budget is shorter than the usual poll interval.
			interval = min(interval, time.Until(deadline)/2)
		}
		if retry == nil {
			retry = time.NewTimer(interval)
			defer retry.Stop()
		} else {
			retry.Reset(interval)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-retry.C:
		}
	}
}

// The deadline can pass before the context's timer goroutine gets to cancel it.
func contextError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	return nil
}
