// Package hoststat reads the load of the machine Graftdeck runs on: CPU use, memory and the disk that holds Graftdeck's
// state. The panel shows it next to each backend's own numbers. Linux reads /proc; macOS asks sysctl and vm_stat.
package hoststat

import (
	"runtime"
	"sync"
	"syscall"
	"time"
)

// Stat is one reading. Percentages are 0-100; sizes in MB.
type Stat struct {
	OS          string    `json:"os"`
	CPUs        int       `json:"cpus"`
	CPUPct      float64   `json:"cpu_pct"`
	Load1       float64   `json:"load1"`
	MemTotalMB  float64   `json:"mem_total_mb"`
	MemUsedMB   float64   `json:"mem_used_mb"`
	DiskTotalGB float64   `json:"disk_total_gb"`
	DiskFreeGB  float64   `json:"disk_free_gb"`
	At          time.Time `json:"at"`
}

// Reader caches a reading for ttl (a CPU reading compares two samples, so the first one after a long pause is
// taken over a short interval).
type Reader struct {
	Dir string // the disk to report (Graftdeck's home)
	TTL time.Duration

	mu   sync.Mutex
	last Stat
	prev cpuSample
}

type cpuSample struct{ busy, total float64 }

func (r *Reader) Read() Stat {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.last.At.IsZero() && time.Since(r.last.At) < r.TTL {
		return r.last
	}
	s := Stat{OS: runtime.GOOS + "/" + runtime.GOARCH, CPUs: runtime.NumCPU(), At: time.Now().UTC()}
	cur, ok := cpuNow()
	if ok && r.prev.total == 0 {
		time.Sleep(250 * time.Millisecond)
		r.prev = cur
		cur, ok = cpuNow()
	}
	if ok && cur.total > r.prev.total {
		s.CPUPct = 100 * (cur.busy - r.prev.busy) / (cur.total - r.prev.total)
	} else if !ok {
		s.CPUPct = psCPU(s.CPUs)
	}
	if ok {
		r.prev = cur
	}
	s.Load1 = load1()
	s.MemTotalMB, s.MemUsedMB = memory()
	var fs syscall.Statfs_t
	if r.Dir != "" && syscall.Statfs(r.Dir, &fs) == nil {
		s.DiskTotalGB = float64(fs.Blocks) * float64(fs.Bsize) / 1e9
		s.DiskFreeGB = float64(fs.Bavail) * float64(fs.Bsize) / 1e9
	}
	r.last = s
	return s
}
