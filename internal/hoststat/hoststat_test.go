package hoststat

import (
	"testing"
	"time"
)

// Read returns plausible numbers on the machine that runs the tests and caches them for TTL.
func TestReadIsPlausibleAndCached(t *testing.T) {
	r := &Reader{Dir: t.TempDir(), TTL: time.Minute}
	a := r.Read()
	if a.CPUs < 1 || a.MemTotalMB <= 0 || a.MemUsedMB < 0 || a.MemUsedMB > a.MemTotalMB || a.DiskTotalGB <= 0 || a.CPUPct < 0 || a.CPUPct > 100*float64(a.CPUs) {
		t.Fatalf("%+v", a)
	}
	if b := r.Read(); b.At != a.At {
		t.Fatal("not cached within TTL")
	}
}
