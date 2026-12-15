package webdriver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/logx"
)

const cleanupTimeout = 10 * time.Second
const brokerCleanupTimeout = 20 * time.Second // includes the automation backend's stop budget
const openTimeout = 30 * time.Minute

type sessionOpen struct {
	cancel context.CancelFunc
	done   chan struct{}
	ending bool // guarded by the server mutex
}

type closingSessionKey struct{}

type session struct {
	driven         Driven
	owner          Caller
	base           *url.URL
	innerID        string
	innerPath      string
	commandContext context.Context
	cancelCommands context.CancelFunc

	// The server mutex guards these fields.
	ready     bool
	closing   bool
	active    int
	drained   chan struct{}
	closed    chan struct{}
	idle      time.Duration
	idleTimer *time.Timer
	idleUntil time.Time
	ending    bool // the Graftdeck session is ending: Close must not take it down again
	opened    time.Time
	commands  int
	last      string // the last command's method and path
	stale     bool   // the device may have gone back to the pool: skip the inner DELETE
}

func (s *Server) createSession(w http.ResponseWriter, r *http.Request, caller Caller, body []byte) {
	candidates, err := sessionCandidates(body)
	if err != nil {
		writeError(w, "invalid argument", err.Error())
		return
	}

	s.mu.Lock()
	if s.stopping {
		s.mu.Unlock()
		writeError(w, "session not created", "WebDriver gateway is shutting down")
		return
	}
	s.pending.Add(1)
	s.mu.Unlock()
	defer s.pending.Done()

	ctx, cancel := context.WithTimeout(r.Context(), openTimeout)
	stop := context.AfterFunc(s.openContext, cancel)
	defer stop()
	defer cancel()

	reason := ""
	for _, candidate := range candidates {
		if ctx.Err() != nil || s.openContext.Err() != nil {
			break
		}
		d, why := s.openSession(ctx, caller, candidate)
		if why != "" {
			reason = why
		}
		if d != nil {
			writeValue(w, http.StatusOK, map[string]any{
				"sessionId": d.driven.Session, "capabilities": reportedCapabilities(candidate, d.driven),
			})
			return
		}
	}
	message := "could not create a device automation session"
	if reason != "" {
		// Say why when Graftdeck refused (a fresh Cuttlefish install without source builds answered only the line
		// above, hiding "backend.android.source_builds does not permit running Gradle here. Upload a prebuilt APK.").
		message += ": " + reason
	}
	writeError(w, "session not created", message)
}

// openReason is the first line of a refusal, at most 300 bytes: what MCP's session_open would answer the same caller.
func openReason(err error) string {
	msg, _, _ := strings.Cut(strings.TrimSpace(err.Error()), "\n")
	if len(msg) > 300 {
		msg = msg[:300]
	}
	return msg
}

// openSession answers the session, or nil and why it could not open when the reason is one a client can act on
// (Graftdeck's own refusal, such as an engine that cannot build the app); other failures answer an empty reason.
func (s *Server) openSession(ctx context.Context, caller Caller, candidate sessionCandidate) (*session, string) {
	inner := innerCapabilities(candidate.platform, candidate.caps)
	payload, err := json.Marshal(inner)
	if err != nil || int64(len(payload)) > s.opts.MaxBodyBytes {
		return nil, ""
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	opening := &sessionOpen{cancel: cancel, done: make(chan struct{})}
	var d *session
	track := func(driven Driven) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		id := driven.Session
		if !validID(id) || d != nil || s.opening[id] != nil || (s.sessions[id] != nil && !s.sessions[id].closing) {
			return errors.New("cannot track device automation allocation")
		}
		d = &session{driven: driven, owner: caller, idle: candidate.idle,
			drained: make(chan struct{}), closed: make(chan struct{})}
		s.opening[id] = opening
		return nil
	}

	published := false
	defer func() {
		if d != nil && !published {
			s.mu.Lock()
			d.ending = d.ending || opening.ending
			s.mu.Unlock()
			clean := context.WithValue(context.WithoutCancel(ctx), closingSessionKey{}, opening)
			err := s.teardown(clean, caller, d)
			s.mu.Lock()
			delete(s.opening, d.driven.Session)
			s.mu.Unlock()
			s.forget(d, err)
		}
		close(opening.done)
	}()

	driven, err := s.broker.Open(ctx, caller, candidate.caps, track)
	if err != nil || d == nil || driven.Session != d.driven.Session {
		if d != nil {
			d.ending = errors.Is(err, ErrSessionNotReady)
		}
		if err != nil && ctx.Err() == nil {
			return nil, openReason(err)
		}
		return nil, ""
	}
	d.driven = driven
	platform := strings.ToLower(driven.Platform)
	if platform != candidate.platform || ctx.Err() != nil || s.openContext.Err() != nil {
		return nil, ""
	}
	d.base, err = innerBase(driven.Inner)
	if err != nil {
		return nil, ""
	}
	if always := inner["capabilities"].(map[string]any)["alwaysMatch"].(Capabilities); platform == "ios" && driven.App != "" && always["bundleId"] == nil {
		// The client named no app: give WDA the one Graftdeck built and installed, as Appium's XCUITest driver
		// always does, or WDA's session drives whatever is in front (its own runner after it starts).
		if validateIOSBundle(driven.App) != nil {
			return nil, ""
		}
		always["bundleId"] = driven.App
		if payload, err = json.Marshal(inner); err != nil {
			return nil, ""
		}
	}
	reply, err := s.sendInner(ctx, http.MethodPost, innerURL(d.base, "/session", ""), nil, payload)
	if err != nil || reply.status >= 300 {
		return nil, ""
	}
	d.innerID = reply.sessionID()
	if !validID(d.innerID) {
		return nil, ""
	}
	d.innerPath = "/session/" + url.PathEscape(d.innerID)
	d.driven.Platform = platform

	if err := s.broker.Check(ctx, caller, driven.Session); err != nil {
		d.stale = errors.Is(err, ErrSessionNotReady)
		d.ending = d.stale
		return nil, ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping || ctx.Err() != nil {
		return nil, ""
	}
	d.commandContext, d.cancelCommands = context.WithCancel(context.Background())
	d.ready = true
	d.opened = time.Now()
	published = true
	delete(s.opening, driven.Session)
	s.sessions[driven.Session] = d
	s.pending.Add(1)
	s.armIdleLocked(d)
	return d, ""
}

func (s *Server) beginCommand(d *session, label string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping || !d.ready || d.closing {
		return false
	}
	d.active++
	d.commands++
	d.last = label
	s.stopIdleLocked(d)
	return true
}

func (s *Server) endCommand(d *session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d.active--
	if d.active == 0 {
		if d.closing {
			close(d.drained)
		} else {
			s.armIdleLocked(d)
		}
	}
}

func (s *Server) stopIdleLocked(d *session) {
	if d.idleTimer != nil {
		d.idleTimer.Stop()
		d.idleTimer = nil
	}
}

func (s *Server) armIdleLocked(d *session) {
	if d.idle == 0 {
		return
	}
	d.idleUntil = time.Now().Add(d.idle)
	d.idleTimer = time.AfterFunc(d.idle, func() {
		s.mu.Lock()
		expired := d.idleTimer != nil && !time.Now().Before(d.idleUntil) && s.claimCloseLocked(d)
		s.mu.Unlock()
		if expired {
			_ = s.closeSession(context.Background(), d.owner, d)
		}
	})
}

func (s *Server) claimCloseLocked(d *session) bool {
	if !d.ready || d.closing {
		return false
	}
	d.closing = true
	s.stopIdleLocked(d)
	d.cancelCommands()
	if d.active == 0 {
		close(d.drained)
	}
	return true
}

// closeSession is called only by the operation that claimed closure.
func (s *Server) closeSession(ctx context.Context, caller Caller, d *session) error {
	defer s.pending.Done()
	defer close(d.closed)
	waitCtx, cancel := context.WithTimeout(ctx, cleanupTimeout)
	defer cancel()
	select {
	case <-d.drained:
	case <-waitCtx.Done():
	}
	err := s.teardown(context.WithValue(ctx, closingSessionKey{}, d), caller, d)
	s.forget(d, err)
	if err != nil {
		// The client only learns that the close failed; the cause goes to the log (a DELETE answered 500 after 10 s on
		// the Windows test PC, 15 Dec 2026, with nothing logged to say why).
		logx.For("webdriver").Warn("WebDriver session close failed", "event", "webdriver.close_failed", "session_id", d.driven.Session,
			"err", strings.ReplaceAll(err.Error(), "\n", "; "))
	}
	return err
}

func (s *Server) teardown(ctx context.Context, caller Caller, d *session) error {
	var innerErr error
	if d.innerPath != "" && !d.stale {
		deleteCtx, cancel := context.WithTimeout(ctx, cleanupTimeout)
		reply, err := s.sendInner(deleteCtx, http.MethodDelete, innerURL(d.base, d.innerPath, ""), nil, nil)
		cancel()
		if err != nil {
			innerErr = fmt.Errorf("device automation server did not delete the session: %w", err)
		} else if reply.status >= 300 && !alreadyDeleted(reply) {
			innerErr = fmt.Errorf("device automation server did not delete the session (HTTP %d)", reply.status)
		}
	}
	closeCtx, cancel := context.WithTimeout(ctx, brokerCleanupTimeout)
	defer cancel()
	driven := d.driven
	if d.ending {
		driven.Attached = true // stop only the automation server: the session itself is already going down
	}
	if err := s.broker.Close(closeCtx, caller, driven); err != nil {
		return errors.Join(innerErr, fmt.Errorf("broker did not close the session: %w", err))
	}
	return innerErr
}

func alreadyDeleted(reply innerResponse) bool {
	value, _ := reply.object["value"].(map[string]any)
	return value["error"] == "invalid session id"
}

func (s *Server) forget(d *session, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// The broker can have released this ID to a new attachment while the old
	// cleanup was returning. Its table entry belongs to the new allocation.
	if s.sessions[d.driven.Session] == d {
		delete(s.sessions, d.driven.Session)
	}
	if s.stopping && err != nil {
		s.shutdownError = errors.Join(s.shutdownError, err)
	}
}

// End closes the WebDriver session that drives Graftdeck session id because that session is ending (released, or its
// device lost): its commands stop and the broker stops the automation server, without taking the session down
// again. It answers whether there was such a WebDriver session.
func (s *Server) End(ctx context.Context, id string) bool {
	// Manager.Down can call End from inside Broker.Close. Skip only that allocation;
	// a new attachment to the same ID still needs to stop before the device goes back.
	closing := ctx.Value(closingSessionKey{})
	s.mu.Lock()
	if opening := s.opening[id]; opening != nil {
		if closing == opening {
			s.mu.Unlock()
			return false
		}
		opening.ending = true
		opening.cancel()
		s.mu.Unlock()
		waitForClose(ctx, opening.done)
		return true
	}
	d := s.sessions[id]
	if d == nil || closing == d {
		s.mu.Unlock()
		return false
	}
	claimed := s.claimEndLocked(d, false)
	s.mu.Unlock()
	if claimed {
		_ = s.closeSession(ctx, d.owner, d)
	} else {
		waitForClose(ctx, d.closed)
	}
	return true
}

func waitForClose(ctx context.Context, done <-chan struct{}) {
	select {
	case <-done:
	case <-ctx.Done():
	}
}

func (s *Server) endStale(ctx context.Context, d *session) {
	s.mu.Lock()
	claimed := s.claimEndLocked(d, true)
	s.mu.Unlock()
	if claimed {
		_ = s.closeSession(ctx, d.owner, d)
	}
}

func (s *Server) claimEndLocked(d *session, stale bool) bool {
	if !s.claimCloseLocked(d) {
		return false
	}
	d.ending = true
	d.stale = stale
	return true
}

// Shutdown stops new sessions and closes all tracked allocations. Its context
// bounds the wait and the cleanup it starts. Broker operations must honor their
// contexts so that cancellation can drain in-flight work.
func (s *Server) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	if !s.stopping {
		s.stopping = true
		s.cancelOpens()
		for _, d := range s.sessions {
			if s.claimCloseLocked(d) {
				go s.closeSession(ctx, d.owner, d)
			}
		}
		go func() {
			s.pending.Wait()
			s.client.CloseIdleConnections()
			close(s.shutdownDone)
		}()
	}
	s.mu.Unlock()

	select {
	case <-s.shutdownDone:
		if releases, ok := s.broker.(interface{ Wait(context.Context) error }); ok {
			return errors.Join(s.shutdownError, releases.Wait(ctx))
		}
		return s.shutdownError
	case <-ctx.Done():
		return ctx.Err()
	}
}
