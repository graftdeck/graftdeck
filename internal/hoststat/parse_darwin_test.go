package hoststat

import "testing"

func TestParseVMStat(t *testing.T) {
	out := "Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                               65536.\nPages active: 1.\nPages inactive:                           65536.\nPages speculative:                            0.\n"
	used := parseVMStat(out, 16384)
	if int(used) != 16384-2048 {
		t.Fatalf("used %v MB, want %d", used, 16384-2048)
	}
}
