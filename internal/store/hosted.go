package store

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
)

// A system an engine hosts (xnulinux's vmapple guest) runs every simulator of that engine, so stopping it and admitting
// a session of the engine exclude each other. BeginHostedStop counts the engine's live sessions under the record lock
// Reserve takes and keeps the engine's hosted-stop lock until the stop ends; Reserve refuses the engine's sessions
// while that lock is held. Both are lockFile locks: flock on unix, so they hold across the Graftdeck processes that
// share the store (the panel and each `graftdeck mcp`); elsewhere lockFile is a mutex of this process
// (lock_other.go), and so is this exclusion.

// HostedStoppingError refuses a session, or a second stop, while the engine's hosted system is being stopped.
type HostedStoppingError struct{ Backend string }

func (e HostedStoppingError) Error() string {
	return fmt.Sprintf("the system %s hosts is being stopped: try again when it has stopped (the next session starts it again)", e.Backend)
}

func (s *Store) hostedLock(backend string) string {
	return filepath.Join(s.Root, ".hosted-"+url.PathEscape(backend)+".lock")
}

// BeginHostedStop takes the engine's hosted-stop lock without waiting and runs check with the engine's live sessions
// (strictly: a session record it cannot read fails the stop, as it may be live). Without an error it returns the
// release of the lock, which the caller holds until the hosted system has stopped.
func (s *Store) BeginHostedStop(backend string, check func(live []*Session) error) (func(), error) {
	unlock, err := lockFile(filepath.Join(s.Root, ".record.lock"), true)
	if err != nil {
		return nil, err
	}
	defer unlock()
	// the file is what tells Reserve to look (lock_other.go's lock makes none)
	f, err := os.OpenFile(s.hostedLock(backend), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	f.Close()
	release, err := lockFile(s.hostedLock(backend), false)
	if errors.Is(err, errLocked) {
		return nil, HostedStoppingError{backend}
	}
	if err != nil {
		return nil, err
	}
	live, err := s.LiveForAdmission()
	if err != nil {
		release()
		return nil, err
	}
	var mine []*Session
	for _, x := range live {
		if x.Backend == backend {
			mine = append(mine, x)
		}
	}
	if err := check(mine); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

// hostedStopping is Reserve's check, under the record lock: a stop of the engine's hosted system holds its lock. An
// engine no stop ever ran for has no lock file, and none is made for it.
func (s *Store) hostedStopping(backend string) error {
	p := s.hostedLock(backend)
	if _, err := os.Stat(p); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	unlock, err := lockFile(p, false)
	if errors.Is(err, errLocked) {
		return HostedStoppingError{backend}
	}
	if err != nil {
		return err
	}
	unlock()
	return nil
}
