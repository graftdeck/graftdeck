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
	"strconv"
	"strings"
	"sync"
	"time"

	"graftdeck/internal/config"
	"graftdeck/internal/logx"
)

// X86Sim drives x86sim (Apple's iOS simulator on x86-64 Linux) through its CLI. Command is the argv prefix that runs
// x86sim, so the same code works with a host install (["x86sim"]) or inside a container
// (["nerdctl","exec","-u","lab","xsim","/home/lab/bin/x86sim"]); Shell runs plain commands the same way
// (["bash","-c"] or ["nerdctl","exec","-u","lab","xsim","bash","-c"]). Workspace is where projects are synced.
type X86Sim struct {
	SyncGit  bool
	Command  []string
	Shell    []string
	ShellBin string // x86sim as Shell finds it (for commands that leave processes behind, see Boot)
	// Fidelity of new devices: auto (fast without a GPU), fast or high (config backend.x86sim.fidelity).
	Fidelity          string
	cpuOnce           sync.Once
	cpuOnly           bool
	Workspace         string
	workspaceMu       sync.Mutex
	resolvedWorkspace string
	BuildTailBytes    int
	MCPEventBytes     int
	BootWait          time.Duration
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
	pool       *x86simPool
	poolStart  sync.Once
}

func NewX86Sim(command, shell []string, workspace string, bootWait time.Duration) *X86Sim {
	return &X86Sim{Command: command, Shell: shell, Workspace: workspace, BuildTailBytes: config.DefaultBuildTailBytes, MCPEventBytes: config.DefaultMCPEventBytes, BootWait: bootWait, log: logx.For("backend.x86sim")}
}

func (x *X86Sim) Name() string { return "x86sim" }

func (x *X86Sim) exec(ctx context.Context, argv []string, stdin io.Reader, w io.Writer) (string, int, error) {
	start := time.Now()
	c := exec.CommandContext(ctx, argv[0], argv[1:]...)
	// A process the command leaves behind (through limactl: the ssh it ran; through nerdctl exec: a daemon) can hold
	// the output pipe after the command itself ended; WaitDelay closes the pipe then instead of waiting for ever
	// (Graftdeck serve hung at start on 11 Dec, an orphaned ssh held the pipe of the x86sim serve start).
	c.WaitDelay = x.waitDelay()
	var buf, stderr bytes.Buffer
	var diagnostic fmt.Stringer = &stderr
	capture := w == nil
	c.Stdin = stdin
	if capture {
		c.Stdout, c.Stderr = &buf, &stderr
	} else {
		w = &lockedWriter{w: w}
		tail := &logx.Tail{Limit: 300}
		c.Stdout, c.Stderr = w, io.MultiWriter(w, tail)
		diagnostic = tail
	}
	err := c.Run()
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code, err = ee.ExitCode(), nil
	}
	x.log.Debug("x86sim call", "event", "x86sim.exec", "argv", truncate(strings.Join(argv, " "), 300), "exit", code, logx.Since(start), "err", errString(err), "stderr", tailStr(diagnostic.String(), 300))
	if capture && code != 0 {
		return buf.String() + stderr.String(), code, err
	}
	return buf.String(), code, err
}

// exec copies stdout and stderr concurrently when stderr also goes to the log.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.w.Write(p)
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

// Resolve the engine's home in its own shell. Recheck permissions before each use.
func (x *X86Sim) workspaceDir(ctx context.Context) (string, error) {
	x.workspaceMu.Lock()
	defer x.workspaceMu.Unlock()
	dir := x.resolvedWorkspace
	if dir == "" {
		if x.Workspace == "" {
			return "", errors.New("x86sim workspace is empty")
		}
		dir = x.Workspace
		if !filepath.IsAbs(dir) {
			word := `"$PWD"/` + shellQuote(dir)
			if strings.HasPrefix(dir, "~/") {
				word = shellPath(dir)
			}
			out, code, err := x.sh(ctx, "printf '%s' "+word, nil, nil)
			if err != nil {
				return "", err
			}
			if code != 0 || !filepath.IsAbs(out) {
				return "", fmt.Errorf("cannot resolve x86sim workspace %q in the engine shell", dir)
			}
			dir = out
		}
		dir = filepath.Clean(dir)
	}
	cmd := `umask 077
p=` + shellQuote(dir) + `
mkdir -p "$p" && [ -n "$(find "$p" -prune -type d -user "$(id -u)" ! -perm -020 ! -perm -002 -print)" ]`
	out, code, err := x.sh(ctx, cmd, nil, nil)
	if err != nil {
		return "", fmt.Errorf("checking x86sim workspace: %w", err)
	}
	if code != 0 {
		// other users who may write there could change what this engine builds and runs; say how to fix it
		return "", fmt.Errorf("x86sim workspace %q must be a directory owned by the engine user and writable only by that user (fix it as that user: chmod go-w %s): %s",
			dir, shellQuote(dir), strings.TrimSpace(out))
	}
	x.resolvedWorkspace = dir
	return dir, nil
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
	if t.Device == "" {
		t.Device = x.DefaultDevice()
	}
	if d, ok := x.tryPool(ctx, sessionID, t); ok {
		return d, nil
	}
	name := "s" + strings.ReplaceAll(sessionID, "-", "")
	args := []string{"device", "create", "--model", t.Device}
	if t.Runtime != "" {
		// device create --help: --ios accepts an installed runtime's version, build or directory name.
		args = append(args, "--ios", t.Runtime)
	}
	if _, err := x.sim(ctx, nil, append(args, name)...); err != nil {
		if t.Runtime != "" {
			return Device{}, fmt.Errorf("x86sim could not create %s with runtime %q: %w", t.Device, t.Runtime, err)
		}
		return Device{}, err
	}
	x.applyFidelity(ctx, name)
	return Device{ID: name, Name: name, Runtime: t.Runtime, State: "off"}, nil
}

// applyFidelity sets the new device's fidelity before its first boot (x86sim applies the scale at the next boot).
// Failing to set it costs frames, not the session: it is logged and the device boots as it is.
func (x *X86Sim) applyFidelity(ctx context.Context, name string) {
	want := x.wantFidelity(ctx)
	if want == "" {
		return
	}
	if _, err := x.sim(ctx, nil, "--phone", name, "fidelity", want); err != nil {
		x.log.Warn("could not set the device's fidelity", "event", "device.fidelity", "device", name, "fidelity", want, "err", err.Error())
		return
	}
	x.log.Info("device fidelity set", "event", "device.fidelity", "device", name, "fidelity", want)
}

// wantFidelity is the fidelity to set, or "" for x86sim's own default. auto is fast when every GPU `x86sim gpu list`
// shows is the CPU (llvmpipe/lavapipe), asked once per process.
func (x *X86Sim) wantFidelity(ctx context.Context) string {
	switch x.Fidelity {
	case "fast", "high":
		return x.Fidelity
	case "auto":
		x.cpuOnce.Do(func() { x.cpuOnly = x.rendersOnCPUOnly(ctx) })
		if x.cpuOnly {
			return "fast"
		}
	}
	return ""
}

// rendersOnCPUOnly reads `x86sim gpu list` (0.13.0: "#  type  name" then "0  cpu  llvmpipe  [auto]", one row per GPU).
// No answer counts as "has a GPU", so a failed check never lowers the picture.
func (x *X86Sim) rendersOnCPUOnly(ctx context.Context) bool {
	out, err := x.sim(ctx, nil, "gpu", "list")
	if err != nil {
		return false
	}
	rows := 0
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if len(f) < 2 || f[0] == "#" {
			continue
		}
		if _, numErr := strconv.Atoi(f[0]); numErr != nil {
			continue
		}
		rows++
		if f[1] != "cpu" {
			return false
		}
	}
	return rows > 0
}

// Boot starts the phone and waits for its home screen. It runs through the shell with the output in a file, so the
// caller never reads a pipe that a process left running can hold open: under FEX the first FEX program starts a
// FEXServer that kept the caller's stdout/stderr (notes/upstream-issues.md #21, fixed locally), and `nerdctl exec` then
// did not return for the whole boot_wait. Whether this is still needed with the FEX fix was not tested.
func (x *X86Sim) Boot(ctx context.Context, d Device) error {
	if phone, ok := x.pooledPhone(d.ID); ok {
		ctx, done, err := x.poolDeviceContext(ctx, phone)
		if err != nil {
			return err
		}
		defer done()
		seconds := strconv.FormatInt(max(1, int64(x.pool.quick/time.Second)), 10)
		_, code, err := x.poolCommand(ctx, x.pool.quick, "--phone", phone, "wait", "home", seconds)
		if err == nil && code != 0 {
			err = fmt.Errorf("waiting for pooled phone %s to reach home exited %d", phone, code)
		}
		return err
	}
	ws, err := x.workspaceDir(ctx)
	if err != nil {
		return err
	}
	bin, id := shellQuote(x.shellBin()), shellQuote(d.ID)
	logf := shellQuote(filepath.Join(ws, ".start-"+d.ID+".log"))
	// Wait for the home screen before installing.
	secs := shellQuote(fmt.Sprint(int(x.BootWait.Seconds())))
	cmd := fmt.Sprintf("{ %s start %s --wait %s && %s --phone %s wait home %s; } > %s 2>&1 < /dev/null; rc=$?; cat %s; exit $rc",
		bin, id, secs, bin, id, secs, logf, logf)
	bctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	if grace := x.BootOffGrace; grace > 0 && x.Serve != nil {
		// the watcher can outlive Boot by a moment: it gets the grace as a value, not by reading x later (a data
		// race under -race on Linux, 12 Dec 2026)
		go x.watchBoot(bctx, d.ID, grace, stop)
	}
	out, code, err := x.sh(bctx, cmd, nil, nil)
	var gave ErrBootGaveUp
	if errors.As(context.Cause(bctx), &gave) {
		// the stopped command never reached its `cat`: read what the boot wrote so far
		if tail, _, terr := x.sh(ctx, fmt.Sprintf("tail -c 600 %s 2>/dev/null", logf), nil, nil); terr == nil {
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
func (x *X86Sim) watchBoot(ctx context.Context, id string, grace time.Duration, stop context.CancelCauseFunc) {
	every := max(grace/6, time.Second)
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
			case time.Since(off) >= grace:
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
	if phone, ok := x.pooledPhone(d.ID); ok {
		return x.releasePoolDevice(ctx, phone)
	}
	if pool, _, _ := poolNamespace(d.ID); pool != "" {
		// A device left behind after a pool rename belongs to its old pool.
		// Neither it nor a template is ever deleted through session release.
		return nil
	}
	// pgrep also matches this shell (its own command line holds the patterns): skip $$
	_, _, _ = x.sh(ctx, fmt.Sprintf(`for p in $(pgrep -f -- %s; pgrep -f -- %s); do [ "$p" != "$$" ] && kill "$p" 2>/dev/null; done; true`, shellQuote("--phone "+d.ID+" wait"), shellQuote("start "+shellQuote(d.ID)+" --wait")), nil, nil)
	_, err := x.sim(ctx, nil, "device", "delete", d.ID, "--stop")
	// a device that is already gone is released: x86sim answers `no device "ID" (x86sim device list)` (seen 12 Dec 2026,
	// when the reaper retried sessions whose devices had been deleted, and warned on every pass)
	if err != nil && strings.Contains(err.Error(), `no device "`+d.ID+`"`) {
		return nil
	}
	if err != nil && !x.deviceListed(ctx, d.ID) {
		// x86sim 0.13.0 deletes the device and still exits 3 when it leaves a root-owned overlayfs work folder behind
		// ("left: …a64prefix-<name>.workdir holds a root-owned folder", a Windows 11 test PC, 12 Dec 2026): the device
		// is gone, so the release is done; what was left is x86sim's to clean up and is logged, not a failed close.
		x.log.Warn("x86sim deleted the device but reported leftovers", "event", "device.release_leftovers", "device", d.ID, "err", truncate(err.Error(), 600))
		return nil
	}
	return err
}

// deviceListed says whether `x86sim device list` still shows the device (its name is the last column). No answer
// counts as listed, so a failed delete is never taken for a finished one.
func (x *X86Sim) deviceListed(ctx context.Context, id string) bool {
	out, err := x.sim(ctx, nil, "device", "list")
	if err != nil {
		return true
	}
	for _, l := range strings.Split(out, "\n") {
		if f := strings.Fields(l); len(f) > 0 && f[len(f)-1] == id {
			return true
		}
	}
	return false
}

func projectTar(ctx context.Context, parent, base string, syncGit bool) *exec.Cmd {
	args := []string{"-C", parent, "--exclude", "*.xcodeproj/xcuserdata"}
	if !syncGit {
		args = append(args, "--exclude", ".git")
	}
	return exec.CommandContext(ctx, "tar", append(args, "-cf", "-", base)...)
}

// Sync copies the project into <workspace>/<session>/ through the shell (works across a container boundary).
func (x *X86Sim) Sync(ctx context.Context, sessionID, localDir string) (string, error) {
	base := filepath.Base(localDir)
	ws, err := x.workspaceDir(ctx)
	if err != nil {
		return "", err
	}
	dst := filepath.Join(ws, sessionID)
	tar := projectTar(ctx, filepath.Dir(localDir), base, x.SyncGit)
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
	_, code, err := x.sh(ctx, "mkdir -p "+shellQuote(dst)+" && tar -C "+shellQuote(dst)+" -xf -", r, io.Discard)
	r.Close()
	if werr := tar.Wait(); werr != nil && err == nil {
		err = fmt.Errorf("tar %s: %w: %s", localDir, werr, strings.TrimSpace(tailStr(tarErr.String(), 400)))
	}
	if err == nil && code != 0 {
		err = fmt.Errorf("untar in workspace exited %d", code)
	}
	return dst + "/" + base, err
}

// DefaultBuildScheme lets dev build select the scheme for the project it detects.
func (x *X86Sim) DefaultBuildScheme() string { return "" }

func (x *X86Sim) Build(ctx context.Context, sessionID string, _ Device, remoteDir, scheme string, w io.Writer) (BuildResult, error) {
	start := time.Now()
	// Through the shell with the output in a file, as for Boot: a process left running (a FEXServer, a build service)
	// must not be able to hold the caller's pipe open. The log is copied to w afterwards.
	ws, err := x.workspaceDir(ctx)
	if err != nil {
		return BuildResult{}, err
	}
	dir := filepath.Join(ws, sessionID)
	logf := filepath.Join(dir, "build.log")
	env := ""
	scan := buildProduct{limit: x.BuildTailBytes}
	if scheme != "" {
		env = "XCODE_SCHEME=" + shellQuote(scheme) + " "
		// The Xcode builder prints the scheme and destination it uses. Other project builders may ignore XCODE_SCHEME.
		scan.schemeLine = []byte("== build " + scheme + " (generic/platform=")
	}
	cmd := fmt.Sprintf("%s%s dev build %s > %s 2>&1 < /dev/null; rc=$?; cat %s; exit $rc", env, shellQuote(x.shellBin()), shellQuote(remoteDir), shellQuote(logf), shellQuote(logf))
	tail := logx.Tail{Limit: x.BuildTailBytes}
	_, code, err := x.sh(ctx, cmd, nil, io.MultiWriter(w, &tail, &scan))
	res := BuildResult{Duration: time.Since(start), LogPath: logf}
	if err == nil && code != 0 {
		err = fmt.Errorf("x86sim dev build exited %d (log: %s): %s", code, logf, tailStr(tail.String(), 600))
	}
	if err != nil {
		return res, err
	}
	app := scan.path()
	if scheme != "" && !scan.schemeUsed {
		return res, fmt.Errorf("x86sim did not confirm building scheme %q; scheme selection requires its Xcode project or workspace builder", scheme)
	}
	if app == "" {
		return res, errors.New("x86sim dev build printed no product path")
	}
	app = filepath.Clean(app)
	// The product is this build's: inside the session's workspace, or in the engine user's DerivedData, where x86sim's
	// builds put it (~/Library/Developer/Xcode/DerivedData/<project>-<hash>/Build/Products/..., seen 11 Dec 2026).
	// DerivedData is shared by every session of the engine, so a product there must also have been written by this
	// build (not older than its start), and the build's last "product:" line is the one taken (x86sim prints its own
	// after the project's output).
	if rel, err := filepath.Rel(dir, app); err != nil || rel == "." || !filepath.IsLocal(rel) {
		if !strings.Contains(app, "/Library/Developer/Xcode/DerivedData/") || !strings.Contains(app, "/Build/Products/") {
			return res, fmt.Errorf("product %q is outside session workspace %q and the engine's DerivedData", app, dir)
		}
	}
	// Resolve links on the engine before opening the plist.
	const readPlist = `import os,plistlib,sys
ws,dd,plist=map(os.path.realpath,sys.argv[1:4])
since=float(sys.argv[4])
inside=lambda root: os.path.commonpath([root,plist])==root
if not inside(ws):
    if not inside(dd): sys.exit("Info.plist outside session workspace and DerivedData")
    if os.path.getmtime(os.path.dirname(plist)) < since: sys.exit("the product in DerivedData was not written by this build")
with open(plist,"rb") as f: print(plistlib.load(f)["CFBundleIdentifier"])`
	since := strconv.FormatInt(start.Add(-5*time.Second).Unix(), 10)
	out, code, err := x.sh(ctx, "/usr/bin/python3 -c "+shellQuote(readPlist)+" "+shellQuote(dir)+` "$HOME"/Library/Developer/Xcode/DerivedData `+shellQuote(filepath.Join(app, "Info.plist"))+" "+since, nil, nil)
	if err != nil {
		return res, err
	}
	if code != 0 {
		return res, fmt.Errorf("reading product Info.plist: %s", tailStr(strings.TrimSpace(out), 600))
	}
	res.App, res.BundleID = app, strings.TrimSpace(out)
	return res, nil
}

func (x *X86Sim) Install(ctx context.Context, d Device, app string) error {
	_, err := x.deviceSim(ctx, d, "install", app)
	return err
}

func (x *X86Sim) Launch(ctx context.Context, d Device, bundleID string) error {
	if err := validBundleID(bundleID); err != nil {
		return err
	}
	// config backend.x86sim.launch_args: by default a new build replaces the running one (as Xcode's Run does) and the
	// app's os_log is recorded, so `logs BUNDLEID` (the panel's app log, session_app_log) has it
	args := append(append([]string{"launch"}, x.LaunchArgs...), bundleID)
	_, err := x.deviceSim(ctx, d, args...)
	return err
}

func (x *X86Sim) Screenshot(ctx context.Context, d Device, w io.Writer) (err error) {
	// Keep the PNG suffix for engines that choose the encoder from the filename. The template names $TMPDIR itself:
	// a bare `mktemp -d` ignores it on macOS (it uses the per-user temp folder), where the tests run.
	const makeTemp = `umask 077; d=$(mktemp -d "${TMPDIR:-/tmp}/graftdeck-shot.XXXXXX") || exit 1; if touch "$d/shot.png"; then printf '%s' "$d"; else rmdir "$d"; exit 1; fi`
	out, code, err := x.sh(ctx, makeTemp, nil, nil)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("creating screenshot file: %s", strings.TrimSpace(out))
	}
	dir := out
	tmp := filepath.Join(dir, "shot.png")
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), x.waitDelay())
		defer cancel()
		out, code, e := x.sh(cleanup, "rm -f -- "+shellQuote(tmp)+" && rmdir -- "+shellQuote(dir), nil, nil)
		if e == nil && code != 0 {
			e = fmt.Errorf("removing screenshot: %s", strings.TrimSpace(out))
		}
		err = errors.Join(err, e)
	}()
	if _, err = x.deviceSim(ctx, d, "screenshot", tmp); err != nil {
		return err
	}
	_, code, err = x.sh(ctx, "cat "+shellQuote(tmp), nil, w)
	if err == nil && code != 0 {
		return fmt.Errorf("reading screenshot exited %d", code)
	}
	return err
}

func (x *X86Sim) Exec(ctx context.Context, cmd string, w io.Writer) (int, error) {
	_, code, err := x.sh(ctx, cmd, nil, w)
	return code, err
}

// A product line can come early. Keep it even after the log tail moves on.
type buildProduct struct {
	limit         int
	line          []byte
	overflow      bool
	product, last string
	schemeLine    []byte
	schemeUsed    bool
}

func (b *buildProduct) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexAny(p, "\r\n")
		k := len(p)
		if i >= 0 {
			k = i
		}
		if k > b.limit-len(b.line) {
			b.overflow = true
		}
		if !b.overflow {
			b.line = append(b.line, p[:k]...)
		}
		if i < 0 {
			break
		}
		b.endLine()
		p = p[i+1:]
	}
	return n, nil
}

func (b *buildProduct) endLine() {
	if b.overflow {
		b.last = ""
	} else if line := bytes.TrimSpace(b.line); len(line) != 0 {
		b.last = ""
		if len(b.schemeLine) > 0 && bytes.HasPrefix(line, b.schemeLine) {
			b.schemeUsed = true
		}
		if p, ok := bytes.CutPrefix(line, []byte("product: ")); ok { // the last one: x86sim prints its own at the end
			b.product = string(bytes.TrimSpace(p))
		}
		if p := bytes.TrimSuffix(line, []byte("/")); bytes.HasSuffix(p, []byte(".app")) {
			b.last = string(p)
		}
	}
	b.overflow = false
	b.line = b.line[:0]
}

func (b *buildProduct) path() string {
	b.endLine()
	if b.product != "" {
		return b.product
	}
	return b.last
}

// shellBin is x86sim as the shell finds it.
func (x *X86Sim) shellBin() string {
	if x.ShellBin == "" {
		return "x86sim"
	}
	return x.ShellBin
}

func (x *X86Sim) waitDelay() time.Duration { return 10 * time.Second }
