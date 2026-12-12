package backend

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const androidLiveTestTap = `{"type":"tap","x":12,"y":34}`

func androidLiveTestPath(t *testing.T, a *Android, d Device, label, action string, control bool) *url.URL {
	t.Helper()
	link, err := a.LiveLink(t.Context(), d, label, time.Hour, control)
	if err != nil {
		t.Fatal(err)
	}
	path, err := url.Parse(link.Path)
	if err != nil {
		t.Fatal(err)
	}
	path.Path += action
	return path
}

func androidLiveInputRequest(ctx context.Context, path *url.URL, body io.Reader) *http.Request {
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, path.String(), body)
	r.Header.Set("Content-Type", "application/json")
	return r
}

type androidLiveReadHook struct {
	io.Reader
	before func()
}

func (r *androidLiveReadHook) Read(p []byte) (int, error) {
	if r.before != nil {
		r.before()
		r.before = nil
	}
	return r.Reader.Read(p)
}

func TestAndroidLiveInputRechecksGrant(t *testing.T) {
	a, root := androidFixture(t)
	d := startFakeAndroid(t, a, "input-recheck", "")
	handler := a.LiveRelay(nil)
	for _, tc := range []struct {
		name string
		want int
	}{
		{"revoked", http.StatusNotFound},
		{"expired", http.StatusNotFound},
		{"watch-only", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := androidLiveTestPath(t, a, d, tc.name, "input", true)
			body := &androidLiveReadHook{Reader: strings.NewReader(androidLiveTestTap), before: func() {
				// Body reads start after the middleware has accepted the grant.
				if tc.name == "revoked" {
					if err := a.RevokeLinks(t.Context(), d, tc.name); err != nil {
						t.Fatal(err)
					}
					return
				}
				g := androidLiveGrant{Label: tc.name, Expires: time.Now().Add(time.Hour)}
				if tc.name == "expired" {
					g.Control = true
					g.Expires = time.Now().Add(-time.Minute)
				}
				b, err := json.Marshal(g)
				if err != nil {
					t.Fatal(err)
				}
				writeAndroidFile(t, filepath.Join(a.linksDir(d.ID), path.Query().Get("t")), b, 0o600)
			}}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, androidLiveInputRequest(t.Context(), path, body))
			if w.Code != tc.want {
				t.Fatalf("input after grant became %s = %d, want %d", tc.name, w.Code, tc.want)
			}
			if _, err := os.Stat(filepath.Join(root, "input")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("fake adb received refused input, stat error = %v", err)
			}
		})
	}
}

func TestAndroidLiveInputAdmissionIsPerDevice(t *testing.T) {
	a, _ := androidFixture(t)
	d := startFakeAndroid(t, a, "input-busy", "")
	other := startFakeAndroid(t, a, "input-free", "")
	held := androidLiveTestPath(t, a, d, "held", "input", true)
	sameDevice := androidLiveTestPath(t, a, d, "same-device", "input", true)
	otherDevice := androidLiveTestPath(t, a, other, "other-device", "input", true)
	handler := a.LiveRelay(nil)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	release := make(chan struct{})
	entered := make(chan struct{}, androidInputsPerDevice)
	results := make(chan int, androidInputsPerDevice)
	for range androidInputsPerDevice {
		body := &androidLiveReadHook{Reader: strings.NewReader(androidLiveTestTap), before: func() {
			entered <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
			}
		}}
		go func() {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, androidLiveInputRequest(ctx, held, body))
			results <- w.Code
		}()
	}
	for range androidInputsPerDevice {
		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal("inputs did not reach the body read")
		}
	}
	request := func(path *url.URL, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, androidLiveInputRequest(ctx, path, strings.NewReader(androidLiveTestTap)))
		if w.Code != want {
			t.Fatalf("input status = %d, want %d: %s", w.Code, want, w.Body)
		}
	}
	request(sameDevice, http.StatusTooManyRequests)
	request(otherDevice, http.StatusNoContent)
	close(release)
	for range androidInputsPerDevice {
		select {
		case code := <-results:
			if code != http.StatusNoContent {
				t.Fatalf("admitted input = %d, want 204", code)
			}
		case <-ctx.Done():
			t.Fatal("admitted inputs did not finish")
		}
	}
	request(sameDevice, http.StatusNoContent)
}

// Use a real HTTP server and a zero-buffer connection without binding a socket.
type androidLivePipeListener struct {
	net.Conn
	closed   chan struct{}
	close    sync.Once
	accepted bool
}

func (l *androidLivePipeListener) Accept() (net.Conn, error) {
	if l.accepted {
		<-l.closed
		return nil, net.ErrClosed
	}
	l.accepted = true
	return l.Conn, nil
}

func (l *androidLivePipeListener) Close() error {
	l.close.Do(func() { close(l.closed) })
	return nil
}

func (l *androidLivePipeListener) Addr() net.Addr { return l.Conn.LocalAddr() }

func androidLivePipeClient(t *testing.T, handler http.Handler) net.Conn {
	t.Helper()
	server, client := net.Pipe()
	listener := &androidLivePipeListener{Conn: server, closed: make(chan struct{})}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 2 * time.Second}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(listener) }()
	t.Cleanup(func() {
		client.Close()
		server.Close()
		srv.Close()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("test HTTP server did not stop")
		}
	})
	if err := client.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return client
}

func TestAndroidLiveInputBodyReadDeadline(t *testing.T) {
	a, root := androidFixture(t)
	d := startFakeAndroid(t, a, "input-read-deadline", "")
	path := androidLiveTestPath(t, a, d, "slow-body", "input", true)
	relay := a.LiveRelay(nil)
	client := androidLivePipeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 100*time.Millisecond)
		defer cancel()
		relay.ServeHTTP(w, r.WithContext(ctx))
	}))
	if _, err := fmt.Fprintf(client, "POST %s HTTP/1.1\r\nHost: relay\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n{", path); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(client), nil)
	if err != nil {
		t.Fatal(err)
	}
	client.Close()
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("stalled request body status = %d, want 400", resp.StatusCode)
	}
	if _, err := os.Stat(filepath.Join(root, "input")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fake adb received incomplete input, stat error = %v", err)
	}
}

func TestAndroidLiveStreamAdmissionIsPerGrantAndDevice(t *testing.T) {
	a, root := androidFixture(t)
	d := startFakeAndroid(t, a, "stream-busy", "")
	path := androidLiveTestPath(t, a, d, "held", "stream", false)
	other := androidLiveTestPath(t, a, d, "free", "stream", false)
	extra := androidLiveTestPath(t, a, d, "extra", "stream", false)
	second := startFakeAndroid(t, a, "other-stream-device", "")
	separate := androidLiveTestPath(t, a, second, "other-device", "stream", false)
	writeAndroidFile(t, filepath.Join(root, "stream.h264"), idr, 0o600)
	writeAndroidFile(t, filepath.Join(root, "stream-hold"), nil, 0o600)
	relay := a.LiveRelay(nil)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	open := func(path *url.URL, want int) {
		t.Helper()
		done := make(chan struct{})
		client := androidLivePipeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer close(done)
			relay.ServeHTTP(w, r.WithContext(ctx))
		}))
		if _, err := fmt.Fprintf(client, "GET %s HTTP/1.1\r\nHost: relay\r\n\r\n", path); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(client), nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			client.Close()
			resp.Body.Close()
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Error("test stream did not stop")
			}
		})
		if resp.StatusCode != want {
			t.Fatalf("stream status = %d, want %d", resp.StatusCode, want)
		}
	}
	for range androidStreamsPerGrant {
		open(path, http.StatusOK)
	}
	open(path, http.StatusTooManyRequests)
	open(other, http.StatusOK)
	open(extra, http.StatusTooManyRequests)
	open(separate, http.StatusOK)
}

func TestAndroidLiveUnreadStreamReleasesSlot(t *testing.T) {
	a, root := androidFixture(t)
	d := startFakeAndroid(t, a, "stream-deadline", "")
	path := androidLiveTestPath(t, a, d, "stalled", "stream", false)
	writeAndroidFile(t, filepath.Join(root, "stream.h264"), idr, 0o600)
	writeAndroidFile(t, filepath.Join(root, "stream-hold"), nil, 0o600)
	writeTimeout := 100 * time.Millisecond
	relay := a.liveRelay(nil, writeTimeout)
	// Repeat past the grant's slot count so a leaked slot fails admission.
	for range androidStreamsPerGrant + 1 {
		done := make(chan struct{})
		client := androidLivePipeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer close(done)
			relay.ServeHTTP(w, r)
		}))
		if _, err := fmt.Fprintf(client, "GET %s HTTP/1.1\r\nHost: relay\r\n\r\n", path); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(client), nil)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("stream status = %d, want an available slot", resp.StatusCode)
		}
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("the stream held its slot after the write deadline")
		}
		client.Close()
		resp.Body.Close()
	}
}

func TestAndroidLiveRevocationCancelsOnlyMatchingInput(t *testing.T) {
	a, _ := androidFixture(t)
	d := startFakeAndroid(t, a, "input-revoke", "")
	revoked := androidLiveTestPath(t, a, d, "revoked", "input", true)
	active := androidLiveTestPath(t, a, d, "active", "input", true)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	contexts := make(chan context.Context, 2)
	done := make(chan struct{}, 2)
	handler := a.withLiveGrantFor(true, androidLiveAnswer, func(_ http.ResponseWriter, r *http.Request, _ Device, _ androidLiveGrant) {
		contexts <- r.Context()
		<-r.Context().Done()
	})
	begin := func(path *url.URL) context.Context {
		t.Helper()
		go func() {
			handler(httptest.NewRecorder(), androidLiveInputRequest(ctx, path, strings.NewReader(androidLiveTestTap)))
			done <- struct{}{}
		}()
		select {
		case c := <-contexts:
			return c
		case <-ctx.Done():
			t.Fatal("input did not start")
			return nil
		}
	}
	old, current := begin(revoked), begin(active)
	if err := a.RevokeLinks(ctx, d, "revoked"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-old.Done():
		if current.Err() != nil {
			t.Fatal("revocation canceled the other grant")
		}
	case <-ctx.Done():
		t.Fatal("revocation did not cancel in-flight input")
	}
	cancel()
	for range 2 {
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("input did not return")
		}
	}
}

func TestAndroidADBRotationRechecksGrantBeforeWrite(t *testing.T) {
	a, root := androidFixture(t)
	d := startFakeAndroid(t, a, "rotation-recheck", "")
	read := filepath.Join(root, "rotation-read")
	written := filepath.Join(root, "rotation-written")
	wrapper := filepath.Join(root, "adb-wrapper")
	writeAndroidFile(t, wrapper, []byte(`#!/bin/sh
case "$*" in
  *"wm' 'user-rotation' 'lock' "*) touch "$1/rotation-written"; exit 0 ;;
  *"wm' 'user-rotation'"*) touch "$1/rotation-read"; echo 'lock 0'; exit 0 ;;
esac
root=$1
script=$2
shift 2
exec /bin/sh "$script" "$root" "$@"
`), 0o700)
	a.cfg.ADB = append([]string{"bash", wrapper, a.cfg.ADB[2], a.cfg.ADB[1]}, a.cfg.ADB[3:]...)
	check := func() bool {
		_, err := os.Stat(read)
		return errors.Is(err, os.ErrNotExist)
	}
	err := a.dispatchAndroidInput(t.Context(), d, androidInput{Type: "rotate", Transport: "screenrecord"}, "", check, nil)
	if !errors.Is(err, errAndroidInputGrant) {
		t.Fatalf("rotation after authorization changed = %v", err)
	}
	if _, err := os.Stat(written); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fake adb received a revoked write: %v", err)
	}
}

func TestAndroidLiveInputRemovedGrantFile(t *testing.T) {
	a, root := androidFixture(t)
	d := startFakeAndroid(t, a, "removed", "")
	path := androidLiveTestPath(t, a, d, "removed", "input", true)
	wrapper := filepath.Join(root, "adb-wrapper")
	writeAndroidFile(t, wrapper, []byte("#!/bin/sh\ncase \"$*\" in *\"'input' 'tap'\"*) touch \"$1/entered\"; exec sleep 10;; esac\nroot=$1; script=$2; shift 2; exec sh \"$script\" \"$root\" \"$@\"\n"), 0700)
	a.cfg.ADB = []string{"sh", wrapper, root, a.cfg.ADB[1]}
	a.cfg.Scrcpy.Enabled = "off"
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan int, 1)
	go func() {
		w := httptest.NewRecorder()
		a.LiveRelay(nil).ServeHTTP(w, androidLiveInputRequest(ctx, path, strings.NewReader(androidLiveTestTap)))
		done <- w.Code
	}()
	waitAndroid(t, "input entered adb", func() bool { _, err := os.Stat(filepath.Join(root, "entered")); return err == nil })
	if err := os.Remove(filepath.Join(a.linksDir(d.ID), path.Query().Get("t"))); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != http.StatusNotFound {
			t.Errorf("revoked input status %d", code)
		}
	case <-time.After(3 * time.Second):
		cancel()
		<-done
		t.Fatal("removing grant did not cancel adb")
	}
}
