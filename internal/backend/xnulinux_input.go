package backend

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"os/exec"
	"sort"
	"strings"
	"time"
)

// Input for the hosted macOS. xnulinux's XnuInput kext is a HID keyboard and an absolute pointer whose events come
// from the Linux host: evdev records {u16 type, u16 code, s32 value} appended to the file xnu.ko was loaded with
// (its input_in parameter), a SYN_REPORT ending each report. Graftdeck writes those records itself over one SSH
// command per call, so the Linux host needs no tool of xnulinux's for it. The pointer's image is not part of the
// screen xnu.ko dumps (macOS draws it on a layer of its own): a move alone changes nothing in HostedScreen.

// XNUInputGap is the pause after each input report. macOS takes a key or button that goes down and up in the same
// instant as nothing, and it scales wheel turns by their rate; xnulinux's own xnu-input.py waits as long.
var XNUInputGap = 20 * time.Millisecond

// XNUInputLimits bound one HostedInput call, so a caller cannot hold the input queue for minutes.
var XNUInputLimits = struct{ Events, TextRunes, Notches, Clicks int }{Events: 500, TextRunes: 2000, Notches: 200, Clicks: 3}

// hostedInputSlot keeps two callers' reports apart: a button one of them holds must not meet the other's move.
var hostedInputSlot = make(chan struct{}, 1)

const (
	evSyn, evKey, evRel, evAbs = 0, 1, 2, 3
	absAxisX, absAxisY         = 0, 1
	relHWheel, relWheel        = 6, 8
	absAxisMax                 = 32767 // the tablet's range across the screen, each way
	xnuParams                  = "/sys/module/xnu/parameters"
)

var pointerButtons = map[string]uint16{"": 0x110, "left": 0x110, "right": 0x111, "middle": 0x112}

// keyNames are the names a person or an agent writes (lower case); Linux key codes (input-event-codes.h).
var keyNames = map[string]uint16{
	"esc": 1, "escape": 1, "backspace": 14, "delete": 14, "tab": 15, "return": 28, "enter": 28, "ctrl": 29, "control": 29,
	"shift": 42, "rshift": 54, "alt": 56, "option": 56, "opt": 56, "space": 57, "capslock": 58, "cmd": 125, "command": 125,
	"meta": 125, "rcmd": 126, "rctrl": 97, "ralt": 100, "roption": 100, "up": 103, "left": 105, "right": 106, "down": 108,
	"home": 102, "end": 107, "pageup": 104, "pagedown": 109, "forwarddelete": 111,
	"f1": 59, "f2": 60, "f3": 61, "f4": 62, "f5": 63, "f6": 64, "f7": 65, "f8": 66, "f9": 67, "f10": 68, "f11": 87, "f12": 88,
}

// keyCodes are a browser's KeyboardEvent.code values, so a page can pass what it gets. "Delete" here is the forward
// delete of a PC keyboard; the Mac's delete key is "Backspace" (or the name "delete").
var keyCodes = map[string]uint16{
	"Escape": 1, "Minus": 12, "Equal": 13, "Backspace": 14, "Tab": 15, "BracketLeft": 26, "BracketRight": 27, "Enter": 28,
	"ControlLeft": 29, "Semicolon": 39, "Quote": 40, "Backquote": 41, "ShiftLeft": 42, "Backslash": 43, "Comma": 51,
	"Period": 52, "Slash": 53, "ShiftRight": 54, "AltLeft": 56, "Space": 57, "CapsLock": 58, "F11": 87, "F12": 88,
	"ControlRight": 97, "AltRight": 100, "Home": 102, "ArrowUp": 103, "PageUp": 104, "ArrowLeft": 105, "ArrowRight": 106,
	"End": 107, "ArrowDown": 108, "PageDown": 109, "Delete": 111, "MetaLeft": 125, "MetaRight": 126, "OSLeft": 125, "OSRight": 126,
}

// plainKeys are the keys of a US layout by the character they type; shiftedKeys the characters shift makes of them.
var plainKeys = map[rune]uint16{'-': 12, '=': 13, '[': 26, ']': 27, ';': 39, '\'': 40, '`': 41, '\\': 43, ',': 51, '.': 52,
	'/': 53, ' ': 57, '\n': 28, '\t': 15}
var shiftedKeys = map[rune]rune{'!': '1', '@': '2', '#': '3', '$': '4', '%': '5', '^': '6', '&': '7', '*': '8', '(': '9',
	')': '0', '_': '-', '+': '=', '{': '[', '}': ']', ':': ';', '"': '\'', '~': '`', '|': '\\', '<': ',', '>': '.', '?': '/'}

func init() {
	for i, ch := range "1234567890" {
		plainKeys[ch] = uint16(2 + i)
		keyCodes["Digit"+string(ch)] = uint16(2 + i)
	}
	for _, row := range []struct {
		keys  string
		first uint16
	}{{"qwertyuiop", 16}, {"asdfghjkl", 30}, {"zxcvbnm", 44}} {
		for i, ch := range row.keys {
			plainKeys[ch] = row.first + uint16(i)
			keyCodes["Key"+strings.ToUpper(string(ch))] = row.first + uint16(i)
		}
	}
	for i := 1; i <= 10; i++ {
		keyCodes[fmt.Sprintf("F%d", i)] = uint16(58 + i)
	}
}

// keyCode finds a key by a browser's code ("KeyA", "ArrowUp"), by name ("cmd", "return") or by the character it
// types unshifted ("a", ",").
func keyCode(name string) (uint16, bool) {
	if c, ok := keyCodes[name]; ok {
		return c, true
	}
	l := strings.ToLower(name)
	if c, ok := keyNames[l]; ok {
		return c, true
	}
	if r := []rune(l); len(r) == 1 {
		c, ok := plainKeys[r[0]]
		return c, ok
	}
	return 0, false
}

// chord is the keys that type r on a US layout (shift first).
func chord(r rune) ([]uint16, bool) {
	if base, ok := shiftedKeys[r]; ok {
		return []uint16{keyNames["shift"], plainKeys[base]}, true
	}
	if r >= 'A' && r <= 'Z' {
		return []uint16{keyNames["shift"], plainKeys[r+'a'-'A']}, true
	}
	c, ok := plainKeys[r]
	return []uint16{c}, ok
}

type evRecord struct {
	Type, Code uint16
	Value      int32
}

// inputFrame is one report: its records, then SYN_REPORT.
type inputFrame []evRecord

func (f inputFrame) bytes() []byte {
	b := make([]byte, 0, (len(f)+1)*8)
	for _, r := range append(append(inputFrame{}, f...), evRecord{evSyn, 0, 0}) {
		b = binary.LittleEndian.AppendUint16(b, r.Type)
		b = binary.LittleEndian.AppendUint16(b, r.Code)
		b = binary.LittleEndian.AppendUint32(b, uint32(r.Value))
	}
	return b
}

// inputFrames turns events into reports for a screen of w x h pixels. It checks everything first: a call with a key
// nobody has, text the layout cannot type or a point outside the screen sends nothing at all.
func inputFrames(events []InputEvent, w, h int) ([]inputFrame, error) {
	if len(events) > XNUInputLimits.Events {
		return nil, fmt.Errorf("%d input events in one call (at most %d)", len(events), XNUInputLimits.Events)
	}
	var out []inputFrame
	at := func(e InputEvent, need bool) error {
		if e.X == nil || e.Y == nil {
			if need || e.X != nil || e.Y != nil {
				return fmt.Errorf("%s needs both x and y", e.Type)
			}
			return nil
		}
		if *e.X < 0 || *e.Y < 0 || *e.X > float64(w-1) || *e.Y > float64(h-1) {
			return fmt.Errorf("%s at %.0f,%.0f is outside the %dx%d screen", e.Type, *e.X, *e.Y, w, h)
		}
		out = append(out, inputFrame{{evAbs, absAxisX, int32(*e.X * absAxisMax / float64(w-1))}, {evAbs, absAxisY, int32(*e.Y * absAxisMax / float64(h-1))}})
		return nil
	}
	keys := func(codes []uint16, value int32) inputFrame {
		f := make(inputFrame, len(codes))
		for i, c := range codes {
			f[i] = evRecord{evKey, c, value}
		}
		return f
	}
	reversed := func(codes []uint16) []uint16 {
		r := make([]uint16, len(codes))
		for i, c := range codes {
			r[len(codes)-1-i] = c
		}
		return r
	}
	for i, e := range events {
		fail := func(err error) ([]inputFrame, error) { return nil, fmt.Errorf("input event %d: %w", i+1, err) }
		switch e.Type {
		case "move":
			if err := at(e, true); err != nil {
				return fail(err)
			}
		case "down", "up", "click":
			btn, ok := pointerButtons[e.Button]
			if !ok {
				return fail(fmt.Errorf("no pointer button %q (left, right, middle)", e.Button))
			}
			if err := at(e, false); err != nil {
				return fail(err)
			}
			n := 1
			if e.Type == "click" && e.Count > 1 {
				n = e.Count
			}
			if n > XNUInputLimits.Clicks {
				return fail(fmt.Errorf("%d clicks in a row (at most %d)", n, XNUInputLimits.Clicks))
			}
			for ; n > 0; n-- {
				if e.Type != "up" {
					out = append(out, inputFrame{{evKey, btn, 1}})
				}
				if e.Type != "down" {
					out = append(out, inputFrame{{evKey, btn, 0}})
				}
			}
		case "scroll":
			if err := at(e, false); err != nil {
				return fail(err)
			}
			if e.DX == 0 && e.DY == 0 {
				return fail(errors.New("scroll needs dx or dy (wheel notches)"))
			}
			// one notch a report: macOS scales a wheel by how fast its reports come, not by the size of one
			for _, axis := range []struct {
				code uint16
				n    int
			}{{relWheel, e.DY}, {relHWheel, e.DX}} {
				step, n := int32(1), axis.n
				if n < 0 {
					step, n = -1, -n
				}
				if n > XNUInputLimits.Notches {
					return fail(fmt.Errorf("%d wheel notches in one event (at most %d)", n, XNUInputLimits.Notches))
				}
				for ; n > 0; n-- {
					out = append(out, inputFrame{{evRel, axis.code, step}})
				}
			}
		case "key":
			if len(e.Keys) == 0 {
				return fail(errors.New("key needs keys, e.g. [\"cmd\", \"space\"]"))
			}
			codes := make([]uint16, len(e.Keys))
			for j, name := range e.Keys {
				c, ok := keyCode(name)
				if !ok {
					return fail(fmt.Errorf("no key named %q", name))
				}
				codes[j] = c
			}
			switch e.Press {
			case "":
				out = append(out, keys(codes, 1), keys(reversed(codes), 0))
			case "down":
				out = append(out, keys(codes, 1))
			case "up":
				out = append(out, keys(reversed(codes), 0))
			default:
				return fail(fmt.Errorf("press is %q (empty for press and release, down, up)", e.Press))
			}
		case "text":
			runes := []rune(e.Text)
			if len(runes) > XNUInputLimits.TextRunes {
				return fail(fmt.Errorf("%d characters of text in one event (at most %d)", len(runes), XNUInputLimits.TextRunes))
			}
			missing := map[rune]bool{}
			for _, r := range runes {
				c, ok := chord(r)
				if !ok {
					missing[r] = true
					continue
				}
				out = append(out, keys(c, 1), keys(reversed(c), 0))
			}
			if len(missing) > 0 { // all of it or none: text with a character missing is not what was asked for
				var m []string
				for r := range missing {
					m = append(m, fmt.Sprintf("%q", r))
				}
				sort.Strings(m)
				return fail(fmt.Errorf("the US layout has no key for %s", strings.Join(m, " ")))
			}
		default:
			return fail(fmt.Errorf("unknown type %q (move, down, up, click, scroll, key, text)", e.Type))
		}
	}
	return out, nil
}

// heldAfter is what a run of reports leaves pressed (keys and buttons), in the order to let go.
func heldAfter(frames []inputFrame) inputFrame {
	var order []uint16
	down := map[uint16]bool{}
	for _, f := range frames {
		for _, r := range f {
			if r.Type != evKey {
				continue
			}
			if r.Value != 0 && !down[r.Code] {
				order = append(order, r.Code)
			}
			down[r.Code] = r.Value != 0
		}
	}
	var up inputFrame
	for i := len(order) - 1; i >= 0; i-- {
		if down[order[i]] {
			up = append(up, evRecord{evKey, order[i], 0})
			down[order[i]] = false
		}
	}
	return up
}

// hostedInputScript runs on the Linux host: it says the screen's size, then appends what it reads to xnu.ko's input
// file (as the SSH user when the file is theirs, else through sudo: a system started by root has root's file).
func hostedInputScript() string {
	return `p=` + xnuParams + `; [ -d $p ] || { echo "the xnu module is not loaded: the hosted system is not running" >&2; exit 3; }; ` +
		`[ "$(cat $p/stop_run 2>/dev/null)" != 1 ] || { echo "the hosted system has stopped (a halt or a panic: see its kernel log)" >&2; exit 3; }; ` +
		`f=$(cat $p/input_in 2>/dev/null); [ -n "$f" ] && [ "$f" != "(null)" ] || { echo "xnu.ko was loaded without input_in: the hosted system takes no input" >&2; exit 4; }; ` +
		`[ -e "$f" ] || { echo "the input file $f is gone" >&2; exit 4; }; ` +
		`echo "screen $(cat $p/fb_width) $(cat $p/fb_height)"; ` +
		`if [ -w "$f" ]; then exec cat >> "$f"; else exec sudo -n sh -c 'exec cat >> "$1"' sh "$f"; fi`
}

func (x *XNULinux) linuxHostArgs(remote string) ([]string, error) {
	target := x.LinuxHost
	if target == "" {
		target = x.Jump
	}
	if target == "" {
		return nil, ErrUnsupported{Backend: "xnulinux", Op: "reach the Linux host", Why: "backend.xnulinux.linux_host (or jump) is not set"}
	}
	return append(append([]string{}, x.SSHOpts...), "-o", "BatchMode=yes", "-o", "ConnectTimeout=15", target, remote), nil
}

// HostedInput sends pointer and keyboard events to the hosted macOS, in order. It returns when they are in the
// hosted system's input queue (the kext reads it every few milliseconds), not when the screen shows their effect.
// A call that is cut short lets go of the keys and buttons it had pressed.
func (x *XNULinux) HostedInput(ctx context.Context, events []InputEvent) error {
	if x.VMApple != nil {
		return errVMAppleUnsupported("take input for the hosted macOS")
	}
	if len(events) == 0 {
		return nil
	}
	// what does not depend on the screen is checked before anything connects (a 2x2 screen never fits a real point)
	if _, err := inputFrames(withoutPoints(events), 2, 2); err != nil {
		return err
	}
	args, err := x.linuxHostArgs(hostedInputScript())
	if err != nil {
		return err
	}
	select {
	case hostedInputSlot <- struct{}{}:
		defer func() { <-hostedInputSlot }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	start := time.Now()
	// the command outlives ctx by the moment it takes to let go of what was pressed
	runCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
	defer stop()
	c := exec.CommandContext(runCtx, x.SSHBin, args...)
	c.WaitDelay = x.InputCleanup
	// A blocked pipe write also has to end when the request is canceled.
	disarm := context.AfterFunc(ctx, func() { time.AfterFunc(x.InputCleanup, stop) })
	defer disarm()
	var errb sshDiagnostic
	c.Stderr = &errb
	in, err := c.StdinPipe()
	if err != nil {
		return err
	}
	outp, err := c.StdoutPipe()
	if err != nil {
		return err
	}
	if err := c.Start(); err != nil {
		return fmt.Errorf("linux host: %w", err)
	}
	finish := func(cause error) error {
		// A normal EOF may take longer to drain through a jump host. Cancellation
		// still interrupts this wait via the request callback above.
		grace := x.InputCleanup
		if cause == nil && ctx.Err() == nil {
			grace = max(grace, 5*time.Second)
		}
		timer := time.AfterFunc(grace, stop)
		defer timer.Stop()
		in.Close()
		werr := c.Wait()
		msg := truncate(strings.TrimSpace(errb.String()), 300)
		if cause == nil && werr != nil {
			cause = fmt.Errorf("hosted input: %v: %s", werr, msg)
		} else if cause != nil && msg != "" {
			cause = fmt.Errorf("%w: %s", cause, msg)
		}
		if x.log != nil {
			x.log.Debug("hosted input", "event", "xnulinux.input", "events", len(events), "duration_ms", time.Since(start).Milliseconds(), "err", errString(cause))
		}
		return cause
	}
	size := make(chan string, 1)
	go func() {
		l, _ := bufio.NewReader(outp).ReadSlice('\n')
		size <- string(l)
	}()
	var w, h int
	select {
	case l := <-size:
		if n, _ := fmt.Sscanf(strings.TrimSpace(l), "screen %d %d", &w, &h); n != 2 || w < 2 || h < 2 {
			return finish(errors.New("the Linux host did not say the hosted screen's size"))
		}
	case <-ctx.Done():
		stop()
		return finish(ctx.Err())
	}
	frames, err := inputFrames(events, w, h)
	if err != nil {
		return finish(err)
	}
	for i, f := range frames {
		if _, err := in.Write(f.bytes()); err != nil {
			return finish(fmt.Errorf("hosted input: the Linux host stopped reading after %d of %d reports: %w", i, len(frames), err))
		}
		select {
		case <-time.After(XNUInputGap):
		case <-ctx.Done():
			if up := heldAfter(frames[:i+1]); len(up) > 0 {
				_, _ = in.Write(up.bytes())
			}
			return finish(fmt.Errorf("hosted input: stopped after %d of %d reports: %w", i+1, len(frames), ctx.Err()))
		}
	}
	return finish(nil)
}

// withoutPoints is events with every point replaced by the origin: for the checks that need no screen.
func withoutPoints(events []InputEvent) []InputEvent {
	zero := 0.0
	out := make([]InputEvent, len(events))
	for i, e := range events {
		if e.X != nil && e.Y != nil {
			e.X, e.Y = &zero, &zero
		}
		out[i] = e
	}
	return out
}

var _ HostedInput = (*XNULinux)(nil)

// HostedFrame writes the hosted screen as a JPEG, encoded here from the raw frame xnu.ko dumps (BGRA rows). The
// Linux host needs nothing but cat for it, and a frame is a tenth of HostedScreen's PNG: what a screen someone
// drives is refreshed with. quality is JPEG's 1..100 (0: 80).
func (x *XNULinux) HostedFrame(ctx context.Context, w io.Writer, quality int) error {
	if x.VMApple != nil {
		return errVMAppleUnsupported("show a quick frame of the hosted macOS")
	}
	if quality <= 0 || quality > 100 {
		quality = 80
	}
	remote := `p=` + xnuParams + `; f=$(cat $p/fb_dump 2>/dev/null) && W=$(cat $p/fb_width) && H=$(cat $p/fb_height) && [ -n "$f" ] && [ "$W" != 0 ] && [ -r "$f" ] || ` +
		`{ echo "no framebuffer dump (xnu.ko fb_dump, fb_width)" >&2; exit 3; }; echo "frame $W $H"; exec cat "$f"`
	args, err := x.linuxHostArgs(remote)
	if err != nil {
		return err
	}
	var last error
	for try := 0; try < 3; try++ { // a frame caught while xnu.ko writes it is read again
		c := exec.CommandContext(ctx, x.SSHBin, args...)
		c.WaitDelay = 5 * time.Second
		var errb sshDiagnostic
		c.Stderr = &errb
		stdout, err := c.StdoutPipe()
		if err != nil {
			return err
		}
		if err = c.Start(); err != nil {
			return err
		}
		rd := bufio.NewReader(stdout)
		head, herr := rd.ReadSlice('\n')
		var fw, fh int
		n, _ := fmt.Sscanf(string(head), "frame %d %d", &fw, &fh)
		if herr != nil || n != 2 || fw <= 0 || fh <= 0 || fw > 16384 || fh > 16384 || int64(fw)*int64(fh)*4 > x.MaxFrameBytes {
			_ = c.Process.Kill()
			_ = c.Wait()
			return fmt.Errorf("hosted frame: unexpected answer %q: %s", truncate(string(head), 80), strings.TrimSpace(errb.String()))
		}
		px := fw * fh * 4
		// One counter may follow the pixels. Stop before waiting on an oversized dump.
		rest, err := io.ReadAll(io.LimitReader(rd, int64(px)+9))
		if err != nil || len(rest) > px+8 {
			_ = c.Process.Kill()
			_ = c.Wait()
			if err != nil {
				return err
			}
			return errors.New("hosted frame: excess data")
		}
		if err := c.Wait(); err != nil {
			return fmt.Errorf("hosted frame: %v: %s", err, strings.TrimSpace(errb.String()))
		}
		if len(rest) < px {
			last = fmt.Errorf("hosted frame: %d bytes of a %dx%d frame (%d)", len(rest), fw, fh, px)
			continue
		}
		// after the pixels xnu.ko keeps a counter that is odd while it writes the frame
		if len(rest) >= px+8 && binary.LittleEndian.Uint64(rest[px:px+8])%2 == 1 {
			last = errors.New("hosted frame: the frame was being written")
			continue
		}
		img := image.NewRGBA(image.Rect(0, 0, fw, fh))
		for i := 0; i < px; i += 4 {
			img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = rest[i+2], rest[i+1], rest[i], 0xff
		}
		return jpeg.Encode(w, img, &jpeg.Options{Quality: quality})
	}
	return last
}

var _ HostedFramer = (*XNULinux)(nil)

// Keep only the diagnostic the caller will see.
type sshDiagnostic struct{ b bytes.Buffer }

func (d *sshDiagnostic) Write(p []byte) (int, error) {
	d.b.Write(p[:min(len(p), 300-d.b.Len())])
	return len(p), nil
}
func (d *sshDiagnostic) String() string { return d.b.String() }
