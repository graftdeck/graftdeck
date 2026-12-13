package backend

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
)

// vmappleFixture is xnulinux in vmapple mode against the fakes in testdata/vmapple: ssh runs the Linux host's commands
// here, vmapple-cli boots a fake guest, and the hosted macOS answers while that guest is up.
func vmappleFixture(t *testing.T) (x *XNULinux, vm, calls string) {
	t.Helper()
	bin := t.TempDir()
	for _, name := range []string{"ssh", "vmapple-cli", "setsid", "flock"} {
		b, err := os.ReadFile(filepath.Join("testdata/vmapple", name))
		if err != nil {
			t.Fatal(err)
		}
		writeAndroidFile(t, filepath.Join(bin, name), b, 0o755)
	}
	vm = filepath.Join(t.TempDir(), "vms", "sonoma")
	if err := os.MkdirAll(vm, 0o700); err != nil {
		t.Fatal(err)
	}
	calls = filepath.Join(t.TempDir(), "calls")
	t.Setenv("FAKE_VMAPPLE_CALLS", calls)
	t.Setenv("FAKE_VMAPPLE_VM", vm)
	x = NewXNULinux("192.168.64.5", "admin", "", "", "/Users/admin/graftdeck")
	x.SSHBin, x.LinuxHost = filepath.Join(bin, "ssh"), "spark"
	x.VMApple = NewVMApple(config.VMApple{CLI: filepath.Join(bin, "vmapple-cli"), VMDir: vm, CPUs: 4, MemoryGiB: 8,
		BootTimeout: "1s", StopTimeout: "2m"})
	x.VMApple.Poll = 20 * time.Millisecond
	t.Cleanup(func() {
		// end a fake guest the test left running, the way vmapple-cli stop would
		_ = os.WriteFile(filepath.Join(vm, "stop-requested"), nil, 0o600)
		for i := 0; i < 100 && bootPID(vm) != 0; i++ {
			time.Sleep(20 * time.Millisecond)
		}
	})
	return x, vm, calls
}

// bootPID is the fake boot's process while it runs (0 when it does not).
func bootPID(vm string) int {
	b, err := os.ReadFile(filepath.Join(vm, vmapplePIDFile))
	var pid int
	if err != nil || len(bytes.TrimSpace(b)) == 0 {
		return 0
	}
	for _, c := range bytes.TrimSpace(b) {
		pid = pid*10 + int(c-'0')
	}
	if syscall.Kill(pid, 0) != nil {
		return 0
	}
	return pid
}

func readCalls(t *testing.T, calls string) string {
	t.Helper()
	b, _ := os.ReadFile(calls)
	return string(b)
}

func TestVMAppleCommands(t *testing.T) {
	v := NewVMApple(config.VMApple{CLI: "~/.local/bin/vmapple-cli", VMDir: "/srv/it's vms/sonoma", QEMU: "/opt/qemu/bin/qemu-system-aarch64",
		ROM: "/opt/OpenAVB.bin", CPUs: 6, MemoryGiB: 12, BootTimeout: "10m", StopTimeout: "90s"})
	start := v.startCommand()
	for _, want := range []string{`vm='/srv/it'\''s vms/sonoma'; cd "$vm" || exit 3;`, `exec 9>>graftdeck-boot.lock && flock 9`,
		`setsid nohup "${HOME:?}"/'.local/bin/vmapple-cli' boot "$vm" '--cpus' '6' '--memory' '12' '--qemu' '/opt/qemu/bin/qemu-system-aarch64' '--rom' '/opt/OpenAVB.bin' >graftdeck-boot.log 2>&1 </dev/null 9>&- &`,
		`echo $! >graftdeck-boot.pid`, `grep -qF -- " boot $vm"`} {
		if !strings.Contains(start, want) {
			t.Fatalf("start command lacks %q:\n%s", want, start)
		}
	}
	if stop := v.stopCommand(); !strings.HasSuffix(stop, `exec "${HOME:?}"/'.local/bin/vmapple-cli' stop "$vm" '--timeout' '90'`) {
		t.Fatalf("stop command: %s", stop)
	}
	if v.doctorCommand() != `vm='/srv/it'\''s vms/sonoma'; cd "$vm" || exit 3; exec "${HOME:?}"/'.local/bin/vmapple-cli' 'doctor'` {
		t.Fatalf("doctor command: %s", v.doctorCommand())
	}
	// stopping a guest by force counts as a failed boot: no command ever signals or kills it
	for _, cmd := range []string{start, v.stopCommand(), v.statusCommand(), v.doctorCommand(), v.probeCommand()} {
		if strings.Contains(cmd, "kill") || strings.Contains(cmd, "SIG") {
			t.Fatalf("a command signals the guest: %s", cmd)
		}
	}
}

func TestVMAppleDoctorAndProbeBecomeChecks(t *testing.T) {
	doctor := parseVMAppleDoctor("ok      host      Linux aarch64 6.11.0-1016-nvidia\n" +
		"missing kvm       no access to /dev/kvm: add this user to the kvm group\n" +
		"missing pac       no paca/pacg\nmissing disk      42 GB free\nwarning: unrelated line\n")
	want := []Check{{Name: "vmapple host", Status: "ok", Detail: "Linux aarch64 6.11.0-1016-nvidia"},
		{Name: "vmapple kvm", Status: "missing", Detail: "no access to /dev/kvm: add this user to the kvm group", Fix: doctorFixes["kvm"]},
		{Name: "vmapple pac", Status: "missing", Detail: "no paca/pacg", Fix: doctorFixes["pac"]},
		{Name: "vmapple disk", Status: "check", Detail: "42 GB free", Fix: doctorFixes["disk"]}}
	if len(doctor) != len(want) {
		t.Fatalf("doctor checks: %+v", doctor)
	}
	for i := range want {
		if doctor[i] != want[i] {
			t.Fatalf("doctor check %d = %+v, want %+v", i, doctor[i], want[i])
		}
	}
	probe := parseVMAppleProbe("Cortex-X925 (cpu 10, 10 cores)\n  ok   16K stage 1: TGran16=1\n  FAIL VMApple hypercalls: forwarded and resumed\n" +
		"  IPA 40 bits, PARange 2, counter 1000000000 Hz\nCortex-A725 (cpu 0, 10 cores)\n  failed: KVM_CREATE_VM: Permission denied\n")
	if len(probe) != 3 || probe[0].Name != "vmapple probe 16K stage 1 (Cortex-X925)" || probe[0].Status != "ok" || probe[0].Detail != "TGran16=1" ||
		probe[1].Status != "missing" || probe[1].Fix != probeFixes["VMApple hypercalls"] ||
		probe[2].Name != "vmapple probe Cortex-A725" || probe[2].Status != "missing" || !strings.Contains(probe[2].Detail, "Permission denied") {
		t.Fatalf("probe checks: %+v", probe)
	}
}

func TestVMAppleStartsTheGuestForASessionAndStopsIt(t *testing.T) {
	x, vm, calls := vmappleFixture(t)
	ti, err := x.Toolchain(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	statuses := map[string]string{}
	for _, c := range ti.Checks {
		statuses[c.Name] = c.Status + " " + c.Detail
	}
	if h, err := x.Health(t.Context()); err != nil || h["guest"] != "stopped: it boots with the next session" {
		t.Fatalf("health of a stopped guest: %v %v", h, err)
	}
	if !strings.HasPrefix(statuses["vmapple kvm"], "ok") || !strings.HasPrefix(statuses["vmapple probe 16K stage 1 (Cortex-X925)"], "ok") ||
		!strings.HasPrefix(statuses["macOS guest"], "check Stopped: it boots with the next session") {
		t.Fatalf("checks of a stopped guest: %v", statuses)
	}
	d, err := x.Create(t.Context(), "s1", Target{Device: "iPhone 17 Pro"})
	if err != nil || d.ID != "0A1B2C3D-0000-4000-8000-00000000ABCD" {
		t.Fatalf("create: %+v %v", d, err)
	}
	pid := bootPID(vm)
	if pid == 0 {
		t.Fatal("the guest's boot does not run")
	}
	if _, err := x.Create(t.Context(), "s2", Target{Device: "iPhone 17 Pro"}); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(readCalls(t, calls), "vmapple-cli boot "+vm+" --cpus 4 --memory 8\n"); n != 1 {
		t.Fatalf("guest booted %d times:\n%s", n, readCalls(t, calls))
	}
	if st, err := x.HostedStatus(t.Context()); err != nil || !st.GuestReach || !strings.Contains(st.Service, "vmapple-cli boot") {
		t.Fatalf("hosted status: %+v %v", st, err)
	}
	var png bytes.Buffer
	if err := x.HostedScreen(t.Context(), &png); err != nil || !bytes.HasPrefix(png.Bytes(), []byte("\x89PNG")) {
		t.Fatalf("hosted screen: %v", err)
	}
	if err := x.StopGuest(t.Context()); err != nil {
		t.Fatal(err)
	}
	if bootPID(vm) != 0 || !strings.Contains(readCalls(t, calls), "vmapple-cli stop "+vm+" --timeout 120\n") {
		t.Fatalf("stop left the boot running or did not use vmapple-cli stop:\n%s", readCalls(t, calls))
	}
	if _, err := os.Stat(filepath.Join(vm, "signalled")); err == nil {
		t.Fatal("the guest's boot was signalled")
	}
	// stopping a stopped guest is done
	if err := x.StopGuest(t.Context()); err != nil {
		t.Fatalf("stop of a stopped guest: %v", err)
	}
	if err := x.HostedInput(t.Context(), nil); !errors.As(err, new(ErrUnsupported)) {
		t.Fatalf("input into a vmapple guest: %v", err)
	}
}

func TestVMAppleFailuresAreReportedAndTheGuestIsNeverKilled(t *testing.T) {
	t.Run("doctor", func(t *testing.T) {
		x, vm, _ := vmappleFixture(t)
		writeAndroidFile(t, filepath.Join(vm, "doctor-missing"), nil, 0o600)
		writeAndroidFile(t, filepath.Join(vm, "probe-fail"), nil, 0o600)
		ti, err := x.Toolchain(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		found := map[string]Check{}
		for _, c := range ti.Checks {
			found[c.Name] = c
		}
		if c := found["vmapple kvm"]; c.Status != "missing" || !strings.Contains(c.Fix, "usermod -aG kvm") {
			t.Fatalf("kvm check: %+v", c)
		}
		if c := found["vmapple vulkan"]; c.Status != "missing" || c.Fix == "" {
			t.Fatalf("vulkan check: %+v", c)
		}
		if c := found["vmapple disk"]; c.Status != "check" {
			t.Fatalf("disk check: %+v", c)
		}
		if c := found["vmapple probe 16K stage 1 (Cortex-A725)"]; c.Status != "missing" || !strings.Contains(c.Fix, "16 KiB") {
			t.Fatalf("probe check: %+v", found)
		}
		// a probe that failed runs again next time
		if x.VMApple.probe != nil {
			t.Fatal("a failed probe was kept")
		}
		x.VMApple.CLI = filepath.Join(vm, "no-such-vmapple-cli")
		ti, _ = x.Toolchain(t.Context())
		if ti.Checks[0].Name != "vmapple-cli" || ti.Checks[0].Status != "missing" || !strings.Contains(ti.Checks[0].Fix, "Install vmapple-cli") {
			t.Fatalf("missing vmapple-cli: %+v", ti.Checks[0])
		}
	})
	t.Run("boot", func(t *testing.T) {
		x, vm, _ := vmappleFixture(t)
		writeAndroidFile(t, filepath.Join(vm, "boot-fails"), nil, 0o600)
		_, err := x.Create(t.Context(), "s1", Target{Device: "iPhone 17 Pro"})
		if err == nil || !strings.Contains(err.Error(), "boot ended before macOS answered") || !strings.Contains(err.Error(), "already running; stop it first") {
			t.Fatalf("failed boot: %v", err)
		}
	})
	t.Run("guest SSH", func(t *testing.T) {
		x, vm, calls := vmappleFixture(t)
		writeAndroidFile(t, filepath.Join(vm, "guest-never"), nil, 0o600)
		_, err := x.Create(t.Context(), "s1", Target{Device: "iPhone 17 Pro"})
		if err == nil || !strings.Contains(err.Error(), "did not answer over SSH within 1s") || !strings.Contains(err.Error(), "left running") {
			t.Fatalf("guest without SSH: %v", err)
		}
		if bootPID(vm) == 0 {
			t.Fatal("the guest was stopped when macOS did not answer")
		}
		writeAndroidFile(t, filepath.Join(vm, "stop-fails"), nil, 0o600)
		if err := x.StopGuest(t.Context()); err == nil || !strings.Contains(err.Error(), "left running") {
			t.Fatalf("failed stop: %v", err)
		}
		if bootPID(vm) == 0 {
			t.Fatal("a failed stop ended the guest another way")
		}
		if _, err := os.Stat(filepath.Join(vm, "signalled")); err == nil || strings.Contains(readCalls(t, calls), "kill") {
			t.Fatalf("the guest was signalled or killed:\n%s", readCalls(t, calls))
		}
	})
}
