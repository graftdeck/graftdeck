//go:build !unix

package identity

import "sync"

var fileMu sync.Mutex

// lockFile: without flock, changes are serialized within this process only.
func lockFile(string) (func(), error) {
	fileMu.Lock()
	return fileMu.Unlock, nil
}
