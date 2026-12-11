package hoststat

import (
	"os"
	"strconv"
	"strings"
)

func cpuNow() (cpuSample, bool) {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return cpuSample{}, false
	}
	return parseProcStat(string(b))
}

// parseProcStat reads the aggregate "cpu" line: user nice system idle iowait irq softirq steal ...
func parseProcStat(s string) (cpuSample, bool) {
	for _, l := range strings.Split(s, "\n") {
		f := strings.Fields(l)
		if len(f) < 5 || f[0] != "cpu" {
			continue
		}
		var c cpuSample
		for i, v := range f[1:] {
			n, _ := strconv.ParseFloat(v, 64)
			c.total += n
			if i != 3 && i != 4 { // idle, iowait
				c.busy += n
			}
		}
		return c, true
	}
	return cpuSample{}, false
}

func load1() float64 {
	b, _ := os.ReadFile("/proc/loadavg")
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return 0
	}
	v, _ := strconv.ParseFloat(f[0], 64)
	return v
}

func memory() (total, used float64) {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, 0
	}
	return parseMeminfo(string(b))
}

func parseMeminfo(s string) (total, used float64) {
	var avail float64
	for _, l := range strings.Split(s, "\n") {
		f := strings.Fields(l)
		if len(f) < 2 {
			continue
		}
		v, _ := strconv.ParseFloat(f[1], 64)
		switch f[0] {
		case "MemTotal:":
			total = v / 1024
		case "MemAvailable:":
			avail = v / 1024
		}
	}
	return total, total - avail
}

func psCPU(int) float64 { return 0 }
