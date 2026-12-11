package hoststat

import "testing"

func TestParseProcStatAndMeminfo(t *testing.T) {
	c, ok := parseProcStat("cpu  100 0 50 800 50 0 0 0 0 0\ncpu0 1 2 3 4\n")
	if !ok || c.total != 1000 || c.busy != 150 {
		t.Fatalf("%+v %v", c, ok)
	}
	tot, used := parseMeminfo("MemTotal:       16000000 kB\nMemFree: 1 kB\nMemAvailable:    4000000 kB\n")
	if int(tot) != 15625 || int(used) != 11718 {
		t.Fatalf("%v %v", tot, used)
	}
}
