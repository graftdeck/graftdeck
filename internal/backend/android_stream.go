package backend

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"sync"
	"time"
)

// The live screen as H.264 from the device's own encoder (screenrecord): adb screencap takes about 2 s a frame on a
// Cuttlefish phone without a GPU (720x1348, measured on a Windows 11 test PC under WSL2, 12 Dec 2026), screenrecord sends a frame for every
// change. The viewer decodes it with the browser's WebCodecs and falls back to screenshots without them.

// androidStreamSeconds is screenrecord's own longest recording; the viewer opens the next stream when one ends.
const androidStreamSeconds = 180

// androidStreamIdle is how long the last picture may wait for more of itself before it is sent anyway (a picture is
// sent at once when the next one begins; only the last of a burst waits). screenrecord writes each picture at once,
// but under load its pieces arrive apart: at 15 ms, pictures right after a boot were cut and the browser could not
// decode them, while the same screenrecord output, read directly, decoded with no errors (ffmpeg: 8 errors vs 0;
// a Windows 11 test PC, 12 Dec 2026).
const androidStreamIdle = 150 * time.Millisecond

func (a *Android) streamCommand(transport string) string {
	return "exec " + a.adbArgs("-t", transport, "exec-out", "screenrecord", "--output-format=h264",
		"--time-limit="+strconv.Itoa(androidStreamSeconds), "--bit-rate="+strconv.Itoa(a.cfg.LiveBitRate), "-")
}

func (a *Android) sizeCommand(transport string) string { return a.guest(transport, "wm", "size") }

var androidWMSize = regexp.MustCompile(`(?m)^(Physical|Override) size: (\d{1,5})x(\d{1,5})\s*$`)

// screenSize is the device's screen in pixels, as input events take them (an override from `wm size` wins).
func (a *Android) screenSize(ctx context.Context, d Device) (int, int, error) {
	t, err := a.transport(ctx, d)
	if err != nil {
		return 0, 0, err
	}
	out, err := a.output(ctx, "Android screen size", a.sizeCommand(t))
	if err != nil {
		return 0, 0, err
	}
	return parseWMSize(out)
}

func parseWMSize(out string) (int, int, error) {
	var w, h int
	for _, m := range androidWMSize.FindAllStringSubmatch(out, -1) {
		if w == 0 || m[1] == "Override" {
			w, _ = strconv.Atoi(m[2])
			h, _ = strconv.Atoi(m[3])
		}
	}
	if w <= 0 || h <= 0 {
		return 0, 0, fmt.Errorf("android wm size gave no screen size: %.200q", out)
	}
	return w, h, nil
}

// screenStream writes the device's screen until ctx ends or screenrecord stops (after androidStreamSeconds), as
// access units: each a 4-byte big-endian length and the Annex B bytes of one picture with the parameter sets before
// it. flush is called after each unit. It answers how many pictures went out.
func (a *Android) screenStream(ctx context.Context, d Device, w io.Writer, flush func()) (int, error) {
	t, err := a.transport(ctx, d)
	if err != nil {
		return 0, err
	}
	f := newAnnexBFramer(w, flush, a.cfg.MaxFrameBytes, androidStreamIdle)
	defer f.Close()
	limit := int64(a.cfg.LiveBitRate)/8*androidStreamSeconds*2 + int64(a.cfg.MaxFrameBytes)
	err = a.runCommand(ctx, "Android screen stream", a.streamCommand(t), nil, f, limit)
	if ferr := f.Close(); err == nil {
		err = ferr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.units, err
}

// annexBFramer cuts an H.264 Annex B byte stream into access units. A unit is sent when the next start code comes,
// or when the stream has been quiet for idle.
type annexBFramer struct {
	mu      sync.Mutex
	w       io.Writer
	flush   func()
	max     int
	idle    time.Duration
	buf     []byte // from the first unsent start code on
	picture []byte // the access unit being gathered: parameter sets and other units, then its slices
	sliced  bool   // picture has a slice
	gen     uint64
	timer   *time.Timer
	units   int // pictures sent
	err     error
	closed  bool
}

func newAnnexBFramer(w io.Writer, flush func(), max int, idle time.Duration) *annexBFramer {
	if flush == nil {
		flush = func() {}
	}
	return &annexBFramer{w: w, flush: flush, max: max, idle: idle}
}

// startCode finds the next start code at or after from: its first byte (a 4-byte code's leading zero included) and
// its length, or -1.
func startCode(b []byte, from int) (int, int) {
	for i := max(from, 0); i+3 <= len(b); i++ {
		if b[i] == 0 && b[i+1] == 0 && b[i+2] == 1 {
			if i > from && b[i-1] == 0 {
				return i - 1, 4
			}
			return i, 3
		}
	}
	return -1, 0
}

func (f *annexBFramer) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return 0, f.err
	}
	if f.closed {
		return 0, errors.New("android screen stream is closed")
	}
	f.gen++
	if f.timer != nil {
		f.timer.Stop()
	}
	f.buf = append(f.buf, p...)
	first, n := startCode(f.buf, 0)
	if first < 0 {
		// nothing before the first start code is used; keep at most a partial code
		f.buf = f.buf[max(0, len(f.buf)-3):]
		return len(p), nil
	}
	for {
		next, _ := startCode(f.buf, first+n)
		if next < 0 {
			break
		}
		if err := f.nal(f.buf[first:next]); err != nil {
			f.err = err
			return 0, err
		}
		first, n = startCode(f.buf, next)
	}
	f.buf = append(f.buf[:0], f.buf[first:]...)
	// the next picture has begun: the gathered one is whole, send it now rather than when this one ends
	if _, n := startCode(f.buf, 0); f.sliced && n > 0 && len(f.buf) > n+1 {
		if typ := f.buf[n] & 0x1f; typ < 1 || typ > 5 || f.buf[n+1]&0x80 != 0 {
			if err := f.emit(); err != nil {
				f.err = err
				return 0, err
			}
		}
	}
	if len(f.buf) > f.max {
		f.err = fmt.Errorf("android screen stream: a picture exceeds %d bytes", f.max)
		return 0, f.err
	}
	gen := f.gen
	f.timer = time.AfterFunc(f.idle, func() { f.quiet(gen) })
	return len(p), nil
}

// quiet sends the last NAL unit when nothing came after it for idle.
func (f *annexBFramer) quiet(gen uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if gen != f.gen || f.err != nil || f.closed || len(f.buf) == 0 {
		return
	}
	err := f.nal(f.buf)
	if err == nil {
		err = f.emit()
	}
	if err != nil {
		f.err = err
	}
	f.buf = f.buf[:0]
}

// Close stops the idle timer and sends what is left. Later writes fail.
func (f *annexBFramer) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return f.err
	}
	f.closed = true
	if f.timer != nil {
		f.timer.Stop()
	}
	if f.err == nil && len(f.buf) > 0 {
		f.err = f.nal(f.buf)
		f.buf = nil
	}
	if f.err == nil {
		f.err = f.emit()
	}
	return f.err
}

// nal takes one NAL unit with its start code into the picture being gathered. A picture can come in several slices
// (NAL units of types 1–5): the next picture starts with a slice whose first_mb_in_slice is 0, or with a parameter set
// or other non-slice unit after slices. Sending each slice as its own picture made the browser's decoder fail
// ("EncodingError: Decoding error") on the busy first screens after a device booted (12 Dec 2026).
func (f *annexBFramer) nal(b []byte) error {
	_, n := startCode(b, 0)
	if n == 0 || len(b) <= n {
		return nil
	}
	typ := b[n] & 0x1f
	slice := typ >= 1 && typ <= 5
	// first_mb_in_slice is the slice header's first ue(v): 0 is the single bit 1
	starts := !slice || len(b) <= n+1 || b[n+1]&0x80 != 0
	if f.sliced && starts {
		if err := f.emit(); err != nil {
			return err
		}
	}
	if len(f.picture)+len(b) > f.max {
		return fmt.Errorf("android screen stream: a picture exceeds %d bytes", f.max)
	}
	f.picture = append(f.picture, b...)
	f.sliced = f.sliced || slice
	return nil
}

// emit sends the gathered picture, when it has slices, as one access unit.
func (f *annexBFramer) emit() error {
	if !f.sliced {
		return nil
	}
	var head [4]byte
	binary.BigEndian.PutUint32(head[:], uint32(len(f.picture)))
	for _, part := range [][]byte{head[:], f.picture} {
		if _, err := f.w.Write(part); err != nil {
			return err
		}
	}
	f.picture, f.sliced = f.picture[:0], false
	f.units++
	f.flush()
	return nil
}
