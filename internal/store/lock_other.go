//go:build !unix

package store

import (
	"errors"
	"sync"
)

var (
	errLocked = errors.New("locked")
	locksMu   sync.Mutex
	locks     = map[string]*sync.Mutex{}
)

// lockFile without flock (not a Unix host): one process at a time only. Graftdeck runs on Linux (WSL2 on Windows).
func lockFile(path string, wait bool) (func(), error) {
	locksMu.Lock()
	m := locks[path]
	if m == nil {
		m = &sync.Mutex{}
		locks[path] = m
	}
	locksMu.Unlock()
	if wait {
		m.Lock()
	} else if !m.TryLock() {
		return nil, errLocked
	}
	return m.Unlock, nil
}

func alive(int) bool { return true }
