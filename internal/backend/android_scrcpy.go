package backend

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/logx"
)

type scrcpyDeviceKey struct{ state, device string }

// Backend instances for the panel and tools can refer to the same device.
var androidScrcpySessions = struct {
	sync.Mutex
	devices map[scrcpyDeviceKey]*androidScrcpySession
	budgets map[scrcpyDeviceKey]*scrcpyVideoBudget
}{
	devices: make(map[scrcpyDeviceKey]*androidScrcpySession),
	budgets: make(map[scrcpyDeviceKey]*scrcpyVideoBudget),
}

type scrcpyViewer struct {
	owner   string
	waiting bool
}

type androidScrcpySession struct {
	ctx              context.Context
	cancel           context.CancelFunc
	lease            string // the session its viewers watch for (WithLeaseSession), carried into its own context
	ready, done      chan struct{}
	startErr, endErr error // published by ready and done respectively

	// Protected by androidScrcpySessions.Mutex.
	refs int
	idle *time.Timer

	mu           sync.Mutex
	size, native scrcpySize
	lastKey      []byte
	resetPending bool
	viewers      map[chan []byte]scrcpyViewer

	audio scrcpyAudio

	control     net.Conn
	gate        chan struct{} // serializes control writes and pointer state
	pointers    map[scrcpyPointerKey]scrcpyPointer
	nextPointer uint64
	cfg         config.AndroidScrcpy
}

func (a *Android) acquireScrcpy(ctx context.Context, d Device, start scrcpyStart) (*androidScrcpySession, func(), error) {
	cfg := a.cfg.Scrcpy
	if cfg.Enabled != "on" && cfg.Enabled != "auto" {
		return nil, nil, errScrcpyOff
	}
	if !a.owns(d.ID) {
		return nil, nil, errors.New("invalid Android session device ID")
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}

	key := scrcpyDeviceKey{a.state, d.ID}
	m := &androidScrcpySessions
	// a viewer whose session no longer leases the device starts and joins nothing
	if err := a.checkLease(ctx, d.ID); err != nil {
		return nil, nil, err
	}
	lease := leaseSession(ctx)
	m.Lock()
	s := m.devices[key]
	if s != nil && s.lease != lease {
		// a screen started for another session (or for a link that names none) is not shared: the device's lease
		// decides who sees it, and the server's own calls carry the session that started it. One whose session no
		// longer leases the device is ended, so the current session's next try starts its own.
		m.Unlock()
		if s.lease != "" && a.checkLease(WithLeaseSession(context.WithoutCancel(ctx), s.lease), d.ID) != nil {
			s.cancel()
		}
		return nil, nil, errAndroidLeaseEnded
	}
	if s == nil {
		life, cancel := context.WithCancel(context.Background())
		if lease != "" {
			life = WithLeaseSession(life, lease)
		}
		s = &androidScrcpySession{
			ctx: life, cancel: cancel, lease: lease, cfg: cfg, ready: make(chan struct{}), done: make(chan struct{}),
			viewers: make(map[chan []byte]scrcpyViewer), gate: make(chan struct{}, 1),
			pointers: make(map[scrcpyPointerKey]scrcpyPointer),
		}
		m.devices[key] = s
		// Reconnects and device-side restarts share one allowance until release.
		budget := m.budgets[key]
		if budget == nil {
			budget = &scrcpyVideoBudget{rate: cfg.VideoBytesPerSecond, burst: cfg.VideoBurstBytes, maxConfig: a.cfg.MaxCodecConfigBytes}
			m.budgets[key] = budget
		}
		go s.run(key, d, a.cfg.MaxFrameBytes, budget, start)
	}
	s.refs++
	if s.idle != nil {
		s.idle.Stop()
		s.idle = nil
	}
	m.Unlock()
	release := s.releaser(cfg)
	select {
	case <-ctx.Done():
		release()
		return nil, nil, ctx.Err()
	case <-s.ready:
		if s.startErr != nil {
			release()
			return nil, nil, s.startErr
		}
		if s.ctx.Err() != nil {
			release()
			return nil, nil, errors.New("scrcpy session is closing")
		}
		return s, release, nil
	}
}

func (a *Android) stopScrcpy(ctx context.Context, d Device) error {
	m := &androidScrcpySessions
	key := scrcpyDeviceKey{a.state, d.ID}
	m.Lock()
	s := m.devices[key]
	delete(m.budgets, key)
	if s != nil {
		s.cancel()
	}
	m.Unlock()
	if s != nil {
		select {
		case <-s.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func (s *androidScrcpySession) run(key scrcpyDeviceKey, d Device, maxFrame int, budget *scrcpyVideoBudget, start scrcpyStart) {
	startCtx, cancel := context.WithTimeout(s.ctx, config.Dur(s.cfg.StartTimeout))
	sockets, err := start(s.ctx, startCtx, d)
	video := scrcpyVideo{}
	if err == nil {
		s.control = sockets.control
		s.native = scrcpySize{sockets.nativeWidth, sockets.nativeHeight}
		deadline, _ := startCtx.Deadline()
		_ = sockets.video.SetReadDeadline(deadline)
		stop := context.AfterFunc(s.ctx, func() {
			_ = sockets.video.Close()
			_ = sockets.control.Close()
			if sockets.audio != nil {
				_ = sockets.audio.Close()
			}
		})
		if sockets.audio != nil {
			go s.audio.read(sockets.audio, d.ID)
		} else {
			s.audio.finish(scrcpyAudioOff)
		}
		defer stop()
		go func() {
			// This integration never requests clipboard data or acknowledgements.
			// Either unsolicited data or EOF means control is lost.
			var unused [1]byte
			_, _ = io.ReadFull(s.control, unused[:])
			s.cancel()
		}()

		err = s.readVideo(sockets.video, &video, maxFrame, budget, true)
		if err == nil {
			_ = sockets.video.SetReadDeadline(time.Time{})
		}
	}
	if startCtx.Err() != nil {
		err = startCtx.Err()
	}
	cancel()
	s.startErr = err
	close(s.ready)

	if err == nil {
		err = s.readVideo(sockets.video, &video, maxFrame, budget, false)
	}
	if errors.Is(err, errScrcpyVideoBudget) {
		logx.For("android").Warn("scrcpy video stopped", "event", "android.scrcpy.video_budget", "device", d.ID, "reason", err.Error())
	}
	keepFailure := s.ctx.Err() == nil && s.startErr != nil &&
		!errors.Is(s.startErr, errScrcpyMissing) && !errors.Is(s.startErr, errScrcpyVideoBudget) &&
		!errors.Is(s.startErr, errAndroidLeaseEnded) // a start for an ended lease says nothing of the device
	s.cancel()
	s.endErr = err
	// A start that failed never read the audio socket; a stream still on ends with the session.
	s.audio.finish(scrcpyAudioFailed)
	// Readers and writers are woken by cancellation. Wait for cleanup before
	// another job may start this device's server.
	sockets.close()
	forget := func() {
		m := &androidScrcpySessions
		m.Lock()
		defer m.Unlock()
		if m.devices[key] == s {
			delete(m.devices, key)
		}
	}
	if keepFailure {
		time.AfterFunc(config.Dur(s.cfg.RetryAfter), forget)
	} else {
		forget()
	}
	close(s.done)
}

func (s *androidScrcpySession) readVideo(r io.Reader, video *scrcpyVideo, maxFrame int, budget *scrcpyVideoBudget, first bool) error {
	if first {
		var codec [4]byte
		if _, err := io.ReadFull(r, codec[:]); err != nil {
			return err
		}
		if string(codec[:]) != "h264" {
			return errors.New("scrcpy did not start an H.264 stream")
		}
	}
	for {
		p, err := readScrcpyPacket(r, maxFrame, budget)
		if err != nil {
			return err
		}
		unit, err := video.frame(p, maxFrame, budget)
		if err != nil {
			return err
		}
		if p.size.width != 0 {
			s.mu.Lock()
			s.size, s.lastKey = p.size, nil
			s.mu.Unlock()
		}
		if unit != nil {
			s.publish(unit, p.key)
			if first {
				return nil
			}
		}
	}
}

func (s *androidScrcpySession) publish(unit []byte, key bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastKey = nil
	if key {
		s.lastKey, s.resetPending = unit, false
	}
	for viewer, state := range s.viewers {
		if state.waiting && !key {
			continue
		}
		select {
		case viewer <- unit:
			if state.waiting {
				state.waiting = false
				s.viewers[viewer] = state
			}
		default:
			// Ending the slow stream lets it reconnect at a new key frame
			// without dropping a reference frame from its current decoder.
			delete(s.viewers, viewer)
			close(viewer)
		}
	}
}

func (s *androidScrcpySession) subscribe(ctx context.Context, owner string) (<-chan []byte, func(), scrcpySize) {
	viewer := make(chan []byte, s.cfg.ViewerBuffer)
	s.mu.Lock()
	size := s.size
	reset := s.lastKey == nil && !s.resetPending
	s.viewers[viewer] = scrcpyViewer{owner: owner, waiting: s.lastKey == nil}
	if s.lastKey != nil {
		viewer <- s.lastKey
	}
	if reset {
		s.resetPending = true
	}
	s.mu.Unlock()
	if reset {
		// RESET_VIDEO restarts the encoder and produces config and a key
		// frame even when nothing on the device screen is changing.
		if err := s.send(ctx, []byte{scrcpyResetVideo}, nil); err != nil {
			s.mu.Lock()
			s.resetPending = false
			s.mu.Unlock()
		}
	}
	return viewer, func() {
		s.mu.Lock()
		delete(s.viewers, viewer)
		s.mu.Unlock()
	}, size
}

func (s *androidScrcpySession) withControl(ctx context.Context, fn func() error) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.ctx.Done():
		return s.ctx.Err()
	case s.gate <- struct{}{}:
		defer func() { <-s.gate }()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.ctx.Err(); err != nil {
		return err
	}
	return fn()
}

func (s *androidScrcpySession) writeControl(ctx context.Context, data []byte, check func() bool) error {
	deadline := time.Now().Add(config.Dur(s.cfg.ControlTimeout))
	if until, ok := ctx.Deadline(); ok {
		deadline = minTime(deadline, until)
	}
	if err := s.control.SetWriteDeadline(deadline); err != nil {
		s.cancel()
		return errors.New("scrcpy control socket closed")
	}
	// Interrupt a blocked write on revocation and finish setting the deadline
	// before the next writer can take the gate.
	interrupted := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		_ = s.control.SetWriteDeadline(time.Now())
		close(interrupted)
	})
	defer func() {
		if !stop() {
			<-interrupted
		}
	}()
	if err := checkAndroidInput(ctx, check); err != nil {
		return err
	}
	if n, err := s.control.Write(data); err != nil || n != len(data) {
		if n == 0 && ctx.Err() != nil {
			return ctx.Err()
		}
		// A partial message leaves the control protocol out of sync.
		s.cancel()
		return errors.New("scrcpy control write failed")
	}
	return nil
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func (s *androidScrcpySession) send(ctx context.Context, wire []byte, check func() bool) error {
	return s.withControl(ctx, func() error { return s.writeControl(ctx, wire, check) })
}

// releaser gives back one reference to the session; the last one starts its idle grace.
func (s *androidScrcpySession) releaser(cfg config.AndroidScrcpy) func() {
	m := &androidScrcpySessions
	return func() {
		m.Lock()
		defer m.Unlock()
		s.refs--
		if s.refs != 0 || s.ctx.Err() != nil {
			return
		}
		var idle *time.Timer
		idle = time.AfterFunc(config.Dur(cfg.IdleGrace), func() {
			m.Lock()
			defer m.Unlock()
			if s.idle == idle && s.refs == 0 {
				s.cancel()
			}
		})
		s.idle = idle
	}
}

// acquireReadyScrcpy takes a reference to the device's scrcpy session only when one is already up for this lease, in
// one step under the sessions' lock: an agent's input never starts scrcpy, also when a live screen's session ends
// between a check and the input (review of 14 Dec 2026).
func (a *Android) acquireReadyScrcpy(ctx context.Context, d Device) (*androidScrcpySession, func(), bool) {
	cfg := a.cfg.Scrcpy
	if cfg.Enabled != "on" && cfg.Enabled != "auto" || a.checkLease(ctx, d.ID) != nil {
		return nil, nil, false
	}
	m := &androidScrcpySessions
	m.Lock()
	defer m.Unlock()
	s := m.devices[scrcpyDeviceKey{a.state, d.ID}]
	if s == nil || s.lease != leaseSession(ctx) || s.ctx.Err() != nil {
		return nil, nil, false
	}
	select {
	case <-s.ready:
		if s.startErr != nil {
			return nil, nil, false
		}
	default:
		return nil, nil, false
	}
	s.refs++
	if s.idle != nil {
		s.idle.Stop()
		s.idle = nil
	}
	return s, s.releaser(cfg), true
}
