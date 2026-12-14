package backend

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/logx"
	"github.com/graftdeck/graftdeck/internal/store"
)

type hostStarts string

// hostStartLockWait and hostStartLockRetry: how long a cold start waits for another start's memory check.
var (
	hostStartLockWait  = 20 * time.Second
	hostStartLockRetry = 50 * time.Millisecond
)

func coldStartsAt(state string) hostStarts {
	return hostStarts(filepath.Join(state, "cold-starts"))
}

type hostStart struct {
	MiB     uint64    `json:"mib"`
	Worker  string    `json:"worker"`
	Expires time.Time `json:"expires"`
	Engine  string    `json:"engine,omitempty"` // the part of the device key before ":" (android, iphone)
}

// hostStartEngine is the engine a ledger key names ("android:<group>" -> "android").
func hostStartEngine(device string) string {
	engine, _, _ := strings.Cut(device, ":")
	return engine
}

func hostStartPrefix(device string) string {
	return fmt.Sprintf("%x-", sha256.Sum256([]byte(device)))
}

func readHostStart(path string) (hostStart, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return hostStart{}, nil
	}
	if err != nil {
		return hostStart{}, err
	}
	var entry hostStart
	if json.Unmarshal(data, &entry) != nil {
		// An interrupted write cannot have started a device.
		return hostStart{}, nil
	}
	return entry, nil
}

// A reservation from Create already grants room to Boot. It stays valid
// without taking the admission lock again if this worker can finish in time.
func (l hostStarts) covers(device string, until time.Time) bool {
	files, _ := os.ReadDir(string(l))
	prefix, worker := hostStartPrefix(device), store.ThisWorker()
	for _, f := range files {
		if !strings.HasPrefix(f.Name(), prefix) || !strings.HasSuffix(f.Name(), ".start") {
			continue
		}
		entry, err := readHostStart(filepath.Join(string(l), f.Name()))
		if err == nil && entry.MiB != 0 && entry.Worker == worker && entry.Expires.After(until) {
			return true
		}
	}
	return false
}

// Take the sample and reserve under the same lock so a second controller cannot
// admit against it before this start is accounted for. Individual entries let
// a boot finish and release memory accounting without waiting for a probe.
// reserve: countOwnEngine=false leaves the pending starts of the device's own engine out of the sum: x86sim already
// admits its own concurrent starts against the memory it sees (the Windows test PC booted two cold iPhones together),
// and counting them a second time made an iPhone wait for another iPhone (408 s instead of about 220 s for the second
// of two, 14 Dec 2026). What x86sim cannot see is Android's pending starts, and Android counts everything.
func (l hostStarts) reserve(ctx context.Context, device string, expires time.Time, countOwnEngine bool, check func(uint64) (uint64, error)) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir := string(l)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	// The lock is held only while one start samples memory (an `x86sim limits` call at most), so wait for it briefly
	// instead of refusing every open that arrives at the same moment.
	var unlock func()
	for wait := time.NewTimer(hostStartLockWait); ; {
		var busy bool
		var err error
		unlock, busy, err = store.TryLockFile(filepath.Join(dir, "ledger.lock"))
		if err != nil {
			wait.Stop()
			return nil, err
		}
		if !busy {
			wait.Stop()
			break
		}
		select {
		case <-ctx.Done():
			wait.Stop()
			return nil, ctx.Err()
		case <-wait.C:
			return nil, RoomError("another device is checking host memory for a cold start")
		case <-time.After(hostStartLockRetry):
		}
	}
	defer unlock()

	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	var pending, need uint64
	var previous []string
	prefix := hostStartPrefix(device)
	for _, file := range files {
		if file.IsDir() || !strings.HasSuffix(file.Name(), ".start") {
			continue
		}
		p := filepath.Join(dir, file.Name())
		entry, err := readHostStart(p)
		if err != nil {
			return nil, err
		}
		if entry.MiB == 0 || entry.Worker == "" ||
			!entry.Expires.After(now) || store.WorkerGone(entry.Worker) {
			// A stale entry is ignored even if the filesystem refuses to remove it.
			removeHostStart(p)
			continue
		}
		if strings.HasPrefix(file.Name(), prefix) {
			previous = append(previous, p)
			need = max(need, entry.MiB)
			continue
		}
		if !countOwnEngine && entry.Engine == hostStartEngine(device) {
			continue
		}
		pending += min(math.MaxUint64-pending, entry.MiB)
	}
	if need == 0 {
		need, err = check(pending)
		if err != nil {
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, err := json.Marshal(hostStart{MiB: need, Worker: store.ThisWorker(), Expires: expires, Engine: hostStartEngine(device)})
	if err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(dir, prefix+"*.start")
	if err != nil {
		return nil, err
	}
	_, writeErr := f.Write(data)
	if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
		removeHostStart(f.Name())
		return nil, err
	}
	for _, p := range previous {
		removeHostStart(p)
	}
	return func() { removeHostStart(f.Name()) }, nil
}

// Forget a device while its lifecycle is still exclusive, so a late release
// cannot remove a new reservation for the same device.
func (l hostStarts) forget(device string) {
	files, err := os.ReadDir(string(l))
	if err == nil {
		prefix := hostStartPrefix(device)
		for _, f := range files {
			if strings.HasPrefix(f.Name(), prefix) && strings.HasSuffix(f.Name(), ".start") {
				removeHostStart(filepath.Join(string(l), f.Name()))
			}
		}
	}
}

func removeHostStart(path string) {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		logx.For("backend").Warn("could not remove a cold start reservation", "event", "capacity.reservation", "err", err.Error())
	}
}

func memoryNeeded(available, need, pending uint64) bool {
	return available < need || available-need < pending
}
