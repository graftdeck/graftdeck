package backend

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/logx"
)

type unitSink struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	flushes int
}

func (s *unitSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}
func (s *unitSink) flush() { s.mu.Lock(); s.flushes++; s.mu.Unlock() }

// units reads back the length-prefixed access units.
func (s *unitSink) units(t *testing.T) [][]byte {
	t.Helper()
	s.mu.Lock()
	b := append([]byte(nil), s.buf.Bytes()...)
	s.mu.Unlock()
	var out [][]byte
	for len(b) > 0 {
		if len(b) < 4 {
			t.Fatalf("trailing %d bytes", len(b))
		}
		n := int(binary.BigEndian.Uint32(b))
		if len(b) < 4+n {
			t.Fatalf("unit of %d bytes cut at %d", n, len(b)-4)
		}
		out = append(out, b[4:4+n])
		b = b[4+n:]
	}
	return out
}

var (
	sps   = []byte{0, 0, 0, 1, 0x67, 0x42, 0xc0, 0x29, 0x8d, 0x00} // ends in a zero byte, like a real one can
	pps   = []byte{0, 0, 0, 1, 0x68, 0xce, 0x3c, 0x80}
	idr   = []byte{0, 0, 1, 0x65, 0x88, 0x84, 0x00, 0x00, 0x03, 0x01, 0x10}
	slice = []byte{0, 0, 0, 1, 0x41, 0x9a, 0x02, 0x03}
)

func joined(parts ...[]byte) []byte { return bytes.Join(parts, nil) }

// A stream cut at awkward places (inside start codes, inside pictures) comes out as whole pictures, each with the
// parameter sets before it, and the last picture comes out once the stream is quiet, before any later change.
func TestAnnexBFramerCutsPictures(t *testing.T) {
	sink := &unitSink{}
	f := newAnnexBFramer(sink, sink.flush, 1<<20, 20*time.Millisecond)
	stream := joined([]byte{0xff, 0x00}, sps, pps, idr, slice, slice)
	for _, cut := range [][2]int{{0, 3}, {3, 7}, {7, 13}, {13, 25}, {25, 26}, {26, len(stream)}} {
		if _, err := f.Write(stream[cut[0]:cut[1]]); err != nil {
			t.Fatal(err)
		}
	}
	got := sink.units(t)
	want := [][]byte{joined(sps, pps, idr), slice}
	if len(got) != len(want) {
		t.Fatalf("before the quiet time: %d units, want %d (the last picture waits for its end)", len(got), len(want))
	}
	for i := range want {
		if !bytes.Equal(got[i], want[i]) {
			t.Fatalf("unit %d = % x, want % x", i, got[i], want[i])
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for len(sink.units(t)) < 3 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	got = sink.units(t)
	if len(got) != 3 || !bytes.Equal(got[2], slice) {
		t.Fatalf("after the quiet time: %d units, last % x; want the last picture sent", len(got), got[len(got)-1])
	}
	sink.mu.Lock()
	flushes := sink.flushes
	sink.mu.Unlock()
	if flushes != 3 {
		t.Fatalf("flushes = %d, want one per unit", flushes)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if len(sink.units(t)) != 3 {
		t.Fatal("Close sent a unit twice")
	}
}

// More data coming before the quiet time means the picture was not whole: it is not sent early.
func TestAnnexBFramerWaitsForAPictureStillComing(t *testing.T) {
	sink := &unitSink{}
	f := newAnnexBFramer(sink, sink.flush, 1<<20, 200*time.Millisecond)
	big := joined(sps, pps, []byte{0, 0, 1, 0x65}, bytes.Repeat([]byte{0x11}, 5000))
	for i := 0; i < len(big); i += 700 {
		if _, err := f.Write(big[i:min(len(big), i+700)]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.Write(slice); err != nil {
		t.Fatal(err)
	}
	got := sink.units(t)
	if len(got) != 1 || !bytes.Equal(got[0], big) {
		t.Fatalf("got %d units; want the whole first picture once the next one started", len(got))
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if got = sink.units(t); len(got) != 2 || !bytes.Equal(got[1], slice) {
		t.Fatal("Close did not send the last picture")
	}
	if _, err := f.Write(slice); err == nil {
		t.Fatal("a write after Close was taken")
	}
}

func TestAnnexBFramerRefusesAnOversizedPicture(t *testing.T) {
	sink := &unitSink{}
	f := newAnnexBFramer(sink, sink.flush, 64, time.Hour)
	_, err := f.Write(joined([]byte{0, 0, 1, 0x65}, bytes.Repeat([]byte{0x22}, 100)))
	if err == nil || !strings.Contains(err.Error(), "exceeds 64 bytes") {
		t.Fatalf("err = %v, want a size error", err)
	}
	if _, err := f.Write(slice); err == nil {
		t.Fatal("the stream went on after an error")
	}
}

func TestAndroidScreenSizePrefersTheOverride(t *testing.T) {
	for out, want := range map[string][2]int{
		"Physical size: 720x1348\n":                             {720, 1348},
		"Physical size: 720x1348\r\nOverride size: 1080x2020\n": {1080, 2020},
	} {
		w, h, err := parseWMSize(out)
		if err != nil || [2]int{w, h} != want {
			t.Fatalf("%q: %dx%d %v, want %v", out, w, h, err, want)
		}
	}
	if _, _, err := parseWMSize("error: no devices"); err == nil {
		t.Fatal("no size was taken as a size")
	}
}

// The live stream answers with the device's size and its pictures as length-prefixed units, refuses a link for
// another device, and ends within seconds when its link is revoked.
func TestAndroidLiveStreamSendsPicturesAndEndsOnRevoke(t *testing.T) {
	a, root := androidFixture(t)
	ctx := t.Context()
	d := startFakeAndroid(t, a, "stream", "")
	other := startFakeAndroid(t, a, "stream-other", "")
	writeAndroidFile(t, filepath.Join(root, "stream.h264"), joined(sps, pps, idr, slice), 0o600)
	link, err := a.LiveLink(ctx, d, "session-share", time.Hour, false)
	if err != nil {
		t.Fatal(err)
	}
	relay := NewAndroid(a.cfg, a.state, false, 4096).LiveRelay(nil)
	r, _ := androidStreamTestGet(t, relay, link.Path)
	body, _ := io.ReadAll(r.Body)
	r.Body.Close()
	if r.StatusCode != 200 || r.Header.Get("X-Graftdeck-Screen") != "720x1348" || r.Header.Get("X-Graftdeck-Control") != "" {
		t.Fatalf("stream = %d %v", r.StatusCode, r.Header)
	}
	sink := &unitSink{}
	sink.buf.Write(body)
	units := sink.units(t)
	if len(units) != 2 || !bytes.Equal(units[0], joined(sps, pps, idr)) || !bytes.Equal(units[1], slice) {
		t.Fatalf("stream units = %d (% x)", len(units), body)
	}
	calls, _ := os.ReadFile(filepath.Join(root, "calls"))
	if !strings.Contains(string(calls), "exec-out screenrecord --output-format=h264 --time-limit=180 --bit-rate=4000000 -") {
		t.Fatalf("screenrecord call missing from %q", calls)
	}
	if r, _ := androidStreamTestGet(t, relay, strings.Replace(link.Path, d.ID, other.ID, 1)); r.StatusCode != 404 {
		t.Fatalf("a link for one device streamed another: %d", r.StatusCode)
	}

	writeAndroidFile(t, filepath.Join(root, "stream-hold"), nil, 0o600)
	r, conn := androidStreamTestGet(t, relay, link.Path)
	if err := conn.SetDeadline(time.Now().Add(8 * time.Second)); err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	head := make([]byte, 4)
	if _, err := io.ReadFull(r.Body, head); err != nil {
		t.Fatalf("held stream sent nothing: %v", err)
	}
	if err := a.RevokeLinks(ctx, d, "session"); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { _, err := io.Copy(io.Discard, r.Body); ended <- err }()
	select {
	case err := <-ended:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("the stream went on after its link was revoked")
	}
}

func androidStreamTestGet(t *testing.T, handler http.Handler, path string) (*http.Response, net.Conn) {
	t.Helper()
	u, err := url.Parse(path)
	if err != nil {
		t.Fatal(err)
	}
	u.Path += "stream"
	conn := androidLivePipeClient(t, handler)
	if _, err := fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: relay\r\n\r\n", u); err != nil {
		t.Fatal(err)
	}
	r, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	return r, conn
}

// Every end of a live stream is logged with its pictures and reason, so a stream that ends without a picture can be
// explained afterwards.
func TestAndroidLiveStreamEndIsLogged(t *testing.T) {
	logs := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(logx.Init(logs, "info", "json"))
	t.Cleanup(func() { _ = logx.Init("", "info", "text") })
	a, root := androidFixture(t)
	d := startFakeAndroid(t, a, "logged", "")
	writeAndroidFile(t, filepath.Join(root, "stream.h264"), joined(sps, pps, idr, slice), 0o600)
	link, err := a.LiveLink(t.Context(), d, "session-share", time.Hour, false)
	must(err)
	relay := NewAndroid(a.cfg, a.state, false, 4096)
	t.Cleanup(func() { waitScrcpyFetch(t, relay) })
	r, _ := androidStreamTestGet(t, relay.LiveRelay(nil), link.Path)
	_, _ = io.Copy(io.Discard, r.Body)
	r.Body.Close()
	var line string
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		b, _ := os.ReadFile(filepath.Join(logs, "graftdeck.jsonl"))
		for _, l := range strings.Split(string(b), "\n") {
			if strings.Contains(l, `"event":"android.stream"`) {
				line = l
			}
		}
		if line != "" {
			break
		}
	}
	if !strings.Contains(line, `"pictures":2`) || !strings.Contains(line, `"end":"screenrecord ended"`) ||
		!strings.Contains(line, `"transport":"screenrecord"`) || !strings.Contains(line, `"reason":"scrcpy server file is missing"`) {
		t.Fatalf("stream end log = %q", line)
	}
}

// A picture in several slices goes out as one unit: the next picture starts with first_mb_in_slice 0 (a slice
// header whose first bit is 1) or with a non-slice unit.
func TestAnnexBFramerKeepsSlicesOfOnePicture(t *testing.T) {
	sink := &unitSink{}
	f := newAnnexBFramer(sink, sink.flush, 1<<20, time.Hour)
	idrA := []byte{0, 0, 1, 0x65, 0x88, 0x11}  // first_mb_in_slice 0
	idrB := []byte{0, 0, 1, 0x65, 0x22, 0x33}  // a later slice of the same picture
	pB := []byte{0, 0, 0, 1, 0x41, 0x9a, 0x44} // the next picture
	pC := []byte{0, 0, 0, 1, 0x41, 0x05, 0x55} // its second slice
	stream := joined(sps, pps, idrA, idrB, pB, pC, slice)
	for i := 0; i < len(stream); i += 5 {
		if _, err := f.Write(stream[i:min(len(stream), i+5)]); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	got := sink.units(t)
	want := [][]byte{joined(sps, pps, idrA, idrB), joined(pB, pC), slice}
	if len(got) != len(want) {
		t.Fatalf("%d units, want %d", len(got), len(want))
	}
	for i := range want {
		if !bytes.Equal(got[i], want[i]) {
			t.Fatalf("unit %d = % x, want % x", i, got[i], want[i])
		}
	}
}
