//go:build unix

package logx

import (
	"os"
	"syscall"
)

// lockDir holds an exclusive flock on the log's directory, shared by the CLI and the service across renames. Closing
// the directory releases it too.
func lockDir(dir *os.File) (func(), error) {
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX); err != nil {
		return nil, err
	}
	return func() { _ = syscall.Flock(int(dir.Fd()), syscall.LOCK_UN) }, nil
}
