package backend

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const scrcpyTestHello = "6832363480000000000002d000000544"

type fakeScrcpy struct {
	video, control net.Conn
	closed         chan struct{}
	started        atomic.Int32
}

func newFakeScrcpy(t *testing.T) (*fakeScrcpy, scrcpyStart) {
	t.Helper()
	fake := &fakeScrcpy{closed: make(chan struct{})}
	video, guestVideo := net.Pipe()
	control, guestControl := net.Pipe()
	fake.video, fake.control = guestVideo, guestControl
	fake.video.SetDeadline(time.Now().Add(5 * time.Second))
	fake.control.SetDeadline(time.Now().Add(5 * time.Second))
	t.Cleanup(func() {
		_ = video.Close()
		_ = control.Close()
		_ = fake.video.Close()
		_ = fake.control.Close()
	})
	start := func(_, _ context.Context, _ Device) (scrcpySockets, error) {
		if fake.started.Add(1) != 1 {
			return scrcpySockets{}, errors.New("fake scrcpy can only start once")
		}
		go func() {
			hello, _ := hex.DecodeString(scrcpyTestHello)
			_, _ = guestVideo.Write(joined(hello,
				scrcpyTestMedia(0x4000000000000000, joined(sps, pps)), scrcpyTestMedia(0x2000000000000000, idr)))
		}()
		return scrcpySockets{video: video, control: control, nativeWidth: 1440, nativeHeight: 2696,
			cleanup: func() { close(fake.closed) }}, nil
	}
	return fake, start
}

func TestAndroidScrcpySessionFanoutAndIdle(t *testing.T) {
	a, _ := androidFixture(t)
	a.cfg.Scrcpy.IdleGrace = "45ms"
	a.cfg.Scrcpy.MoveInterval = "100ms"
	d := Device{ID: a.group("shared")}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	fake, start := newFakeScrcpy(t)
	s, release, err := a.acquireScrcpy(ctx, d, start)
	if err != nil {
		t.Fatal(err)
	}
	frames, unsubscribe, size := s.subscribe(ctx, "first")
	if size != (scrcpySize{720, 1348}) {
		t.Fatalf("session size = %+v", size)
	}
	next := func(ch <-chan []byte, unit []byte) {
		t.Helper()
		select {
		case raw := <-ch:
			assertScrcpyFrame(t, raw, unit)
		case <-ctx.Done():
			t.Fatal("viewer did not receive a frame")
		}
	}
	write := func(flags uint64, raw []byte) {
		t.Helper()
		if _, err := fake.video.Write(scrcpyTestMedia(flags, raw)); err != nil {
			t.Fatal(err)
		}
	}
	next(frames, joined(sps, pps, idr))
	write(12345, slice)
	next(frames, slice)

	also, releaseSecond, err := a.acquireScrcpy(ctx, d, start)
	if err != nil || also != s || fake.started.Load() != 1 {
		t.Fatalf("second viewer did not share the server: %v, starts %d", err, fake.started.Load())
	}
	reset := make(chan byte, 1)
	go func() {
		var b [1]byte
		_, _ = io.ReadFull(fake.control, b[:])
		reset <- b[0]
	}()
	second, unsubscribeSecond, _ := s.subscribe(ctx, "second")
	select {
	case msg := <-reset:
		if msg != 17 {
			t.Fatalf("join sent control byte %d, want reset (17)", msg)
		}
	case <-ctx.Done():
		t.Fatal("join did not request a key frame")
	}
	write(12346, slice)
	next(frames, slice)
	select {
	case <-second:
		t.Fatal("late viewer received a delta frame before a key frame")
	default:
	}
	write(0x2000000000000001, idr)
	next(frames, joined(sps, pps, idr))
	next(second, joined(sps, pps, idr))

	_, inputDone, err := a.acquireScrcpy(ctx, d, start)
	if err != nil {
		t.Fatal(err)
	}
	unsubscribe()
	release()
	unsubscribeSecond()
	releaseSecond()
	select {
	case <-fake.closed:
		t.Fatal("server stopped while an input user remained")
	case <-time.After(100 * time.Millisecond):
	}
	inputDone()
	select {
	case <-fake.closed:
	case <-ctx.Done():
		t.Fatal("server did not stop after the last viewer and input user left")
	}
	if _, err := fake.control.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("server control remained open: %v", err)
	}
}

func TestAndroidScrcpyRelayControlAndGrantRevocation(t *testing.T) {
	a, _ := androidFixture(t)
	a.cfg.Scrcpy.MoveInterval = "1s"
	d := startFakeAndroid(t, a, "scrcpy-link", "")
	stream := androidLiveTestPath(t, a, d, "control", "stream", true)
	input := *stream
	input.Path = androidRelayPath + "input"
	q := input.Query()
	q.Set("v", "00000000000000000000000000000001")
	input.RawQuery = q.Encode()
	stream.RawQuery = input.RawQuery
	fake, start := newFakeScrcpy(t)
	handler := a.liveRelayWithScrcpy(nil, time.Second, start)
	client := androidLivePipeClient(t, handler)
	if _, err := fmt.Fprintf(client, "GET %s HTTP/1.1\r\nHost: relay\r\n\r\n", stream); err != nil {
		t.Fatal(err)
	}
	r, err := http.ReadResponse(bufio.NewReader(client), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	if r.StatusCode != http.StatusOK || r.Header.Get("X-Graftdeck-Transport") != "scrcpy" ||
		r.Header.Get("X-Graftdeck-Screen") != "720x1348" {
		t.Fatalf("scrcpy stream = %d %v", r.StatusCode, r.Header)
	}
	frame := make([]byte, 4+len(sps)+len(pps)+len(idr))
	if _, err := io.ReadFull(r.Body, frame); err != nil {
		t.Fatal(err)
	}
	assertScrcpyFrame(t, frame, joined(sps, pps, idr))

	sent := make(chan []byte, 1)
	long := strings.Repeat("ü", 3000)
	go func() {
		// Down, first move, up, Enter down/up, rotate, clipboard.
		data := make([]byte, 96+28+1+14+len(long))
		if _, err := io.ReadFull(fake.control, data); err == nil {
			sent <- data
		}
	}()
	for _, body := range []string{
		`{"type":"pointer","action":"down","pointer_id":123,"x":4,"y":8,"width":720,"height":1348}`,
		`{"type":"pointer","action":"move","pointer_id":123,"x":5,"y":9,"width":720,"height":1348}`,
		`{"type":"pointer","action":"move","pointer_id":123,"x":20,"y":21,"width":720,"height":1348}`,
		`{"type":"pointer","action":"up","pointer_id":123,"x":6,"y":10,"width":720,"height":1348}`,
		`{"type":"key","key":"Enter"}`, `{"type":"rotate"}`, fmt.Sprintf(`{"type":"paste","text":%q}`, long),
	} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, androidLiveInputRequest(t.Context(), &input, strings.NewReader(body)))
		if w.Code != http.StatusNoContent {
			t.Fatalf("input returned %d: %s", w.Code, w.Body)
		}
	}
	select {
	case data := <-sent:
		want := joined(scrcpyTouch(0, 1, scrcpyPoint{4, 8}, scrcpySize{720, 1348}),
			scrcpyTouch(2, 1, scrcpyPoint{5, 9}, scrcpySize{720, 1348}),
			scrcpyTouch(1, 1, scrcpyPoint{6, 10}, scrcpySize{720, 1348}), scrcpyKey(0, 66), scrcpyKey(1, 66),
			[]byte{11}, scrcpyPaste(long))
		if !bytes.Equal(want, data) {
			t.Fatalf("input wire prefix = %x, want %x", data[:127], want[:127])
		}
	case <-time.After(time.Second):
		t.Fatal("server did not receive input")
	}
	for _, end := range []string{"expire", "revoke"} {
		t.Run(end, func(t *testing.T) {
			var watch LiveLink
			var err error
			if end == "expire" {
				watch, err = a.LiveLink(t.Context(), d, end, 500*time.Millisecond, false)
			} else {
				watch, err = a.LiveLink(t.Context(), d, end, time.Hour, false)
			}
			if err != nil {
				t.Fatal(err)
			}
			watchClient := androidLivePipeClient(t, handler)
			path := strings.Replace(watch.Path, "?", "stream?", 1)
			if _, err := fmt.Fprintf(watchClient, "GET %s HTTP/1.1\r\nHost: relay\r\n\r\n", path); err != nil {
				t.Fatal(err)
			}
			watching, err := http.ReadResponse(bufio.NewReader(watchClient), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer watching.Body.Close()
			if watching.StatusCode != http.StatusOK {
				t.Fatalf("watch stream status = %d", watching.StatusCode)
			}
			if _, err := io.ReadFull(watching.Body, frame); err != nil {
				t.Fatal(err)
			}
			if end == "revoke" {
				if err := a.RevokeLinks(t.Context(), d, end); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := io.Copy(io.Discard, watching.Body); err != nil {
				t.Fatalf("watch stream did not end: %v", err)
			}
			if _, err := fake.video.Write(scrcpyTestMedia(scrcpyKeyFlag, idr)); err != nil {
				t.Fatalf("driver lost the shared server on watch %s: %v", end, err)
			}
			if _, err := io.ReadFull(r.Body, frame); err != nil {
				t.Fatalf("driver lost video on watch %s: %v", end, err)
			}
		})
	}
}

func TestAndroidScrcpyStartTimeoutFallsBack(t *testing.T) {
	a, root := androidFixture(t)
	a.cfg.Scrcpy.StartTimeout = "25ms"
	d := startFakeAndroid(t, a, "start-timeout", "")
	writeAndroidFile(t, filepath.Join(root, "stream.h264"), joined(sps, pps, idr), 0o600)
	stream := androidLiveTestPath(t, a, d, "control", "stream", true)
	var starts atomic.Int32
	handler := a.liveRelayWithScrcpy(nil, time.Second, func(_, _ context.Context, _ Device) (scrcpySockets, error) {
		starts.Add(1)
		video, videoPeer := net.Pipe()
		control, controlPeer := net.Pipe()
		// The service connected but never sent the video metadata.
		return scrcpySockets{video: video, control: control, cleanup: func() {
			videoPeer.Close()
			controlPeer.Close()
		}}, nil
	})
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, stream.String(), nil))
	if w.Code != http.StatusOK || w.Header().Get("X-Graftdeck-Transport") != "screenrecord" {
		t.Fatalf("failed start did not fall back: %d %v %s", w.Code, w.Header(), w.Body)
	}
	assertScrcpyFrame(t, w.Body.Bytes(), joined(sps, pps, idr))
	input := *stream
	input.Path = androidRelayPath + "input"
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, androidLiveInputRequest(t.Context(), &input, strings.NewReader(androidLiveTestTap)))
	if w.Code != http.StatusNoContent || starts.Load() != 1 {
		t.Fatalf("input did not reuse the fallback: %d, startup attempts %d", w.Code, starts.Load())
	}
}

// Release ends the device's scrcpy session itself: the reaper and the CLI release devices without revoking the live
// screen's grants first, and the server's adb forward and sockets must not outlive the device.
func TestAndroidReleaseStopsTheLiveScreenServer(t *testing.T) {
	a, _ := androidFixture(t)
	d := Device{ID: a.group("released")}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	fake, start := newFakeScrcpy(t)
	_, release, err := a.acquireScrcpy(ctx, d, start)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err := a.Release(ctx, d); err != nil {
		t.Fatal(err)
	}
	select {
	case <-fake.closed:
	case <-ctx.Done():
		t.Fatal("Release left the scrcpy server running")
	}
}

type scrcpyWriteDeadlineHook struct {
	net.Conn
	before func()
}

func (c scrcpyWriteDeadlineHook) SetWriteDeadline(deadline time.Time) error {
	c.before()
	return c.Conn.SetWriteDeadline(deadline)
}

func TestAndroidScrcpyChecksGrantAtControlWrite(t *testing.T) {
	a, _ := androidFixture(t)
	d := Device{ID: a.group("write-check")}
	fake, start := newFakeScrcpy(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	var permitted atomic.Bool
	permitted.Store(true)
	wrapped := func(life, startup context.Context, d Device) (scrcpySockets, error) {
		sockets, err := start(life, startup, d)
		if err == nil {
			sockets.control = scrcpyWriteDeadlineHook{Conn: sockets.control, before: func() { permitted.Store(false) }}
		}
		return sockets, err
	}
	go io.Copy(io.Discard, fake.control)
	err := a.dispatchAndroidInput(ctx, d, androidInput{Type: "rotate"}, "", permitted.Load, wrapped)
	if !errors.Is(err, errAndroidInputGrant) {
		t.Fatalf("control write after authorization changed = %v", err)
	}
}

func TestAndroidScrcpyBudgetRejectsBeforeReadingPayload(t *testing.T) {
	a, _ := androidFixture(t)
	// The small fixture budget accommodates the startup key frame and one delta.
	if err := json.Unmarshal([]byte(`{"video_bytes_per_second":1,"video_burst_bytes":96}`), &a.cfg.Scrcpy); err != nil {
		t.Fatal(err)
	}
	d := Device{ID: a.group("budget")}
	fake, start := newFakeScrcpy(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	s, release, err := a.acquireScrcpy(ctx, d, start)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err := fake.video.Write(scrcpyTestMedia(0, slice)); err != nil {
		t.Fatal(err)
	}
	header := scrcpyTestMedia(0, make([]byte, 64))[:12]
	if _, err := fake.video.Write(header); err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.done:
		if s.endErr == nil || !strings.Contains(s.endErr.Error(), "video byte-rate budget") {
			t.Fatalf("unexpected stream end: %v", s.endErr)
		}
	case <-ctx.Done():
		t.Fatal("stream waited for a payload beyond its budget")
	}
	_, restart := newFakeScrcpy(t)
	if _, release, err := a.acquireScrcpy(ctx, d, restart); !errors.Is(err, errScrcpyVideoBudget) {
		if release != nil {
			release()
		}
		t.Fatalf("reconnecting gave the device a fresh burst: %v", err)
	}
}

type scrcpyWriteStart struct {
	net.Conn
	entered chan struct{}
}

func (c scrcpyWriteStart) Write(p []byte) (int, error) {
	select {
	case c.entered <- struct{}{}:
	default:
	}
	return c.Conn.Write(p)
}

func TestAndroidScrcpyRevocationInterruptsBlockedControlWrite(t *testing.T) {
	a, _ := androidFixture(t)
	d := startFakeAndroid(t, a, "blocked-control", "")
	revoked := androidLiveTestPath(t, a, d, "revoked", "input", true)
	current := androidLiveTestPath(t, a, d, "current", "input", true)
	fake, start := newFakeScrcpy(t)
	entered := make(chan struct{}, 1)
	handler := a.liveRelayWithScrcpy(nil, time.Second, func(life, startup context.Context, d Device) (scrcpySockets, error) {
		sockets, err := start(life, startup, d)
		if err == nil {
			sockets.control = scrcpyWriteStart{Conn: sockets.control, entered: entered}
		}
		return sockets, err
	})
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	results := make(chan int, 2)
	begin := func(path *url.URL) {
		go func() {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, androidLiveInputRequest(ctx, path, strings.NewReader(`{"type":"rotate"}`)))
			results <- w.Code
		}()
	}
	begin(revoked)
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("control did not reach the socket")
	}
	if err := a.RevokeLinks(ctx, d, "revoked"); err != nil {
		t.Fatal(err)
	}
	select {
	case status := <-results:
		if status != http.StatusNotFound {
			t.Fatalf("revoked write response = %d", status)
		}
	case <-ctx.Done():
		t.Fatal("revocation left the control write blocked")
	}
	if err := fake.control.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	begin(current)
	var wire [1]byte
	if _, err := io.ReadFull(fake.control, wire[:]); err != nil || wire[0] != scrcpyRotate {
		t.Fatalf("current grant could not use the control socket: %x (%v)", wire, err)
	}
	select {
	case status := <-results:
		if status != http.StatusNoContent {
			t.Fatalf("current write response = %d", status)
		}
	case <-ctx.Done():
		t.Fatal("current write did not finish")
	}
}

func TestAndroidScrcpyPointerCleanupCongestion(t *testing.T) {
	a, _ := androidFixture(t)
	a.cfg.Scrcpy.ControlTimeout = "20ms"
	_, start := newFakeScrcpy(t)
	s, release, err := a.acquireScrcpy(t.Context(), Device{ID: a.group("congestion")}, start)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	s.gate <- struct{}{}
	s.pointers[scrcpyPointerKey{owner: "gone"}] = scrcpyPointer{size: s.videoSize()}
	s.releasePointers("gone")
	<-s.gate
	if s.ctx.Err() == nil {
		t.Fatal("session survived failed pointer cleanup")
	}
}

func TestAndroidScrcpyReconstructedBudget(t *testing.T) {
	cfg := joined(sps, make([]byte, 80), pps)
	key := scrcpyTestMedia(scrcpyKeyFlag, idr)
	wire := joined(scrcpyTestMedia(scrcpyConfigFlag, cfg), key, key, key)
	budget := &scrcpyVideoBudget{rate: 1, burst: len(wire)}
	v := &scrcpyVideo{size: scrcpySize{720, 1348}}
	s := &androidScrcpySession{}
	err := s.readVideo(bytes.NewReader(wire), v, 1024, budget, false)
	if !errors.Is(err, errScrcpyVideoBudget) {
		t.Errorf("repeated cached configuration escaped output budget: %v", err)
	}
	v = &scrcpyVideo{size: scrcpySize{720, 1348}}
	if _, err := v.frame(scrcpyPacket{config: true, data: cfg}, 1024, &scrcpyVideoBudget{maxConfig: len(cfg) - 1}); err == nil {
		t.Error("oversized codec configuration cached")
	}
}
