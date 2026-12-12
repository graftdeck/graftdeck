//go:build !unix

package backend

import (
	"errors"

	"graftdeck/internal/store"
)

func lockX86SimPoolDevice(path string, _ bool) (func(), error) {
	unlock, busy, err := store.TryLockFile(path)
	if busy {
		return nil, errors.New("another operation holds the x86sim pool device")
	}
	return unlock, err
}
