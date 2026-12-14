package backend

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/logx"
	"github.com/graftdeck/graftdeck/internal/store"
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
	homeReadyTimeout  time.Duration
	homeReadyPoll     time.Duration
	coldStarts        hostStarts
	coldDeviceMiB     int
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
	LaunchArgs       []string
	mcpOnce          sync.Once
	mcpc             *mcpClient
	log              *slog.Logger
	pool             *x86simPool
	poolStart        sync.Once
	automationConfig config.Automation
	automationState  string
	automationHTTP   http.RoundTripper
	automationApps   sync.Map // last build or install, scoped to the device lease
}

func NewX86Sim(command, shell []string, workspace string, bootWait time.Duration) *X86Sim {
	return &X86Sim{Command: command, Shell: shell, Workspace: workspace, BuildTailBytes: config.DefaultBuildTailBytes, MCPEventBytes: config.DefaultMCPEventBytes, BootWait: bootWait,
		automationConfig: config.DefaultWDA(), automationState: filepath.Join(config.Default().Paths.Home, "x86sim", "automation"),
		homeReadyTimeout: config.Dur(config.DefaultHomeReadyTimeout), homeReadyPoll: config.Dur(config.DefaultHomeReadyPoll), log: logx.For("backend.x86sim")}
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
	return x.create(ctx, sessionID, t, nil)
}

type x86simRoom struct {
	remaining time.Duration
	report    func(*store.RoomWaiting)
}

// CreateWithRoom charges a wait for a resetting pool member to the session's room budget.
func (x *X86Sim) CreateWithRoom(ctx context.Context, sessionID string, t Target, budget time.Duration, report func(*store.RoomWaiting)) (Device, time.Duration, error) {
	room := &x86simRoom{remaining: budget, report: report}
	d, err := x.create(ctx, sessionID, t, room)
	return d, room.remaining, err
}

func (x *X86Sim) create(ctx context.Context, sessionID string, t Target, room *x86simRoom) (Device, error) {
	if t.Device == "" {
		t.Device = x.DefaultDevice()
	}
	if t.NoPool {
		x.log.Info("x86sim pool skipped: the session asked for a device of its own", "event", "pool.miss", "session_id", sessionID, "reason", "pool=false")
	} else if d, ok := x.tryPool(ctx, sessionID, t, room); ok {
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

const x86simDefaultFidelity = "high"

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
	var out string
	var code int
	var err error
	if x.pool != nil {
		out, code, err = x.poolCommand(ctx, x.pool.quick, "gpu", "list")
	} else {
		out, err = x.sim(ctx, nil, "gpu", "list")
	}
	if err != nil || code != 0 {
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
	return x.boot(ctx, d, true)
}

func (x *X86Sim) boot(ctx context.Context, d Device, checkIcons bool) error {
	return x.bootDevice(ctx, d, checkIcons, time.Time{}, nil)
}

// ConfigureColdStarts uses the same installation state as Android even when
// sessions live outside paths.home.
func (x *X86Sim) ConfigureColdStarts(cfg config.Config) {
	x.coldStarts = coldStartsAt(cfg.Paths.Home)
	x.coldDeviceMiB = cfg.Panel.PoolMemory.IOSMiB
	x.automationConfig = cfg.Backend.X86Sim.Automation
	x.automationState = filepath.Join(cfg.Paths.Home, "x86sim", "automation")
}

func (x *X86Sim) reserveColdStart(ctx context.Context, phone string, deadline time.Time) (func(), error) {
	ledger, fallback := x.coldStarts, x.coldDeviceMiB
	if x.pool == nil {
		return func() {}, nil
	}
	if ledger == "" {
		// The usual sessions directory is a direct child of the installation home.
		if filepath.Base(x.pool.stateDir) != "sessions" {
			return func() {}, nil
		}
		ledger = coldStartsAt(filepath.Dir(x.pool.stateDir))
		fallback = config.Default().Panel.PoolMemory.IOSMiB
	}
	expires := time.Now().Add(x.BootWait)
	if deadline.After(expires) {
		expires = deadline
	}
	// start can return once admitted and launched. Keep the reservation through
	// wait home, which confirms that the new phone is using the host.
	return ledger.reserve(ctx, "iphone:"+phone, expires.Add(x.BootWait), false, func(pending uint64) (uint64, error) {
		var limits struct {
			Limits struct {
				MinFreeMB uint64 `json:"min_free_mb"`
			} `json:"limits"`
			Usage struct {
				AvailableMB *uint64 `json:"mem_available_mb"`
			} `json:"usage"`
		}
		out, code, err := x.poolCommand(ctx, x.pool.quick, "limits", "--json")
		if err != nil || code != 0 || json.Unmarshal([]byte(out), &limits) != nil || limits.Usage.AvailableMB == nil {
			if pending != 0 && !deadline.IsZero() {
				return 0, RoomError("x86sim could not verify host memory while other devices are starting")
			}
			return uint64(fallback), nil // x86sim still performs its own admission check
		}
		need := limits.Limits.MinFreeMB
		if need == 0 {
			need = uint64(fallback)
		}
		available := *limits.Usage.AvailableMB
		// Without a room budget (session.room_wait "0") iOS keeps x86sim's own wait for memory: record the start for
		// Android to see, but do not refuse it here.
		if pending != 0 && memoryNeeded(available, need, pending) && !deadline.IsZero() {
			return 0, RoomError(fmt.Sprintf("x86sim host has %d MiB available; an iPhone needs %d MiB with %d MiB reserved for pending starts", available, need, pending))
		}
		return need, nil
	})
}

// BootWithRoom checks shared memory before entering x86sim's native admission queue.
func (x *X86Sim) BootWithRoom(ctx context.Context, d Device, deadline time.Time, report func(*store.RoomWaiting)) error {
	return x.bootDevice(ctx, d, true, deadline, report)
}

func (x *X86Sim) bootDevice(ctx context.Context, d Device, checkIcons bool, deadline time.Time, report func(*store.RoomWaiting)) error {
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
	releaseStart, err := x.reserveColdStart(ctx, d.ID, deadline)
	if err != nil {
		return err
	}
	releaseStart = sync.OnceFunc(releaseStart)
	defer releaseStart()
	bin, id := shellQuote(x.shellBin()), shellQuote(d.ID)
	logf := shellQuote(filepath.Join(ws, ".start-"+d.ID+".log"))
	// Wait for the home screen before installing.
	secs := shellQuote(fmt.Sprint(int(x.BootWait.Seconds())))
	cmd := fmt.Sprintf("{ %s start %s --wait %s && %s --phone %s wait home %s; } > %s 2>&1 < /dev/null; rc=$?; cat %s; exit $rc",
		bin, id, secs, bin, id, secs, logf, logf)
	if report != nil {
		if err := x.startWithRoom(ctx, d.ID, logf, deadline, report); err != nil {
			return err
		}
		cmd = fmt.Sprintf("{ %s --phone %s wait home %s; } >> %s 2>&1 < /dev/null; rc=$?; cat %s; exit $rc", bin, id, secs, logf, logf)
	}
	bctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	if grace := x.BootOffGrace; grace > 0 && x.Serve != nil {
		// the watcher can outlive Boot by a moment: it gets the grace as a value, not by reading x later (a data
		// race under -race on Linux, 12 Dec 2026)
		go x.watchBoot(bctx, d.ID, grace, stop)
	}
	out, code, err := x.sh(bctx, cmd, nil, nil)
	releaseStart()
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
	if err != nil || !checkIcons {
		return err
	}
	stop(nil)
	return x.waitForHomeIcons(ctx, d.ID)
}

func (x *X86Sim) startWithRoom(parent context.Context, phone, logf string, deadline time.Time, report func(*store.RoomWaiting)) error {
	since := time.Now()
	budget := deadline.Sub(since)
	ctx, cancel := context.WithTimeout(parent, x.BootWait)
	wait := int64(0)
	if budget > 0 {
		cancel()
		ctx, cancel = context.WithDeadline(parent, deadline)
		wait = int64((budget-1)/time.Second + 1)
	}
	defer cancel()
	var stopProbe func() (*store.RoomWaiting, string)
	if wait > 0 {
		stopProbe = x.monitorRoom(ctx, phone, "", report)
	}
	cmd := fmt.Sprintf("exec %s start %s --wait %d > %s 2>&1 < /dev/null", shellQuote(x.shellBin()), shellQuote(phone), wait, logf)
	_, code, err := x.sh(ctx, cmd, nil, nil)
	elapsed := time.Since(since)
	var last *store.RoomWaiting
	var ticket string
	if stopProbe != nil {
		last, ticket = stopProbe()
	}
	if err == nil && code == 0 && ctx.Err() == nil {
		return nil
	}
	return x.startRoomError(parent, ctx, phone, logf, elapsed, budget, code, err, last, ticket)
}

func (x *X86Sim) startRoomError(parent, ctx context.Context, phone, logf string, elapsed, budget time.Duration, code int, err error, last *store.RoomWaiting, ticket string) error {
	inspect, done := context.WithTimeout(context.WithoutCancel(parent), 2*time.Second)
	defer done()
	if ctx.Err() != nil && budget > 0 {
		if sample := x.cancelRoomTicket(inspect, phone, "", ticket); last == nil {
			last = sample
		}
	}
	if parent.Err() != nil {
		return parent.Err()
	}
	tail, _, _ := x.sh(inspect, "tail -c 600 "+logf+" 2>/dev/null", nil, nil)
	if budget > 0 && (ctx.Err() != nil || strings.Contains(tail, "host limit reached")) {
		reason := strings.TrimSpace(tail)
		if reason == "" && last != nil {
			reason = last.Reason
		}
		if reason == "" {
			reason = "x86sim queue"
		}
		return RoomError(fmt.Sprintf("timed out waiting %s for iphone: %s", elapsed.Round(time.Millisecond), reason))
	}
	if strings.Contains(tail, "host limit reached") {
		return RoomError(strings.TrimSpace(tail))
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("x86sim start %s exited %d: %s", phone, code, strings.TrimSpace(tail))
}

func (x *X86Sim) cancelRoomTicket(ctx context.Context, phone, holder, ticket string) *store.RoomWaiting {
	var sample *store.RoomWaiting
	if ticket == "" {
		sample, ticket = x.roomStatus(ctx, phone, holder, time.Now().UTC())
	}
	if ticket != "" {
		if _, err := x.sim(ctx, nil, "limits", "cancel", ticket); err != nil {
			x.log.Warn("could not cancel x86sim queue ticket", "event", "device.room_cancel", "device", phone, "holder", holder, "err", err)
		}
	}
	return sample
}

func (x *X86Sim) monitorRoom(ctx context.Context, phone, holder string, report func(*store.RoomWaiting)) func() (*store.RoomWaiting, string) {
	done := make(chan struct{})
	probe, stop := context.WithCancel(ctx)
	var last *store.RoomWaiting
	var ticket string
	go func() {
		defer close(done)
		last, ticket = x.watchRoom(probe, phone, holder, report)
	}()
	return func() (*store.RoomWaiting, string) {
		stop()
		<-done
		report(nil)
		return last, ticket
	}
}

func (x *X86Sim) watchRoom(ctx context.Context, phone, holder string, report func(*store.RoomWaiting)) (*store.RoomWaiting, string) {
	since := time.Now().UTC()
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	var last *store.RoomWaiting
	var ticket string
	for {
		select {
		case <-ctx.Done():
			return last, ticket
		case <-tick.C:
			probe, stop := context.WithTimeout(ctx, time.Second)
			waiting, id := x.roomStatus(probe, phone, holder, since)
			stop()
			if waiting != nil {
				if last != nil {
					waiting.Since = last.Since
				}
				report(waiting)
				last, ticket = waiting, id
			}
		}
	}
}

func (x *X86Sim) roomStatus(ctx context.Context, phone, holder string, since time.Time) (*store.RoomWaiting, string) {
	var status struct {
		CanBoot *bool    `json:"can_boot"`
		Reasons []string `json:"reasons"`
		Usage   struct {
			Running  []string `json:"running"`
			Starting []string `json:"starting"`
		} `json:"usage"`
		Waiting []struct {
			ID       string   `json:"id"`
			Holder   string   `json:"holder"`
			Phones   []string `json:"phones"`
			Place    int      `json:"place"`
			WaitedMS int64    `json:"waited_ms"`
		} `json:"waiting"`
	}
	out, err := x.sim(ctx, nil, "limits", "--json")
	if err != nil || json.Unmarshal([]byte(out), &status) != nil {
		return nil, ""
	}
	waiting := &store.RoomWaiting{For: "iphone", Since: since, Reason: "x86sim queue"}
	if len(status.Reasons) != 0 {
		waiting.Reason += ": " + truncate(strings.Join(status.Reasons, "; "), 500)
	}
	for _, entry := range status.Waiting {
		if phone != "" && slices.Contains(entry.Phones, phone) || holder != "" && entry.Holder == holder {
			if entry.Place > 0 {
				ahead := entry.Place - 1
				waiting.Ahead = &ahead
			}
			if entry.WaitedMS > 0 {
				waiting.Since = time.Now().UTC().Add(-time.Duration(entry.WaitedMS) * time.Millisecond)
			}
			return waiting, entry.ID
		}
	}
	if phone != "" && status.CanBoot != nil && !*status.CanBoot && len(status.Waiting) == 0 &&
		!slices.Contains(status.Usage.Running, phone) && !slices.Contains(status.Usage.Starting, phone) {
		return waiting, ""
	}
	return nil, ""
}

func (x *X86Sim) waitForHomeIcons(ctx context.Context, phone string) error {
	ctx, cancel := context.WithTimeout(ctx, x.homeReadyTimeout)
	defer cancel()
	// On the Windows test PC (12 Dec 2026), wait home completed while accessibility exposed only the page control.
	var lastErr error
	for ctx.Err() == nil {
		ready, err := x.homeIcons(ctx, phone)
		if ready && ctx.Err() == nil {
			return nil
		}
		if ctx.Err() == nil {
			lastErr = err
			select {
			case <-ctx.Done():
			case <-time.After(x.homeReadyPoll):
			}
		}
	}
	return fmt.Errorf("waiting for labelled home-screen app icons: %w", errors.Join(ctx.Err(), lastErr))
}

func (x *X86Sim) homeIcons(ctx context.Context, phone string) (bool, error) {
	if len(x.Command) == 0 {
		return false, errors.New("missing x86sim command")
	}
	args := append(append([]string{}, x.Command[1:]...), "--phone", phone, "snapshot", "--json")
	cmd := exec.CommandContext(ctx, x.Command[0], args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return false, err
	}
	if err := cmd.Start(); err != nil {
		return false, err
	}
	// A child of the CLI may inherit stdout. Close the read end at the deadline even if the child keeps it open.
	stop := context.AfterFunc(ctx, func() { _ = stdout.Close() })
	defer stop()
	data, readErr := io.ReadAll(io.LimitReader(stdout, int64(x.MCPEventBytes)))
	_ = stdout.Close()
	if err := errors.Join(readErr, cmd.Wait()); err != nil {
		return false, err
	}
	if len(data) >= x.MCPEventBytes {
		return false, errors.New("x86sim snapshot exceeded its output limit")
	}
	var snap struct {
		Schema   int
		Phone    string
		Front    []string
		Locked   bool
		Elements []struct {
			App, Layer, Role, Label string
			Covered, Offscreen      bool
		}
	}
	if json.Unmarshal(data, &snap) != nil || snap.Schema != 1 || snap.Phone != phone || len(snap.Front) == 0 {
		return false, errors.New("x86sim returned an invalid accessibility snapshot")
	}
	for _, e := range snap.Elements {
		if !snap.Locked && e.App == snap.Front[0] && e.Layer == "home" && homeAppRole(snap.Front[0], e.Role) && !e.Covered && !e.Offscreen && strings.TrimSpace(e.Label) != "" {
			return true, nil
		}
	}
	return false, nil
}

// homeAppRole says whether a home-screen element is an app the user can open. iOS's SpringBoard shows its apps as
// icons (its page indicator is not one); tvOS's HeadBoard lists them as elements: on the Windows test PC (13 Dec 2026)
// an Apple TV 4K (3rd generation) on tvOS 27.2 24K150 reached home with only {HeadBoard, home, element, "Settings"},
// so every Apple TV session failed after 60 s of "waiting for labelled home-screen app icons".
func homeAppRole(front, role string) bool {
	return role == "icon" || (role == "element" && front != "com.apple.springboard")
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
	x.automationApps.Delete(d.ID)
	if phone, ok := x.pooledPhone(d.ID); ok {
		x.stopLeftoverWDA(ctx, d)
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
	return filepath.Join(dst, base), x.copyProject(ctx, localDir, "mkdir -p "+shellQuote(dst)+" && tar -C "+shellQuote(dst)+" -xf -", io.Discard)
}

func (x *X86Sim) copyProject(ctx context.Context, localDir, command string, out io.Writer) error {
	base := filepath.Base(localDir)
	tar := projectTar(ctx, filepath.Dir(localDir), "./"+base, x.SyncGit)
	var tarErr bytes.Buffer
	tar.Stderr = &tarErr
	tar.Env = append(os.Environ(), "COPYFILE_DISABLE=1") // macOS tar: no AppleDouble ._ files or xattr headers
	r, err := tar.StdoutPipe()
	if err != nil {
		return err
	}
	if err := tar.Start(); err != nil {
		return err
	}
	_, code, err := x.sh(ctx, command, r, out)
	r.Close()
	if werr := tar.Wait(); werr != nil && err == nil {
		err = fmt.Errorf("tar %s: %w: %s", localDir, werr, strings.TrimSpace(tailStr(tarErr.String(), 400)))
	}
	if err == nil && code != 0 {
		err = fmt.Errorf("untar in workspace exited %d", code)
	}
	return err
}

// Project workspaces are siblings of per-session folders. Both backends feed the
// same tar stream through the engine shell, so a remote host need not mount the source.
const projectWorkspaceDir = ".projects"

var projectWorkspaceKey = regexp.MustCompile(`^[a-f0-9]{64}$`)

type projectSyncResult struct {
	Dir      string `json:"dir"`
	Existing bool   `json:"existing"`
}

func readProjectSync(out string) (string, bool, error) {
	var r projectSyncResult
	if err := json.Unmarshal([]byte(out), &r); err != nil || !filepath.IsAbs(r.Dir) || strings.ContainsAny(r.Dir, "\x00\r\n") {
		return "", false, errors.New("invalid project sync result from engine")
	}
	return r.Dir, r.Existing, nil
}

// The manifest tracks source paths so deletion does not remove a tool's own
// generated files (for example .gradle or .build). Comparing file bytes lets a
// fresh checkout keep the engine's mtimes, even when Git gave it new mtimes.
const mirrorProject = `import json, os, pathlib, shutil, stat, sys, tarfile, tempfile

slot, base = sys.argv[1:]
slot = pathlib.Path(slot)
project = slot / base
manifest = slot / ".manifest"
dirty = slot / ".syncing"
reserved = {manifest.name, dirty.name, ".derived-data"}

def mode(p):
    try:
        return p.lstat().st_mode
    except FileNotFoundError:
        return 0

def remove(p):
    m = mode(p)
    if stat.S_ISDIR(m):
        shutil.rmtree(p)
    elif m:
        p.unlink()

def directory(p):
    if not stat.S_ISDIR(mode(p)):
        remove(p)
        p.mkdir(mode=0o700)

def regular(archive, entry, dst):
    m = mode(dst)
    perm = entry.mode & 0o777
    with archive.extractfile(entry) as incoming:
        if stat.S_ISREG(m) and dst.stat().st_size == entry.size:
            with dst.open("rb") as old:
                prefix = 0
                while True:
                    chunk = incoming.read(shutil.COPY_BUFSIZE)
                    if not chunk:
                        if stat.S_IMODE(m) != perm:
                            dst.chmod(perm)
                            os.utime(dst, None)
                        return
                    if old.read(len(chunk)) != chunk:
                        old.seek(0)
                        replace_file(incoming, dst, perm, old, prefix, chunk)
                        return
                    prefix += len(chunk)
        replace_file(incoming, dst, perm)
        if not existing and not m:
            os.utime(dst, (entry.mtime, entry.mtime))

def replace_file(incoming, dst, perm, old=None, prefix=0, chunk=b""):
    with tempfile.NamedTemporaryFile(dir=dst.parent, delete=False) as tmp:
        name = tmp.name
        try:
            while prefix:
                data = old.read(min(prefix, shutil.COPY_BUFSIZE))
                if not data:
                    raise OSError("project file changed during sync")
                tmp.write(data)
                prefix -= len(data)
            tmp.write(chunk)
            shutil.copyfileobj(incoming, tmp)
            tmp.close()
            os.chmod(name, perm)
            if stat.S_ISDIR(mode(dst)):
                remove(dst)
            os.replace(name, dst)
        finally:
            if os.path.exists(name):
                os.unlink(name)

def relative(name):
    p = pathlib.PurePosixPath(name)
    if not p.parts or p.parts[0] != base or ".." in p.parts:
        raise ValueError("archive path escapes the project")
    return p.parts[1:]

if base in reserved:
    raise ValueError("project folder has a reserved name")
previous = {}
if stat.S_ISREG(mode(manifest)):
    with manifest.open() as f:
        previous = json.load(f)
old_base = previous.get("base")
if old_base and old_base != base:
    if old_base in reserved or old_base in {".", ".."} or "/" in old_base:
        raise ValueError("invalid previous project directory")
    remove(slot / old_base)
existing = old_base == base and not mode(dirty) and stat.S_ISDIR(mode(project))
old = {tuple(p) for p in previous["paths"]} if existing else set()
if not existing:
    remove(project)
    remove(manifest)
remove(dirty)
dirty.touch(exist_ok=False)
directory(project)
seen = {()}
with tarfile.open(fileobj=sys.stdin.buffer, mode="r|") as archive:
    for entry in archive:
        parts = relative(entry.name)
        dst = project.joinpath(*parts)
        if parts and parts[:-1] not in seen:
            raise ValueError("archive entry has no parent directory")
        if parts and not stat.S_ISDIR(mode(dst.parent)):
            raise ValueError("archive entry has a non-directory parent")
        if entry.isdir():
            directory(dst)
        elif not parts:
            raise ValueError("archive root is not a directory")
        elif entry.issym():
            if not stat.S_ISLNK(mode(dst)) or os.readlink(dst) != entry.linkname:
                remove(dst)
                dst.symlink_to(entry.linkname)
        elif entry.islnk():
            link = relative(entry.linkname)
            src = project.joinpath(*link)
            if link not in seen or not stat.S_ISREG(mode(src)) or src.resolve() != src:
                raise ValueError("invalid project hard link")
            if not stat.S_ISREG(mode(dst)) or not os.path.samefile(src, dst):
                remove(dst)
                os.link(src, dst)
        elif entry.isfile():
            regular(archive, entry, dst)
        else:
            raise ValueError("unsupported project archive entry")
        seen.add(parts)
    # Drain tar's padding so the producer can finish even for small projects.
    while sys.stdin.buffer.read(shutil.COPY_BUFSIZE):
        pass

for parts in sorted(old - seen, key=len):
    if parts[:-1] in seen:
        parent = project.joinpath(*parts[:-1])
        if stat.S_ISDIR(mode(parent)):
            remove(project.joinpath(*parts))
with tempfile.NamedTemporaryFile(dir=slot, mode="w", delete=False) as f:
    json.dump({"base": base, "paths": sorted(seen)}, f)
os.replace(f.name, manifest)
dirty.unlink()
print(json.dumps({"dir": str(project), "existing": existing}))
`

func projectMirrorCommand(dst, base string, stable bool) string {
	cmd := "umask 077; dst=" + dst + "\n"
	if stable {
		cmd += `parent=${dst%/*}; mkdir -p "$parent" && ` + privateProjectDirectory("parent") + " || exit 1\n"
	}
	return cmd + `mkdir -p "$dst" && ` + privateProjectDirectory("dst") + ` &&
cd "$dst" && exec python3 -c ` + shellQuote(mirrorProject) + ` "$(pwd -P)" ` + shellQuote(base)
}

func privateProjectDirectory(variable string) string {
	return `[ -n "$(find "$` + variable + `" -prune -type d -user "$(id -u)" ! -perm -020 ! -perm -002 -print)" ]`
}

func (x *X86Sim) SyncProject(ctx context.Context, sessionID, key, localDir string) (string, bool, error) {
	ws, err := x.workspaceDir(ctx)
	if err != nil {
		return "", false, err
	}
	localDir, err = filepath.EvalSymlinks(localDir)
	if err != nil {
		return "", false, err
	}
	dst := filepath.Join(ws, sessionID)
	if key != "" {
		if !projectWorkspaceKey.MatchString(key) {
			return "", false, errors.New("invalid project workspace key")
		}
		dst = filepath.Join(ws, projectWorkspaceDir, key)
	}
	out := &logx.Tail{Limit: x.BuildTailBytes}
	err = x.copyProject(ctx, localDir, projectMirrorCommand(shellQuote(dst), filepath.Base(localDir), key != ""), out)
	if err != nil {
		return "", false, fmt.Errorf("%w: %s", err, strings.TrimSpace(out.String()))
	}
	return readProjectSync(out.String())
}

// x86sim 0.12.9 and 0.13.0 name DerivedData after the absolute container
// path (dev/project.rs). Derive the name before accepting a cached product or deleting it.
const projectDerivedData = `import hashlib, os, pathlib, sys

def derived_name(container):
    name = pathlib.Path(container).stem
    digest = hashlib.md5(os.fsencode(container)).digest()
    for offset in (0, 8):
        n = int.from_bytes(digest[offset:offset+8], "big")
        digits = ""
        for _ in range(14):
            n, d = divmod(n, 26)
            digits = chr(97 + d) + digits
        name += ("-" if offset == 0 else "") + digits
    return name

def within(root, p):
    return os.path.commonpath([root, p]) == root

def receipt(slot, name):
    return os.path.join(slot, ".derived-data", name)
`

// buildX86Project builds the project in argv[2] with the x86sim binary in argv[1]. A plain Xcode project or workspace
// is built as Xcode's Run builds it: the scheme Graftdeck was asked for (XCODE_SCHEME) with the scheme's own build
// configuration, in the DerivedData folder x86sim uses, under `x86sim dev env` (Swift Build's toolchain), after
// clearing what a crashed build left behind. x86sim's `dev build` takes no scheme, and before x86sim 0.13.3
// (x86sim/x86sim#355) it always passed Debug, which projects with their own configuration names, such as
// Development, do not have. Every other kind of project, and a host where `dev env` fails, goes to `x86sim dev build`.
// The .app's path is printed after "product: ".
const buildX86Project = projectDerivedData + `
import json, subprocess
binary, project, platform, metro_project = sys.argv[1:5]
SIMULATORS = {"ios": "iOS Simulator", "tvos": "tvOS Simulator", "watchos": "watchOS Simulator", "xros": "visionOS Simulator"}
if platform not in SIMULATORS:
    sys.exit("unknown platform " + platform)
project = os.path.realpath(project)

def needs_metro():
    try:
        with open(os.path.join(project, "package.json"), encoding="utf-8") as f:
            package = json.load(f)
    except (OSError, ValueError):
        return False
    if not isinstance(package, dict):
        return False
    return any(isinstance(deps, dict) and ("react-native" in deps or "expo" in deps)
               for deps in (package.get("dependencies"), package.get("devDependencies")))

def metro(action, directory, timeout, *flags):
    import tempfile
    failure = "Metro %s failed for %s" % (action, directory)
    try:
        # A detached packager can keep its output open after the CLI returns.
        with tempfile.TemporaryFile() as log:
            try:
                result = subprocess.run([binary, "dev", "metro", directory, *flags], stdin=subprocess.DEVNULL,
                                        stdout=log, stderr=subprocess.STDOUT, timeout=timeout)
            finally:
                log.seek(0)
                output = log.read().decode(errors="replace")
                if output:
                    print(output.rstrip())
    except subprocess.TimeoutExpired:
        sys.exit("%s: timed out after %d seconds" % (failure, timeout))
    except OSError as e:
        sys.exit("%s: %s" % (failure, e))
    if result.returncode != 0:
        sys.exit("%s (x86sim exited %d)" % (failure, result.returncode))
    return output

def start_metro():
    import fcntl, time
    marker = pathlib.Path(metro_project)
    # Metro has one port per engine, so keep concurrent builds from interleaving switches.
    with marker.with_suffix(".lock").open("a") as lock:
        deadline = time.monotonic() + 190
        while True:
            try:
                fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
                break
            except BlockingIOError:
                if time.monotonic() >= deadline:
                    sys.exit("Metro start failed for %s: timed out waiting for another build's Metro command" % project)
                time.sleep(0.2)
        try:
            previous = os.fsdecode(marker.read_bytes())
        except FileNotFoundError:
            previous = ""
        if previous and previous != project and os.path.isdir(previous):
            metro("stop", previous, 30, "--stop")
            marker.unlink()
            print("== Switching Metro from %s to %s; apps in other sessions on this engine will load this project's JavaScript on reload"
                  % (previous, project))
        output = metro("start", project, 150)
        if previous != project and "Metro already answers on localhost:8081" in output:
            sys.exit("Metro start failed for %s: port 8081 is already serving an unverified project" % project)
        pending = marker.with_suffix(".tmp")
        pending.write_bytes(os.fsencode(project))
        pending.replace(marker)

def dev_build(note=""):
    if note:
        print("== " + note, flush=True)
    args = [binary, "dev", "build", "--platform", platform, project]
    if not needs_metro():
        os.execvp(binary, args)
    # dev build prints the app's path as its last line on stdout; Metro's lines come after it, so it is said again
    # below as "product:", which Graftdeck reads wherever it is (13 Dec 2026: "printed no product path")
    build = subprocess.Popen(args, stdout=subprocess.PIPE)
    app = ""
    for raw in build.stdout:
        line = raw.decode(errors="replace")
        sys.stdout.write(line)
        if line.strip().endswith(".app"):
            app = line.strip()
    sys.stdout.flush()
    rc = build.wait()
    if rc != 0:
        sys.exit(rc if rc > 0 else 128 - rc)
    # Graftdeck installs the Debug app itself, so dev run never starts its packager.
    print()
    start_metro()
    if app:
        print("product: " + app)
    sys.exit(0)

# x86sim's other project kinds (xtool, Flutter, Godot, Unity, JavaScript, Rust, Bazel, Tuist, XcodeGen, Carthage,
# .NET): their builders prepare the project first
OTHER = ("xtool.yml", "pubspec.yaml", "project.godot", "package.json", "Cargo.toml", "MODULE.bazel", "WORKSPACE",
         "WORKSPACE.bazel", "Project.swift", "project.yml", "Cartfile", "ProjectSettings/ProjectVersion.txt",
         "src-tauri/Cargo.toml")
try:
    names = sorted(os.listdir(project))
except OSError:
    dev_build()
if any(os.path.exists(os.path.join(project, n)) for n in OTHER) or any(n.endswith(".csproj") for n in names):
    dev_build()
spaces = [n for n in names if n.endswith(".xcworkspace") and os.path.isfile(os.path.join(project, n, "contents.xcworkspacedata"))]
projects = [n for n in names if n.endswith(".xcodeproj") and os.path.isdir(os.path.join(project, n))]
if not spaces and not projects:
    dev_build()
flag, container = ("-workspace", spaces[0]) if spaces else ("-project", projects[0])
container = os.path.join(project, container)

got = subprocess.run(["bash", "-c", 'out=$("$0" dev env) && eval "$out" && env -0', binary], stdin=subprocess.DEVNULL,
                     stdout=subprocess.PIPE, stderr=subprocess.PIPE, cwd=project)
if got.returncode != 0:
    dev_build("x86sim dev env failed (%s): building with x86sim dev build" % got.stderr.decode(errors="replace").strip()[-300:])
env = dict(kv.split("=", 1) for kv in got.stdout.decode(errors="replace").split("\0") if "=" in kv)

scheme = os.environ.get("XCODE_SCHEME", "")
if not scheme:
    listed = subprocess.run([binary, "tool", "xcodebuild", flag, container, "-list", "-json"], stdin=subprocess.DEVNULL,
                            stdout=subprocess.PIPE, stderr=subprocess.PIPE, cwd=project, env=env)
    try:
        info = json.loads(listed.stdout)
    except ValueError:
        sys.exit("xcodebuild -list: " + listed.stderr.decode(errors="replace").strip()[-600:])
    schemes = [s for k in ("project", "workspace") for s in (info.get(k) or {}).get("schemes") or [] if isinstance(s, str)]
    stem = os.path.splitext(os.path.basename(container))[0]
    scheme = stem if stem in schemes else (schemes[0] if schemes else "")
    if not scheme:
        sys.exit("the project has no scheme")

dd = os.path.join(os.path.expanduser("~"), "Library/Developer/Xcode/DerivedData", derived_name(container))
dest = "generic/platform=" + SIMULATORS[platform]
print("== build %s (%s, the scheme's build configuration)" % (scheme, dest), flush=True)
# What a crashed build system leaves behind (12 Dec 2026: a crash at the open-file limit left a half-written module,
# "is not a valid module file: file too small to contain precompiled file magic", and "Build again" failed on it; a
# partial clean then left the build database pointing at deleted files, "Failed to query serialized dependencies").
BROKEN = ("The Xcode build system has crashed", "is not a valid module file",
          "file too small to contain precompiled file magic", "Failed to query serialized dependencies")

def run_build():
    build = subprocess.Popen([binary, "tool", "xcodebuild", flag, container, "-scheme", scheme, "-destination", dest,
                              "-derivedDataPath", dd, "build"], stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                             stderr=subprocess.STDOUT, cwd=project, env=env)
    product, broken = "", False
    for raw in build.stdout:
        line = raw.decode(errors="replace")
        sys.stdout.write(line)
        if line.startswith("product: "):
            product = line[len("product: "):].strip()
        broken = broken or any(b in line for b in BROKEN)
    sys.stdout.flush()
    rc = build.wait()
    return rc, product, broken

rc, product, broken = run_build()
if rc != 0 and broken:
    # As "Clean Build Folder" in Xcode, keeping the fetched packages (SourcePackages): the build products, the module
    # caches and the build database go, so the next build starts from consistent state; once.
    import shutil
    cleared = [n for n in ("Build", "ModuleCache.noindex", "SDKExplicitPrecompiledModules", "SwiftExplicitPrecompiledModules")
               if os.path.isdir(os.path.join(dd, n)) and not os.path.islink(os.path.join(dd, n))]
    for n in cleared:
        shutil.rmtree(os.path.join(dd, n), ignore_errors=True)
    print("== graftdeck: the build system crashed or left a broken module cache; cleared %s in %s and building again"
          % (", ".join(cleared) or "nothing", dd), flush=True)
    rc, product, broken = run_build()
if rc != 0:
    sys.exit(rc if rc > 0 else 128 - rc)
if not product.endswith(".app"):
    products = os.path.join(dd, "Build", "Products")
    apps = [os.path.join(products, d, a) for d in (os.listdir(products) if os.path.isdir(products) else [])
            if d.endswith("simulator") for a in os.listdir(os.path.join(products, d)) if a.endswith(".app")]
    product = max(apps, key=os.path.getmtime) if apps else ""
if not product:
    sys.exit("the build named no .app (is the scheme an app?)")
print("product: " + product)
`

const removeX86Project = projectDerivedData + `
import shutil, stat
slot, dd = map(os.path.abspath, sys.argv[1:3])
if os.path.islink(os.path.dirname(slot)):
    sys.exit("invalid project workspace parent")
if not os.path.lexists(slot):
    sys.exit(0)
if not stat.S_ISDIR(os.lstat(slot).st_mode):
    sys.exit("invalid project workspace directory")
slot = os.path.realpath(slot)
receipts = os.path.join(slot, ".derived-data")
if os.path.isdir(receipts) and not os.path.islink(receipts):
    for name in os.listdir(receipts):
        p = receipt(slot, name)
        if not stat.S_ISREG(os.lstat(p).st_mode):
            continue
        with open(p) as f:
            container = f.read()
        if (os.path.isabs(container) and within(slot, os.path.normpath(container)) and
                container == os.path.normpath(container) and derived_name(container) == name):
            d = os.path.join(dd, name)
            if os.path.isdir(d) and not os.path.islink(d):
                shutil.rmtree(d)
shutil.rmtree(slot)
`

func (x *X86Sim) RemoveProjectWorkspace(ctx context.Context, key string) error {
	if !projectWorkspaceKey.MatchString(key) {
		return errors.New("invalid project workspace key")
	}
	ws, err := x.workspaceDir(ctx)
	if err != nil {
		return err
	}
	dst := filepath.Join(ws, projectWorkspaceDir, key)
	cmd := "python3 -c " + shellQuote(removeX86Project) + " " + shellQuote(dst) + ` "$HOME"/Library/Developer/Xcode/DerivedData`
	_, code, err := x.sh(ctx, cmd, nil, io.Discard)
	if err == nil && code != 0 {
		err = fmt.Errorf("remove project workspace exited %d", code)
	}
	return err
}

// DefaultBuildScheme lets dev build select the scheme for the project it detects.
func (x *X86Sim) DefaultBuildScheme() string { return "" }

func (x *X86Sim) Build(ctx context.Context, sessionID string, d Device, remoteDir, scheme string, w io.Writer) (BuildResult, error) {
	start := time.Now()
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
	tail := logx.Tail{Limit: x.BuildTailBytes}
	logWord := shellQuote(logf)
	// Clear the previous log before the follower can read it.
	_, code, err := x.sh(ctx, "mkdir -p "+shellQuote(dir)+" && : > "+logWord, nil, &tail)
	if err == nil && code == 0 {
		// A build service can inherit the log file without holding the caller's pipe open.
		metroProject := filepath.Join(ws, ".metro-project")
		cmd := fmt.Sprintf("%sexec python3 -u -c %s %s %s %s %s >> %s 2>&1 < /dev/null",
			env, shellQuote(buildX86Project), shellQuote(x.shellBin()), shellQuote(remoteDir), devicePlatform(d), shellQuote(metroProject), logWord)
		var diagnostic string
		diagnostic, code, err = x.runBuildWithLog(ctx, cmd, logf, io.MultiWriter(w, &tail, &scan))
		io.WriteString(&tail, diagnostic)
	}
	res := BuildResult{Duration: time.Since(start), LogPath: logf}
	if err == nil && code != 0 {
		err = fmt.Errorf("the x86sim build exited %d (log: %s): %s", code, logf, tailStr(tail.String(), 600))
	}
	if err != nil {
		return res, err
	}
	app := scan.path()
	if scheme != "" && !scan.schemeUsed {
		return res, fmt.Errorf("x86sim did not confirm building scheme %q; scheme selection requires its Xcode project or workspace builder", scheme)
	}
	if app == "" {
		return res, errors.New("the x86sim build printed no product path")
	}
	app = filepath.Clean(app)
	// The project owns its DerivedData, even when the builder reuses an app
	// without touching it. A session using the legacy Sync path keeps the old fresh-product rule.
	const readPlist = projectDerivedData + `
import plistlib, tempfile
ws, root, dd, plist = map(os.path.realpath, sys.argv[1:5])
slot = os.path.realpath(os.path.dirname(sys.argv[2]))
managed = os.path.isfile(os.path.join(slot, ".manifest")) or os.path.basename(os.path.dirname(slot)) == ".projects"
if managed and root != os.path.join(slot, os.path.basename(sys.argv[2])):
    sys.exit("project directory changed after sync")
if os.path.dirname(plist) != os.path.realpath(os.path.dirname(sys.argv[4])):
    sys.exit("Info.plist outside the app bundle")
if not within(root if managed else ws, plist):
    if not within(dd, plist): sys.exit("Info.plist outside the project and DerivedData")
    name, *parts = os.path.relpath(plist, dd).split(os.sep)
    if parts[:2] != ["Build", "Products"]: sys.exit("Info.plist outside DerivedData build products")
    if managed:
        container = root if name == derived_name(root) else None
        for parent, dirs, _ in os.walk(root):
            if container:
                break
            for child in dirs:
                if child.endswith((".xcodeproj", ".xcworkspace")):
                    candidate = os.path.join(parent, child)
                    if derived_name(candidate) == name and os.path.realpath(candidate) == candidate:
                        container = candidate
                        break
        if not container: sys.exit("DerivedData product belongs to another project")
        if os.path.basename(os.path.dirname(slot)) == ".projects":
            receipts = os.path.dirname(receipt(slot, name))
            os.makedirs(receipts, exist_ok=True)
            if os.path.islink(receipts): sys.exit("invalid DerivedData receipt directory")
            with tempfile.NamedTemporaryFile(dir=receipts, mode="w", delete=False) as f:
                f.write(container)
            os.replace(f.name, receipt(slot, name))
    elif os.path.getmtime(os.path.dirname(plist)) < float(sys.argv[5]):
        sys.exit("the product in DerivedData was not written by this build")
with open(plist, "rb") as f:
    print(plistlib.load(f)["CFBundleIdentifier"])`
	since := strconv.FormatInt(start.Add(-5*time.Second).Unix(), 10)
	out := &logx.Tail{Limit: x.BuildTailBytes}
	_, code, err = x.sh(ctx, "python3 -c "+shellQuote(readPlist)+" "+shellQuote(dir)+" "+shellQuote(remoteDir)+` "$HOME"/Library/Developer/Xcode/DerivedData `+shellQuote(filepath.Join(app, "Info.plist"))+" "+since, nil, out)
	if err != nil {
		return res, err
	}
	if code != 0 {
		return res, fmt.Errorf("reading product Info.plist: %s", tailStr(strings.TrimSpace(out.String()), 600))
	}
	bundle := strings.TrimSpace(out.String())
	if err := validBundleID(bundle); err != nil {
		return res, errors.New("invalid bundle identifier in build product")
	}
	res.App, res.BundleID = app, bundle
	x.rememberWDAApp(ctx, d, app)
	return res, nil
}

func (x *X86Sim) runBuildWithLog(ctx context.Context, cmd, logf string, w io.Writer) (string, int, error) {
	stream := &buildLogWriter{Writer: w}
	follow, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(2 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-follow.Done():
				return
			case <-tick.C:
				// A failed poll can resume from the last byte delivered.
				poll, cancel := context.WithTimeout(follow, 2*time.Second)
				_ = x.readBuildLog(poll, logf, stream)
				cancel()
				if stream.err != nil {
					return
				}
			}
		}
	}()
	diagnostic, code, err := x.sh(ctx, cmd, nil, nil)
	stop()
	<-done
	logErr := stream.err
	if logErr == nil {
		if logErr = ctx.Err(); logErr == nil {
			logErr = x.readBuildLog(ctx, logf, stream)
		}
	}
	if err == nil && code == 0 {
		err = logErr
	}
	return diagnostic, code, err
}

func (x *X86Sim) readBuildLog(ctx context.Context, logf string, w *buildLogWriter) error {
	cmd := fmt.Sprintf("exec tail -c +%d %s", w.offset+1, shellQuote(logf))
	argv := append(append([]string{}, x.Shell...), cmd)
	c := exec.CommandContext(ctx, argv[0], argv[1:]...)
	c.WaitDelay = 2 * time.Second
	// Stream large logs and keep shell diagnostics out of the byte stream.
	stderr := logx.Tail{Limit: 600}
	c.Stdout, c.Stderr = w, &stderr
	if err := c.Run(); err != nil {
		return fmt.Errorf("reading x86sim build log %s: %w (%s)", logf, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

type buildLogWriter struct {
	io.Writer
	offset int64
	err    error
}

func (w *buildLogWriter) Write(p []byte) (int, error) {
	n, err := w.Writer.Write(p)
	w.offset += int64(n)
	w.err = err
	return n, err
}

func (x *X86Sim) Install(ctx context.Context, d Device, app string) error {
	_, err := x.deviceSim(ctx, d, "install", app)
	if err == nil {
		x.rememberWDAApp(ctx, d, app)
	}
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

// devicePlatform is the simulator platform of a device model, as x86sim names it: builds and tests go to that
// platform's simulator (an Apple TV session runs a tvOS build, not the iOS one).
func devicePlatform(d Device) string {
	switch name := d.Name; {
	case strings.HasPrefix(name, "Apple TV"):
		return "tvos"
	case strings.HasPrefix(name, "Apple Watch"):
		return "watchos"
	case strings.HasPrefix(name, "Apple Vision"):
		return "xros"
	default:
		return "ios"
	}
}
