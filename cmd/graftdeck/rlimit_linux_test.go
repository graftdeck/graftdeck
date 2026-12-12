package main

import (
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// A build started by Graftdeck gets the hard open-file limit, not the 1024 that Go hands children back by default.
func TestChildrenGetTheRaisedFileLimit(t *testing.T) {
	var lim syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &lim); err != nil {
		t.Fatal(err)
	}
	if lim.Max == ^uint64(0) || lim.Max > 1<<30 {
		t.Skipf("hard limit %d: nothing to compare", lim.Max)
	}
	if _, after, err := raiseFileLimit(); err != nil || after != lim.Max {
		t.Fatalf("raiseFileLimit = %d, %v; hard limit %d", after, err, lim.Max)
	}
	out, err := exec.Command("sh", "-c", "ulimit -n").Output()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := strconv.ParseUint(strings.TrimSpace(string(out)), 10, 64); err != nil || got != lim.Max {
		t.Fatalf("a child's open-file limit = %q, want the hard limit %d", out, lim.Max)
	}
}
