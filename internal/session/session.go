// Package session runs the lifecycle of Graftdeck sessions on the configured backends and records every step: the session
// record (store), its events (events.jsonl, via logx.Session) and its artefacts (build logs, screenshots, recordings).
//
// Every step has a deadline (config session.timeouts), one operation runs per session at a time (across processes:
// the panel and an agent's CLI), and each event says who did it (the actor of that call, not only the session's owner).
package session

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/logx"
	"github.com/graftdeck/graftdeck/internal/projects"
	"github.com/graftdeck/graftdeck/internal/store"
)

// Timeouts bounds each step; zero means no deadline for that step.
type Timeouts struct {
	Sync, Build, Install, Launch, Screenshot, AppAction, Release time.Duration
}

type Manager struct {
	ProjectKeep   time.Duration
	LostClose     time.Duration
	MaxConcurrent int
	RoomWait      time.Duration
	ControlTTL    time.Duration
	InspectBytes  int64
	Admit         func(actor store.Actor) error // organization limit, under the admission lock
	Store         *store.Store
	Backends      map[string]backend.Backend // every enabled backend by name
	Default       string                     // backend of a session that does not name one
	Versions      map[string]string          // recorded in every session for reproducibility
	Timeouts      Timeouts
	// LinkTTL is the lifetime of a live-screen link a session hands out.
	LinkTTL time.Duration
	// IdleTimeout closes a ready session nobody used for this long, and MaxLifetime one open longer than this (0: never).
	IdleTimeout, MaxLifetime time.Duration
	// HoldTTL is how long a person keeps a device they took over (session.takeover); WatchTools are the x86sim device
	// tools that only look (backend.x86sim.watch_tools), which agents keep meanwhile.
	HoldTTL        time.Duration
	WatchTools     []string
	tunnels        adbTunnels
	ops            opCancels
	testRecordings sync.Map // session ID to completion channel for an active test recording
	endingMu       sync.Mutex
	ending         []func(ctx context.Context, id string) // OnSessionEnding
	// LaunchCheck: how long after a launch Run asks the backend whether the app still runs (session.launch_check).
	// An app that closed by then is reported as a crash with its reason, not as running. 0: no check.
	LaunchCheck     time.Duration
	pretranslations sync.Map
	starting        sync.Map    // session ID to its opening context's cancellation
	screens         screenMemos // what the sessions' last screens showed, for replay steps (replay.go)
}

// ErrNotSupported says the session's backend lacks a capability (a live screen on xnulinux, for example).
type ErrNotSupported struct{ Backend, What string }

func (e ErrNotSupported) Error() string {
	return fmt.Sprintf("%s is not available on the %s backend", e.What, e.Backend)
}

// Backend returns a backend by name ("" = the default).
func (m *Manager) Backend(name string) (backend.Backend, error) {
	if name == "" {
		name = m.Default
	}
	b, ok := m.Backends[name]
	if !ok {
		return nil, fmt.Errorf("backend %q is not enabled (backend.enabled)", name)
	}
	return b, nil
}

// Names lists the enabled backends, the default first.
func (m *Manager) Names() []string {
	var out []string
	for n := range m.Backends {
		if n != m.Default {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	if _, ok := m.Backends[m.Default]; ok {
		out = append([]string{m.Default}, out...)
	}
	return out
}

// DeviceDefault selects the engine's own model when the caller omits a device.
func (m *Manager) DeviceDefault(name, fallback string) string {
	if b, err := m.Backend(name); err == nil {
		if d, ok := b.(interface{ DefaultDevice() string }); ok {
			if model := d.DefaultDevice(); model != "" {
				return model
			}
		}
	}
	return fallback
}

func actorString(a store.Actor) string { return a.Kind + ":" + a.Name }

func (m *Manager) logger(s *store.Session, actor store.Actor) (*slog.Logger, func()) {
	if actor.Kind == "" {
		actor = s.Actor
	}
	l, closeFn, err := logx.Session("session", s.ID, actorString(actor), m.Store.Dir(s.ID))
	if err != nil {
		return logx.For("session").With("session_id", s.ID, "actor", actorString(actor)), func() {}
	}
	return l, closeFn
}

// Note writes one entry in a session's timeline for work done outside the device tools (a WebDriver client's
// command through the gateway), in the actor's name.
func (m *Manager) Note(id string, actor store.Actor, msg string, attrs ...any) {
	m.note(context.Background(), id, actor, false, msg, attrs...)
}

// NoteActivity records a command and refreshes a ready session's activity, with throttled writes.
func (m *Manager) NoteActivity(ctx context.Context, id string, actor store.Actor, msg string, attrs ...any) {
	m.note(ctx, id, actor, true, msg, attrs...)
}

func (m *Manager) note(ctx context.Context, id string, actor store.Actor, activity bool, msg string, attrs ...any) {
	s, err := m.Store.Get(id)
	if err != nil {
		return
	}
	if activity && s.State == store.Ready {
		_ = m.refreshWebDriverActivity(ctx, s)
	}
	l, done := m.logger(s, actor)
	defer done()
	l.Info(msg, attrs...)
}

var errWebDriverNotReady = errors.New("the WebDriver session is no longer ready")

// BeginWebDriverCommand admits an external command and keeps the idle sweep away until it finishes. reads: the
// command only looks at the device, so a person's hold does not stop it.
func (m *Manager) BeginWebDriverCommand(ctx context.Context, actor store.Actor, id string, reads bool) (func(), error) {
	finish := m.toolStarted(id)
	s, err := m.Store.Get(id)
	if err == nil {
		if s.State != store.Ready {
			err = errWebDriverNotReady
		} else if !reads {
			err = m.heldFrom(s, actor, "WebDriver command")
		}
		if err == nil {
			err = m.refreshWebDriverActivity(ctx, s)
		}
	}
	if err != nil {
		finish()
		return nil, err
	}
	return finish, nil
}

func (m *Manager) refreshWebDriverActivity(ctx context.Context, s *store.Session) error {
	interval := time.Minute
	if m.IdleTimeout > 0 {
		interval = min(interval, m.IdleTimeout/2)
	}
	if time.Since(s.LastActive) < interval {
		return ctx.Err()
	}
	_, err := m.Store.UpdateContext(ctx, s.ID, func(x *store.Session) error {
		now := time.Now().UTC()
		if x.State != store.Ready {
			return errWebDriverNotReady
		}
		if now.Sub(x.LastActive) < interval {
			return errStillInUse
		}
		x.LastActive = now
		return nil
	})
	if errors.Is(err, errStillInUse) {
		return nil
	}
	return err
}

func step(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d <= 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, d)
}

// stepErr names the step and its deadline when the deadline was what ended it.
func stepErr(ctx context.Context, name string, d time.Duration, err error) error {
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%s did not finish within %s (session.timeouts.%s): %w", name, d, name, err)
	}
	return err
}

// Up opens a session and waits until its device is booted (Prepare, then Start).
func (m *Manager) Up(ctx context.Context, actor store.Actor, backendName string, t backend.Target, project string) (*store.Session, error) {
	s, err := m.prepare(ctx, actor, backendName, t, project, "")
	if err != nil {
		return s, err
	}
	return m.Start(ctx, actor, s.ID)
}

// AdmissionError identifies a failure counting or recording sessions.
type AdmissionError struct{ Err error }

func (e AdmissionError) Error() string { return e.Err.Error() }
func (e AdmissionError) Unwrap() error { return e.Err }

// Prepare checks the request and records a new session (state preparing) without touching the backend, so a caller
// (the panel, an agent's MCP call) has its id at once and can follow Start.
func (m *Manager) Prepare(actor store.Actor, backendName string, t backend.Target, project string) (*store.Session, error) {
	return m.prepare(context.Background(), actor, backendName, t, project, "")
}

func (m *Manager) prepare(ctx context.Context, actor store.Actor, backendName string, t backend.Target, project, savedState string) (*store.Session, error) {
	b, err := m.Backend(backendName)
	if err != nil {
		return nil, err
	}
	// A project that is not there fails now, before a simulator is created and booted for nothing.
	if project != "" {
		if fi, err := os.Stat(project); err != nil {
			return nil, fmt.Errorf("project: %w", err)
		} else if !fi.IsDir() {
			return nil, fmt.Errorf("project %s is not a directory", project)
		}
	}
	if t.Device == "" {
		t.Device = m.DeviceDefault(backendName, "")
	}
	now := time.Now().UTC()
	s := &store.Session{ID: store.NewID(), Actor: actor, Org: actor.Org, Owner: actor.Owner, Xcode: t.Xcode, Runtime: t.Runtime, Device: t.Device, Project: project,
		Backend: b.Name(), Versions: m.Versions, State: store.Preparing, Created: now, LastActive: now,
		Endpoints: map[string]string{}, Stats: map[string]any{}, RoomWait: m.RoomWait}
	if t.RoomWait != nil {
		s.RoomWait = min(s.RoomWait, *t.RoomWait)
	}
	if savedState != "" {
		s.Stats[statSavedState] = savedState
	}
	if t.NoPool {
		s.Stats[statNoPool] = true
	}
	reserveCtx := ctx
	if s.RoomWait > 0 {
		var cancel context.CancelFunc
		reserveCtx, cancel = context.WithDeadline(ctx, now.Add(s.RoomWait))
		defer cancel()
	}
	if err := m.Store.ReserveWaiting(reserveCtx, s, m.MaxConcurrent, m.Admit, s.RoomWait > 0); err != nil {
		if ctx.Err() != nil {
			return nil, AdmissionError{ctx.Err()}
		}
		if s.RoomWait > 0 && errors.Is(err, context.DeadlineExceeded) {
			err = roomTimeout("session admission", "session records are busy", now)
		}
		return nil, AdmissionError{err}
	}
	l, done := m.logger(s, actor)
	defer done()
	l.Info("session created", "event", "session.created", "backend", b.Name(), "device_type", t.Device, "xcode", t.Xcode, "project", project)
	return s, nil
}

// PrepareSource reserves the slot before a clone and records the app before boot.
func (m *Manager) PrepareSource(actor store.Actor, name string, t backend.Target, resolve func(reserve func() error) (string, *projects.Unpacked, error), source ...projects.Source) (*store.Session, *projects.Unpacked, error) {
	return m.prepareSource(actor, name, t, "", resolve, source...)
}

func (m *Manager) prepareSource(actor store.Actor, name string, t backend.Target, savedState string, resolve func(reserve func() error) (string, *projects.Unpacked, error), source ...projects.Source) (*store.Session, *projects.Unpacked, error) {
	return m.prepareSourceContext(context.Background(), actor, name, t, savedState, resolve, source...)
}

// PrepareSourceContext allows the caller to cancel a wait for a session reservation.
func (m *Manager) PrepareSourceContext(ctx context.Context, actor store.Actor, name string, t backend.Target, resolve func(reserve func() error) (string, *projects.Unpacked, error), source ...projects.Source) (*store.Session, *projects.Unpacked, error) {
	return m.prepareSourceContext(ctx, actor, name, t, "", resolve, source...)
}

func (m *Manager) prepareSourceContext(ctx context.Context, actor store.Actor, name string, t backend.Target, savedState string, resolve func(reserve func() error) (string, *projects.Unpacked, error), source ...projects.Source) (*store.Session, *projects.Unpacked, error) {
	b, err := m.Backend(name)
	if err != nil {
		return nil, nil, err
	}
	var sess *store.Session
	project, app, err := resolve(func() error {
		var reserveErr error
		sess, reserveErr = m.prepare(ctx, actor, name, t, "", savedState)
		return reserveErr
	})
	if err == nil {
		err = m.sourceCompatible(b, project, app)
	}
	if err == nil && sess == nil {
		sess, err = m.prepare(ctx, actor, name, t, project, savedState)
	}
	sourceKey := ""
	if len(source) != 0 {
		sourceKey = projectSourceKey(source[0], actor.Owner, project, app)
	}
	if err == nil && (app != nil || sourceKey != "" || sess.Project != project) {
		_, err = m.Store.Update(sess.ID, func(x *store.Session) error {
			if x.State != store.Preparing {
				return errors.New("session closed during preparation")
			}
			setSource(x, project, sourceKey, app)
			return nil
		})
	}
	if err != nil {
		app.RemoveCheckout()
		if sess != nil {
			_, _ = m.Store.Update(sess.ID, func(x *store.Session) error {
				if x.State == store.Preparing {
					now := time.Now().UTC()
					x.State, x.Closed, x.Reason = store.Failed, &now, err.Error()
				}
				return nil
			})
		}
		return nil, nil, err
	}
	sess.Project = project
	return sess, app, nil
}

// Start leases and boots the device of a prepared session and syncs its project. On failure the session is kept as
// failed with the reason and its device released.
func (m *Manager) Start(ctx context.Context, actor store.Actor, id string) (*store.Session, error) {
	s, err := m.Store.Get(id)
	if err != nil {
		return nil, err
	}
	if s.State != store.Preparing {
		return s, fmt.Errorf("session %s is %s, not preparing", id, s.State)
	}
	b, err := m.Backend(s.Backend)
	if err != nil {
		return s, err
	}
	now := s.Created
	l, done := m.logger(s, actor)
	defer done()
	if s, err = m.Store.Update(id, func(x *store.Session) error {
		if x.State != store.Preparing || x.Worker != "" {
			return errors.New("session no longer waiting to start")
		}
		x.Worker = store.ThisWorker()
		if x.Backend == "android" && !x.AdmissionPending && x.DeviceQueued == nil {
			// Join when opening starts so preparing a project cannot hold a place in the device queue.
			queued := time.Now().UTC()
			x.DeviceQueued = &queued
		}
		return nil
	}); err != nil {
		return s, err
	}
	ctx, stop := m.openingContext(ctx, id)
	defer stop()
	roomStart := time.Now().Add(-s.RoomWaitUsed)
	if s.AdmissionPending {
		roomStart = s.Waiting.Since
		if err := m.waitForAdmission(ctx, s, roomStart.Add(s.RoomWait)); err != nil {
			return s, m.fail(s, l, "room", err)
		}
	}
	roomBudget := max(0, time.Until(roomStart.Add(s.RoomWait)))
	noPool, _ := s.Stats[statNoPool].(bool)
	t := backend.Target{Xcode: s.Xcode, Runtime: s.Runtime, Device: s.Device, NoPool: noPool}
	start := time.Now()
	// the organization: a physical phone is leased only to its own organization's sessions
	ctx = backend.WithLeaseOrganization(backend.WithLeaseSession(ctx, id), s.Org)
	var d backend.Device
	var createErr error
	var restored backend.StateSaver
	createStep := "create"
	if state, _ := s.Stats[statSavedState].(string); state != "" {
		createStep = "restore"
		restored, err = stateSaver(b)
		if err != nil {
			return s, m.fail(s, l, "restore", err)
		}
		d, createErr = restored.RestoreState(ctx, s.Org, state, s.ID, t)
	} else {
		// room_wait "0" leaves iOS as it was: x86sim's own pool and boot waits, not a budget of nothing
		if ios, ok := b.(*backend.X86Sim); ok && s.RoomWait > 0 {
			d, roomBudget, createErr = ios.CreateWithRoom(ctx, s.ID, t, roomBudget, func(waiting *store.RoomWaiting) {
				_ = m.setWaiting(s.ID, waiting)
			})
		} else if s.Backend == "android" {
			d, createErr = m.createAndroid(ctx, b, s, t, roomStart)
		} else {
			d, createErr = b.Create(ctx, s.ID, t)
		}
	}
	if createErr != nil && d.ID == "" {
		return s, m.fail(s, l, createStep, createErr)
	}
	leased, err := m.Store.Update(id, func(x *store.Session) error {
		if x.State != store.Preparing {
			return fmt.Errorf("session became %s during creation", x.State)
		}
		x.Endpoints["device"], x.LastActive = d.ID, time.Now().UTC()
		x.DeviceQueued, x.Waiting = nil, nil
		return nil
	})
	if err != nil {
		// A close can finish before the engine returns the device.
		_, saveErr := m.queueRelease(id, d.ID, store.Closed, "closed during creation")
		if saveErr != nil {
			rctx, cancel := step(context.WithoutCancel(ctx), m.Timeouts.Release)
			defer cancel()
			return s, errors.Join(err, saveErr, b.Release(rctx, d))
		}
		return s, errors.Join(err, m.releasePending(context.WithoutCancel(ctx), id))
	}
	s = leased
	if createErr != nil {
		return s, m.fail(s, l, createStep, createErr)
	}
	l.Info("device created", "event", "device.created", "device", d.ID, logx.Since(start))
	start = time.Now()
	bootErr := m.bootWithRoom(ctx, b, s, d, time.Now().Add(roomBudget))
	if bootErr != nil {
		var room backend.RoomError
		atCapacity := errors.As(bootErr, &room)
		if atCapacity && roomBudget == 0 && s.RoomWait > 0 {
			bootErr = roomTimeout("iphone", room.Error(), roomStart)
		}
		// how busy the engine was: a boot that ran out of time on a loaded machine is not a broken engine
		if lr, ok := b.(backend.LoadReporter); ok && ctx.Err() == nil && !atCapacity {
			lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			if load, lerr := lr.EngineLoad(lctx); lerr == nil {
				l.Warn("boot failed on a machine this busy", "event", "device.boot_load", "engine_load", load)
			}
			cancel()
		}
		return s, m.fail(s, l, "boot", bootErr)
	}
	if restored != nil {
		if err := restored.ClearRestoredClipboard(ctx, d); err != nil {
			return s, m.fail(s, l, "clear restored clipboard", err)
		}
	}
	l.Info("device booted", "event", "device.booted", "device", d.ID, logx.Since(start))
	if s.Project != "" {
		workspace, err := m.takeProject(s, b, l)
		if err != nil {
			return s, m.fail(s, l, "sync", err)
		}
		defer workspace.finish(l)
		if err := m.sync(ctx, b, s, l, &workspace); err != nil {
			return s, m.fail(s, l, "sync", err)
		}
	}
	return m.Store.Update(s.ID, func(x *store.Session) error {
		if x.State != store.Preparing { // closed while booting
			return fmt.Errorf("session became %s while it was starting", x.State)
		}
		r := time.Now().UTC()
		x.State, x.Ready, x.LastActive = store.Ready, &r, r
		x.Endpoints["workspace"] = s.Endpoints["workspace"]
		x.Stats["up_ms"] = time.Since(now).Milliseconds()
		l.Info("session ready", "event", "session.ready", "duration_ms", time.Since(now).Milliseconds())
		return nil
	})
}

func (m *Manager) sync(ctx context.Context, b backend.Backend, s *store.Session, l *slog.Logger, workspace *projectWorkspace) error {
	start := time.Now()
	sctx, cancel := step(ctx, m.Timeouts.Sync)
	defer cancel()
	var dir string
	var err error
	if wb, ok := b.(projectWorkspaces); ok && s.Stats[StatPrebuiltApp] == nil {
		dir, workspace.existing, err = wb.SyncProject(sctx, s.ID, workspace.key, s.Project)
	} else {
		dir, err = b.Sync(sctx, s.ID, s.Project)
	}
	if err != nil {
		return stepErr(sctx, "sync", m.Timeouts.Sync, err)
	}
	if !workspace.existing && workspace.saved.Build != "" {
		if err := workspace.saveBuild(""); err != nil {
			return err
		}
	}
	s.Endpoints["workspace"] = dir
	l.Info("project synced", "event", "project.synced", "remote", dir, logx.Since(start))
	return nil
}

// op opens a live session for one operation: its backend, device, a logger for actor and the operation lock.
type op struct {
	s    *store.Session
	b    backend.Backend
	d    backend.Device
	l    *slog.Logger
	done func()
}

func (m *Manager) begin(id, name string, actor store.Actor) (*op, error) {
	s, err := m.live(id)
	if err != nil {
		return nil, err
	}
	b, err := m.Backend(s.Backend)
	if err != nil {
		return nil, err
	}
	unlock, err := m.Store.Begin(id, name)
	if err != nil {
		return nil, err
	}
	// App actions may have updated the installed fingerprint before we got the lock.
	s, err = m.live(id)
	if err != nil {
		unlock()
		return nil, err
	}
	switch name {
	case "screenshot", "record start", "record stop": // these only look
	default:
		if err := m.heldFrom(s, actor, name); err != nil {
			unlock()
			return nil, err
		}
	}
	l, closeLog := m.logger(s, actor)
	// the model and runtime say which simulator platform builds and tests are for (an Apple TV runs tvOS apps)
	return &op{s: s, b: b, d: backend.Device{ID: s.Endpoints["device"], Name: s.Device, Runtime: s.Runtime}, l: l, done: func() { closeLog(); unlock() }}, nil
}

func (m *Manager) touch(id string, fn func(*store.Session)) {
	_, _ = m.Store.Update(id, func(x *store.Session) error {
		x.LastActive = time.Now().UTC()
		if fn != nil {
			fn(x)
		}
		return nil
	})
}

// Session stats that mark an app built elsewhere (set by SetPrebuilt): Run installs it without building.
const (
	StatPrebuiltApp    = "prebuilt_app"    // the .app's path inside the project folder
	StatPrebuiltBundle = "prebuilt_bundle" // its bundle id
	StatScheme         = "scheme"          // the scheme to build when Run names none
	StatAppPlatform    = "app_platform"    // a built app: simulator | device (a build for a real iPhone)
	StatCrash          = "crash"           // why the app closed right after the last launch (absent: it kept running)
)

// SetStat records one fact about a session (e.g. "source": the uploaded file's or repository's name).
func (m *Manager) SetStat(id, key string, v any) error {
	_, err := m.Store.Update(id, func(x *store.Session) error {
		if x.Stats == nil {
			x.Stats = map[string]any{}
		}
		x.Stats[key] = v
		return nil
	})
	return err
}

// SetScheme records the scheme a prepared session's project builds by default.
func (m *Manager) SetScheme(id, scheme string) error {
	_, err := m.Store.Update(id, func(x *store.Session) error {
		if x.Stats == nil {
			x.Stats = map[string]any{}
		}
		x.Stats[StatScheme] = scheme
		return nil
	})
	return err
}

// SetPrebuilt marks a prepared session's project as an app built elsewhere: rel is the .app inside the project.
func (m *Manager) SetPrebuilt(id, rel, bundleID string) error {
	_, err := m.Store.Update(id, func(x *store.Session) error {
		if x.Stats == nil {
			x.Stats = map[string]any{}
		}
		x.Stats[StatPrebuiltApp], x.Stats[StatPrebuiltBundle] = rel, bundleID
		return nil
	})
	return err
}

// Run copies the project, builds it for the simulator, installs and launches it. The build log is kept.
// DeviceBuildProblem says why an app built for a real iPhone cannot run on this engine, naming the engines that can;
// nil when the app is not a device build or the engine converts one.
func (m *Manager) appCompatibility(b backend.Backend, app, platform string) error {
	apk := platform == "android" || strings.EqualFold(path.Ext(app), ".apk")
	switch {
	case apk && b.Name() != "android":
		return fmt.Errorf("%s is an Android APK; select the android engine (%s installs iOS apps)", app, b.Name())
	case !apk && b.Name() == "android":
		return fmt.Errorf("%s is an iOS app; Android requires an .apk (use an iOS engine for .app or .ipa)", app)
	}
	return m.DeviceBuildProblem(b, app, platform)
}

func (m *Manager) DeviceBuildProblem(b backend.Backend, app, platform string) error {
	if platform != "device" {
		return nil
	}
	if r, ok := b.(backend.DeviceBuildRunner); ok && r.RunsDeviceBuilds() {
		return nil
	}
	can := []string{}
	for n, o := range m.Backends {
		if r, ok := o.(backend.DeviceBuildRunner); ok && r.RunsDeviceBuilds() {
			can = append(can, n)
		}
	}
	sort.Strings(can)
	msg := fmt.Sprintf("%s is built for a real iPhone, and %s installs only apps built for the simulator. Build it for the simulator (Xcode: an iOS Simulator destination), or upload the project", nameOr(app, "this app"), b.Name())
	if len(can) > 0 {
		msg += ", or open it on " + strings.Join(can, " or ") + ", which converts device builds"
	}
	return errors.New(msg + ".")
}

func nameOr(s, or string) string {
	if s == "" {
		return or
	}
	return s
}

// RunResult reports the workspace state at build time and whether this run invoked an install.
type RunResult struct {
	// Errors are a failed build's first error lines (logx.ErrorLines): the end of an Xcode log lists the failed
	// commands, not why they failed.
	Errors []string `json:"errors,omitempty"`
	Log    string   `json:"log,omitempty"` // the build log's name in the session's logs
	backend.BuildResult
	Incremental    bool `json:"incremental"`
	InstallSkipped bool `json:"install_skipped"`
}

func (m *Manager) Run(ctx context.Context, actor store.Actor, id, scheme string, out io.Writer) (RunResult, error) {
	return m.RunSource(ctx, actor, id, scheme, nil, projects.Source{}, out)
}

// RunSource is Run with new code: an upload (as session_open takes one) replaces the session's project first, in the
// same session. The device stays the same (a new session took another one, and a person watching lost the screen:
// 12 Dec 2026) and so does the project's workspace, so only changed files rebuild. An empty source runs as Run.
func (m *Manager) RunSource(ctx context.Context, actor store.Actor, id, scheme string, resolve func(reserve func() error) (string, *projects.Unpacked, error), src projects.Source, out io.Writer) (res RunResult, err error) {
	o, err := m.begin(id, "run", actor)
	if err != nil {
		return RunResult{}, err
	}
	defer o.done()
	if src != (projects.Source{}) {
		if err := m.replaceSource(o, resolve, src); err != nil {
			return RunResult{}, err
		}
	}
	s, l := o.s, o.l
	ctx, endOp := m.endsWithSession(backend.WithLeaseSession(ctx, id), id)
	defer endOp()
	if rel, _ := s.Stats[StatPrebuiltApp].(string); rel != "" { // a device build on an engine that cannot install one
		if scheme != "" {
			return RunResult{}, errors.New("prebuilt apps have no build scheme; leave scheme empty")
		}
		platform, _ := s.Stats[StatAppPlatform].(string)
		if platform == "" && s.Project != "" {
			if ai, err := projects.ProjectAppInfo(s.Project, filepath.FromSlash(rel), m.InspectBytes); err == nil {
				platform = ai.Platform
			}
		}
		if err := m.appCompatibility(o.b, path.Base(rel), platform); err != nil {
			l.Error("app not installed", "event", "app.install", "ok", false, "err", err.Error(), "reason", "device_build")
			return RunResult{}, err
		}
	}
	if scheme == "" {
		if b, ok := o.b.(interface{ DefaultBuildScheme() string }); ok {
			scheme = b.DefaultBuildScheme()
		} else if v, _ := s.Stats[StatScheme].(string); v != "" {
			scheme = v // read from the project when it came in (an upload unpacks into "src", a clone into its repo's name)
		} else {
			scheme = filepath.Base(strings.TrimRight(s.Project, "/"))
		}
	}
	logName := fmt.Sprintf("build-%s.log", time.Now().UTC().Format("150405"))
	logFile, err := os.Create(filepath.Join(m.Store.Dir(id), "logs", logName))
	if err != nil {
		return RunResult{}, err
	}
	defer logFile.Close()
	// A log read on its own (downloaded, exported, shared) says what ran and how it ended.
	started := time.Now()
	writeLogHeader(logFile, "run", s, m.Versions, "scheme "+scheme)
	defer func() { writeLogFooter(logFile, "run", started, runSummary(res), err, 4096) }()
	errs := &logx.ErrorLines{}
	w := io.MultiWriter(logFile, errs)
	if out != nil {
		w = io.MultiWriter(logFile, errs, out)
	}
	workspace, err := m.takeProject(s, o.b, l)
	if err != nil {
		return RunResult{}, err
	}
	defer workspace.finish(l)
	if s.Project != "" {
		if err := m.sync(ctx, o.b, s, l, &workspace); err != nil {
			l.Error("sync failed", "event", "project.synced", "ok", false, "err", err.Error())
			return RunResult{}, err
		}
	}
	res = RunResult{Log: logName}
	if rel, _ := s.Stats[StatPrebuiltApp].(string); rel != "" {
		// an app built elsewhere (an uploaded .app or .ipa): installed as it is
		bundle, _ := s.Stats[StatPrebuiltBundle].(string)
		res.BuildResult = backend.BuildResult{App: path.Join(s.Endpoints["workspace"], rel), BundleID: bundle}
		fmt.Fprintf(w, "prebuilt app %s (%s): no build\n", rel, bundle)
		if _, known := s.Stats[StatAppPlatform]; !known {
			if ai, err := projects.ProjectAppInfo(s.Project, filepath.FromSlash(rel), m.InspectBytes); err == nil && ai.Platform != "" {
				s.Stats[StatAppPlatform] = ai.Platform
				m.touch(id, func(x *store.Session) { x.Stats[StatAppPlatform] = ai.Platform })
			}
		}
		l.Info("prebuilt app: no build", "event", "build.end", "ok", true, "prebuilt", true, "app", res.App, "bundle_id", bundle, "log", logName)
	} else {
		buildKey := workspaceDigest(s.Endpoints["workspace"], scheme, s.Xcode)
		previous := workspace.saved.Build
		if workspace.record == "" {
			previous, _ = s.Stats[statWorkspaceBuild].(string)
		}
		res.Incremental = workspace.existing && previous == buildKey
		l.Info("build started", "event", "build.start", "scheme", scheme, "log", logName, "incremental", res.Incremental)
		bctx, cancel := step(ctx, m.Timeouts.Build)
		res.BuildResult, err = o.b.Build(bctx, id, o.d, s.Endpoints["workspace"], scheme, w)
		err = stepErr(bctx, "build", m.Timeouts.Build, err)
		cancel()
		if err != nil {
			res.Errors = errs.Lines()
			err = withErrorLines(res.Errors, err)
			attrs := []any{"event", "build.end", "ok", false, "duration_ms", res.Duration.Milliseconds(), "log", logName, "incremental", res.Incremental, "err", err.Error()}
			if len(res.Errors) > 0 {
				attrs = append(attrs, "first_error", res.Errors[0], "errors", res.Errors)
			}
			l.Error("build failed", attrs...)
			m.touch(id, func(x *store.Session) { x.Stats["builds_failed"] = toInt(x.Stats["builds_failed"]) + 1 })
			return res, err
		}
		if workspace.record != "" {
			if err := workspace.saveBuild(buildKey); err != nil {
				l.Warn("could not record a completed workspace build", "event", "project.workspace_build", "err", err.Error())
			}
		} else {
			m.touch(id, func(x *store.Session) { x.Stats[statWorkspaceBuild] = buildKey })
		}
		message := "build done"
		if _, ok := o.b.(projectWorkspaces); ok {
			message = "build done (cold workspace)"
		}
		if res.Incremental {
			message = "build done (incremental workspace)"
		}
		l.Info(message, "event", "build.end", "ok", true, "duration_ms", res.Duration.Milliseconds(), "app", res.App, "bundle_id", res.BundleID, "log", logName, "incremental", res.Incremental)
	}
	if err := m.StillFree(id, actor, "install"); err != nil {
		return res, err
	}
	// The same app as the last install (the build changed nothing): relaunch it without installing again.
	fp := ""
	if f, ok := o.b.(backend.Fingerprinter); ok {
		start := time.Now()
		fctx, cancel := step(ctx, m.Timeouts.Install)
		v, err := f.AppFingerprint(fctx, res.App)
		cancel()
		if err == nil {
			fp = v
		} else {
			l.Warn("app fingerprint failed: installing", "event", "app.fingerprint", "err", err.Error(), logx.Since(start))
		}
	}
	installedKey := workspaceDigest(o.d.ID, res.BundleID, fp)
	installed, _ := s.Stats[statInstalledApp].(string)
	install := func() error {
		// A partial install can change the device even when the engine reports failure.
		if err := m.rememberInstall(s, ""); err != nil {
			return err
		}
		start := time.Now()
		ictx, cancel := step(ctx, m.Timeouts.Install)
		err := stepErr(ictx, "install", m.Timeouts.Install, o.b.Install(ictx, o.d, res.App))
		cancel()
		if err != nil && strings.Contains(err.Error(), "waiting for the AOT cache") {
			err = fmt.Errorf("x86sim was pre-translating (it does so by itself after a simulator stops) and the install waited for it until the deadline; run again once it is done (Engines › x86sim › pre-translation): %w", err)
		}
		if err != nil {
			l.Error("install failed", "event", "app.install", "ok", false, "skipped", false, "bundle_id", res.BundleID, logx.Since(start), "err", err.Error())
			return err
		}
		l.Info("app installed", "event", "app.install", "ok", true, "skipped", false, "bundle_id", res.BundleID, logx.Since(start))
		if fp != "" {
			if err := m.rememberInstall(s, installedKey); err != nil {
				return err
			}
		}
		return nil
	}
	launch := func() error {
		lctx, cancel := step(ctx, m.Timeouts.Launch)
		defer cancel()
		return stepErr(lctx, "launch", m.Timeouts.Launch, o.b.Launch(lctx, o.d, res.BundleID))
	}
	res.InstallSkipped = fp != "" && installed == installedKey
	if res.InstallSkipped {
		l.Info("install skipped: unchanged", "event", "app.install", "ok", true, "skipped", true, "bundle_id", res.BundleID)
		m.terminateBeforeRelaunch(ctx, o, res.BundleID)
	} else if err := install(); err != nil {
		return res, err
	}
	start := time.Now()
	err = launch()
	if err != nil && res.InstallSkipped && ctx.Err() == nil {
		res.InstallSkipped = false
		// the app may have been removed outside Graftdeck (a device tool, the device's own UI): install it and retry once
		l.Warn("launch without install failed: installing", "event", "app.launch", "ok", false, "bundle_id", res.BundleID, "err", err.Error(), logx.Since(start))
		if ierr := install(); ierr != nil {
			return res, ierr
		}
		start = time.Now()
		err = launch()
	}
	if err != nil {
		l.Error("launch failed", "event", "app.launch", "ok", false, "bundle_id", res.BundleID, logx.Since(start), "err", err.Error())
		return res, err
	}
	took := slog.Int64("duration_ms", time.Since(start).Milliseconds())
	// A launch that worked says the app started, not that it stayed: one that aborts while loading (a missing
	// framework) is gone a moment later. Ask before calling it running.
	reason, closed := m.closedAfterLaunch(ctx, o, res.BundleID)
	record := func(x *store.Session) {
		x.Stats["builds"] = toInt(x.Stats["builds"]) + 1
		x.Stats["last_build_ms"] = res.Duration.Milliseconds()
		x.Stats["last_build_incremental"] = res.Incremental
		x.Stats["last_install_skipped"] = res.InstallSkipped
		rememberApp(x, res.BundleID)
		x.Stats["app"] = res.BundleID
		x.Endpoints["workspace"] = s.Endpoints["workspace"]
		delete(x.Stats, StatCrash)
		if closed {
			x.Stats[StatCrash] = reason
		} else {
			x.Stats["app_launched"] = true
		}
	}
	if closed {
		l.Error("app closed right after it opened", "event", "app.launch", "ok", false, "crashed", true, "reason", reason, "bundle_id", res.BundleID, took)
		m.touch(id, record)
		m.saveAppLogs(ctx, actor, s, o.b, o.d, []string{res.BundleID}, "app closed after launch")
		msg := "The app closed right after it opened: " + reason
		if p, _ := s.Stats[StatAppPlatform].(string); p == "device" && missingLibrary(reason) {
			msg += ". This is a build for a real iPhone, and device builds can need frameworks that no simulator has: build it for the simulator, or upload the project and Graftdeck builds it"
		}
		return res, errors.New(msg)
	}
	l.Info("app running", "event", "app.launch", "ok", true, "bundle_id", res.BundleID, took)
	m.touch(id, record)
	return res, nil
}

func (m *Manager) terminateBeforeRelaunch(ctx context.Context, o *op, bundleID string) {
	// x86sim can terminate the old process as part of launch, saving a CLI call.
	if x, ok := o.b.(*backend.X86Sim); ok && slices.Contains(x.LaunchArgs, "--terminate-running-process") {
		return
	}
	if am, ok := o.b.(backend.AppManager); ok {
		tctx, cancel := step(ctx, m.Timeouts.AppAction)
		defer cancel()
		if err := am.Terminate(tctx, o.d, bundleID); err != nil {
			// Terminating a stopped app can fail. Launch will tell us whether it is still installed.
			o.l.Warn("could not terminate before relaunch", "event", "app.terminate", "bundle_id", bundleID, "err", err.Error())
		}
	}
}

// missingLibrary: the loader could not find a framework or a symbol the app links.
func missingLibrary(reason string) bool {
	for _, w := range []string{"Library not loaded", "image not found", "Symbol not found", "no such file"} {
		if strings.Contains(reason, w) {
			return true
		}
	}
	return false
}

// closedAfterLaunch waits LaunchCheck and asks the backend whether the app still runs. It answers closed only when
// the backend says so; a backend that cannot tell, or a check that fails, leaves the launch as it was reported.
func (m *Manager) closedAfterLaunch(ctx context.Context, o *op, bundleID string) (reason string, closed bool) {
	as, ok := o.b.(backend.AppStater)
	if !ok || m.LaunchCheck <= 0 {
		return "", false
	}
	select {
	case <-ctx.Done():
		return "", false
	case <-time.After(m.LaunchCheck):
	}
	cctx, cancel := step(ctx, m.Timeouts.AppAction)
	defer cancel()
	st, err := as.AppState(cctx, o.d, bundleID)
	if err != nil {
		o.l.Warn("could not check that the app still runs", "event", "app.launch_check", "ok", false, "bundle_id", bundleID, "err", err.Error())
		return "", false
	}
	if st.Running {
		return "", false
	}
	if e := st.LastExit; e != nil {
		reason, _, _ = strings.Cut(strings.TrimSpace(e.Reason), "\n")
		if reason == "" && e.How != "" {
			reason = "it ended with " + e.How
		}
	}
	if reason == "" {
		reason = "it is not running any more, and the engine has no reason for it"
	}
	return reason, true
}

// Screenshot saves a PNG into the session's screenshots folder and returns its path.
func (m *Manager) Screenshot(ctx context.Context, actor store.Actor, id string) (string, error) {
	o, err := m.begin(id, "screenshot", actor)
	if err != nil {
		return "", err
	}
	defer o.done()
	var buf bytes.Buffer
	start := time.Now()
	sctx, cancel := step(backend.WithLeaseSession(ctx, id), m.Timeouts.Screenshot)
	defer cancel()
	if err := stepErr(sctx, "screenshot", m.Timeouts.Screenshot, o.b.Screenshot(sctx, o.d, &buf)); err != nil {
		o.l.Error("screenshot failed", "event", "screenshot", "ok", false, "err", err.Error())
		return "", err
	}
	p := filepath.Join(m.Store.Dir(id), "screenshots", time.Now().UTC().Format("150405.000")+".png")
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		return "", err
	}
	o.l.Info("screenshot", "event", "screenshot", "ok", true, "file", filepath.Base(p), "bytes", buf.Len(), logx.Since(start))
	m.touch(id, nil)
	return p, nil
}

// Apps lists the apps on the session's device.
func (m *Manager) Apps(ctx context.Context, id string) ([]backend.App, error) {
	s, b, err := m.liveBackend(id)
	if err != nil {
		return nil, err
	}
	am, ok := b.(backend.AppManager)
	if !ok {
		return nil, ErrNotSupported{b.Name(), "the app list"}
	}
	actx, cancel := step(backend.WithLeaseSession(ctx, id), m.Timeouts.AppAction)
	defer cancel()
	apps, err := am.ListApps(actx, backend.Device{ID: s.Endpoints["device"]})
	return apps, stepErr(actx, "app_action", m.Timeouts.AppAction, err)
}

// AppAction launches, terminates or uninstalls an app on the session's device, recorded as the actor's step.
func (m *Manager) AppAction(ctx context.Context, actor store.Actor, id, action, bundleID string) error {
	o, err := m.begin(id, "app "+action, actor)
	if err != nil {
		return err
	}
	defer o.done()
	am, _ := o.b.(backend.AppManager)
	actx, cancel := step(backend.WithLeaseSession(ctx, id), m.Timeouts.AppAction)
	defer cancel()
	start := time.Now()
	switch action {
	case "launch":
		err = o.b.Launch(actx, o.d, bundleID)
	case "terminate", "uninstall":
		if am == nil {
			return ErrNotSupported{o.b.Name(), "app " + action}
		}
		if action == "terminate" {
			err = am.Terminate(actx, o.d, bundleID)
		} else {
			err = am.Uninstall(actx, o.d, bundleID)
			if err == nil {
				m.touch(id, func(x *store.Session) { delete(x.Stats, statInstalledApp) }) // the next run installs again
			}
		}
	default:
		return fmt.Errorf("unknown app action %q (launch, terminate, uninstall)", action)
	}
	err = stepErr(actx, "app_action", m.Timeouts.AppAction, err)
	if err != nil {
		o.l.Error("app "+action+" failed", "event", "app."+action, "ok", false, "bundle_id", bundleID, logx.Since(start), "err", err.Error())
		return err
	}
	o.l.Info("app "+action, "event", "app."+action, "ok", true, "bundle_id", bundleID, logx.Since(start))
	m.touch(id, func(x *store.Session) {
		if action == "launch" {
			rememberApp(x, bundleID)
		}
	})
	return nil
}

// AppLog writes the app's log to w (following it while ctx lives when follow is set). It takes no operation lock:
// reading a log never blocks a build.
func (m *Manager) AppLog(ctx context.Context, id, bundleID string, lines int, follow bool, w io.Writer) error {
	s, b, err := m.liveBackend(id)
	if err != nil {
		return err
	}
	al, ok := b.(backend.AppLogger)
	if !ok {
		return ErrNotSupported{b.Name(), "the app log"}
	}
	return al.AppLog(backend.WithLeaseSession(ctx, id), backend.Device{ID: s.Endpoints["device"]}, bundleID, lines, follow, w)
}

// LiveLink hands out an expiring link to the session's live screen (touch, keys, buttons); it is revoked at Down.
// LiveLink hands a viewer (who: a stable id of the person or agent) a live-screen link of the session's device;
// control=false makes it watch-only. Each viewer has one link at a time: a new one ends their previous one.
func (m *Manager) LiveLink(ctx context.Context, actor store.Actor, id, who string, control bool) (backend.LiveLink, error) {
	if err := m.refuseHeldLink(id, actor, control); err != nil {
		return backend.LiveLink{}, err
	}
	return m.liveLink(ctx, actor, id, who, "-agent", m.LinkTTL, control, false)
}

func (m *Manager) PanelLink(ctx context.Context, actor store.Actor, id, who string, control, share bool) (backend.LiveLink, error) {
	if share {
		return m.liveLink(ctx, actor, id, who, "-share", m.LinkTTL, false, false)
	}
	return m.PanelFrame(ctx, actor, id, who, control, "")
}

// PanelFrame uses two fixed labels per viewer. A fresh open revokes both. On
// renewal only the inactive label is recycled while its frame connects.
func (m *Manager) PanelFrame(ctx context.Context, actor store.Actor, id, who string, control bool, slot string) (backend.LiveLink, error) {
	fresh := slot == ""
	if fresh {
		slot = "a"
	}
	if slot != "a" && slot != "b" {
		return backend.LiveLink{}, errors.New("invalid frame slot")
	}
	ttl := m.LinkTTL
	if control {
		ttl = m.ControlTTL
		if ttl <= 0 {
			ttl = config.Dur(config.DefaultControlTTL)
		}
	}
	return m.liveLink(ctx, actor, id, who, "-frame-"+slot, ttl, control, fresh)
}

// RetireFrame ends the previous link after the replacement is displaying video.
func (m *Manager) RetireFrame(ctx context.Context, id, who, slot string) error {
	if slot != "a" && slot != "b" {
		return errors.New("invalid frame slot")
	}
	s, b, err := m.liveBackend(id)
	if err != nil {
		return err
	}
	lv, ok := b.(backend.LiveViewer)
	if !ok || lv.DeviceUI() == "" {
		return ErrNotSupported{b.Name(), "live screen"}
	}
	return lv.RevokeLinks(ctx, backend.Device{ID: s.Endpoints["device"]}, linkLabel(id)+"-"+viewerKey(who)+"-frame-"+slot)
}

func (m *Manager) liveLink(ctx context.Context, actor store.Actor, id, who, suffix string, ttl time.Duration, control, freshFrame bool) (backend.LiveLink, error) {
	s, b, err := m.liveBackend(id)
	if err != nil {
		return backend.LiveLink{}, err
	}
	lv, ok := b.(backend.LiveViewer)
	if !ok {
		return backend.LiveLink{}, ErrNotSupported{b.Name(), "a live screen with touch"}
	}
	if err := lv.EnsureDeviceUI(ctx); err != nil {
		return backend.LiveLink{}, err
	}
	d := backend.Device{ID: s.Endpoints["device"]}
	label := linkLabel(id) + "-" + viewerKey(who) + suffix
	revoke := label
	if freshFrame {
		revoke = strings.TrimSuffix(label, "-a")
	}
	if err := lv.RevokeLinks(ctx, d, revoke); err != nil {
		logx.For("session").Warn("revoking the previous live link failed", "event", "live.revoke", "session_id", id, "err", err.Error())
	}
	link, err := lv.LiveLink(backend.WithLeaseSession(ctx, id), d, label, ttl, control)
	if err != nil {
		return link, err
	}
	l, done := m.logger(s, actor)
	defer done()
	l.Info("live screen opened", "event", "live.link", "expires", link.Expires, "control", control)
	// a person on the live screen is using the session: the panel renews a frame with control every ControlTTL
	m.touch(id, nil)
	return link, nil
}

func linkLabel(id string) string { return "graftdeck-" + id }

// ViewerIn names one place a principal watches from, such as one browser sign-in. The same account in two
// browsers then gets two sets of live-link labels, so opening the screen in one does not revoke the other's (they
// shared one label and kept reconnecting each other; a Windows and a macOS browser, 12 Dec 2026).
func ViewerIn(subject, place string) string {
	if place == "" {
		return subject
	}
	return subject + "\x00" + place
}

// viewerKey is a short, stable, non-reversible name for a viewer in a link label: the principal, then the place it
// watches from. RevokeViewer passes the principal alone, and its key is a prefix of every place's.
func viewerKey(who string) string {
	subject, place, _ := strings.Cut(who, "\x00")
	h := sha256.Sum256([]byte(subject))
	key := hex.EncodeToString(h[:4])
	if place != "" {
		p := sha256.Sum256([]byte(place))
		key += "-" + hex.EncodeToString(p[:4])
	}
	return key
}

// RecordStart starts a screen recording; RecordStop saves it into the session's recordings folder.
func (m *Manager) RecordStart(ctx context.Context, actor store.Actor, id string, maxSecs int) error {
	o, err := m.begin(id, "record start", actor)
	if err != nil {
		return err
	}
	defer o.done()
	rec, ok := o.b.(backend.Recorder)
	if !ok {
		return ErrNotSupported{o.b.Name(), "screen recording"}
	}
	if err := rec.RecordStart(backend.WithLeaseSession(ctx, id), o.d, maxSecs); err != nil {
		o.l.Error("recording failed", "event", "record.start", "ok", false, "err", err.Error())
		return err
	}
	o.l.Info("recording started", "event", "record.start", "ok", true, "max_s", maxSecs)
	m.touch(id, func(x *store.Session) { x.Stats["recording"] = time.Now().UTC().Format(time.RFC3339) })
	return nil
}

func (m *Manager) RecordStop(ctx context.Context, actor store.Actor, id string) (string, error) {
	o, err := m.begin(id, "record stop", actor)
	if err != nil {
		return "", err
	}
	defer o.done()
	rec, ok := o.b.(backend.Recorder)
	if !ok {
		return "", ErrNotSupported{o.b.Name(), "screen recording"}
	}
	dir := filepath.Join(m.Store.Dir(id), "recordings")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	p := filepath.Join(dir, time.Now().UTC().Format("150405")+".mp4")
	f, err := os.Create(p)
	if err != nil {
		return "", err
	}
	err = rec.RecordStop(backend.WithLeaseSession(ctx, id), o.d, f)
	f.Close()
	fi, _ := os.Stat(p)
	if err != nil || fi == nil || fi.Size() == 0 {
		_ = os.Remove(p)
		if err == nil {
			err = errors.New("the recording is empty")
		}
		o.l.Error("recording failed", "event", "record.stop", "ok", false, "err", err.Error())
		return "", err
	}
	o.l.Info("recording saved", "event", "record.stop", "ok", true, "file", filepath.Base(p), "bytes", fi.Size())
	m.touch(id, func(x *store.Session) { delete(x.Stats, "recording") })
	return p, nil
}

// Down releases the device, revokes the session's live links and archives the session. It takes no operation lock,
// so a session whose run hangs can still be closed.
func (m *Manager) Down(ctx context.Context, actor store.Actor, id, reason string) error {
	s, err := m.Store.Update(id, func(x *store.Session) error {
		if !x.State.Live() || x.State == store.Releasing {
			return fmt.Errorf("session %s is already %s", id, x.State)
		}
		if h := x.Held(time.Now()); h != nil && bound(actor) {
			return ErrHeld{*h}
		}
		queueClose(x, reason)
		return nil
	})
	if err != nil {
		return err
	}
	if cancel, ok := m.starting.Load(id); ok {
		cancel.(context.CancelFunc)()
	}
	return m.completeClose(ctx, actor, s)
}

func queueClose(x *store.Session, reason string) {
	x.State, x.Worker = store.Releasing, store.ThisWorker()
	x.AfterRelease, x.PendingDevice, x.Reason = store.Closed, x.Endpoints["device"], reason
	x.Waiting, x.DeviceQueued = nil, nil
}

func (m *Manager) completeClose(ctx context.Context, actor store.Actor, s *store.Session) error {
	if err := m.releasePendingAs(ctx, actor, s.ID); err != nil {
		l, done := m.logger(s, actor)
		defer done()
		l.Warn("release failed", "event", "device.release", "err", err.Error())
		return err
	}
	return nil
}

// Keep the slot until the engine confirms release.
func (m *Manager) queueRelease(id, device string, after store.State, why string) (*store.Session, error) {
	return m.Store.Update(id, func(x *store.Session) error {
		if x.State == store.Releasing {
			if x.PendingDevice == "" {
				x.PendingDevice = device
			}
			return nil
		}
		if after == store.Failed && x.State != store.Preparing {
			return fmt.Errorf("session is %s", x.State)
		}
		x.State, x.PendingDevice, x.AfterRelease, x.Closed, x.Reason = store.Releasing, device, after, nil, why
		x.Waiting, x.DeviceQueued = nil, nil
		return nil
	})
}

func (m *Manager) releasePending(ctx context.Context, id string) error {
	return m.releasePendingAs(ctx, store.Actor{Kind: "system", Name: "reaper"}, id)
}

func (m *Manager) releasePendingAs(ctx context.Context, actor store.Actor, id string) error {
	unlock, err := m.Store.BeginRelease(id)
	if err != nil {
		return err
	}
	defer unlock()
	x, err := m.Store.Get(id)
	if err != nil || x.State != store.Releasing {
		return err
	}
	m.sessionEnding(ctx, id)
	if n := m.closeADBTunnels(id); n > 0 {
		logx.For("session").Info("adb tunnels closed before the release", "event", "adb.tunnel_closed", "session_id", id, "count", n)
	}
	if n := m.cancelOps(id); n > 0 {
		logx.For("session").Info("running operations stopped before the release", "event", "session.ops_cancelled", "session_id", id, "count", n)
	}
	if done, ok := m.testRecordings.Load(id); ok {
		// Give the cancelled test time to collect its recording before the device is reset or deleted.
		timer := time.NewTimer(testRecordingStopTimeout)
		defer timer.Stop()
		select {
		case <-done.(chan struct{}):
		case <-timer.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if x.PendingDevice != "" {
		b, err := m.Backend(x.Backend)
		if err != nil {
			return err
		}
		d := backend.Device{ID: x.PendingDevice}
		if x.AfterRelease == store.Closed {
			m.saveAppLogs(ctx, actor, x, b, d, appBundles(x), "session closed")
		}
		if lv, ok := b.(backend.LiveViewer); ok && lv.DeviceUI() != "" {
			limit := 5 * time.Second
			if m.Timeouts.Release > 0 {
				limit = min(limit, m.Timeouts.Release)
			}
			revoke, cancel := context.WithTimeout(ctx, limit)
			err := lv.RevokeLinks(revoke, d, linkLabel(id))
			cancel()
			if err != nil {
				logx.For("session").Warn("revoking live links failed", "event", "live.revoke", "session_id", id, "err", err.Error())
			}
		}
		rctx, cancel := step(ctx, m.Timeouts.Release)
		defer cancel()
		if err := stepErr(rctx, "release", m.Timeouts.Release, b.Release(backend.WithLeaseSession(rctx, id), d)); err != nil {
			return err
		}
	}
	if err := m.finishRelease(id, x.PendingDevice, false); err != nil {
		return err
	}
	if x.AfterRelease == store.Closed {
		l, done := m.logger(x, actor)
		defer done()
		l.Info("session closed", "event", "session.closed", "reason", x.Reason)
	}
	return nil
}

// ConfirmReleased is for a local operator who verified the device is gone
// outside Graftdeck. Never infer release from an unreachable or disabled backend.
func (m *Manager) ConfirmReleased(id, device string) error {
	if device == "" {
		return errors.New("confirm the exact device ID after checking the engine")
	}
	unlock, err := m.Store.BeginRelease(id)
	if err != nil {
		return err
	}
	defer unlock()
	if err := m.finishRelease(id, device, true); err != nil {
		return err
	}
	logx.For("session").Warn("operator confirmed external release", "event", "device.release.confirmed", "session_id", id, "device", device)
	return nil
}

func (m *Manager) finishRelease(id, device string, manual bool) error {
	_, err := m.Store.Update(id, func(x *store.Session) error {
		// A device can arrive while a close with no device is in flight.
		if x.State != store.Releasing || x.PendingDevice != device {
			return errors.New("pending release changed or device ID does not match")
		}
		if device != "" {
			x.Stats[StatReleased] = true
		}
		if manual {
			x.Stats["release_confirmed_locally"] = true
		}
		now := time.Now().UTC()
		x.State, x.Closed, x.PendingDevice, x.AfterRelease, x.Worker = x.AfterRelease, &now, "", "", ""
		x.AdmissionPending = false
		x.Stats["lifetime_ms"] = now.Sub(x.Created).Milliseconds()
		return nil
	})
	return err
}

// Reap closes sessions whose process died while preparing or closing (older than maxAge), releasing their device.
func (m *Manager) Reap(ctx context.Context, maxAge time.Duration) (int, error) {
	stale, err := m.Store.Stale(maxAge)
	if err != nil {
		return 0, err
	}
	n := m.releaseLeftovers(ctx)
	var failures []error
	for _, s := range stale {
		why := "reaped: stuck in " + string(s.State)
		if store.WorkerGone(s.Worker) {
			why = fmt.Sprintf("reaped: the process that was %s it (%s) stopped", map[store.State]string{store.Preparing: "opening", store.Closing: "closing"}[s.State], s.Worker)
		}
		if err := m.Down(ctx, store.Actor{Kind: "system", Name: "reaper"}, s.ID, why); err != nil {
			failures = append(failures, fmt.Errorf("reap %s: %w", s.ID, err))
			continue
		}
		n++
	}
	closed, errs := m.closeIdle(ctx)
	n += closed
	failures = append(failures, errs...)
	return n, errors.Join(append(failures, m.pruneProjectWorkspaces(ctx))...)
}

var errStillInUse = errors.New("the session was used again")

// idleListed runs after closeIdle read the session list (tests use it to act between the list and the close).
var idleListed = func() {}

// closeIdle closes ready sessions nobody used for IdleTimeout (no tool call, run, test, app action or live screen
// opened or renewed) and sessions open longer than MaxLifetime, so the device of an agent that went away (its process
// ended without session_close) goes back to the pool. A session with an operation running, such as a build or a test
// run longer than the timeout, is left until it ends.
func (m *Manager) closeIdle(ctx context.Context) (int, []error) {
	if m.IdleTimeout <= 0 && m.MaxLifetime <= 0 {
		return 0, nil
	}
	live, err := m.Store.List(true)
	if err != nil {
		return 0, []error{err}
	}
	idleListed()
	n, now := 0, time.Now()
	var failures []error
	for _, s := range live {
		if s.State != store.Ready {
			continue
		}
		var why string
		expired := m.MaxLifetime > 0 && now.Sub(s.Created) > m.MaxLifetime
		switch {
		case !expired && (m.hasADBTunnel(s.ID) || m.toolsInFlight(s.ID) || s.Held(now) != nil):
			continue // a developer's adb, a device tool call under way, or a person who took it over is using the device
		case expired:
			why = fmt.Sprintf("closed: open longer than session.max_lifetime (%s)", m.MaxLifetime)
		case m.IdleTimeout > 0 && now.Sub(s.LastActive) > m.IdleTimeout:
			why = fmt.Sprintf("closed: unused for session.idle_timeout (%s)", m.IdleTimeout)
		default:
			continue
		}
		// Hold the operation lock while the session turns releasing, and decide again under the record's lock: a run
		// or a tool call that came after the list was read keeps the session, and no run can start once it is releasing.
		unlock, err := m.Store.Begin(s.ID, "idle check")
		if err != nil {
			continue // an operation still runs (or the session just went): the next round looks again
		}
		x, err := m.queueIdleClose(ctx, s, why, expired)
		unlock()
		if errors.Is(err, errStillInUse) {
			continue
		}
		if err == nil {
			err = m.completeClose(ctx, store.Actor{Kind: "system", Name: "reaper"}, x)
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("close idle %s: %w", s.ID, err))
			continue
		}
		n++
	}
	return n, failures
}

func (m *Manager) queueIdleClose(ctx context.Context, listed *store.Session, why string, expired bool) (*store.Session, error) {
	locked := false
	defer func() {
		if locked {
			m.ops.mu.Unlock()
		}
	}()
	return m.Store.UpdateContext(ctx, listed.ID, func(x *store.Session) error {
		if x.State != store.Ready || !x.LastActive.Equal(listed.LastActive) {
			return errStillInUse
		}
		if !expired {
			// Keep new commands out until the closing state is published. Take
			// this lock after the record lock so commands can start while we wait for it.
			m.ops.mu.Lock()
			locked = true
			if m.ops.inflight[x.ID] > 0 {
				return errStillInUse
			}
		}
		queueClose(x, why)
		return nil
	})
}

const statLostSince = "lost_since"

// CheckDevices marks stopped devices lost, restores recovered ones, and closes sessions past the lost grace period.
func (m *Manager) CheckDevices(ctx context.Context) ([]string, error) {
	live, err := m.Store.List(true)
	if err != nil {
		return nil, err
	}
	states := map[string]map[string]backend.DeviceState{}
	var changes []string
	var failures []error
	// Renew first so a slow device list cannot consume the check's deadline
	// before sessions with leases have had a chance to extend them.
	unconfirmed := map[string]bool{}
	for _, s := range live {
		dev := s.Endpoints["device"]
		if dev == "" || s.State == store.Releasing || s.State == store.Closing {
			continue
		}
		b, err := m.Backend(s.Backend)
		if err != nil {
			continue
		}
		if renewer, ok := b.(backend.LeaseRenewer); ok {
			err := renewer.RenewLease(backend.WithLeaseSession(ctx, s.ID), backend.Device{ID: dev})
			if err == nil {
				continue
			}
			unconfirmed[s.ID] = true
			if errors.Is(err, backend.ErrDeviceLeaseLost) {
				if s.State == store.Ready {
					if m.setDeviceState(s, store.Lost, "device.lease_lost", err.Error()) {
						changes = append(changes, s.ID+": lost (lease ended)")
					}
				}
			} else {
				logx.For("session").Warn("device lease renewal failed", "event", "device.lease_renew", "session_id", s.ID, "device", dev, "err", err.Error())
			}
		}
	}
	for _, s := range live {
		if s.State != store.Ready && s.State != store.Lost {
			continue
		}
		dev := s.Endpoints["device"]
		if _, seen := states[s.Backend]; !seen && !unconfirmed[s.ID] {
			states[s.Backend] = nil
			if b, err := m.Backend(s.Backend); err == nil {
				if dl, ok := b.(backend.DeviceLister); ok {
					if ds, err := dl.Devices(ctx); err == nil {
						states[s.Backend] = map[string]backend.DeviceState{}
						for _, d := range ds {
							states[s.Backend][d.ID] = d
						}
					}
				}
			}
		}
		known := states[s.Backend]
		confirmed := known != nil && !unconfirmed[s.ID]
		d, ok := known[dev]
		switch {
		case confirmed && s.State == store.Ready && !d.Running:
			state := "missing"
			if ok {
				state = d.State
			}
			if m.setDeviceState(s, store.Lost, "device.lost", "device is "+state) {
				changes = append(changes, s.ID+": lost ("+state+")")
			}
		case confirmed && s.State == store.Lost && d.Running:
			if m.setDeviceState(s, store.Ready, "device.back", "device is running again") {
				changes = append(changes, s.ID+": ready again")
			}
		case s.State == store.Lost && m.LostClose > 0:
			closed, err := m.closeExpiredLost(ctx, s)
			if err != nil {
				failures = append(failures, fmt.Errorf("close lost session %s: %w", s.ID, err))
			} else if closed {
				changes = append(changes, s.ID+": closed (device lost)")
			}
		}
	}
	return changes, errors.Join(failures...)
}

var errLostChanged = errors.New("lost state changed meanwhile")

func (m *Manager) closeExpiredLost(ctx context.Context, s *store.Session) (bool, error) {
	stamp, _ := s.Stats[statLostSince].(string)
	since, _ := time.Parse(time.RFC3339Nano, stamp)
	if !since.IsZero() && time.Since(since) <= m.LostClose {
		return false, nil
	}
	x, err := m.Store.Update(s.ID, func(x *store.Session) error {
		current, _ := x.Stats[statLostSince].(string)
		if x.State != store.Lost || current != stamp {
			return errLostChanged
		}
		if since.IsZero() {
			// Older records have no loss time, so give them a full grace period.
			x.Stats[statLostSince] = time.Now().UTC().Format(time.RFC3339Nano)
		} else {
			queueClose(x, fmt.Sprintf("the device was lost for more than %s", m.LostClose))
		}
		return nil
	})
	if errors.Is(err, errLostChanged) {
		return false, nil
	}
	if err != nil || x.State != store.Releasing {
		return false, err
	}
	err = m.completeClose(ctx, store.Actor{Kind: "system", Name: "device-check"}, x)
	return err == nil, err
}

func (m *Manager) setDeviceState(s *store.Session, to store.State, event, why string) bool {
	// A save powers the device off temporarily while holding the release lock.
	unlock, err := m.Store.BeginRelease(s.ID)
	if err != nil {
		return false
	}
	defer unlock()
	from := s.State
	x, err := m.Store.Update(s.ID, func(x *store.Session) error {
		if x.State != from || !x.LastActive.Equal(s.LastActive) {
			return errors.New("changed meanwhile")
		}
		x.State, x.Reason = to, ""
		if to == store.Lost {
			delete(x.Stats, statInstalledApp)
			x.Stats[statLostSince] = time.Now().UTC().Format(time.RFC3339Nano)
			x.Reason = why
		} else {
			delete(x.Stats, statLostSince)
		}
		return nil
	})
	if err != nil {
		return false
	}
	l, done := m.logger(x, store.Actor{Kind: "system", Name: "device-check"})
	defer done()
	if to == store.Lost {
		go m.sessionEnding(context.Background(), x.ID)
		l.Warn("device stopped under the session", "event", event, "device", x.Endpoints["device"], "reason", why)
	} else {
		l.Info("device back", "event", event, "device", x.Endpoints["device"])
	}
	return true
}

// OnSessionEnding registers fn, called with a session's ID when the session starts releasing or loses its device,
// before the device goes back: what drives the device on the session's behalf outside the Manager (the WebDriver
// gateway's on-device automation server) stops there. fn must honor its context.
func (m *Manager) OnSessionEnding(fn func(ctx context.Context, id string)) {
	m.endingMu.Lock()
	defer m.endingMu.Unlock()
	m.ending = append(m.ending, fn)
}

func (m *Manager) sessionEnding(ctx context.Context, id string) {
	m.endingMu.Lock()
	hooks := slices.Clone(m.ending)
	m.endingMu.Unlock()
	if len(hooks) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sessionEndingWait)
	defer cancel()
	for _, fn := range hooks {
		fn(ctx, id)
	}
}

// sessionEndingWait bounds the ending hooks of one session (stopping an automation server takes seconds).
const sessionEndingWait = 30 * time.Second

// Entry is one line of a session's timeline: an Graftdeck event or an agent's call through the backend's MCP server.
type Entry struct {
	Time   time.Time      `json:"ts"`
	Source string         `json:"source"` // Graftdeck | mcp
	Level  string         `json:"level"`
	Event  string         `json:"event"`
	Actor  string         `json:"actor,omitempty"`
	Msg    string         `json:"msg,omitempty"`
	OK     *bool          `json:"ok,omitempty"`
	MS     int64          `json:"duration_ms,omitempty"`
	Fields map[string]any `json:"fields,omitempty"`
}

// Timeline merges the session's events with the agent calls the backend audited for its device during its lifetime,
// oldest first. An audit the backend cannot give is left out (the events still come).
func (m *Manager) Timeline(ctx context.Context, id string) ([]Entry, error) {
	s, err := m.Store.Get(id)
	if err != nil {
		return nil, err
	}
	out, err := m.events(id)
	if err != nil {
		return nil, err
	}
	// Graftdeck's own device tool calls are already events (tool.<name>, with the agent's name); the backend audits the
	// same calls under Graftdeck's key, so those are left out: what remains is agents that went to the backend directly
	mine := map[string][]time.Time{}
	visible := out[:0]
	for _, e := range out {
		if e.Event == secretProbeEvent {
			// An empty password-field probe is audited as a type call too. The timeline shows the secret call once.
			mine["type"] = append(mine["type"], e.Time)
			continue
		}
		visible = append(visible, e)
		if strings.HasPrefix(e.Event, "tool.") {
			mine[strings.TrimPrefix(e.Event, "tool.")] = append(mine[strings.TrimPrefix(e.Event, "tool.")], e.Time)
		}
	}
	out = visible
	isMine := func(tool string, t time.Time) bool {
		for _, x := range mine[tool] {
			if d := x.Sub(t); d > -5*time.Second && d < 5*time.Second {
				return true
			}
		}
		return false
	}
	if b, err := m.Backend(s.Backend); err == nil {
		reused, _ := b.(interface{ ReusesDeviceName(string) bool })
		// The engine audit identifies a phone by name. A lease may have
		// expired before Graftdeck closed the session record.
		if au, ok := b.(backend.Auditor); ok && (reused == nil || !reused.ReusesDeviceName(s.Endpoints["device"])) {
			if es, err := au.Audit(ctx); err == nil {
				end := time.Now().UTC().Add(time.Minute)
				if s.Closed != nil {
					end = *s.Closed
				}
				for _, e := range es {
					if e.Device != s.Endpoints["device"] || e.Time.Before(s.Created) || e.Time.After(end) || e.Tool == "" || isMine(e.Tool, e.Time) {
						continue
					}
					lvl := "INFO"
					if e.OK != nil && !*e.OK {
						lvl = "ERROR"
					}
					out = append(out, Entry{Time: e.Time, Source: "mcp", Level: lvl, Event: "mcp." + e.Tool, Actor: "agent:" + e.Who,
						OK: e.OK, MS: e.MS, Fields: map[string]any{"mcp_session": e.Session, "scope": e.Scope}})
				}
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Time.Before(out[j].Time) })
	return out, nil
}

func (m *Manager) events(id string) ([]Entry, error) {
	b, err := os.ReadFile(filepath.Join(m.Store.Dir(id), "events.jsonl"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []Entry{}, nil
		}
		return nil, err
	}
	out := []Entry{}
	for _, line := range bytes.Split(b, []byte("\n")) {
		var raw map[string]any
		if json.Unmarshal(line, &raw) != nil {
			continue
		}
		e := Entry{Source: "graftdeck", Fields: map[string]any{}}
		for k, v := range raw {
			switch k {
			case "ts":
				e.Time, _ = time.Parse(time.RFC3339Nano, fmt.Sprint(v))
			case "level":
				e.Level = fmt.Sprint(v)
			case "event":
				e.Event = fmt.Sprint(v)
			case "actor":
				e.Actor = fmt.Sprint(v)
			case "msg":
				e.Msg = fmt.Sprint(v)
			case "duration_ms":
				if f, ok := v.(float64); ok {
					e.MS = int64(f)
				}
			case "ok":
				if bv, ok := v.(bool); ok {
					e.OK = &bv
				}
			case "component", "session_id":
			default:
				e.Fields[k] = v
			}
		}
		out = append(out, e)
	}
	return out, nil
}

func (m *Manager) live(id string) (*store.Session, error) {
	s, err := m.Store.Get(id)
	if err != nil {
		return nil, err
	}
	switch s.State {
	case store.Ready:
		return s, nil
	case store.Lost:
		return nil, fmt.Errorf("session %s lost its device (%s): close it and open a new one", id, s.Reason)
	}
	return nil, fmt.Errorf("session %s is %s, not ready", id, s.State)
}

func (m *Manager) liveBackend(id string) (*store.Session, backend.Backend, error) {
	s, err := m.live(id)
	if err != nil {
		return nil, nil, err
	}
	b, err := m.Backend(s.Backend)
	return s, b, err
}

func (m *Manager) fail(s *store.Session, l *slog.Logger, stepName string, err error) error {
	l.Error("session failed", "event", "session.failed", "step", stepName, "err", err.Error())
	if _, qerr := m.queueRelease(s.ID, s.Endpoints["device"], store.Failed, stepName+": "+err.Error()); qerr != nil {
		l.Warn("release not queued", "event", "device.release", "err", qerr.Error())
	} else {
		if rerr := m.releasePending(context.Background(), s.ID); rerr != nil {
			l.Warn("release after failure failed", "event", "device.release", "err", rerr.Error())
		}
	}
	return fmt.Errorf("%s: %w", stepName, err)
}

func toInt(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	}
	return 0
}

// Exec runs one shell command in the session's backend (the panel's command box); the command and its exit code are
// recorded in the session's timeline under the actor.
func (m *Manager) Exec(ctx context.Context, actor store.Actor, id, cmd string, w io.Writer) (int, error) {
	o, err := m.begin(id, "exec", actor)
	if err != nil {
		return -1, err
	}
	defer o.done()
	start := time.Now()
	code, err := o.b.Exec(ctx, cmd, w)
	if err != nil {
		o.l.Error("command failed", "event", "exec", "ok", false, "cmd", cmd, "err", err.Error(), logx.Since(start))
		return code, err
	}
	o.l.Info("command run", "event", "exec", "ok", code == 0, "cmd", cmd, "exit", code, logx.Since(start))
	m.touch(id, nil)
	return code, nil
}

// DeviceTools lists the device tools the session's backend offers through its own MCP server (none: ErrNotSupported).
func (m *Manager) DeviceTools(ctx context.Context, backendName string) ([]backend.ToolDef, error) {
	b, err := m.Backend(backendName)
	if err != nil {
		return nil, err
	}
	dt, ok := b.(backend.DeviceTools)
	if !ok {
		return nil, ErrNotSupported{b.Name(), "device tools (tap, type, snapshot)"}
	}
	return dt.DeviceTools(ctx)
}

// CallDeviceTool runs a backend device tool on the session's own device and records it in the session's timeline
// (tool, actor, duration, ok, and an action's replay step: replay.go). It takes no operation lock: an agent may read
// or tap the screen while a build runs.
func (m *Manager) CallDeviceTool(ctx context.Context, actor store.Actor, id, tool string, args map[string]any) (json.RawMessage, error) {
	s, b, err := m.liveBackend(id)
	if err != nil {
		return nil, err
	}
	if tool == "nfc_tag" || tool == backend.NFCPanelTagTool || tool == "nfc_apdu" {
		if s.Backend != "android" {
			if tool == backend.NFCPanelTagTool && args["action"] == "status" {
				return backend.NFCUnsupportedStatus()
			}
			return nil, backend.ErrUnsupported{Backend: s.Backend, Op: "simulate NFC", Why: backend.NFCIOSNote}
		}
		if args["action"] == "present" && (args["package"] == nil || args["package"] == "") {
			if pkg := sessionNFCApp(s); pkg != "" {
				args = maps.Clone(args)
				args["package"] = pkg
			}
		}
	}
	dt, ok := b.(backend.DeviceTools)
	if !ok {
		return nil, ErrNotSupported{b.Name(), "device tools (tap, type, snapshot)"}
	}
	if bound(actor) && !m.readsOnly(ctx, b, dt, tool, args) {
		// Registered first, then checked: a take-over in between finds this call, or this call finds the hold.
		var stop func()
		ctx, stop = m.stoppable(ctx, id)
		defer stop()
		if err := m.StillFree(id, actor, tool); err != nil {
			return nil, err
		}
	}
	defer m.toolStarted(id)()
	l, done := m.logger(s, actor)
	defer done()
	start := time.Now()
	r, err := dt.CallDeviceTool(backend.WithLeaseSession(ctx, id), backend.Device{ID: s.Endpoints["device"]}, tool, args)
	isErr := false
	if err == nil {
		var res struct {
			IsError bool `json:"isError"`
		}
		_ = json.Unmarshal(r, &res)
		isErr = res.IsError
	}
	if held := (ErrHeld{}); (err != nil || isErr) && errors.As(context.Cause(ctx), &held) {
		err, isErr = held, false // TakeOver ended the call; an Android batch answers what it had done, not why it ended
	}
	err = hideReplayVars(ctx, err) // before the log below and the caller's
	step, shown := m.record(ctx, id, tool, args, r, err != nil || isErr)
	summary := summarizeArgs(shown)
	if err != nil {
		l.Error("device tool failed", "event", "tool."+tool, "ok", false, "args", summary, logx.Since(start), "err", err.Error())
		return nil, err
	}
	attrs := []any{"event", "tool." + tool, "ok", !isErr, "args", summary, logx.Since(start)}
	if step != nil {
		attrs = append(attrs, "replay", step)
	}
	l.Info("device tool", attrs...)
	m.touch(id, func(x *store.Session) { x.Stats["tool_calls"] = toInt(x.Stats["tool_calls"]) + 1 })
	return r, nil
}

// sessionNFCApp prefers the most recent session launch and supports older sessions with only "app".
func sessionNFCApp(s *store.Session) string {
	if recent, ok := s.Stats[statAppBundles].([]any); ok && len(recent) != 0 {
		if pkg, ok := recent[0].(string); ok && pkg != "" {
			return pkg
		}
	}
	pkg, _ := s.Stats["app"].(string)
	return pkg
}

// summarizeArgs keeps a tool call's arguments readable in the timeline: short values as they are, long ones cut
// (text typed into a field stays visible unless record masked it as a secret; a pasted file does not flood the log).
func summarizeArgs(args map[string]any) string {
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		v := fmt.Sprint(args[k])
		if b, err := json.Marshal(args[k]); err == nil {
			v = string(b)
		}
		if len(v) > 80 {
			v = v[:80] + "…"
		}
		parts = append(parts, k+"="+v)
	}
	return strings.Join(parts, " ")
}

// StatReleased marks a failed session whose device was released.
const StatReleased = "device_released"

func (m *Manager) markReleased(id string) {
	_, _ = m.Store.Update(id, func(x *store.Session) error {
		if x.Stats == nil {
			x.Stats = map[string]any{}
		}
		x.Stats[StatReleased] = true
		return nil
	})
}

// releaseLeftovers releases the devices of sessions that failed in the last day without their device being released:
// Graftdeck stopped while it was releasing it (seen on 11 Dec: a restart one minute after a failed boot left the
// simulator running). It skips a session whose worker still runs (it may be releasing it right now).
func (m *Manager) releaseLeftovers(ctx context.Context) int {
	all, err := m.Store.List(false)
	if err != nil {
		return 0
	}
	n := 0
	for _, s := range all {
		if s.State == store.Releasing {
			var busy store.ErrBusy
			if err := m.releasePending(ctx, s.ID); err == nil {
				n++
			} else if errors.As(err, &busy) && busy.Holder == "release" {
				// Another process (graftdeck down, a second serve) is releasing it right now; it finishes the release or
				// leaves the session Releasing for the next sweep. Not a failure: a Windows 11 test PC logged it as one
				// 45 times by 15 Dec 2026, each within a second of a graftdeck down that closed the session.
				logx.For("session").Debug("release already running elsewhere", "event", "device.release", "session_id", s.ID)
			} else {
				logx.For("session").Warn("release retry failed", "event", "device.release", "session_id", s.ID, "err", err.Error())
			}
			continue
		}
		dev := s.Endpoints["device"]
		if s.State != store.Failed || dev == "" || s.Closed == nil || time.Since(*s.Closed) > 24*time.Hour {
			continue
		}
		if done, _ := s.Stats[StatReleased].(bool); done || !store.WorkerGone(s.Worker) {
			continue
		}
		b, err := m.Backend(s.Backend)
		if err != nil {
			continue
		}
		l, finish := m.logger(s, store.Actor{Kind: "system", Name: "reaper"})
		rctx, cancel := step(ctx, m.Timeouts.Release)
		err = b.Release(backend.WithLeaseSession(rctx, s.ID), backend.Device{ID: dev})
		cancel()
		if err != nil {
			l.Warn("releasing a failed session's device failed", "event", "device.release", "device", dev, "err", err.Error())
		} else {
			m.markReleased(s.ID)
			l.Info("released the device a failed session left behind", "event", "device.release", "device", dev)
			n++
		}
		finish()
	}
	return n
}

// Revoking the viewer prefix also ends shares and links issued through MCP.
func (m *Manager) RevokeViewer(ctx context.Context, who string, match func(string) bool) error {
	live, err := m.Store.List(true)
	if err != nil {
		return err
	}
	var errs []error
	for _, x := range live {
		if !match(x.Org) || x.Endpoints["device"] == "" {
			continue
		}
		if lv, ok := m.Backends[x.Backend].(backend.LiveViewer); ok && lv.DeviceUI() != "" {
			errs = append(errs, lv.RevokeLinks(ctx, backend.Device{ID: x.Endpoints["device"]}, linkLabel(x.ID)+"-"+viewerKey(who)))
		}
	}
	return errors.Join(errs...)
}

// sourceCompatible tells whether the engine can take what a source turned out to be: a built app it can install, or a
// project it can build.
func (m *Manager) sourceCompatible(b backend.Backend, project string, app *projects.Unpacked) error {
	if app != nil {
		switch {
		case app.Kind == "app":
			if err := m.appCompatibility(b, path.Base(app.App), app.Platform); err != nil {
				return err
			}
		case app.Platform == "android" && b.Name() != "android":
			return fmt.Errorf("Android Gradle projects require the android engine; %s cannot build them", b.Name())
		case app.Platform == "ios" && b.Name() == "android":
			return errors.New("iOS projects require an iOS engine. Select x86sim or xnulinux")
		}
	}
	if project != "" && (app == nil || app.Kind != "app") {
		if checker, ok := b.(interface{ CheckBuildSource(context.Context) error }); ok {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			return checker.CheckBuildSource(ctx)
		}
	}
	return nil
}

// setSource records a session's project and what it holds, replacing what an earlier source left.
func setSource(x *store.Session, project, sourceKey string, app *projects.Unpacked) {
	x.Project = project
	if sourceKey != "" {
		x.Stats[statProjectSource] = sourceKey
	}
	for _, k := range []string{StatPrebuiltApp, StatPrebuiltBundle, StatScheme, StatAppPlatform} {
		delete(x.Stats, k)
	}
	if app == nil {
		return
	}
	if app.Kind == "app" {
		x.Stats[StatPrebuiltApp], x.Stats[StatPrebuiltBundle] = app.App, app.BundleID
	}
	if app.Scheme != "" {
		x.Stats[StatScheme] = app.Scheme
	}
	if app.Platform != "" {
		x.Stats[StatAppPlatform] = app.Platform
	}
}

// replaceSource gives a ready session the project of a new upload, under the session's operation lock.
func (m *Manager) replaceSource(o *op, resolve func(reserve func() error) (string, *projects.Unpacked, error), src projects.Source) error {
	if src.Upload == "" || src.Git != "" || src.Project != "" {
		return errors.New("a running session takes new code as an upload (upload_start); a git repository or folder needs session_open")
	}
	if o.s.State != store.Ready {
		return fmt.Errorf("the device is %s: new code needs a ready device", o.s.State)
	}
	if resolve == nil {
		return errors.New("uploads are not available on this server")
	}
	project, app, err := resolve(func() error { return nil })
	if err == nil {
		err = m.sourceCompatible(o.b, project, app)
	}
	if err != nil {
		o.l.Error("new code refused", "event", "project.replace", "ok", false, "upload", src.Upload, "err", err.Error())
		return err
	}
	key := projectSourceKey(src, o.s.Owner, project, app)
	updated, err := m.Store.Update(o.s.ID, func(x *store.Session) error {
		if x.State != store.Ready {
			return fmt.Errorf("the device is %s: new code needs a ready device", x.State)
		}
		setSource(x, project, key, app)
		return nil
	})
	if err != nil {
		return err
	}
	o.s = updated
	o.l.Info("new code for the session", "event", "project.replace", "ok", true, "upload", src.Upload)
	return nil
}
