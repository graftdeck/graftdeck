package backend

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"graftdeck/internal/logx"
)

// X86Sim drives x86sim (Apple's iOS simulator on x86-64 Linux) through its CLI. Command is the argv prefix that runs
// x86sim, so the same code works with a host install (["x86sim"]) or inside a container
// (["nerdctl","exec","-u","lab","xsim","/home/lab/bin/x86sim"]); Shell runs plain commands the same way
// (["bash","-c"] or ["nerdctl","exec","-u","lab","xsim","bash","-c"]). Workspace is where projects are synced.
type X86Sim struct {
	Command   []string
	Shell     []string
	ShellBin  string // x86sim as Shell finds it (for commands that leave processes behind, see Boot)
	Workspace string
	BootWait  time.Duration
	// BootOffGrace: a device that was starting and is then off for this long has been given up by x86sim (its own
	// watchdog stops a boot that stalls); Boot then fails at once instead of waiting out BootWait. 0 = no check.
	BootOffGrace time.Duration
	// Serve is x86sim's own server (device UI, agent MCP, audit); nil when not configured.
	Serve *X86SimServe
	// LogFollow bounds one followed app log (the follower ends by itself after it).
	LogFollow time.Duration
	// DenyTools: x86sim MCP tools Graftdeck does not offer agents (config backend.x86sim.deny_tools).
	DenyTools []string
	// LaunchArgs: options of `x86sim launch` before the bundle id (config backend.x86sim.launch_args).
	LaunchArgs []string
	mcpOnce    sync.Once
	mcpc       *mcpClient
	log        *slog.Logger
}

func NewX86Sim(command, shell []string, workspace string, bootWait time.Duration) *X86Sim {
	return &X86Sim{Command: command, Shell: shell, Workspace: workspace, BootWait: bootWait, log: logx.For("backend.x86sim")}
}

func (x *X86Sim) Name() string { return "x86sim" }

func (x *X86Sim) exec(ctx context.Context, argv []string, stdin io.Reader, w io.Writer) (string, int, error) {
	start := time.Now()
	c := exec.CommandContext(ctx, argv[0], argv[1:]...)
	// A process the command leaves behind (through limactl: the ssh it ran; through nerdctl exec: a daemon) can hold
	// the output pipe after the command itself ended; WaitDelay closes the pipe then instead of waiting for ever
	// (Graftdeck serve hung at start on 11 Dec, an orphaned ssh held the pipe of the x86sim serve start).
	c.WaitDelay = x.waitDelay()
	var buf, errb bytes.Buffer
	capture := w == nil
	if capture {
		w = &buf
	}
	c.Stdout, c.Stdin = w, stdin
	if capture {
		c.Stderr = &errb
	} else {
		c.Stderr = io.MultiWriter(w, &errb)
	}
	err := c.Run()
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code, err = ee.ExitCode(), nil
	}
	x.log.Debug("x86sim call", "event", "x86sim.exec", "argv", truncate(strings.Join(argv, " "), 300), "exit", code, logx.Since(start), "err", errString(err), "stderr", tailStr(errb.String(), 300))
	if capture && code != 0 {
		return buf.String() + errb.String(), code, err
	}
	return buf.String(), code, err
}

func (x *X86Sim) sim(ctx context.Context, w io.Writer, args ...string) (string, error) {
	out, code, err := x.exec(ctx, append(append([]string{}, x.Command...), args...), nil, w)
	if err == nil && code != 0 {
		err = fmt.Errorf("x86sim %s exited %d: %s", strings.Join(args, " "), code, truncate(tailStr(out, 600), 600))
	}
	return out, err
}

func (x *X86Sim) sh(ctx context.Context, cmd string, stdin io.Reader, w io.Writer) (string, int, error) {
	return x.exec(ctx, append(append([]string{}, x.Shell...), cmd), stdin, w)
}

func (x *X86Sim) Health(ctx context.Context) (map[string]string, error) {
	out, err := x.sim(ctx, nil, "check")
	h := map[string]string{"backend": "x86sim"}
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "FAIL") || strings.HasPrefix(l, "ok   Runtimes") || strings.HasPrefix(l, "ok   Darling") {
			k, v, _ := strings.Cut(strings.TrimSpace(l[4:]), ":")
			h[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
		}
	}
	if err != nil {
		// the failing checks say why; without output (killed at its deadline, the engine not reachable) the error does
		var fails []string
		for _, l := range strings.Split(out, "\n") {
			if strings.HasPrefix(l, "FAIL") {
				fails = append(fails, strings.TrimSpace(l[4:]))
			}
		}
		why := strings.Join(fails, "; ")
		if why == "" {
			why = strings.TrimSpace(tailStr(out, 400))
		}
		if why == "" {
			why = err.Error()
			if ctx.Err() != nil {
				why = "no answer before the deadline (" + ctx.Err().Error() + "): the engine's machine may be busy"
			}
		}
		return h, fmt.Errorf("x86sim check failed: %s", truncate(why, 400))
	}
	return h, nil
}

func (x *X86Sim) Create(ctx context.Context, sessionID string, t Target) (Device, error) {
	name := "s" + strings.ReplaceAll(sessionID, "-", "")
	if _, err := x.sim(ctx, nil, "device", "create", "--model", t.Device, name); err != nil {
		return Device{}, err
	}
	return Device{ID: name, Name: name, Runtime: t.Runtime, State: "off"}, nil
}

// Boot starts the phone and waits for its home screen. It runs through the shell with the output in a file, so the
// caller never reads a pipe that a process left running can hold open: under FEX the first FEX program starts a
// FEXServer that kept the caller's stdout/stderr (notes/upstream-issues.md #21, fixed locally), and `nerdctl exec` then
// did not return for the whole boot_wait. Whether this is still needed with the FEX fix was not tested.
func (x *X86Sim) Boot(ctx context.Context, d Device) error {
	bin := x.shellBin()
	logf := filepath.ToSlash(filepath.Join(x.Workspace, ".start-"+d.ID+".log"))
	// `start --wait` returns once the phone is starting; installing needs the home screen, so wait for it too.
	secs := int(x.BootWait.Seconds())
	cmd := fmt.Sprintf("mkdir -p '%s' && { '%s' start '%s' --wait %d && '%s' --phone '%s' wait home %d; } > '%s' 2>&1 < /dev/null; rc=$?; cat '%s'; exit $rc",
		filepath.ToSlash(x.Workspace), bin, d.ID, secs, bin, d.ID, secs, logf, logf)
	bctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	if x.BootOffGrace > 0 && x.Serve != nil {
		go x.watchBoot(bctx, d.ID, stop)
	}
	out, code, err := x.sh(bctx, cmd, nil, nil)
	var gave ErrBootGaveUp
	if errors.As(context.Cause(bctx), &gave) {
		// the stopped command never reached its `cat`: read what the boot wrote so far
		if tail, _, terr := x.sh(ctx, fmt.Sprintf("tail -c 600 '%s' 2>/dev/null", logf), nil, nil); terr == nil {
			gave.Log = strings.TrimSpace(tail)
		}
		return gave
	}
	if err == nil && code != 0 {
		err = fmt.Errorf("x86sim start %s exited %d: %s", d.ID, code, truncate(tailStr(out, 600), 600))
	}
	return err
}

// RunsDeviceBuilds: x86sim converts an app built for a real iPhone at install (its `install` says "a device build:
// install converts it for the simulator").
func (x *X86Sim) RunsDeviceBuilds() bool { return true }

// ErrBootGaveUp: the engine stopped starting a device before it reached its home screen.
type ErrBootGaveUp struct {
	Device string
	After  time.Duration // how long the device had been starting
	Off    time.Duration // how long it has been off since
	Log    string        // the end of the boot's own output
}

func (e ErrBootGaveUp) Error() string {
	msg := fmt.Sprintf("x86sim stopped starting %s after %s (it has been off for %s). A boot that stalls is stopped by x86sim itself: most often the engine's machine is out of memory or CPU for one more device. Close a simulator and try again",
		e.Device, e.After.Round(time.Second), e.Off.Round(time.Second))
	if e.Log != "" {
		msg += ": " + e.Log
	}
	return msg
}

// watchBoot follows a booting device through x86sim's own state. A device that was starting and then stays off for
// BootOffGrace was given up by x86sim; `wait home` would still wait for the whole BootWait (seen 11 Dec: x86sim wrote
// "no frame 323 s into the boot, no new process for 62 s", the device went off, and the wait ran on for minutes).
func (x *X86Sim) watchBoot(ctx context.Context, id string, stop context.CancelCauseFunc) {
	every := max(x.BootOffGrace/6, time.Second)
	t := time.NewTicker(every)
	defer t.Stop()
	var up, off time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		ds, err := x.Devices(ctx)
		if err != nil {
			continue // no answer is no verdict
		}
		for _, d := range ds {
			if d.ID != id {
				continue
			}
			switch {
			case d.State != "off":
				if up.IsZero() {
					up = time.Now()
				}
				off = time.Time{}
			case up.IsZero(): // not started yet
			case off.IsZero():
				off = time.Now()
			case time.Since(off) >= x.BootOffGrace:
				x.log.Warn("the engine gave up on a boot", "event", "device.boot_gave_up", "device", id, "starting_for", off.Sub(up).Round(time.Second).String(), "off_for", time.Since(off).Round(time.Second).String())
				stop(ErrBootGaveUp{Device: id, After: off.Sub(up), Off: time.Since(off)})
				return
			}
		}
	}
}

// Release stops the device's own boot waiters first: a boot started through `nerdctl exec` keeps running inside the
// container when Graftdeck's side of the exec ends (a closed or failed session left `x86sim start --wait` and
// `wait home` running for their whole boot_wait, seen 11 Dec), then deletes the device.
func (x *X86Sim) Release(ctx context.Context, d Device) error {
	if err := validBundleID(d.ID); err != nil {
		return fmt.Errorf("device %w", err)
	}
	// pgrep also matches this shell (its own command line holds the patterns): skip $$
	_, _, _ = x.sh(ctx, fmt.Sprintf(`for p in $(pgrep -f -- "--phone %s wait"; pgrep -f -- "start '%s' --wait"); do [ "$p" != "$$" ] && kill "$p" 2>/dev/null; done; true`, d.ID, d.ID), nil, nil)
	_, err := x.sim(ctx, nil, "device", "delete", d.ID, "--stop")
	return err
}

// Sync copies the project into <workspace>/<session>/ through the shell (works across a container boundary).
func (x *X86Sim) Sync(ctx context.Context, sessionID, localDir string) (string, error) {
	base := filepath.Base(localDir)
	dst := filepath.ToSlash(filepath.Join(x.Workspace, sessionID))
	tar := exec.CommandContext(ctx, "tar", "-C", filepath.Dir(localDir), "--exclude", "*.xcodeproj/xcuserdata", "-cf", "-", base)
	var tarErr bytes.Buffer
	tar.Stderr = &tarErr
	tar.Env = append(os.Environ(), "COPYFILE_DISABLE=1") // macOS tar: no AppleDouble ._ files or xattr headers
	r, err := tar.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := tar.Start(); err != nil {
		return "", err
	}
	_, code, err := x.sh(ctx, "mkdir -p '"+dst+"' && tar -C '"+dst+"' -xf -", r, io.Discard)
	if werr := tar.Wait(); werr != nil && err == nil {
		err = fmt.Errorf("tar %s: %w: %s", localDir, werr, strings.TrimSpace(tailStr(tarErr.String(), 400)))
	}
	if err == nil && code != 0 {
		err = fmt.Errorf("untar in workspace exited %d", code)
	}
	return dst + "/" + base, err
}

func (x *X86Sim) Build(ctx context.Context, sessionID string, _ Device, remoteDir, scheme string, w io.Writer) (BuildResult, error) {
	start := time.Now()
	// Through the shell with the output in a file, as for Boot: a process left running (a FEXServer, a build service)
	// must not be able to hold the caller's pipe open. The log is copied to w afterwards.
	logf := filepath.ToSlash(filepath.Join(x.Workspace, sessionID, "build.log"))
	cmd := fmt.Sprintf("'%s' dev build '%s' > '%s' 2>&1 < /dev/null; rc=$?; cat '%s'; exit $rc", x.shellBin(), remoteDir, logf, logf)
	var buf bytes.Buffer
	_, code, err := x.sh(ctx, cmd, nil, io.MultiWriter(w, &buf))
	res := BuildResult{Duration: time.Since(start), LogPath: logf}
	if err == nil && code != 0 {
		err = fmt.Errorf("x86sim dev build exited %d (log: %s): %s", code, logf, truncate(tailStr(buf.String(), 600), 600))
	}
	if err != nil {
		return res, err
	}
	res.App = appPathFromBuildOutput(buf.String())
	if res.App == "" {
		return res, errors.New("x86sim dev build printed no product path")
	}
	out, _, err := x.sh(ctx, "/usr/bin/python3 -c 'import plistlib,sys;print(plistlib.load(open(sys.argv[1],\"rb\"))[\"CFBundleIdentifier\"])' "+shellQuote(res.App+"/Info.plist"), nil, nil)
	res.BundleID = strings.TrimSpace(out)
	return res, err
}

func (x *X86Sim) Install(ctx context.Context, d Device, app string) error {
	_, err := x.sim(ctx, nil, "--phone", d.ID, "install", app)
	return err
}

func (x *X86Sim) Launch(ctx context.Context, d Device, bundleID string) error {
	if err := validBundleID(bundleID); err != nil {
		return err
	}
	// config backend.x86sim.launch_args: by default a new build replaces the running one (as Xcode's Run does) and the
	// app's os_log is recorded, so `logs BUNDLEID` (the panel's app log, session_app_log) has it
	args := append(append([]string{"--phone", d.ID, "launch"}, x.LaunchArgs...), bundleID)
	_, err := x.sim(ctx, nil, args...)
	return err
}

func (x *X86Sim) Screenshot(ctx context.Context, d Device, w io.Writer) error {
	tmp := "/tmp/graftdeck-shot-" + d.ID + ".png"
	if _, err := x.sim(ctx, nil, "--phone", d.ID, "screenshot", tmp); err != nil {
		return err
	}
	_, code, err := x.sh(ctx, "cat '"+tmp+"' && rm -f '"+tmp+"'", nil, w)
	if err == nil && code != 0 {
		err = fmt.Errorf("reading screenshot exited %d", code)
	}
	return err
}

func (x *X86Sim) Exec(ctx context.Context, cmd string, w io.Writer) (int, error) {
	_, code, err := x.sh(ctx, cmd, nil, w)
	return code, err
}

var _ = os.Getenv

// appPathFromBuildOutput finds the built .app in `x86sim dev build` output: a "product: <path>" line if there is one,
// otherwise the last non-empty line when it names a .app (docs/BUILDING-APPS.md: "the .app's path is the last line").
func appPathFromBuildOutput(out string) string {
	lines := strings.Split(strings.ReplaceAll(out, "\r", "\n"), "\n")
	for _, l := range lines {
		if p, ok := strings.CutPrefix(strings.TrimSpace(l), "product: "); ok {
			return strings.TrimSpace(p)
		}
	}
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if l == "" {
			continue
		}
		if strings.HasSuffix(strings.TrimSuffix(l, "/"), ".app") {
			return strings.TrimSuffix(l, "/")
		}
		return ""
	}
	return ""
}

// shellBin is x86sim as the shell finds it.
func (x *X86Sim) shellBin() string {
	if x.ShellBin == "" {
		return "x86sim"
	}
	return x.ShellBin
}

func (x *X86Sim) waitDelay() time.Duration { return 10 * time.Second }
