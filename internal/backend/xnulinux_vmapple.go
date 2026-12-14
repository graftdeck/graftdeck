package backend

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/logx"
)

// VMApple is xnulinux's vmapple host mode: the hosted macOS is QEMU's vmapple machine under KVM on the Linux host,
// booted by vmapple-cli (github.com/Lakr233/vmapple-cli, MIT). Graftdeck starts, stops and checks the guest with
// vmapple-cli over SSH to the Linux host, and reaches macOS itself over SSH as with xnulinux's module.
//
// The guest is never killed, nor is the vmapple-cli boot that runs it signalled: vmapple-cli's README says to stop a
// guest "with stop (or Shut Down inside macOS), not by killing QEMU: killing it counts as a failed boot, and after a
// few of those the guest boots into recovery", and a boot ended by SIGTERM, SIGINT or SIGHUP ends its QEMU
// (Sources/VMAppleKit/QEMUMachine.swift, endWithThisProcess). So the boot runs in a session of its own (setsid), away
// from the SSH connection that started it, and a guest that does not answer in time is left running and reported.
type VMApple struct {
	CLI         string // vmapple-cli on the Linux host
	VMDir       string // the VM's directory on the Linux host
	QEMU, ROM   string // --qemu and --rom ("" leaves them to vmapple-cli)
	CPUs        int
	MemoryGiB   int
	BootTimeout time.Duration // vmapple-cli boot until macOS answers over SSH
	StopTimeout time.Duration // vmapple-cli stop --timeout
	Poll        time.Duration // between checks while the guest starts or stops

	mu    sync.Mutex // one start or stop at a time in this process (the Linux host's flock covers other processes)
	probe []Check    // the last probe that passed: the CPU's and kernel's answers do not change while the host runs
}

func NewVMApple(c config.VMApple) *VMApple {
	return &VMApple{CLI: c.CLI, VMDir: c.VMDir, QEMU: c.QEMU, ROM: c.ROM, CPUs: c.CPUs, MemoryGiB: c.MemoryGiB,
		BootTimeout: config.Dur(c.BootTimeout), StopTimeout: config.Dur(c.StopTimeout), Poll: 2 * time.Second}
}

// Files Graftdeck keeps in the VM's directory, beside vmapple-cli's own.
const (
	vmappleBootLog = "graftdeck-boot.log" // the boot's output
	vmapplePIDFile = "graftdeck-boot.pid" // the boot's process
	vmappleLock    = "graftdeck-boot.lock"
)

func (v *VMApple) cli(args ...string) string { return shellPath(v.CLI) + " " + androidWords(args...) }

// machineArgs are vmapple-cli's MachineOptions (Sources/vmapple-cli/VMAppleCLI.swift): --qemu, --rom, --cpus, --memory.
func (v *VMApple) machineArgs() []string {
	args := []string{"--cpus", strconv.Itoa(v.CPUs), "--memory", strconv.Itoa(v.MemoryGiB)}
	if v.QEMU != "" {
		args = append(args, "--qemu", v.QEMU)
	}
	if v.ROM != "" {
		args = append(args, "--rom", v.ROM)
	}
	return args
}

// inVM enters the VM's directory (vmapple-cli doctor measures free disk in the working directory).
func (v *VMApple) inVM() string { return `vm=` + shellPath(v.VMDir) + `; cd "$vm" || exit 3; ` }

// supervisor sets sup to the PID of the vmapple-cli boot Graftdeck started for this VM, if it still runs.
const vmappleSupervisor = `sup=; if [ -s ` + vmapplePIDFile + ` ] && pid=$(cat ` + vmapplePIDFile + `) && ` +
	`ps -o args= -p "$pid" 2>/dev/null | grep -qF -- " boot $vm"; then sup=$pid; fi; `

// startCommand starts vmapple-cli boot detached, unless the one Graftdeck started still runs. The lock keeps two
// Graftdeck processes from starting it twice; the boot does not inherit it (9>&-).
func (v *VMApple) startCommand() string {
	return v.inVM() + `exec 9>>` + vmappleLock + ` && flock 9 || exit 4; ` + vmappleSupervisor +
		`if [ -n "$sup" ]; then echo "running $sup"; exit 0; fi; ` +
		`setsid nohup ` + shellPath(v.CLI) + ` boot "$vm" ` + androidWords(v.machineArgs()...) +
		` >` + vmappleBootLog + ` 2>&1 </dev/null 9>&- & echo $! >` + vmapplePIDFile + `; echo "started $!"`
}

func (v *VMApple) stopCommand() string {
	return v.inVM() + `exec ` + shellPath(v.CLI) + ` stop "$vm" ` + androidWords("--timeout", strconv.Itoa(int(v.StopTimeout/time.Second)))
}

// statusCommand prints the boot's PID (empty when it does not run) and, when it does not, the end of its output.
func (v *VMApple) statusCommand() string {
	return v.inVM() + vmappleSupervisor + `echo "boot=$sup"; ` +
		`if [ -z "$sup" ] && [ -f ` + vmappleBootLog + ` ]; then tail -n 20 ` + vmappleBootLog + `; fi`
}

func (v *VMApple) doctorCommand() string { return v.inVM() + "exec " + v.cli("doctor") }
func (v *VMApple) probeCommand() string  { return "exec " + v.cli("probe") }

// vmappleState is the guest as the Linux host sees it.
type vmappleState struct {
	Boot    string // PID of the running vmapple-cli boot ("" when none)
	LogTail string // the end of a finished boot's output
}

func (x *XNULinux) vmappleState(ctx context.Context) (vmappleState, error) {
	out, err := x.linuxHost(ctx, x.VMApple.statusCommand(), nil)
	if err != nil {
		return vmappleState{}, err
	}
	head, tail, _ := strings.Cut(out, "\n")
	pid, ok := strings.CutPrefix(strings.TrimSpace(head), "boot=")
	if !ok {
		return vmappleState{}, fmt.Errorf("unexpected vmapple status: %s", truncate(out, 200))
	}
	return vmappleState{Boot: pid, LogTail: strings.TrimSpace(tail)}, nil
}

// guestAnswers is whether macOS answers over SSH.
func (x *XNULinux) guestAnswers(ctx context.Context) bool {
	_, err := x.must(ctx, "true")
	return err == nil
}

// ensureGuest starts the macOS guest when it does not answer over SSH and waits until it does (boot_timeout).
func (x *XNULinux) ensureGuest(ctx context.Context) error {
	v := x.VMApple
	v.mu.Lock()
	defer v.mu.Unlock()
	if x.guestAnswers(ctx) {
		return nil
	}
	out, err := x.linuxHost(ctx, v.startCommand(), nil)
	if err != nil {
		return fmt.Errorf("start the macOS guest with vmapple-cli boot: %w", err)
	}
	start := time.Now()
	x.log.Info("macOS guest starting", "event", "vmapple.boot", "vm", v.VMDir, "answer", strings.TrimSpace(out))
	wait, cancel := context.WithTimeout(ctx, v.BootTimeout)
	defer cancel()
	for {
		if x.guestAnswers(wait) {
			x.log.Info("macOS guest answers over SSH", "event", "vmapple.ready", "vm", v.VMDir, logx.Since(start))
			return nil
		}
		if st, err := x.vmappleState(wait); err == nil && st.Boot == "" {
			return fmt.Errorf("vmapple-cli boot ended before macOS answered over SSH; its output (%s/%s): %s", v.VMDir, vmappleBootLog, truncate(st.LogTail, 1500))
		}
		select {
		case <-wait.Done():
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("macOS did not answer over SSH within %s of vmapple-cli boot. The guest was left running (stopping it by force counts as a failed boot): check its screen and %s/serial.log, and that %s@%s takes the key",
				v.BootTimeout, v.VMDir, x.User, x.Host)
		case <-time.After(v.Poll):
		}
	}
}

// HostedStopTimeout allows time for the remote shutdown, SSH, and confirmation that the boot process has exited.
func (x *XNULinux) HostedStopTimeout() time.Duration {
	if v := x.VMApple; v != nil {
		return v.StopTimeout + v.stopConfirmationTimeout() + time.Minute
	}
	return time.Minute
}

func (v *VMApple) stopConfirmationTimeout() time.Duration { return max(v.Poll*5, 30*time.Second) }

// StopGuest shuts macOS down with vmapple-cli stop and waits for the boot to end. It never kills anything: a stop that
// fails is reported, and the guest keeps running.
func (x *XNULinux) StopGuest(ctx context.Context) error {
	v := x.VMApple
	if v == nil {
		return ErrUnsupported{Backend: "xnulinux", Op: "stop the hosted macOS", Why: "it runs as xnulinux's kernel module (backend.xnulinux.host_mode is xnu)"}
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	st, err := x.vmappleState(ctx)
	if err != nil {
		return err
	}
	if _, err := x.linuxHost(ctx, v.stopCommand(), nil); err != nil {
		if st.Boot == "" && !x.guestAnswers(ctx) {
			return nil // nothing runs: vmapple-cli stop found no monitor to talk to
		}
		return fmt.Errorf("vmapple-cli stop: %w (the guest was left running)", err)
	}
	// stop returns once QEMU quits; its boot then ends by itself
	wait, cancel := context.WithTimeout(ctx, v.stopConfirmationTimeout())
	defer cancel()
	for {
		st, err := x.vmappleState(wait)
		if err == nil && st.Boot == "" {
			x.log.Info("macOS guest stopped", "event", "vmapple.stop", "vm", v.VMDir)
			return nil
		}
		select {
		case <-wait.Done():
			return fmt.Errorf("vmapple-cli stop finished but its boot (pid %s) still runs; it was left running", st.Boot)
		case <-time.After(v.Poll):
		}
	}
}

// doctorFixes: what to do about each of vmapple-cli doctor's checks (Sources/VMAppleKit/HostCheck.swift: host, kvm,
// pac, vulkan, disk).
var doctorFixes = map[string]string{
	"host":   "vmapple-cli runs on arm64 Linux booted at EL2, on bare metal (cloud Arm VMs have no nested KVM)",
	"kvm":    `sudo usermod -aG kvm "$(id -un)", then log in again`,
	"pac":    "This CPU has no pointer authentication (paca, pacg): it cannot run macOS (vmapple-cli Documents/Research/host-compatibility.md)",
	"vulkan": "Install NVIDIA's Vulkan driver (/usr/share/vulkan/icd.d/nvidia_icd.json): Reims draws through it",
	"disk":   "Free disk space where the VM lives",
}

// parseVMAppleDoctor reads doctor's lines: state padded to 8, name padded to 10, then the detail
// (Sources/vmapple-cli/VMAppleCLI.swift, Doctor). Free disk is a warning only: the 100 GiB doctor asks for is room for
// a restore (an IPSW and its build trees, HostCheck.swift), and this VM is already made.
func parseVMAppleDoctor(out string) []Check {
	var checks []Check
	for line := range strings.SplitSeq(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || (fields[0] != "ok" && fields[0] != "missing") {
			continue
		}
		name := fields[1]
		c := Check{Name: "vmapple " + name, Status: "ok", Detail: strings.Join(fields[2:], " ")}
		if fields[0] == "missing" {
			c.Status, c.Fix = "missing", doctorFixes[name]
			if name == "disk" {
				c.Status = "check"
			}
		}
		checks = append(checks, c)
	}
	return checks
}

// probeFixes: what a failed line of vmapple-cli probe means (Documents/Research/host-compatibility.md, "What the host
// needs").
var probeFixes = map[string]string{
	"16K stage 1":            "This CPU has no 16 KiB stage 1 granule (ID_AA64MMFR0_EL1.TGran16), which macOS needs: it cannot run the guest",
	"VMApple hypercalls":     "Linux 6.4 or later (KVM_ARM_VM_SMCCC_FILTER hands VMApple's hypercalls to QEMU)",
	"PSCI 1.1":               "Linux 5.18 or later (PSCI 1.1 in KVM)",
	"pointer authentication": "This CPU's pointer authentication does not work under KVM: it cannot run macOS",
}

// parseVMAppleProbe reads probe's report: a heading per kind of core ("<part> (cpu N, M cores)"), then lines
// "  ok   <name>: <detail>" or "  FAIL <name>…", or "  failed: <error>" (Sources/vmapple-cli/VMAppleCLI.swift, Probe).
func parseVMAppleProbe(out string) []Check {
	var checks []Check
	core := ""
	for line := range strings.SplitSeq(out, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == "":
		case !strings.HasPrefix(line, "  "):
			core, _, _ = strings.Cut(trimmed, " (")
		case strings.HasPrefix(trimmed, "failed: "):
			checks = append(checks, Check{Name: "vmapple probe " + core, Status: "missing", Detail: strings.TrimPrefix(trimmed, "failed: "),
				Fix: "/dev/kvm must be readable and writable by this user, on Linux 6.4 or later"})
		case strings.HasPrefix(trimmed, "ok ") || strings.HasPrefix(trimmed, "FAIL "):
			state, rest, _ := strings.Cut(trimmed, " ")
			name, detail, _ := strings.Cut(strings.TrimSpace(rest), ": ")
			c := Check{Name: "vmapple probe " + name + " (" + core + ")", Status: "ok", Detail: detail}
			if state == "FAIL" {
				c.Status, c.Fix = "missing", probeFixes[name]
			}
			checks = append(checks, c)
		}
	}
	return checks
}

// vmappleChecks runs vmapple-cli doctor and probe on the Linux host, and tells where the guest stands. A doctor that
// prints nothing it knows (vmapple-cli missing, the VM's directory missing) is one check with the way to fix it.
func (x *XNULinux) vmappleChecks(ctx context.Context) []Check {
	v := x.VMApple
	out, err := x.linuxHost(ctx, v.doctorCommand(), nil)
	checks := parseVMAppleDoctor(out)
	if len(checks) == 0 {
		detail := "vmapple-cli doctor gave no answer"
		if err != nil {
			detail = err.Error()
		}
		checks = append(checks, Check{Name: "vmapple-cli", Status: "missing", Detail: detail,
			Fix: "Install vmapple-cli on the Linux host (its README: the release's vmapple-cli-linux-arm64.tar.gz to ~/.local/bin), and set backend.xnulinux.vmapple.cli and vm_dir"})
	}
	v.mu.Lock()
	probe := v.probe
	v.mu.Unlock()
	if probe == nil {
		// probe boots a throwaway KVM guest on each kind of core: run until it passes, then kept
		out, err := x.linuxHost(ctx, v.probeCommand(), nil)
		probe = parseVMAppleProbe(out)
		if len(probe) == 0 && err != nil {
			probe = []Check{{Name: "vmapple probe", Status: "missing", Detail: err.Error(), Fix: "Run vmapple-cli probe on the Linux host"}}
		}
		if err == nil && len(probe) > 0 {
			v.mu.Lock()
			v.probe = probe
			v.mu.Unlock()
		}
	}
	checks = append(checks, probe...)
	guest := Check{Name: "macOS guest", Status: "ok"}
	st, err := x.vmappleState(ctx)
	switch {
	case err != nil:
		guest.Status, guest.Detail = "missing", err.Error()
	case st.Boot == "":
		guest.Status, guest.Detail = "check", "Stopped: it boots with the next session"
		if st.LogTail != "" {
			guest.Detail += ". The last boot ended with: " + truncate(st.LogTail, 600)
		}
	case x.guestAnswers(ctx):
		guest.Detail = "Running (vmapple-cli boot pid " + st.Boot + "); macOS answers over SSH"
	default:
		guest.Status, guest.Detail = "check", "Starting (vmapple-cli boot pid "+st.Boot+"); macOS does not answer over SSH yet"
	}
	return append(checks, guest)
}

// vmappleHostedStatus is HostedStatus for a vmapple guest: the Linux host, the boot and macOS.
func (x *XNULinux) vmappleHostedStatus(ctx context.Context) (HostedStatus, error) {
	st := HostedStatus{LinuxHost: x.LinuxHost, Params: map[string]string{}, Config: map[string]string{"vm_dir": x.VMApple.VMDir}}
	if st.LinuxHost == "" {
		st.LinuxHost = x.Jump
	}
	out, err := x.linuxHost(ctx, `echo "uptime=$(uptime -p 2>/dev/null)"; awk '/MemTotal|MemAvailable/{print $1"="$2}' /proc/meminfo 2>/dev/null; :`, nil)
	if err != nil {
		return st, err
	}
	parseHostedStatus(out, &st)
	vm, err := x.vmappleState(ctx)
	if err != nil {
		return st, err
	}
	st.Service = "stopped"
	if vm.Boot != "" {
		st.Service = "vmapple-cli boot (pid " + vm.Boot + ")"
	}
	gctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if g, err := x.must(gctx, `echo "macOS $(sw_vers -productVersion) ($(sw_vers -buildVersion))"; uptime`); err == nil {
		l := strings.SplitN(strings.TrimSpace(g), "\n", 2)
		st.GuestReach, st.GuestOS = true, l[0]
		if len(l) > 1 {
			st.GuestUptime = strings.TrimSpace(l[1])
		}
	} else if vm.Boot == "" {
		st.Notes = append(st.Notes, "the macOS guest is stopped: it boots with the next session")
	} else {
		st.Notes = append(st.Notes, "the hosted macOS does not answer over SSH: "+truncate(err.Error(), 200))
	}
	return st, nil
}

// vmappleScreen is vmapple-cli screenshot (QEMU's screendump, as a PNG) of the running guest.
func (x *XNULinux) vmappleScreen(ctx context.Context, w io.Writer) error {
	cmd := x.VMApple.inVM() + `o=$(mktemp /tmp/graftdeck-vmapple.XXXXXX.png) && ` + shellPath(x.VMApple.CLI) +
		` screenshot "$vm" "$o" && cat "$o"; rc=$?; rm -f "$o"; exit $rc`
	var buf bytes.Buffer
	if _, err := x.linuxHost(ctx, cmd, &buf); err != nil {
		return err
	}
	if !bytes.HasPrefix(buf.Bytes(), []byte("\x89PNG")) {
		return errors.New("vmapple-cli screenshot did not produce a PNG")
	}
	_, err := w.Write(buf.Bytes())
	return err
}

// vmappleLog is the end of the boot's output and of the guest's serial console.
func (x *XNULinux) vmappleLog(ctx context.Context, lines int) (string, error) {
	n := strconv.Itoa(lines)
	return x.linuxHost(ctx, x.VMApple.inVM()+`echo "--- `+vmappleBootLog+` ---"; tail -n `+n+` `+vmappleBootLog+` 2>&1; `+
		`echo "--- serial.log ---"; tail -n `+n+` serial.log 2>&1`, nil)
}

func errVMAppleUnsupported(op string) error {
	return ErrUnsupported{Backend: "xnulinux", Op: op, Why: "the vmapple guest's screen is not xnu.ko's framebuffer (its screen is shown as a picture)"}
}

// HostedStopper shuts a hosted system down cleanly; it starts again with the next session that needs it.
type HostedStopper interface {
	HostedStopTimeout() time.Duration
	StopGuest(ctx context.Context) error
}

var _ HostedStopper = (*XNULinux)(nil)

// CanStopGuest: the hosted macOS is a vmapple guest Graftdeck can stop (xnulinux's own module has no stop).
func (x *XNULinux) CanStopGuest() bool { return x.VMApple != nil }
