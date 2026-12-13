package backend

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/logx"
)

var scrcpySwipeID atomic.Uint64

var errAndroidInputGrant = errors.New("Android input grant changed")

type scrcpyPointerKey struct {
	owner string
	id    uint64
}

type scrcpyPointer struct {
	id       uint64
	point    scrcpyPoint
	size     scrcpySize
	lastMove time.Time
}

func (e androidInput) validate() error {
	switch e.Type {
	case "type", "paste":
		limit := scrcpyTypeBytes
		if e.Type == "paste" {
			limit = scrcpyClipboardBytes
		}
		if len(e.Text) == 0 || len(e.Text) > limit || !utf8.ValidString(e.Text) || strings.ContainsRune(e.Text, 0) {
			return fmt.Errorf("Android %s needs 1–%d bytes of UTF-8 text", e.Type, limit)
		}
	case "rotate":
	case "pointer":
		if e.Action != "down" && e.Action != "move" && e.Action != "up" && e.Action != "cancel" {
			return errors.New("Android pointer action must be down, move, up or cancel")
		}
		if e.PointerID > (1<<53)-1 || e.Width < 1 || e.Width > 65535 || e.Height < 1 || e.Height > 65535 ||
			e.X == nil || e.Y == nil || *e.X < 0 || *e.X >= e.Width || *e.Y < 0 || *e.Y >= e.Height {
			return errors.New("invalid Android pointer position or ID")
		}
	default:
		_, err := e.args()
		return err
	}
	return nil
}

func checkAndroidInput(ctx context.Context, check func() bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if check != nil && !check() {
		return errAndroidInputGrant
	}
	return ctx.Err()
}

func (a *Android) dispatchAndroidInput(ctx context.Context, d Device, e androidInput, owner string, check func() bool, start scrcpyStart) error {
	if err := e.validate(); err != nil {
		return err
	}
	if e.Type == "pointer" && owner == "" {
		return errors.New("Android pointer input needs a viewer ID")
	}
	if e.Type == "pointer" && e.Transport == "screenrecord" {
		return errors.New("Android pointer events require scrcpy")
	}
	var startErr error
	if e.Transport != "screenrecord" {
		var s *androidScrcpySession
		var release func()
		began := time.Now()
		s, release, startErr = a.acquireScrcpy(ctx, d, start)
		// The first input of a session starts scrcpy; on the Windows test PC (14 Dec 2026) a session's first input took
		// 10-13 s and later ones 0.1-3 s. Log a slow start so the time is known, not guessed.
		if waited := time.Since(began); waited > time.Second {
			attrs := []any{"event", "android.input_scrcpy", "device", d.ID, "ms", waited.Milliseconds(), "ok", startErr == nil}
			if startErr != nil {
				attrs = append(attrs, "err", startErr.Error())
			}
			logx.For("android").Info("scrcpy for input took a while", attrs...)
		}
		if startErr == nil {
			defer release()
			return s.input(ctx, e, owner, check)
		}
	}
	if e.Type == "pointer" {
		return fmt.Errorf("Android pointer input unavailable: %w", startErr)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	args, err := e.args()
	if err != nil && e.Type != "rotate" && e.Type != "paste" {
		return err
	}
	t, err := a.transport(ctx, d)
	if err != nil {
		return err
	}
	switch e.Type {
	case "rotate":
		return a.rotateAndroidADB(ctx, t, check)
	case "paste":
		return a.pasteAndroidADB(ctx, t, e.Text, check)
	default:
		if err := checkAndroidInput(ctx, check); err != nil {
			return err
		}
		_, err := a.output(ctx, "Android input", a.inputCommand(t, args))
		return err
	}
}

func (a *Android) rotateAndroidADB(ctx context.Context, t string, check func() bool) error {
	if err := checkAndroidInput(ctx, check); err != nil {
		return err
	}
	mode, err := a.output(ctx, "Android rotation", a.guest(t, "wm", "user-rotation"))
	if err != nil {
		return err
	}
	value, locked := strings.CutPrefix(mode, "lock ")
	if !locked {
		if mode != "free" {
			return errors.New("Android rotation state unavailable")
		}
		if err := checkAndroidInput(ctx, check); err != nil {
			return err
		}
		value, err = a.output(ctx, "Android user rotation", a.guest(t, "settings", "get", "system", "user_rotation"))
		if err != nil {
			return err
		}
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 0 || n > 3 {
		return errors.New("invalid Android rotation")
	}
	if err := checkAndroidInput(ctx, check); err != nil {
		return err
	}
	_, err = a.output(ctx, "rotate Android display", a.guest(t, "wm", "user-rotation", "lock", strconv.Itoa((n+1)%4)))
	return err
}

func (a *Android) pasteAndroidADB(ctx context.Context, t, value string, check func() bool) error {
	for _, ch := range value {
		if ch != '\n' && ch != '\t' && (ch < 32 || ch > 126) {
			return errors.New("Android paste needs scrcpy for Unicode text")
		}
	}
	// Android's input command interprets %s as a space and uses a key map.
	// Validate the whole paste before sending anything. Queueing the entire
	// script on the guest would let later steps run after the grant was removed.
	var steps []string
	for i := 0; i < len(value); {
		if len(steps) >= a.cfg.MaxPasteSteps {
			return errors.New("Android paste exceeds the ADB step limit")
		}
		if value[i] == '\n' || value[i] == '\t' {
			key := "KEYCODE_ENTER"
			if value[i] == '\t' {
				key = "KEYCODE_TAB"
			}
			steps = append(steps, androidWords("input", "keyevent", key))
			i++
			continue
		}
		end := min(i+256, len(value))
		if next := strings.IndexAny(value[i:end], "\n\t"); next >= 0 {
			end = i + next
		}
		if next := strings.Index(value[i:end], "%s"); next >= 0 {
			end = i + next + 1
		}
		steps = append(steps, androidWords("input", "text", strings.ReplaceAll(value[i:end], " ", "%s")))
		i = end
	}
	line := a.scrcpyADB(t, "shell", "-T", "sh")
	for _, step := range steps {
		if err := checkAndroidInput(ctx, check); err != nil {
			return err
		}
		if err := a.runCommand(ctx, "Android paste using adb", line, strings.NewReader(step+"\n"), nil, 0); err != nil {
			return errors.New("Android paste using adb failed")
		}
	}
	return nil
}

func (s *androidScrcpySession) input(ctx context.Context, e androidInput, owner string, check func() bool) error {
	switch e.Type {
	case "key":
		code := androidKeys[e.Key].code
		if code == 0 {
			n, _ := strconv.ParseUint(e.Key, 10, 32)
			code = uint32(n)
		}
		return s.send(ctx, append(scrcpyKey(scrcpyDown, code), scrcpyKey(scrcpyUp, code)...), check)
	case "type":
		return s.send(ctx, scrcpyText(e.Text), check)
	case "paste":
		return s.send(ctx, scrcpyPaste(e.Text), check)
	case "rotate":
		return s.send(ctx, []byte{scrcpyRotate}, check)
	case "pointer":
		action := byte(scrcpyUp)
		switch e.Action {
		case "down":
			action = scrcpyDown
		case "move":
			action = scrcpyMove
		}
		return s.touch(ctx, scrcpyPointerKey{owner, e.PointerID}, action, scrcpyPoint{*e.X, *e.Y}, scrcpySize{e.Width, e.Height}, true, check)
	case "tap":
		return s.withControl(ctx, func() error {
			if len(s.pointers) >= 10 {
				return errors.New("Android has too many active pointers")
			}
			p, size := s.legacyPoint(*e.X, *e.Y)
			s.nextPointer++
			down, up := scrcpyTouch(scrcpyDown, s.nextPointer, p, size), scrcpyTouch(scrcpyUp, s.nextPointer, p, size)
			return s.writeControl(ctx, append(down, up...), check)
		})
	case "swipe":
		return s.swipe(ctx, e, check)
	}
	return errors.New("invalid Android scrcpy input")
}

func (s *androidScrcpySession) videoSize() scrcpySize {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.size
}

func (s *androidScrcpySession) legacyPoint(x, y int) (scrcpyPoint, scrcpySize) {
	size := s.videoSize()
	native := s.native
	if native.width < 1 || native.height < 1 {
		native = size
	}
	if (size.width > size.height) != (native.width > native.height) {
		native.width, native.height = native.height, native.width
	}
	return scaleScrcpyPoint(scrcpyPoint{x, y}, native, size), size
}

func scaleScrcpyPoint(p scrcpyPoint, from, to scrcpySize) scrcpyPoint {
	return scrcpyPoint{
		min(to.width-1, int(int64(p.x)*int64(to.width)/int64(from.width))),
		min(to.height-1, int(int64(p.y)*int64(to.height)/int64(from.height))),
	}
}

func (s *androidScrcpySession) hasPointerViewer(owner string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, viewer := range s.viewers {
		if viewer.owner == owner {
			return true
		}
	}
	return false
}

func (s *androidScrcpySession) touch(ctx context.Context, key scrcpyPointerKey, action byte, point scrcpyPoint, size scrcpySize, browser bool, check func() bool) error {
	return s.withControl(ctx, func() error {
		p, active := s.pointers[key]
		current := s.videoSize()
		now := time.Now()
		if action == scrcpyDown {
			// scrcpy v5.0.1 and v5.1 (whose server protocol is the same) PointersState keeps at most ten Android pointers.
			if active || size != current || len(s.pointers) >= 10 || (browser && !s.hasPointerViewer(key.owner)) {
				return errors.New("Android pointer down could not be applied")
			}
			s.nextPointer++
			p.id = s.nextPointer
		} else if !active {
			return nil
		}
		if action == scrcpyMove && (size != current || now.Sub(p.lastMove) < config.Dur(s.cfg.MoveInterval)) {
			return nil
		}
		if action == scrcpyUp && size != current {
			point = scaleScrcpyPoint(p.point, p.size, current)
		}
		if err := s.writeControl(ctx, scrcpyTouch(action, p.id, point, current), check); err != nil {
			return err
		}
		if action == scrcpyUp {
			delete(s.pointers, key)
		} else {
			if action == scrcpyMove {
				p.lastMove = now
			}
			p.point, p.size = point, current
			s.pointers[key] = p
		}
		return nil
	})
}

func (s *androidScrcpySession) releasePointers(owner string) {
	ctx, cancel := context.WithTimeout(s.ctx, config.Dur(s.cfg.ControlTimeout))
	defer cancel()
	err := s.withControl(ctx, func() error {
		size := s.videoSize()
		for key, p := range s.pointers {
			if key.owner != owner {
				continue
			}
			point := scaleScrcpyPoint(p.point, p.size, size)
			if err := s.writeControl(ctx, scrcpyTouch(scrcpyUp, p.id, point, size), nil); err != nil {
				return err
			}
			delete(s.pointers, key)
		}
		return nil
	})
	if err != nil {
		// Remaining viewers cannot safely share a gesture with an unknown pointer state.
		s.cancel()
		logx.For("android").Warn("ended scrcpy after pointer cleanup failed", "event", "android.scrcpy.pointer_cleanup", "err", err.Error())
	}
}

func (s *androidScrcpySession) swipe(ctx context.Context, e androidInput, check func() bool) error {
	duration := e.DurationMS
	if duration == 0 {
		duration = 250
	}
	total := time.Duration(duration) * time.Millisecond
	// Separate legacy swipes from browser pointer ID namespaces.
	owner := "swipe-" + strconv.FormatUint(scrcpySwipeID.Add(1), 10)
	key := scrcpyPointerKey{owner: owner}
	start, size := s.legacyPoint(*e.X1, *e.Y1)
	end, _ := s.legacyPoint(*e.X2, *e.Y2)
	if err := s.touch(ctx, key, scrcpyDown, start, size, false, check); err != nil {
		return err
	}
	defer s.releasePointers(owner)
	span := time.NewTimer(total)
	defer span.Stop()
	moves := time.NewTicker(config.Dur(s.cfg.MoveInterval))
	defer moves.Stop()
	began := time.Now()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.ctx.Done():
			return s.ctx.Err()
		case <-span.C:
			return s.touch(ctx, key, scrcpyUp, end, size, false, check)
		case now := <-moves.C:
			elapsed := min(now.Sub(began), total)
			point := scrcpyPoint{
				start.x + int(int64(end.x-start.x)*int64(elapsed)/int64(total)),
				start.y + int(int64(end.y-start.y)*int64(elapsed)/int64(total)),
			}
			if err := s.touch(ctx, key, scrcpyMove, point, size, false, check); err != nil {
				return err
			}
		}
	}
}
