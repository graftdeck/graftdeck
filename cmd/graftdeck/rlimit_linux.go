package main

import "syscall"

// raiseFileLimit gives Graftdeck and every program it starts the hard open-file limit. Go raises its own soft limit
// at start but hands children the original back (often 1024), and Xcode's build service, started by a build, runs out
// of descriptors at that ("Too many open files", then "The Xcode build system has crashed"). Calling Setrlimit
// ourselves keeps the raised limit for children too. It returns the soft limit before and after.
func raiseFileLimit() (before, after uint64, err error) {
	var lim syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &lim); err != nil {
		return 0, 0, err
	}
	before = lim.Cur
	// What Go's own start-up raise set (one below the hard limit) still counts as raised: children get the original.
	lim.Cur = lim.Max
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &lim); err != nil {
		return before, before, err
	}
	return before, lim.Cur, nil
}
