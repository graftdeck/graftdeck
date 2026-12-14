package backend

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/logx"
)

const androidScrcpyFetchFix = "graftdeck android-image fetch"

var (
	errScrcpyOff     = errors.New("scrcpy is disabled")
	errScrcpyMissing = errors.New("scrcpy server file is missing")
	errScrcpyDigest  = errors.New("scrcpy server SHA-256 does not match")
)

func (a *Android) scrcpyServerPath() string {
	cfg := a.cfg.Scrcpy
	name := strings.ReplaceAll(cfg.Server, "{version}", cfg.Version)
	if relative, ok := strings.CutPrefix(name, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, relative)
		}
	}
	if filepath.IsAbs(name) {
		return name
	}
	return filepath.Join(a.state, name)
}

func verifyScrcpyServer(r io.Reader, cfg config.AndroidScrcpy) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, cfg.ServerMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) == 0 || int64(len(data)) > cfg.ServerMaxBytes {
		return nil, errors.New("scrcpy server file size is out of bounds")
	}
	sum := sha256.Sum256(data)
	if !strings.EqualFold(hex.EncodeToString(sum[:]), cfg.SHA256) {
		return nil, errScrcpyDigest
	}
	return data, nil
}

func (a *Android) verifiedScrcpyServer() ([]byte, error) {
	name := a.scrcpyServerPath()
	st, err := os.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, errScrcpyMissing
	}
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, errors.New("scrcpy server is not a regular file")
	}
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return verifyScrcpyServer(f, a.cfg.Scrcpy)
}

func (a *Android) fetchScrcpyServer(ctx context.Context, w io.Writer) error {
	if a.cfg.Scrcpy.Enabled == "off" {
		return nil
	}
	if _, err := a.verifiedScrcpyServer(); err == nil {
		return nil
	}
	if w != nil {
		_, _ = fmt.Fprintf(w, "Fetching scrcpy server %s\n", a.cfg.Scrcpy.Version)
	}
	ctx, cancel := context.WithTimeout(ctx, config.Dur(a.cfg.Scrcpy.DownloadTimeout))
	defer cancel()
	client := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 || req.URL.Scheme != "https" || req.URL.User != nil {
			return errors.New("invalid scrcpy download redirect")
		}
		return nil
	}}
	return a.downloadScrcpyServer(ctx, client)
}

// scrcpyFetchRetry is how long a failed background fetch of the scrcpy server waits before another live screen may try.
const scrcpyFetchRetry = 10 * time.Minute

// fetchScrcpyServerLater fetches the pinned scrcpy server in the background when it is missing: a Graftdeck update that
// pins a new version found no file for it until `graftdeck android-image fetch` ran again, and every live screen fell
// back to screenrecord (test PC, 14 Dec 2026, after the move to 5.1). The viewer that finds it missing gets
// screenrecord; the next one gets scrcpy. One fetch at a time, and a failed one is not tried again for a while.
func (a *Android) fetchScrcpyServerLater() {
	if a.cfg.Scrcpy.Enabled == "off" || time.Now().UnixNano() < a.scrcpyFetchAfter.Load() || !a.scrcpyFetching.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer a.scrcpyFetching.Store(false)
		err := a.fetchScrcpyServer(context.Background(), nil)
		log := logx.For("android")
		if err != nil {
			a.scrcpyFetchAfter.Store(time.Now().Add(scrcpyFetchRetry).UnixNano())
			log.Warn("could not fetch the scrcpy server; live screens use screenrecord", "event", "android.scrcpy.fetch",
				"version", a.cfg.Scrcpy.Version, "err", err.Error())
			return
		}
		log.Info("fetched the scrcpy server", "event", "android.scrcpy.fetch", "version", a.cfg.Scrcpy.Version)
	}()
}

func (a *Android) downloadScrcpyServer(ctx context.Context, client *http.Client) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.cfg.Scrcpy.DownloadURL(), nil)
	if err != nil {
		return errors.New("invalid scrcpy download URL")
	}
	resp, err := client.Do(req)
	if err != nil {
		// Redirect URLs can contain signed query parameters.
		var cause interface{ Timeout() bool }
		if errors.As(err, &cause) && cause.Timeout() {
			return errors.New("scrcpy server download timed out")
		}
		return errors.New("scrcpy server download connection failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("scrcpy server download returned HTTP %d", resp.StatusCode)
	}
	data, err := verifyScrcpyServer(resp.Body, a.cfg.Scrcpy)
	if err != nil {
		return err
	}
	name := a.scrcpyServerPath()
	dir := filepath.Dir(name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := writeScrcpyTemp(dir, data, 0o644)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	return os.Rename(tmp, name)
}

func writeScrcpyTemp(dir string, data []byte, mode os.FileMode) (string, error) {
	f, err := os.CreateTemp(dir, ".scrcpy-*")
	if err != nil {
		return "", err
	}
	_, writeErr := f.Write(data)
	err = errors.Join(writeErr, f.Chmod(mode), f.Close())
	if err != nil {
		_ = os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

type scrcpySockets struct {
	video, control            net.Conn
	audio                     net.Conn // nil when the server was started without audio
	nativeWidth, nativeHeight int
	cleanup                   func()
}

func (s scrcpySockets) close() {
	if s.video != nil {
		_ = s.video.Close()
	}
	if s.audio != nil {
		_ = s.audio.Close()
	}
	if s.control != nil {
		_ = s.control.Close()
	}
	if s.cleanup != nil {
		s.cleanup()
	}
}

type scrcpyStart func(life, start context.Context, d Device) (scrcpySockets, error)

func (a *Android) scrcpyADB(transport string, args ...string) string {
	return "exec " + a.adbArgs(append([]string{"-t", transport}, args...)...)
}

func (a *Android) prepareScrcpyGuest(ctx context.Context, transport, cache, launch string, data []byte) error {
	check := func(name string) bool {
		out, err := a.capture(ctx, "scrcpy guest digest", a.guest(transport, "sha256sum", name), 1024)
		fields := strings.Fields(string(out))
		return err == nil && len(fields) >= 1 && strings.EqualFold(fields[0], a.cfg.Scrcpy.SHA256)
	}
	if !check(cache) {
		// Push the bytes we verified, even if another fetch replaces the local file.
		tmp, err := writeScrcpyTemp(a.state, data, 0o600)
		if err != nil {
			return errors.New("could not stage verified scrcpy server")
		}
		defer os.Remove(tmp)
		if _, err := a.output(ctx, "scrcpy push", a.scrcpyADB(transport, "push", tmp, launch)); err != nil {
			return errors.New("could not push scrcpy server")
		}
		if !check(launch) {
			return errors.New("scrcpy guest SHA-256 does not match")
		}
		if _, err := a.output(ctx, "scrcpy cache", a.guest(transport, "mv", "-f", "--", launch, cache)); err != nil {
			return errors.New("could not install scrcpy guest cache")
		}
	}
	// scrcpy's cleanup unlinks its own CLASSPATH. Use a per-run copy so the
	// next launch can reuse the verified cache without another adb push.
	if _, err := a.output(ctx, "scrcpy launch jar", a.guest(transport, "cp", "--", cache, launch)); err != nil {
		return errors.New("could not prepare scrcpy launch jar")
	}
	if !check(launch) {
		return errors.New("scrcpy launch jar SHA-256 does not match")
	}
	return nil
}

// scrcpy v5.0.1 and v5.1 (whose server protocol is the same) app/src/server.c, Options.java and DesktopConnection.java
// define the forward handshake, server flags and socket order.
func (a *Android) startScrcpy(life, start context.Context, d Device) (scrcpySockets, error) {
	cfg := a.cfg.Scrcpy
	data, err := a.verifiedScrcpyServer()
	if errors.Is(err, errScrcpyMissing) {
		a.fetchScrcpyServerLater()
	}
	if err != nil {
		return scrcpySockets{}, err
	}
	unlock, err := a.lock(start, "scrcpy-"+d.ID, false)
	if err != nil {
		return scrcpySockets{}, errors.New("scrcpy session lock unavailable")
	}

	// Release uses this lock while it stops and removes the device. Finish
	// opening the sockets and removing the forward before it can tear down ADB.
	deviceUnlock, err := a.lock(start, d.ID, true)
	if err != nil {
		unlock()
		return scrcpySockets{}, err
	}
	deviceLocked := true

	var sockets scrcpySockets
	var transport, port, abstract, launch string
	var processStop context.CancelFunc
	var processDone chan struct{}
	forwardAttempted := false
	removeForward := func(ctx context.Context) error {
		// A timed-out adb command can have installed the forward without returning its port.
		if port == "" {
			list, err := a.output(ctx, "scrcpy list forwards", a.adbArgs("forward", "--list"))
			if err != nil {
				return err
			}
			for line := range strings.SplitSeq(list, "\n") {
				fields := strings.Fields(line)
				if len(fields) == 3 && fields[2] == abstract {
					port, _ = strings.CutPrefix(fields[1], "tcp:")
					break
				}
			}
		}
		if !scrcpyValidPort(port) {
			return nil
		}
		_, err := a.output(ctx, "scrcpy remove forward", a.scrcpyADB(transport, "forward", "--remove", "tcp:"+port))
		return err
	}
	budget := config.Dur(cfg.ControlTimeout)
	sockets.cleanup = func() {
		defer unlock()
		if deviceLocked {
			defer deviceUnlock()
		}
		if processStop != nil {
			// Socket closure usually lets the server exit normally. If it is still
			// waiting for a connection, disconnect the adb shell to stop app_process.
			select {
			case <-processDone:
			case <-time.After(budget):
				processStop()
				<-processDone
			}
			processStop()
		}
		if forwardAttempted {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(life), budget)
			if err := removeForward(ctx); err != nil {
				logx.For("android").Warn("could not remove scrcpy forward", "event", "android.scrcpy.cleanup", "device", d.ID)
			}
			cancel()
		}
		if launch != "" {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(life), budget)
			_, _ = a.output(ctx, "scrcpy remove launch jar", a.guest(transport, "rm", "-f", "--", launch))
			cancel()
		}
	}
	fail := func(err error) (scrcpySockets, error) { return sockets, err }
	transport, err = a.transport(start, d)
	if errors.Is(err, errAndroidLeaseEnded) {
		return fail(err)
	}
	if err != nil {
		return fail(errors.New("ADB transport unavailable for scrcpy"))
	}
	if size, err := a.output(start, "scrcpy native display size", a.sizeCommand(transport)); err == nil {
		sockets.nativeWidth, sockets.nativeHeight, _ = parseWMSize(size)
	}
	var randomID [4]byte
	if _, err := rand.Read(randomID[:]); err != nil {
		return fail(err)
	}
	scid := fmt.Sprintf("%08x", binary.BigEndian.Uint32(randomID[:])&0x7fffffff)
	abstract = "localabstract:scrcpy_" + scid
	launch = cfg.DeviceServer + "." + scid + ".jar"
	if err := a.prepareScrcpyGuest(start, transport, cfg.DeviceServer, launch, data); err != nil {
		return fail(err)
	}
	forwardAttempted = true
	port, err = a.output(start, "scrcpy forward", a.scrcpyADB(transport, "forward", "--no-rebind", "tcp:0", abstract))
	if err != nil || !scrcpyValidPort(port) {
		port = ""
		return fail(errors.New("could not allocate scrcpy ADB forward"))
	}

	// The device's sound as Opus (scrcpy captures it on Android 11 and later; an older or silent device answers with a
	// disabled stream and the video goes on). It is read whether anyone listens or not, so it never holds the server.
	audio := cfg.Audio != "off"
	guest := "exec " + androidWords("env", "CLASSPATH="+launch, "app_process", "/", "com.genymobile.scrcpy.Server", cfg.Version,
		"scid="+scid, "tunnel_forward=true", "audio="+strconv.FormatBool(audio), "audio_codec=opus", "video=true", "control=true", "video_codec=h264",
		"cleanup=true", "clipboard_autosync=false", "send_dummy_byte=true", "send_device_meta=false",
		"send_frame_meta=true", "send_stream_meta=true",
		"max_fps="+strconv.Itoa(cfg.MaxFPS), "max_size="+strconv.Itoa(cfg.MaxSize),
		"video_bit_rate="+strconv.Itoa(cfg.BitRate(a.cfg.LiveBitRate)))
	process, stop := context.WithCancel(context.WithoutCancel(life))
	processStop, processDone = stop, make(chan struct{})
	go func() {
		defer close(processDone)
		_ = a.runCommand(process, "scrcpy server", a.scrcpyADB(transport, "shell", "-T", "-n", guest), nil, nil, 0)
	}()

	addr := net.JoinHostPort("127.0.0.1", port)
	sockets.video, sockets.audio, sockets.control, err = connectScrcpy(start, addr, processDone, config.Dur(cfg.ConnectRetry), audio)
	if err != nil {
		return fail(err)
	}
	// ADB only needs the listener for these connections. Removing it
	// prevents further connections and leaves no listener across device release.
	if err := removeForward(start); err != nil {
		return fail(errors.New("could not close the scrcpy ADB listener"))
	}
	forwardAttempted = false
	deviceLocked = false
	deviceUnlock()
	return sockets, nil
}

func scrcpyValidPort(port string) bool {
	n, err := strconv.ParseUint(port, 10, 16)
	return err == nil && n != 0 && strconv.FormatUint(n, 10) == port
}

// connectScrcpy opens the server's sockets in its order (scrcpy's doc/develop.md, "Connection"): video, then audio
// when it was asked for, then control. Only the first carries the dummy byte that says the server is there.
func connectScrcpy(ctx context.Context, addr string, exited <-chan struct{}, retry time.Duration, audio bool) (video, audioConn, control net.Conn, err error) {
	var dialer net.Dialer
	for {
		video, err := dialer.DialContext(ctx, "tcp4", addr)
		if err == nil {
			deadline, _ := ctx.Deadline()
			_ = video.SetReadDeadline(deadline)
			var dummy [1]byte
			stop := context.AfterFunc(ctx, func() { _ = video.Close() })
			_, err = io.ReadFull(video, dummy[:])
			stop()
			if err == nil && dummy[0] == 0 {
				if audio {
					if audioConn, err = dialer.DialContext(ctx, "tcp4", addr); err != nil {
						_ = video.Close()
						return nil, nil, nil, err
					}
				}
				control, err := dialer.DialContext(ctx, "tcp4", addr)
				if err != nil && audioConn != nil {
					_ = audioConn.Close()
					audioConn = nil
				}
				return video, audioConn, control, err
			}
			_ = video.Close()
		}
		select {
		case <-ctx.Done():
			return nil, nil, nil, ctx.Err()
		case <-exited:
			return nil, nil, nil, errors.New("scrcpy server exited before connecting")
		case <-time.After(retry):
		}
	}
}
