//go:build !unix

package backend

import (
	"os/exec"

	"github.com/graftdeck/graftdeck/internal/store"
)

func lockX86SimPoolDevice(path string, _ bool) (func(), error) {
	unlock, busy, err := store.TryLockFile(path)
	if busy {
		return nil, errX86SimPoolBusy
	}
	return unlock, err
}

func configurePoolLogCancel(*exec.Cmd) {}
