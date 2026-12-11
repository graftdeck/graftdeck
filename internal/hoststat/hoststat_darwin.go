package hoststat

import (
	"os/exec"
	"strconv"
	"strings"
)

// cpuNow: macOS has no /proc/stat; Read falls back to psCPU.
func cpuNow() (cpuSample, bool) { return cpuSample{}, false }

func load1() float64 {
	out, err := exec.Command("sysctl", "-n", "vm.loadavg").Output()
	if err != nil {
		return 0
	}
	f := strings.Fields(strings.Trim(strings.TrimSpace(string(out)), "{}"))
	if len(f) == 0 {
		return 0
	}
	v, _ := strconv.ParseFloat(f[0], 64)
	return v
}

func memory() (total, used float64) {
	out, err := exec.Command("sysctl", "-n", "hw.memsize").Output()
	if err != nil {
		return 0, 0
	}
	t, _ := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	vm, err := exec.Command("vm_stat").Output()
	if err != nil {
		return t / 1048576, 0
	}
	return t / 1048576, parseVMStat(string(vm), t/1048576)
}

// parseVMStat: used = total - (free + inactive + speculative) pages, as Activity Monitor counts "available".
func parseVMStat(s string, totalMB float64) float64 {
	page := 16384.0
	var free float64
	for _, l := range strings.Split(s, "\n") {
		if strings.Contains(l, "page size of") {
			f := strings.Fields(l)
			for i, w := range f {
				if w == "of" && i+1 < len(f) {
					page, _ = strconv.ParseFloat(f[i+1], 64)
				}
			}
			continue
		}
		k, v, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		n, _ := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(v), "."), 64)
		switch strings.TrimSpace(k) {
		case "Pages free", "Pages inactive", "Pages speculative":
			free += n
		}
	}
	return totalMB - free*page/1048576
}

// psCPU is the sum of every process's %CPU (ps, a decaying average) over the CPU count.
func psCPU(cpus int) float64 {
	out, err := exec.Command("ps", "-A", "-o", "%cpu=").Output()
	if err != nil || cpus == 0 {
		return 0
	}
	var sum float64
	for _, l := range strings.Fields(string(out)) {
		v, _ := strconv.ParseFloat(strings.ReplaceAll(l, ",", "."), 64)
		sum += v
	}
	return sum / float64(cpus)
}
