//go:build unix

package backend

import (
	"fmt"
	"os"
	"syscall"
)

func lockX86SimPoolDevice(path string, exclusive bool) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	mode := syscall.LOCK_SH
	if exclusive {
		mode = syscall.LOCK_EX
	}
	if err := syscall.Flock(int(f.Fd()), mode|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("locking the x86sim pool device: %w", err)
	}
	return func() { _ = f.Close() }, nil
}
