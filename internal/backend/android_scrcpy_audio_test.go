package backend

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// scrcpyTestAudio is an audio packet as scrcpy 5.1 sends it: the 12-byte header (flags and PTS, size), then the payload.
func scrcpyTestAudio(flags uint64, data []byte) []byte {
	b := make([]byte, 12+len(data))
	binary.BigEndian.PutUint64(b[:8], flags)
	binary.BigEndian.PutUint32(b[8:12], uint32(len(data)))
	copy(b[12:], data)
	return b
}

func scrcpyTestCodec(id uint32) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, id)
	return b
}

func readAudioFrame(t *testing.T, frames <-chan []byte) (byte, string) {
	t.Helper()
	select {
	case f, ok := <-frames:
		if !ok {
			t.Fatal("the stream ended")
		}
		if len(f) < 5 || int(binary.BigEndian.Uint32(f[1:5])) != len(f)-5 {
			t.Fatalf("malformed frame %x", f)
		}
		return f[0], string(f[5:])
	case <-time.After(5 * time.Second):
		t.Fatal("no frame")
	}
	return 0, ""
}

var opusHead = []byte("OpusHead\x01\x02\x38\x01\x80\xbb\x00\x00\x00\x00\x00")

// An Opus stream reaches every listener with its config first; a device that cannot capture its sound, a capture that
// failed, another codec and a broken stream are told apart, and none of them hangs a listener.
func TestScrcpyAudioStreamFansOutOpusAndSaysWhenThereIsNone(t *testing.T) {
	r, w := net.Pipe()
	t.Cleanup(func() { _ = r.Close(); _ = w.Close() })
	a := &scrcpyAudio{}
	go a.read(r, "dev")
	go func() {
		_, _ = w.Write(append([]byte("opus"), scrcpyTestAudio(1<<62, opusHead)...))
	}()
	frames, state, stop := a.listen(nil)
	defer stop()
	if state != scrcpyAudioOn {
		t.Fatalf("state %q", state)
	}
	if kind, data := readAudioFrame(t, frames); kind != scrcpyAudioFrameConfig || data != string(opusHead) {
		t.Fatalf("first frame %d %q", kind, data)
	}
	go func() { _, _ = w.Write(scrcpyTestAudio(20000, []byte("packet one"))) }()
	if kind, data := readAudioFrame(t, frames); kind != scrcpyAudioFramePacket || data != "packet one" {
		t.Fatalf("packet %d %q", kind, data)
	}
	// a listener that comes later gets the config first, then what follows
	late, _, stopLate := a.listen(nil)
	defer stopLate()
	if kind, _ := readAudioFrame(t, late); kind != scrcpyAudioFrameConfig {
		t.Fatalf("a late listener started with %d", kind)
	}
	go func() { _, _ = w.Write(scrcpyTestAudio(40000, []byte("packet two"))) }()
	for _, l := range []<-chan []byte{frames, late} {
		if _, data := readAudioFrame(t, l); data != "packet two" {
			t.Fatalf("packet two: %q", data)
		}
	}
	// a session packet (the MSB) is not audio: the stream ends and the listeners' channels close
	go func() { _, _ = w.Write(scrcpyTestAudio(1<<63, []byte("xx"))) }()
	select {
	case _, ok := <-frames:
		if ok {
			t.Fatal("a frame came from a broken stream")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the broken stream did not end its listeners")
	}

	for _, tc := range []struct {
		name  string
		start []byte
		want  string
	}{
		{"a device that cannot capture its sound", scrcpyTestCodec(0), scrcpyAudioUnavailable},
		{"a capture that failed", scrcpyTestCodec(1), scrcpyAudioFailed},
		{"another codec", []byte("aac\x00"), scrcpyAudioFailed},
		{"an oversized packet", append([]byte("opus"), scrcpyTestAudio(0, nil)[:8]...), scrcpyAudioFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, w := net.Pipe()
			t.Cleanup(func() { _ = r.Close(); _ = w.Close() })
			a := &scrcpyAudio{}
			go a.read(r, "dev")
			go func() {
				_, _ = w.Write(tc.start)
				if tc.name == "an oversized packet" {
					_, _ = w.Write([]byte{0xff, 0xff, 0xff, 0xff})
				}
				_ = w.Close()
			}()
			deadline := time.Now().Add(5 * time.Second)
			for {
				frames, state, stop := a.listen(nil)
				stop()
				if state == tc.want && frames == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("state %q, want %q", state, tc.want)
				}
				time.Sleep(5 * time.Millisecond)
			}
		})
	}
}

// The socket is read whether a listener keeps up or not: one that falls behind is dropped (its channel closed) and the
// server is never held.
func TestScrcpyAudioDropsAListenerThatFallsBehind(t *testing.T) {
	r, w := net.Pipe()
	t.Cleanup(func() { _ = r.Close(); _ = w.Close() })
	a := &scrcpyAudio{}
	go a.read(r, "dev")
	go func() { _, _ = w.Write(append([]byte("opus"), scrcpyTestAudio(1<<62, opusHead)...)) }()
	frames, state, stop := a.listen(nil)
	defer stop()
	if state != scrcpyAudioOn {
		t.Fatalf("state %q", state)
	}
	written := make(chan error, 1)
	go func() {
		for i := range scrcpyAudioListenerBuffer + 50 {
			if _, err := w.Write(scrcpyTestAudio(uint64(i), []byte("p"))); err != nil {
				written <- err
				return
			}
		}
		written <- nil
	}()
	select {
	case err := <-written:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a listener that did not read held the device server")
	}
	n := 0
	for range frames {
		n++
	}
	if n == 0 || n > scrcpyAudioListenerBuffer {
		t.Fatalf("the slow listener got %d frames before it was dropped", n)
	}
}

// With audio the server's sockets open as scrcpy orders them: video (with the dummy byte), audio, control.
func TestConnectScrcpyOpensAudioBetweenVideoAndControl(t *testing.T) {
	for _, audio := range []bool{true, false} {
		t.Run(fmt.Sprintf("audio=%t", audio), func(t *testing.T) {
			ln, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Skipf("no loopback listener: %v", err)
			}
			defer ln.Close()
			names := []string{"video", "control"}
			if audio {
				names = []string{"video", "audio", "control"}
			}
			go func() {
				for i, name := range names {
					c, err := ln.Accept()
					if err != nil {
						return
					}
					if i == 0 {
						_, _ = c.Write([]byte{0})
					}
					_, _ = c.Write([]byte(name))
					defer c.Close()
				}
				time.Sleep(time.Second)
			}()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			video, audioConn, control, err := connectScrcpy(ctx, ln.Addr().String(), nil, 10*time.Millisecond, audio)
			if err != nil {
				t.Fatal(err)
			}
			read := func(c net.Conn, n int) string {
				b := make([]byte, n)
				_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
				if _, err := io.ReadFull(c, b); err != nil {
					t.Fatal(err)
				}
				return string(b)
			}
			if got := read(video, 5); got != "video" {
				t.Fatalf("first socket said %q", got)
			}
			if audio {
				if got := read(audioConn, 5); got != "audio" {
					t.Fatalf("second socket said %q", got)
				}
			} else if audioConn != nil {
				t.Fatal("an audio socket without audio")
			}
			if got := read(control, 7); got != "control" {
				t.Fatalf("last socket said %q", got)
			}
		})
	}
}

// A viewer that turns Sound on hears the device through the screen's scrcpy session: Opus frames over /audio for a
// watch link too; a device without sound answers 409 with the reason.
func TestAndroidLiveAudio(t *testing.T) {
	for _, tc := range []struct {
		name  string
		start []byte
		code  int
		text  string
	}{
		{"opus", append([]byte("opus"), scrcpyTestAudio(1<<62, opusHead)...), http.StatusOK, string(opusHead)},
		{"a device without sound", scrcpyTestCodec(0), http.StatusConflict, "cannot share its sound"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := androidFixture(t)
			d := startFakeAndroid(t, a, "scrcpy-audio", "")
			audioPath := androidLiveTestPath(t, a, d, "watch", "audio", false)
			_, start := newFakeScrcpy(t)
			guestAudio, hostAudio := net.Pipe()
			t.Cleanup(func() { _ = guestAudio.Close(); _ = hostAudio.Close() })
			withAudio := func(life, startCtx context.Context, dev Device) (scrcpySockets, error) {
				s, err := start(life, startCtx, dev)
				s.audio = hostAudio
				go func() { _, _ = guestAudio.Write(tc.start) }()
				return s, err
			}
			handler := a.liveRelayWithScrcpy(nil, time.Second, withAudio)
			client := androidLivePipeClient(t, handler)
			if _, err := fmt.Fprintf(client, "GET %s HTTP/1.1\r\nHost: relay\r\n\r\n", audioPath); err != nil {
				t.Fatal(err)
			}
			r, err := http.ReadResponse(bufio.NewReader(client), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Body.Close()
			if r.StatusCode != tc.code {
				body, _ := io.ReadAll(io.LimitReader(r.Body, 512))
				t.Fatalf("status %d: %s", r.StatusCode, body)
			}
			if tc.code != http.StatusOK {
				body, _ := io.ReadAll(io.LimitReader(r.Body, 512))
				if !strings.Contains(string(body), tc.text) {
					t.Fatalf("body %q", body)
				}
				return
			}
			if r.Header.Get("X-Graftdeck-Audio") != "opus" {
				t.Fatalf("headers %v", r.Header)
			}
			head := make([]byte, 5+len(opusHead))
			if _, err := io.ReadFull(r.Body, head); err != nil {
				t.Fatal(err)
			}
			if head[0] != scrcpyAudioFrameConfig || string(head[5:]) != tc.text {
				t.Fatalf("first frame %x", head)
			}
		})
	}
}

var _ = errors.New
