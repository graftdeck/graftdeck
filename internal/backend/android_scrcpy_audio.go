package backend

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/graftdeck/graftdeck/internal/logx"
)

// The device's sound from scrcpy's audio socket (scrcpy 5.1, doc/develop.md "Video and audio"): a codec id (u32), then
// packets with the video's 12-byte header (config, key and PTS in the first 8 bytes, the size in the last 4). Opus's
// config packet is its OpusHead. A codec id of 0 means the device cannot capture its sound (before Android 11, or no
// audio output) and 1 that capturing failed; the video goes on either way.

// Audio states a live view sees.
const (
	scrcpyAudioStarting    = "starting"    // the codec id has not come yet
	scrcpyAudioOn          = "on"          // Opus packets are coming
	scrcpyAudioUnavailable = "unavailable" // the device cannot share its sound
	scrcpyAudioFailed      = "failed"      // the stream broke or was not Opus
	scrcpyAudioOff         = "off"         // the server was started without audio
)

// scrcpyAudioMaxPacket bounds one packet: an Opus packet of 20 ms is a few hundred bytes.
const scrcpyAudioMaxPacket = 64 << 10

// scrcpyAudioListenerBuffer is how many packets a listener may be behind (about 2 s of 20 ms packets) before it is
// dropped; the socket is always read, so a slow listener never holds the server.
const scrcpyAudioListenerBuffer = 100

// scrcpyAudioWait is how long a new listener waits for the stream to say whether it carries sound.
const scrcpyAudioWait = 5 * time.Second

// Frames sent to a listener: a kind byte, a big-endian u32 length and the payload.
const (
	scrcpyAudioFrameConfig byte = 0 // OpusHead
	scrcpyAudioFramePacket byte = 1 // one Opus packet
)

func scrcpyAudioFrame(kind byte, payload []byte) []byte {
	b := make([]byte, 5+len(payload))
	b[0] = kind
	binary.BigEndian.PutUint32(b[1:5], uint32(len(payload)))
	copy(b[5:], payload)
	return b
}

type scrcpyAudio struct {
	mu        sync.Mutex
	state     string
	config    []byte
	listeners map[chan []byte]struct{}
	decided   chan struct{} // closed when state leaves starting
	once      sync.Once
}

func (a *scrcpyAudio) init() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.decided == nil {
		a.decided = make(chan struct{})
		a.state = scrcpyAudioStarting
		a.listeners = make(map[chan []byte]struct{})
	}
}

// finish ends the stream in state: every listener's channel is closed.
func (a *scrcpyAudio) finish(state string) {
	a.init()
	a.mu.Lock()
	if a.state == scrcpyAudioStarting || a.state == scrcpyAudioOn {
		a.state = state
	}
	for l := range a.listeners {
		delete(a.listeners, l)
		close(l)
	}
	a.mu.Unlock()
	a.once.Do(func() { close(a.decided) })
}

func (a *scrcpyAudio) publish(frame []byte, config bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if config {
		a.config = frame
	}
	for l := range a.listeners {
		select {
		case l <- frame:
		default:
			delete(a.listeners, l)
			close(l)
		}
	}
}

// read reads the audio socket until it ends. It never stops early for lack of listeners.
func (a *scrcpyAudio) read(r io.Reader, device string) {
	a.init()
	state, err := a.readStream(r)
	if err != nil && state == scrcpyAudioFailed {
		logx.For("android").Warn("scrcpy audio stopped", "event", "android.scrcpy.audio", "device", device, "reason", err.Error())
	}
	a.finish(state)
}

func (a *scrcpyAudio) readStream(r io.Reader) (string, error) {
	var codec [4]byte
	if _, err := io.ReadFull(r, codec[:]); err != nil {
		return scrcpyAudioFailed, err
	}
	switch binary.BigEndian.Uint32(codec[:]) {
	case 0:
		return scrcpyAudioUnavailable, nil
	case 1:
		return scrcpyAudioFailed, errors.New("the device server could not capture the device's sound")
	}
	if string(codec[:]) != "opus" {
		return scrcpyAudioFailed, errors.New("scrcpy did not start an Opus audio stream")
	}
	a.mu.Lock()
	a.state = scrcpyAudioOn
	a.mu.Unlock()
	a.once.Do(func() { close(a.decided) })
	var head [12]byte
	for {
		if _, err := io.ReadFull(r, head[:]); err != nil {
			return scrcpyAudioFailed, err
		}
		flags := binary.BigEndian.Uint64(head[:8])
		size := binary.BigEndian.Uint32(head[8:])
		if flags>>63 != 0 {
			return scrcpyAudioFailed, errors.New("scrcpy sent a session packet on the audio stream")
		}
		if size == 0 || size > scrcpyAudioMaxPacket {
			return scrcpyAudioFailed, errors.New("scrcpy audio packet size out of range")
		}
		payload := make([]byte, size)
		if _, err := io.ReadFull(r, payload); err != nil {
			return scrcpyAudioFailed, err
		}
		if flags&(1<<62) != 0 {
			a.publish(scrcpyAudioFrame(scrcpyAudioFrameConfig, payload), true)
		} else {
			a.publish(scrcpyAudioFrame(scrcpyAudioFramePacket, payload), false)
		}
	}
}

// listen waits (at most scrcpyAudioWait, or until done) to know whether the stream carries sound, then returns a
// channel of frames that starts with the config when there is one. state is not "on" when there is no sound; the
// channel is closed when the stream ends or the listener falls behind.
func (a *scrcpyAudio) listen(done <-chan struct{}) (frames <-chan []byte, state string, stop func()) {
	a.init()
	select {
	case <-a.decided:
	case <-done:
	case <-time.After(scrcpyAudioWait):
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.state != scrcpyAudioOn {
		return nil, a.state, func() {}
	}
	l := make(chan []byte, scrcpyAudioListenerBuffer)
	if a.config != nil {
		l <- a.config
	}
	a.listeners[l] = struct{}{}
	return l, a.state, func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if _, ok := a.listeners[l]; ok {
			delete(a.listeners, l)
			close(l)
		}
	}
}

// relayAndroidAudio streams the device's sound to one viewer: the scrcpy session the screen uses (started if it is
// not yet), its audio frames until the viewer goes, the session ends or the viewer falls behind. A device without
// sound answers 409 with the reason, so the viewer can say it.
func (a *Android) relayAndroidAudio(ctx context.Context, w *androidLiveWriter, r *http.Request, d Device, path string, start scrcpyStart) {
	s, release, err := a.acquireScrcpy(ctx, d, start)
	if err != nil {
		http.Error(w, "sound needs the scrcpy device server: "+err.Error(), http.StatusConflict)
		return
	}
	defer release()
	if _, ok := checkAndroidLiveGrant(w, r, path, false); !ok {
		return
	}
	frames, state, stop := s.audio.listen(s.done)
	defer stop()
	if state != scrcpyAudioOn {
		msg := map[string]string{
			scrcpyAudioUnavailable: "this device cannot share its sound (Android 11 or later plays it here)",
			scrcpyAudioOff:         "sound is off in Graftdeck's settings (backend.android.scrcpy.audio)",
			scrcpyAudioStarting:    "the device's sound did not start",
		}[state]
		if msg == "" {
			msg = "the device's sound failed"
		}
		http.Error(w, msg, http.StatusConflict)
		return
	}
	if _, ok := checkAndroidLiveGrant(w, r, path, false); !ok {
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Graftdeck-Audio", "opus")
	w.WriteHeader(http.StatusOK)
	if err := w.flush(); err != nil {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.done:
			return
		case frame, ok := <-frames:
			if !ok {
				return
			}
			if _, err := w.Write(frame); err != nil {
				return
			}
			if err := w.flush(); err != nil {
				return
			}
		}
	}
}
