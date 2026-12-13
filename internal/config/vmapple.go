package config

import (
	"path"
	"strings"
	"time"
)

// XNULinux host modes: how the hosted macOS runs on its Linux host.
const (
	XNUHostModule  = "xnu"     // xnulinux's kernel module (the default)
	XNUHostVMApple = "vmapple" // QEMU's vmapple machine under KVM, driven by vmapple-cli
)

// VMApple is backend.xnulinux.vmapple: the macOS guest that vmapple-cli (github.com/Lakr233/vmapple-cli) boots on the
// Linux host. Graftdeck starts, stops and checks it with vmapple-cli over SSH to the Linux host; everything inside
// macOS (Xcode, simulators, builds) goes over SSH to the guest, as with xnulinux's module.
type VMApple struct {
	CLI   string `json:"cli"`    // vmapple-cli on the Linux host
	VMDir string `json:"vm_dir"` // the VM's directory on the Linux host, made by vmapple-cli create and restore (or pull)
	QEMU  string `json:"qemu"`   // --qemu ("" leaves it to vmapple-cli: $VMAPPLE_QEMU, else qemu-system-aarch64)
	ROM   string `json:"rom"`    // --rom ("" leaves it to vmapple-cli: $VMAPPLE_ROM, else OpenAVB.bin)
	CPUs  int    `json:"cpus"`   // --cpus
	// MemoryGiB is --memory, in GiB.
	MemoryGiB int `json:"memory_gib"`
	// BootTimeout: how long after vmapple-cli boot the guest may take to answer over SSH.
	BootTimeout string `json:"boot_timeout"`
	// StopTimeout: how long vmapple-cli stop waits for macOS to shut down (its --timeout, whole seconds).
	StopTimeout string `json:"stop_timeout"`
}

// defaultVMApple follows vmapple-cli's own defaults (Sources/vmapple-cli/VMAppleCLI.swift, MachineOptions: 4 CPUs,
// 8 GiB; Stop: --timeout 120) and its README's install path (~/.local/bin, which a command over SSH may not have on
// its PATH).
func defaultVMApple() VMApple {
	return VMApple{CLI: "~/.local/bin/vmapple-cli", CPUs: 4, MemoryGiB: 8, BootTimeout: "10m", StopTimeout: "2m"}
}

func validateVMApple(mode string, v VMApple, linuxHost, jump string) []string {
	var errs []string
	add := func(key, problem string) { errs = append(errs, "backend.xnulinux."+key+" "+problem) }
	switch mode {
	case XNUHostModule:
		return nil
	case XNUHostVMApple:
	default:
		add("host_mode", "must be xnu or vmapple")
		return errs
	}
	if linuxHost == "" && jump == "" {
		add("linux_host", "must name the Linux host (or set jump) for vmapple: Graftdeck starts the guest there")
	}
	line := func(s string) bool { return strings.TrimSpace(s) == s && !strings.ContainsAny(s, "\x00\r\n") }
	if v.CLI == "" || !line(v.CLI) {
		add("vmapple.cli", "must be the vmapple-cli command on the Linux host")
	}
	for key, value := range map[string]string{"vmapple.qemu": v.QEMU, "vmapple.rom": v.ROM} {
		if !line(value) {
			add(key, "must be a single-line path on the Linux host")
		}
	}
	if (!path.IsAbs(v.VMDir) && !strings.HasPrefix(v.VMDir, "~/")) || path.Clean(v.VMDir) == "/" || path.Clean(v.VMDir) == "~" ||
		!line(v.VMDir) || strings.Contains("/"+v.VMDir+"/", "/../") {
		add("vmapple.vm_dir", "must be the VM's directory on the Linux host: an absolute path or a path below ~/")
	}
	if v.CPUs < 1 || v.CPUs > 256 {
		add("vmapple.cpus", "must be between 1 and 256")
	}
	if v.MemoryGiB < 1 || v.MemoryGiB > 1024 {
		add("vmapple.memory_gib", "must be between 1 and 1024")
	}
	if d, err := time.ParseDuration(v.BootTimeout); err != nil || d <= 0 {
		add("vmapple.boot_timeout", "must be a positive Go duration")
	}
	if d, err := time.ParseDuration(v.StopTimeout); err != nil || d < time.Second || d%time.Second != 0 {
		add("vmapple.stop_timeout", "must be a whole number of seconds (e.g. 2m)")
	}
	return errs
}
