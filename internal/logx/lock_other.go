//go:build !unix

package logx

import (
	"os"
	"sync"
)

var (
	dirLocksMu sync.Mutex
	dirLocks   = map[string]*sync.Mutex{}
)

// lockDir without flock (not a Unix host): one process at a time only. Graftdeck itself runs on Linux and macOS (WSL2
// on Windows); this lets packages that log build on Windows, where the PowerShell installer's tests run.
func lockDir(dir *os.File) (func(), error) {
	dirLocksMu.Lock()
	m := dirLocks[dir.Name()]
	if m == nil {
		m = &sync.Mutex{}
		dirLocks[dir.Name()] = m
	}
	dirLocksMu.Unlock()
	m.Lock()
	return m.Unlock, nil
}
