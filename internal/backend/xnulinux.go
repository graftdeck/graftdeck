package backend

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/logx"
)

// XNULinux drives a hosted macOS (xnulinux) over SSH: real Xcode, real simctl.
// Everything it needs comes from config: host, user, key, workspace root.
type XNULinux struct {
	SyncGit       bool
	Host          string   // e.g. 192.168.77.37 (the hosted macOS on the Linux host's xnu0 network)
	User          string   // e.g. root
	KeyFile       string   // private key accepted by the hosted macOS
	Jump          string   // optional ssh -J (when Graftdeck runs outside the Linux host)
	Workspace     string   // e.g. /var/root/graftdeck/sessions
	SSHBin        string   // ssh binary (default "ssh")
	SSHOpts       []string // extra ssh arguments (config: ssh_options), e.g. -F <lima ssh.config>
	MaxFrameBytes int64
	InputCleanup  time.Duration
	LinuxHost     string           // ssh target of the Linux host that runs the hosted macOS (default: Jump)
	ConfFile      string           // xnulinux's configuration on the Linux host
	ToolsDir      string           // xnulinux's tools/hosted on the Linux host (fb2png.py)
	Service       string           // systemd unit that runs the hosted system ("" = none)
	Ignore        []*regexp.Regexp // stderr lines left out of error messages (config: stderr_ignore)
	Simslim       string           // simslim inside the hosted macOS: new simulators boot slim ("" = stock)
	VMApple       *VMApple         // the hosted macOS is a vmapple-cli guest (nil: xnulinux's kernel module)
	log           *slog.Logger
}

func NewXNULinux(host, user, key, jump, workspace string) *XNULinux {
	return &XNULinux{Host: host, User: user, KeyFile: key, Jump: jump, Workspace: workspace, SSHBin: "ssh", MaxFrameBytes: config.DefaultMaxFrameBytes, InputCleanup: config.Dur(config.DefaultInputCleanup), log: logx.For("backend.xnulinux")}
}

func (x *XNULinux) Name() string { return "xnulinux" }

func (x *XNULinux) sshArgs() []string {
	a := append(append([]string{}, x.SSHOpts...), "-o", "BatchMode=yes", "-o", "ConnectTimeout=15", "-o", "ServerAliveInterval=30")
	if x.KeyFile != "" {
		a = append(a, "-i", x.KeyFile)
	}
	if x.Jump != "" {
		a = append(a, "-J", x.Jump)
	}
	return append(a, x.User+"@"+x.Host)
}

// run executes a remote shell command; output goes to w (or is returned when w is nil).
func (x *XNULinux) run(ctx context.Context, remote string, stdin io.Reader, w io.Writer) (string, int, error) {
	start := time.Now()
	c := exec.CommandContext(ctx, x.SSHBin, append(x.sshArgs(), remote)...)
	c.WaitDelay = 10 * time.Second // a process left behind on the remote side must not hold the pipe for ever
	var buf, errb bytes.Buffer
	capture := w == nil
	if capture {
		w = &buf
	}
	// captured output (parsed by callers) is stdout only; stderr is kept for errors and streamed when w is given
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
	x.log.Debug("remote", "event", "xnulinux.ssh", "cmd", truncate(remote, 300), "exit", code, logx.Since(start), "err", errString(err), "stderr", tailStr(filterLines(errb.String(), x.Ignore), 300))
	if capture && code != 0 {
		return buf.String() + filterLines(errb.String(), x.Ignore), code, err
	}
	return buf.String(), code, err
}

// filterLines drops the lines matching any of ignore (noise every process prints), keeping the rest in order.
func filterLines(s string, ignore []*regexp.Regexp) string {
	if len(ignore) == 0 || s == "" {
		return s
	}
	var b strings.Builder
	for _, l := range strings.SplitAfter(s, "\n") {
		drop := false
		for _, re := range ignore {
			if re.MatchString(strings.TrimRight(l, "\r\n")) {
				drop = true
				break
			}
		}
		if !drop {
			b.WriteString(l)
		}
	}
	return b.String()
}

func (x *XNULinux) must(ctx context.Context, remote string) (string, error) {
	out, code, err := x.run(ctx, remote, nil, nil)
	if err != nil {
		return out, err
	}
	if code != 0 {
		return out, fmt.Errorf("remote %q exited %d: %s", truncate(remote, 120), code, truncate(out, 400))
	}
	return out, nil
}

func (x *XNULinux) Health(ctx context.Context) (map[string]string, error) {
	out, err := x.must(ctx, "sw_vers -productVersion; xcodebuild -version | head -1; xcrun simctl list runtimes -j; vm_stat | head -2")
	if err != nil && x.VMApple != nil {
		// a stopped vmapple guest is not a fault: it boots with the next session
		if st, stErr := x.vmappleState(ctx); stErr == nil && st.Boot == "" {
			return map[string]string{"backend": "xnulinux", "host": x.Host, "guest": "stopped: it boots with the next session"}, nil
		}
	}
	if err != nil {
		return nil, err
	}
	h := map[string]string{"backend": "xnulinux", "host": x.Host}
	lines := strings.SplitN(out, "\n", 3)
	if len(lines) >= 2 {
		h["macos"], h["xcode"] = strings.TrimSpace(lines[0]), strings.TrimSpace(lines[1])
	}
	var rt struct {
		Runtimes []struct {
			Name  string `json:"name"`
			Build string `json:"buildversion"`
		} `json:"runtimes"`
	}
	if i := strings.Index(out, "{"); i >= 0 {
		if j := strings.LastIndex(out, "}"); j > i {
			_ = json.Unmarshal([]byte(out[i:j+1]), &rt)
		}
	}
	// Two runtimes can share a name (a hosted macOS on 13 Dec 2026 had iOS 27.2 24B8117 and the device-specific
	// 24B91016s): then each says its build, so "iOS 27.2, iOS 27.2" is not read as one listed twice.
	seen := map[string]int{}
	for _, r := range rt.Runtimes {
		seen[r.Name]++
	}
	var names []string
	for _, r := range rt.Runtimes {
		if seen[r.Name] > 1 && r.Build != "" {
			names = append(names, r.Name+" ("+r.Build+")")
		} else {
			names = append(names, r.Name)
		}
	}
	h["runtimes"] = strings.Join(names, ", ")
	if len(names) == 0 {
		return h, errors.New("no simulator runtime installed in the hosted macOS (xcodebuild -downloadPlatform iOS)")
	}
	return h, nil
}

var udidRe = regexp.MustCompile(`^[0-9A-F]{8}-[0-9A-F]{4}-[0-9A-F]{4}-[0-9A-F]{4}-[0-9A-F]{12}$`)

func (x *XNULinux) Create(ctx context.Context, sessionID string, t Target) (Device, error) {
	if x.VMApple != nil {
		// the guest boots with the first session that needs it
		if err := x.ensureGuest(ctx); err != nil {
			return Device{}, err
		}
	}
	name := "graftdeck-" + sessionID
	rt := "" // empty: simctl picks the newest runtime for the device type
	if t.Runtime != "" {
		rt = shellQuote(t.Runtime)
	}
	out, err := x.must(ctx, fmt.Sprintf("xcrun simctl create %s %s %s", shellQuote(name), shellQuote(t.Device), rt))
	if err != nil {
		return Device{}, err
	}
	var id string
	for line := range strings.SplitSeq(out, "\n") {
		if candidate := strings.TrimSpace(line); udidRe.MatchString(candidate) {
			if id != "" && id != candidate {
				return Device{}, errors.New("simctl create gave multiple UDIDs")
			}
			id = candidate
		}
	}
	if id == "" {
		return Device{}, fmt.Errorf("simctl create gave no UDID: %s", truncate(out, 200))
	}
	return Device{ID: id, Name: name, Runtime: t.Runtime, State: "Shutdown"}, nil
}

func (x *XNULinux) Boot(ctx context.Context, d Device) error {
	if x.Simslim != "" {
		// A stock simulator does not survive a build in an 8 GB hosted macOS: in the lab (13 Dec 2026) jetsam killed
		// processes with "vm-compressor-space-shortage" and CoreSimulator died during the install, load average 744.
		// Slim (simslim turns its background services off while it is shut down, then boots it), HelloWorld built in
		// 15-19 s, installed and launched with no jetsam event, using 632 MB. The overrides stay with the device, so a
		// later simctl boot is slim too.
		start := time.Now()
		_, err := x.must(ctx, shellQuote(x.Simslim)+" on "+shellQuote(d.ID)+" && xcrun simctl bootstatus "+shellQuote(d.ID)+" -b")
		x.log.Info("simulator booted slim", "event", "xnulinux.slim", "device", d.ID, logx.Since(start), "err", errString(err))
		return err
	}
	_, err := x.must(ctx, "xcrun simctl boot "+shellQuote(d.ID)+" && xcrun simctl bootstatus "+shellQuote(d.ID)+" -b")
	return err
}

func (x *XNULinux) Release(ctx context.Context, d Device) error {
	_, err := x.must(ctx, "xcrun simctl shutdown "+shellQuote(d.ID)+" 2>/dev/null; xcrun simctl delete "+shellQuote(d.ID))
	return err
}

// Sync streams a tar of localDir into <workspace>/<session>/<base>.
func (x *XNULinux) Sync(ctx context.Context, sessionID, localDir string) (string, error) {
	base := path.Base(localDir)
	dst := path.Join(x.Workspace, sessionID)
	tar := projectTar(ctx, filepath.Dir(localDir), "./"+base, x.SyncGit)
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
	_, code, err := x.run(ctx, "mkdir -p "+shellQuote(dst)+" && tar -C "+shellQuote(dst)+" -xf -", r, io.Discard)
	r.Close()
	if werr := tar.Wait(); werr != nil && err == nil {
		err = fmt.Errorf("tar %s: %w: %s", localDir, werr, strings.TrimSpace(tailStr(tarErr.String(), 400)))
	}
	if err == nil && code != 0 {
		err = fmt.Errorf("remote untar exited %d", code)
	}
	return path.Join(dst, base), err
}

func (x *XNULinux) Build(ctx context.Context, sessionID string, d Device, remoteDir, scheme string, w io.Writer) (BuildResult, error) {
	start := time.Now()
	dd := path.Join(x.Workspace, sessionID, "DerivedData")
	logp := path.Join(x.Workspace, sessionID, "build.log")
	cmd := fmt.Sprintf("cd %s && proj=$(ls -d *.xcworkspace 2>/dev/null | head -1); flag=-workspace; [ -z \"$proj\" ] && proj=$(ls -d *.xcodeproj | head -1) && flag=-project; "+
		"set -o pipefail; xcodebuild $flag \"$proj\" -scheme %s -sdk iphonesimulator %s-derivedDataPath %s CODE_SIGNING_ALLOWED=NO build 2>&1 | tee %s",
		shellQuote(remoteDir), shellQuote(scheme), destinationArg(d), shellQuote(dd), shellQuote(logp))
	_, code, err := x.run(ctx, cmd, nil, w)
	res := BuildResult{Duration: time.Since(start), LogPath: logp}
	if err != nil {
		return res, err
	}
	if code != 0 {
		return res, fmt.Errorf("xcodebuild exited %d (log: %s)", code, logp)
	}
	// the scheme's own build configuration (Xcode's Run), so the products folder is <configuration>-iphonesimulator
	app, err := x.must(ctx, fmt.Sprintf("ls -dt %s/Build/Products/*-iphonesimulator/*.app | head -1", shellQuote(dd)))
	if err != nil {
		return res, err
	}
	res.App = strings.TrimSpace(app)
	bid, err := x.must(ctx, "/usr/libexec/PlistBuddy -c 'Print :CFBundleIdentifier' "+shellQuote(res.App+"/Info.plist"))
	res.BundleID = strings.TrimSpace(bid)
	return res, err
}

// Install boots the device again when it stopped after its boot. On 13 Dec 2026 the hosted macOS (8 GB) ran short of
// memory during a build and ended SimLaunchHost.arm64 (JetsamEvent report, vm-compressor-space-shortage), which shut
// the session's simulator down: the install failed with "Unable to lookup in current state: Shutdown" and the run
// with it, although the device only needed starting again.
func (x *XNULinux) Install(ctx context.Context, d Device, app string) error {
	install := "xcrun simctl install " + shellQuote(d.ID) + " " + shellQuote(app)
	_, err := x.must(ctx, install)
	if err == nil || !strings.Contains(err.Error(), "current state: Shutdown") {
		return err
	}
	x.log.Warn("the device stopped after it booted; booting it again", "event", "xnulinux.device_restart", "device", d.ID,
		"hint", "the hosted macOS ends simulator processes when it runs short of memory: see JetsamEvent reports in /Library/Logs/DiagnosticReports")
	if berr := x.Boot(ctx, d); berr != nil {
		return fmt.Errorf("the device stopped after it booted (the hosted macOS ends simulator processes when it runs short of memory; see its JetsamEvent reports), and booting it again failed: %w", berr)
	}
	_, err = x.must(ctx, install)
	return err
}

func (x *XNULinux) Launch(ctx context.Context, d Device, bundleID string) error {
	_, err := x.must(ctx, "xcrun simctl launch "+shellQuote(d.ID)+" "+shellQuote(bundleID))
	return err
}

func (x *XNULinux) Screenshot(ctx context.Context, d Device, w io.Writer) error {
	_, code, err := x.run(ctx, "f=$(mktemp -t graftdeck).png; xcrun simctl io "+shellQuote(d.ID)+" screenshot \"$f\" >/dev/null 2>&1 && cat \"$f\"; rc=$?; rm -f \"$f\"; exit $rc", nil, w)
	if err == nil && code != 0 {
		err = fmt.Errorf("screenshot exited %d", code)
	}
	return err
}

func (x *XNULinux) Exec(ctx context.Context, cmd string, w io.Writer) (int, error) {
	_, code, err := x.run(ctx, cmd, nil, w)
	return code, err
}

func tailStr(s string, n int) string {
	if len(s) > n {
		return "…" + s[len(s)-n:]
	}
	return s
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// destinationArg targets the session's own simulator, so xcodebuild builds its architecture only (Debug's
// ONLY_ACTIVE_ARCH); without a destination it built every simulator architecture (arm64 and x86_64: twice the
// precompiled modules on a cold DerivedData, 3 min 12 s for HelloWorld on 11 Dec).
func destinationArg(d Device) string {
	if d.ID == "" {
		return ""
	}
	return "-destination " + shellQuote("platform=iOS Simulator,id="+d.ID) + " "
}
