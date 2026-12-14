package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/logx"
)

type androidSpare struct {
	Model   string `json:"model"`
	Runtime string `json:"runtime"`
	Session string `json:"session,omitempty"` // the deterministic group the session would otherwise own
	Ready   bool   `json:"ready,omitempty"`
	Discard bool   `json:"discard,omitempty"`
	Slot    int    `json:"snapshot_slot,omitempty"` // snapshot_reset: the instance whose snapshot the device comes back from
	Parked  bool   `json:"parked,omitempty"`        // stopped until the pool restores it from its snapshot
	Ending  bool   `json:"ending,omitempty"`        // its session is releasing it: the lease no longer lets calls through
}

type androidSpares map[string]androidSpare

func (s androidSpares) leasedDevice(sessionGroup string) string {
	for id, spare := range s {
		if spare.Session == sessionGroup {
			return id
		}
	}
	return ""
}

func (s androidSpares) hasUnleased() bool {
	for _, spare := range s {
		if spare.Session == "" {
			return true
		}
	}
	return false
}

func (a *Android) spareRecordsPath() string {
	switch {
	case a.cfg.IsEmulator():
		return filepath.Join(a.state, "emulator-spares.json")
	case a.cfg.IsPhysical():
		return filepath.Join(a.state, "physical-spares.json") // never written: phones have no pool
	}
	return filepath.Join(a.state, "spares.json")
}

func (a *Android) readSpareRecords() (androidSpares, error) {
	spares := make(androidSpares)
	data, err := os.ReadFile(a.spareRecordsPath())
	if errors.Is(err, os.ErrNotExist) {
		return spares, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read Android spare records: %w", err)
	}
	if err := json.Unmarshal(data, &spares); err != nil || spares == nil {
		return nil, errors.New("invalid Android spare records")
	}
	sessions := make(map[string]bool)
	for id, spare := range spares {
		if !a.owns(id) || spare.Model == "" || spare.Runtime == "" || spare.Slot < 0 ||
			(spare.Parked && (spare.Session != "" || spare.Ready || spare.Slot == 0)) || (spare.Ending && spare.Session == "") {
			return nil, errors.New("invalid Android spare record")
		}
		if spare.Session != "" {
			if !a.owns(spare.Session) || sessions[spare.Session] || !spare.Ready || spare.Discard {
				return nil, errors.New("invalid Android spare lease")
			}
			sessions[spare.Session] = true
		}
	}
	return spares, nil
}

// Write under the engine lock. Readers in other processes see the whole old or new record, including a lease.
func (a *Android) writeSpareRecords(spares androidSpares) error {
	data, err := json.Marshal(spares)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(a.state, ".spares-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(data)
	if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), a.spareRecordsPath()); err != nil {
		return err
	}
	// The lease must survive a local crash even when the Android device stays up.
	dir, err := os.Open(a.state)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

func (a *Android) takeSpare(ctx context.Context, groups []androidVMGroup, spares androidSpares, session, model string) (Device, error) {
	log := logx.For("android")
	reason := "no ready spare"
	switch {
	case a.cfg.Pool.Size == 0:
		reason = "pool disabled"
	case model != a.cfg.PoolModel():
		reason = "different model"
	default:
		for _, id := range slices.Sorted(maps.Keys(spares)) {
			s := spares[id]
			if s.Session != "" || s.Discard || !s.Ready || s.Model != model || s.Runtime != a.runtime() {
				continue
			}
			serial := a.runningSpare(findAndroidVM(groups, id), s.Model)
			if serial == "" {
				reason = "spare group is gone or stopped"
				continue
			}
			if _, err := a.bootedTransport(ctx, id, serial); err != nil {
				if ctx.Err() != nil {
					return Device{}, ctx.Err()
				}
				s.Discard = true
				spares[id] = s
				if err := a.writeSpareRecords(spares); err != nil {
					return Device{}, err
				}
				reason = "spare failed boot check"
				continue
			}
			s.Session = session
			spares[id] = s
			if err := a.writeSpareRecords(spares); err != nil {
				return Device{}, err
			}
			log.Info("leased ready Android device", "event", "pool.take", "device", id, "model", model, "reason", "ready spare")
			return Device{ID: id, Name: model, Runtime: s.Runtime, State: "running"}, nil
		}
	}
	log.Info("creating Android device on demand", "event", "pool.miss", "model", model, "reason", reason)
	return Device{}, nil
}

func (a *Android) runningSpare(g *androidVMGroup, model string) string {
	if g == nil || len(g.Instances) != 1 {
		return ""
	}
	inst := g.Instances[0]
	num := inst.number()
	if !strings.EqualFold(inst.Status, "running") || inst.modelID() != androidModelID(model) ||
		num < a.cfg.InstanceBase || num >= a.cfg.InstanceBase+a.cfg.MaxInstances {
		return ""
	}
	serial, _ := a.vm().serial(inst)
	return serial
}

func (a *Android) evictSpare(ctx context.Context, groups []androidVMGroup, spares androidSpares, memory bool) (int, error) {
	// Prefer a parked group (stopped, it costs a snapshot but no ready device), then one already through boot, since
	// stopping it does not have to wait for an in-flight start to exit.
	rank := func(s androidSpare) int {
		switch {
		case s.Parked:
			return 0
		case s.Ready:
			return 1
		}
		return 2
	}
	for pass := range 3 {
		for i, g := range groups {
			s, ok := spares[g.Name]
			if !ok || s.Session != "" || rank(s) != pass || len(g.Instances) != 1 {
				continue
			}
			if memory && (s.Parked || !s.Ready || !strings.EqualFold(g.Instances[0].Status, "running")) {
				continue
			}
			remaining := append(slices.Clone(groups[:i]), groups[i+1:]...)
			if num := a.freeSlot(remaining); num != 0 {
				if err := a.retireSpare(ctx, spares, g.Name); err != nil {
					return 0, err
				}
				return num, nil
			}
		}
	}
	return 0, nil
}

func (a *Android) retireSpare(ctx context.Context, spares androidSpares, id string) error {
	s := spares[id]
	if !s.Discard {
		// Tell an active filler to stop waiting before taking the device lock. A restart must also finish the removal.
		s.Discard = true
		spares[id] = s
		if err := a.writeSpareRecords(spares); err != nil {
			return err
		}
	}
	if err := a.releaseGroup(ctx, Device{ID: id}); err != nil {
		return err
	}
	delete(spares, id)
	return a.writeSpareRecords(spares)
}

func (a *Android) PoolStatus(ctx context.Context) (PoolStatus, error) {
	status := PoolStatus{Size: a.cfg.Pool.Size, Model: a.cfg.PoolModel(), Runtime: a.runtime()}
	if err := ctx.Err(); err != nil {
		return status, err
	}
	spares, err := a.readSpareRecords()
	if err != nil {
		return status, err
	}
	for _, s := range spares {
		switch {
		case s.Session != "":
			status.Leased++
		case s.Discard || s.Parked || s.Model != status.Model || s.Runtime != status.Runtime || status.Size == 0:
		case s.Ready:
			status.Ready++
		default:
			status.Filling++
		}
	}
	if status.Ready < status.Size {
		switch {
		case status.Filling > 0:
			status.Note = "booting an Android spare"
		default:
			if note := a.poolNote.Load(); note != nil {
				status.Note = *note
			}
			if status.Note == "" {
				status.Note = "waiting for the next pool check"
			}
		}
	}
	return status, nil
}

func (a *Android) StartPool(ctx context.Context) {
	// devices the previous Android engine left running (an engine switch with sessions or spares up) hold memory
	a.retireOtherEngines(ctx)
	// an update that pins a new scrcpy server version fetches it at start rather than at the first live screen
	if _, err := a.verifiedScrcpyServer(); errors.Is(err, errScrcpyMissing) {
		a.fetchScrcpyServerLater()
	}
	if a.cfg.Pool.Size == 0 {
		spares, err := a.readSpareRecords()
		if err == nil && !spares.hasUnleased() {
			return
		}
	}
	every := config.Dur(a.cfg.Pool.CheckEvery)
	delay := every
	for ctx.Err() == nil {
		note, err := a.poolTick(ctx)
		if ctx.Err() != nil {
			return
		}
		if a.cfg.Pool.Size == 0 && note == "" && err == nil {
			return
		}
		previous := a.poolNote.Swap(&note)
		if note != "" && (previous == nil || *previous != note) {
			log := logx.For("android")
			if err == nil {
				log.Info("Android spare pool waiting", "event", "pool.wait", "reason", note)
			} else {
				log.Warn("Android spare pool check failed", "event", "pool.failure", "reason", note, "detail", androidPoolError(err))
			}
		}
		if err != nil {
			ceiling := max(every, a.bootTimeout())
			delay += min(delay, ceiling-delay)
		} else {
			delay = every
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

func androidPoolError(err error) string {
	var exit *exec.ExitError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "command deadline exceeded"
	case errors.Is(err, context.Canceled):
		return "command canceled"
	case errors.As(err, &exit):
		return fmt.Sprintf("command exited with status %d", exit.ExitCode())
	default:
		return "invalid or unavailable engine state"
	}
}

func (a *Android) poolTick(ctx context.Context) (string, error) {
	// Hold this across boot so another process can claim devices but cannot start a second fill or reconcile this one.
	unlock, busy, err := a.tryLock(ctx, "pool-fill")
	if err != nil {
		return "cannot lock the spare pool", err
	}
	if busy {
		return "another process is checking the pool", nil
	}
	defer unlock()
	d, restore, note, err := a.prepareSpare(ctx)
	if d.ID == "" {
		return note, err
	}
	slot := 0
	switch {
	case err != nil:
	case restore:
		if err = a.restoreSpare(ctx, d); err != nil {
			note = "spare did not come back from its snapshot"
		}
	default:
		err = a.bootSpare(ctx, d)
		if err != nil {
			note = "spare did not complete Android boot"
		} else if a.snapshotReset() {
			slot, err = a.takeSpareSnapshot(ctx, d)
			if err != nil {
				note = "spare did not answer after its snapshot"
			}
		}
	}
	if ctx.Err() != nil {
		return note, ctx.Err()
	}
	discarded, finishErr := a.finishSpare(ctx, d.ID, err == nil, slot)
	if finishErr != nil {
		return "cannot finish spare reservation or removal", errors.Join(err, finishErr)
	}
	if discarded {
		return "a session needed the spare's slot", nil
	}
	return note, err
}

// prepareSpare reserves the pool's next device: a parked one to restore from its snapshot (restore), or a new group.
func (a *Android) prepareSpare(ctx context.Context) (d Device, restore bool, note string, err error) {
	ctx, cancel := context.WithTimeout(ctx, a.bootTimeout())
	defer cancel()
	unlock, busy, err := a.tryLock(ctx, "engine")
	if err != nil {
		return Device{}, false, "cannot lock the Android engine", err
	}
	if busy {
		return Device{}, false, "Android engine is busy", nil
	}
	defer unlock()
	if note, err := a.spareSessionPriority(ctx); note != "" {
		return Device{}, false, note, err
	}
	spares, err := a.readSpareRecords()
	if err != nil {
		return Device{}, false, "cannot read spare records", err
	}
	if a.cfg.Pool.Size == 0 && !spares.hasUnleased() {
		return Device{}, false, "", nil
	}
	groups, err := a.fleet(ctx)
	if err != nil {
		return Device{}, false, "cannot read " + a.engineName() + " fleet", err
	}
	ready, groups, err := a.reconcileSpares(ctx, groups, spares)
	if err != nil {
		return Device{}, false, "cannot reconcile Android spares", err
	}
	if ready >= a.cfg.Pool.Size {
		return Device{}, false, "", nil
	}
	parked := ""
	for _, id := range slices.Sorted(maps.Keys(spares)) {
		if spares[id].Parked {
			parked = id // reconcileSpares kept only parked devices the pool can restore
			break
		}
	}
	num := 0
	if parked == "" {
		if num = a.freeSlot(groups); num == 0 {
			return Device{}, false, "no free " + a.engineName() + " instance slot", nil
		}
	}
	out, err := a.output(ctx, "Android host memory", a.meminfoCommand())
	if err != nil {
		return Device{}, false, "cannot read host MemAvailable", err
	}
	available, err := androidMemAvailableMB(out)
	if err != nil {
		return Device{}, false, "invalid host MemAvailable", err
	}
	if available < uint64(a.cfg.MemoryMB)+uint64(a.cfg.Pool.ReserveMB) {
		return Device{}, false, "host memory would fall below the Android reserve", nil
	}
	if err := a.hostRoom(ctx, groups, spares); err != nil {
		var room RoomError
		var memory androidMemoryLimit
		if errors.As(err, &room) || errors.As(err, &memory) {
			return Device{}, false, err.Error(), nil
		}
		return Device{}, false, "cannot check Android host capacity", err
	}
	if err := a.vm().image(ctx); err != nil {
		note := "Android image missing or inaccessible"
		if !a.cfg.IsEmulator() {
			note += "; run graftdeck android-image fetch"
		}
		return Device{}, false, note, err
	}
	if note, err := a.spareSessionPriority(ctx); note != "" {
		return Device{}, false, note, err
	}
	if parked != "" {
		// No longer parked: a crash from here on leaves a stopped, unready record, which the next check removes.
		s := spares[parked]
		s.Parked = false
		spares[parked] = s
		if err := a.writeSpareRecords(spares); err != nil {
			return Device{}, false, "cannot record spare reservation", err
		}
		return Device{ID: parked, Name: s.Model, Runtime: s.Runtime, State: "stopped"}, true, "", nil
	}
	var random [10]byte
	rand.Read(random[:])
	id := fmt.Sprintf("%s%x", a.groupPrefix, random)
	if _, exists := spares[id]; exists || findAndroidVM(groups, id) != nil {
		return Device{}, false, "generated an existing spare ID", errors.New("Android spare ID collision")
	}
	model := a.cfg.PoolModel()
	spares[id] = androidSpare{Model: model, Runtime: a.runtime()}
	// Record first so that a partial create can be found after a crash.
	if err := a.writeSpareRecords(spares); err != nil {
		return Device{}, false, "cannot record spare reservation", err
	}
	if note, err := a.spareSessionPriority(ctx); note != "" {
		delete(spares, id)
		return Device{}, false, note, errors.Join(err, a.writeSpareRecords(spares))
	}
	d, err = a.createGroup(ctx, id, model, num)
	if err != nil {
		return d, false, "cannot create Android spare", err
	}
	return d, false, "", nil
}

// adoptable: a running spare that was not ready yet when a Graftdeck process stopped (the fill lock keeps a running
// fill from being reconciled) may have stopped inside a snapshot restore or take, with adbd still root or the clock
// at the snapshot's time. An interrupted restore (the spare has a slot) is not adopted, and any other spare only with
// adbd under its own user, as a cold boot leaves it, and (with snapshot_reset) its clock within 2 s of the host's.
func (a *Android) adoptable(ctx context.Context, s androidSpare, t string) error {
	if a.cfg.IsEmulator() {
		return nil
	}
	if s.Slot > 0 {
		return errors.New("its snapshot restore was interrupted")
	}
	probe, cancel := context.WithTimeout(ctx, a.probeTimeout())
	defer cancel()
	uid, err := a.output(probe, "adbd user", a.guest(t, "id", "-u"))
	if err == nil && uid == "0" {
		err = errors.New("adbd runs as root")
	}
	if err != nil || !a.snapshotReset() {
		return err
	}
	// a first snapshot take that stopped before its clock was set back leaves the clock at the take's time
	offset, err := a.clockOffset(probe, t)
	if err == nil && (offset < -2 || offset > 2) {
		err = fmt.Errorf("its clock is %d s off", offset)
	}
	return err
}

func (a *Android) spareSessionPriority(ctx context.Context) (string, error) {
	unlock, busy, err := a.tryLock(ctx, "session-create")
	if err != nil {
		return "cannot check for waiting Android sessions", err
	}
	if busy {
		return "Android session is waiting for the engine", nil
	}
	unlock()
	return "", nil
}

func (a *Android) reconcileSpares(ctx context.Context, groups []androidVMGroup, spares androidSpares) (int, []androidVMGroup, error) {
	ready := 0
	for _, id := range slices.Sorted(maps.Keys(spares)) {
		s := spares[id]
		if s.Session != "" || a.keepParked(findAndroidVM(groups, id), s) {
			continue
		}
		serial := a.runningSpare(findAndroidVM(groups, id), s.Model)
		if !s.Discard && serial != "" && ready < a.cfg.Pool.Size && s.Model == a.cfg.PoolModel() && s.Runtime == a.runtime() {
			// A fresh process repeats the boot check before adopting a recorded group.
			if _, known := a.addresses.Load(id); !s.Ready || !known {
				t, err := a.bootedTransport(ctx, id, serial)
				if err == nil && !s.Ready {
					err = a.adoptable(ctx, s, t)
				}
				if err == nil {
					if a.cfg.KeepAwake && !s.Ready {
						a.keepAwake(ctx, Device{ID: id}, t)
					}
					a.addresses.Store(id, serial)
					if !s.Ready {
						s.Ready = true
						spares[id] = s
						if err := a.writeSpareRecords(spares); err != nil {
							return 0, nil, err
						}
					}
				} else {
					logx.For("android").Info("not adopting the Android spare", "event", "pool.adopt", "device", id,
						"ready", s.Ready, "slot", s.Slot, "err", err.Error())
					serial = ""
				}
			}
			if serial != "" {
				ready++
				continue
			}
		}
		if g := findAndroidVM(groups, id); serial != "" && !s.Discard && s.Slot > 0 && a.snapshotReset() &&
			s.Model == a.cfg.PoolModel() && s.Runtime == a.runtime() && g != nil && len(g.Instances) == 1 {
			// One ready device more than the pool needs, with a snapshot: stopped, it holds no memory and the pool can
			// restore it later, where removing it threw its snapshot away.
			if err := (cuttlefishVM{a}).stop(ctx, id, g.Instances[0]); err == nil {
				s.Ready, s.Parked = false, true
				spares[id] = s
				if err := a.writeSpareRecords(spares); err != nil {
					return 0, nil, err
				}
				logx.For("android").Info("parked a ready Android spare the pool does not need", "event", "android.snapshot.park",
					"device", id, "slot", s.Slot, "from", "pool")
				continue
			}
		}
		logx.For("android").Info("removing an Android spare", "event", "pool.retire", "device", id, "ready", s.Ready,
			"discard", s.Discard, "running", serial != "", "pool_ready", ready, "pool_size", a.cfg.Pool.Size)
		if err := a.retireSpare(ctx, spares, id); err != nil {
			return 0, nil, err
		}
		groups = slices.DeleteFunc(groups, func(g androidVMGroup) bool { return g.Name == id })
	}
	return ready, groups, nil
}

func androidMemAvailableMB(meminfo string) (uint64, error) {
	for line := range strings.SplitSeq(meminfo, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != "MemAvailable:" {
			continue
		}
		if len(fields) == 3 && fields[2] == "kB" {
			if kb, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
				return kb / 1024, nil
			}
		}
		break
	}
	return 0, errors.New("missing or invalid MemAvailable in meminfo")
}

func (a *Android) bootSpare(ctx context.Context, d Device) error {
	return a.whileSpare(ctx, d.ID, func(ctx context.Context) error { return a.boot(ctx, d, a.spareStartFlags()) })
}

// whileSpare runs fn until it returns or a session claims the spare's slot (its record gone or marked Discard).
func (a *Android) whileSpare(ctx context.Context, id string, fn func(context.Context) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(a.bootPoll())
		defer ticker.Stop()
		for {
			spares, err := a.readSpareRecords()
			s, exists := spares[id]
			if err != nil || !exists || s.Discard {
				cancel()
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	err := fn(ctx)
	cancel()
	<-done
	return err
}

// finishSpare marks a booted spare ready, with the slot of the snapshot it was restored from or just took (0: none).
func (a *Android) finishSpare(ctx context.Context, id string, booted bool, slot int) (discarded bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, a.bootTimeout())
	defer cancel()
	unlock, err := a.lock(ctx, "engine", true)
	if err != nil {
		return false, err
	}
	defer unlock()
	spares, err := a.readSpareRecords()
	if err != nil {
		return false, err
	}
	s, exists := spares[id]
	if !exists {
		return true, nil
	}
	if s.Discard || !booted {
		return s.Discard, a.retireSpare(ctx, spares, id)
	}
	s.Ready = true
	if slot > 0 {
		s.Slot = slot
	}
	spares[id] = s
	return false, a.writeSpareRecords(spares)
}

var _ Pooler = (*Android)(nil)
