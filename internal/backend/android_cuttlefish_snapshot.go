package backend

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/logx"
)

// Snapshot reset (backend.android.snapshot_reset): a device the pool made keeps its Cuttlefish group, and a release
// brings it back from a snapshot of its first boot instead of removing it for a cold boot. On a Windows 11 test PC
// (Cuttlefish 1.57.15, Android 17 AOSP, 2 vCPU, 4 GB; 13 Dec 2026) a restore reached boot_completed in 6.9–9.8 s at
// 0.08–0.10 cores, a cold boot in 39–41 s at ~2 cores. Each restore was a clean device: a file written after the
// snapshot was gone, one written before it was there.
//
// A snapshot only restores into its own group and instance number: one from instance 9 refused instance 10
// (Expected "target_num" == "snapshot_num" but was 10 vs 9), and one whose group was removed could not open the
// group's home (failed to open /var/tmp/cvd/.../home/.../fetch.log). So the group stays for as long as its snapshot
// does, and there is one snapshot per instance slot.

// Snapshots need these at the device's first start (assemble_cvd's CheckSnapshotCompatible wants virtiofs and USB off
// and the 2D guest_swiftshader GPU; 1.57.15's help text calls the first --snapshot_compat, but the flag is
// --snapshot_compatible). They did not slow the cold boot on the test PC (39.4 s against 41.0 s) and drew the same
// way (ro.hardware.egl=angle).
var cuttlefishSnapshotFlags = []string{"--snapshot_compatible", "--enable_virtiofs=false", "--enable_usb=false", "--gpu_mode=guest_swiftshader"}

const (
	// snapshot_take wrote ~4.1 GB (the device's RAM) in 8.2 s on the test PC; the rest is room for slower disks.
	androidSnapshotTakeLimit = 2 * time.Minute
	// A restore, its clock fix and the transport check. Restores reached boot_completed in 6.9–9.8 s on the test PC;
	// the limit leaves the rest of Release's two minutes for the fallback (stop and remove the device).
	androidSnapshotRestoreLimit = time.Minute
	// How long a first boot may take to show the home screen before its snapshot is taken anyway.
	androidHomeWait = time.Minute
)

// snapshotReset: pool devices keep their groups and come back from snapshots. It needs the pool, whose spares are
// the only devices with snapshots, and Cuttlefish.
func (a *Android) snapshotReset() bool {
	return a.cfg.SnapshotReset == "on" && !a.cfg.IsEmulator() && a.cfg.Pool.Size > 0
}

// spareStartFlags are the extra cvd start words of a pool device.
func (a *Android) spareStartFlags() string {
	if !a.snapshotReset() {
		return ""
	}
	return " " + androidWords(cuttlefishSnapshotFlags...)
}

// snapshotPath is a slot's directory on the engine host: the snapshot itself (snapshot/) and the record of what it
// was made from (made-from). One per instance number bounds the disk to max_instances snapshots of the device's RAM.
func (a *Android) snapshotPath(num int) string {
	return shellPath(path.Join(a.cfg.Workspace, ".snapshots", "slot-"+strconv.Itoa(num)))
}

func (a *Android) cvdSnapshotTake(group string, num int) string {
	// snapshot_util_cvd replaces an existing snapshot path only with --force, and removes what a failed take wrote
	// (cleanup_snapshot_path defaults to true).
	return "umask 077; slot=" + a.snapshotPath(num) + `; rm -rf -- "$slot" && mkdir -p -- "$slot" && exec ` +
		a.groupCommand(group, "snapshot_take", "--auto_suspend") + ` --snapshot_path="$slot/snapshot"`
}

// snapshotSource names what a slot's snapshot is made from. A restore takes the device's settings from the snapshot
// (assemble_cvd loads the saved assembly/cuttlefish_config.json and skips the launch flags), so a changed model, CPU
// count, memory or any other start flag would go unseen: the record covers the whole cold start line, and the
// fetched image's resolved directory is added by the shell.
func (a *Android) snapshotSource(group, model string, num int) string {
	sum := sha256.Sum256([]byte(a.cvdLaunch(group, model, group, a.spareStartFlags())))
	return fmt.Sprintf("group=%s instance=%d build=%s start=%x", group, num, a.cfg.Build, sum[:8])
}

func (a *Android) snapshotRecord(group, model string, num int) string {
	return "umask 077; slot=" + a.snapshotPath(num) + "; p=" + a.imagePath() + ` || exit
[ -s "$slot/snapshot/assembly/cuttlefish_config.json" ] || { echo "snapshot_take wrote no assembly/cuttlefish_config.json" >&2; exit 1; }
printf '%s image=%s\n' ` + shellQuote(a.snapshotSource(group, model, num)) + ` "$p" > "$slot/made-from.new" && mv -f -- "$slot/made-from.new" "$slot/made-from"`
}

// snapshotCheck prints ok, missing or stale.
func (a *Android) snapshotCheck(group, model string, num int) string {
	return "slot=" + a.snapshotPath(num) + "; p=" + a.imagePath() + ` || exit
if [ ! -f "$slot/made-from" ] || [ ! -s "$slot/snapshot/assembly/cuttlefish_config.json" ]; then echo missing
elif [ "$(cat "$slot/made-from")" = ` + shellQuote(a.snapshotSource(group, model, num)) + `" image=$p" ]; then echo ok
else echo stale; fi`
}

// cvdRestore starts a stopped group from its slot's snapshot with the group's cold start line plus --snapshot_path.
// The systemd scope gets a unit of its own: the scope of the start before may not be collected yet.
func (a *Android) cvdRestore(group, model string, num int) string {
	unit := fmt.Sprintf("%s-r%d", group, time.Now().UnixNano())
	return "slot=" + a.snapshotPath(num) + "; " +
		a.cvdLaunch(group, model, unit, a.spareStartFlags()+` --snapshot_path="$slot/snapshot"`)
}

// clockOffset is the guest clock minus the engine host's, in whole seconds.
func (a *Android) clockOffset(ctx context.Context, transport string) (int64, error) {
	out, err := a.output(ctx, "Android clock", `printf '%s ' "$(date +%s)" && `+a.guest(transport, "date", "+%s"))
	if err != nil {
		return 0, err
	}
	fields := strings.Fields(out)
	if len(fields) == 2 {
		host, hostErr := strconv.ParseInt(fields[0], 10, 64)
		guest, guestErr := strconv.ParseInt(fields[1], 10, 64)
		if hostErr == nil && guestErr == nil {
			return guest - host, nil
		}
	}
	return 0, fmt.Errorf("invalid Android clock reading %q", out)
}

// setClockCommand sets the guest clock to the engine host's; toybox date takes @seconds and needs a root adbd.
func (a *Android) setClockCommand(transport string) string {
	return "exec " + a.adbArgs("-t", transport, "shell") + ` "'date' '-u' '@'$(date +%s)"`
}

// switchADBD runs adb root or unroot, up to three times: adbd restarting under a just-switched device once answered
// "adb: unable to connect for unroot: closed" (test PC, 13 Dec 2026), so a failed try looks the transport up again.
func (a *Android) switchADBD(ctx context.Context, group, serial, t, verb string) (string, error) {
	var err error
	for try := 1; ; try++ {
		if _, err = a.output(ctx, "adb "+verb, a.adbdCommand(t, verb)); err == nil || try == 3 {
			return t, err
		}
		select {
		case <-ctx.Done():
			return t, errors.Join(err, ctx.Err())
		case <-time.After(a.bootPoll()):
		}
		if fresh, lookErr := a.bootedTransport(ctx, group, serial); lookErr == nil {
			t = fresh
		}
	}
}

func (a *Android) adbdCommand(transport, verb string) string {
	return "exec " + a.adbArgs("-t", transport, verb)
}

func (a *Android) waitBooted(ctx context.Context, group, serial string) (string, error) {
	for {
		t, err := a.bootedTransport(ctx, group, serial)
		if err == nil {
			return t, nil
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("waiting for Android sys.boot_completed on %s: %w", serial, errors.Join(ctx.Err(), err))
		case <-time.After(a.bootPoll()):
		}
	}
}

// awaitADBUser waits for adbd to come back after adb root or unroot: each restarts it, and the device returns under
// a new transport ID.
func (a *Android) awaitADBUser(ctx context.Context, group, serial string, root bool) (string, error) {
	for {
		t, err := a.bootedTransport(ctx, group, serial)
		if err == nil {
			var uid string
			probe, cancel := context.WithTimeout(ctx, a.probeTimeout())
			uid, err = a.output(probe, "adbd user", a.guest(t, "id", "-u"))
			cancel()
			if err == nil && (uid == "0") == root {
				return t, nil
			}
			if err == nil {
				err = fmt.Errorf("adbd runs as user %s", uid)
			}
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("waiting for adbd to restart (root %t) on %s: %w", root, serial, errors.Join(ctx.Err(), err))
		case <-time.After(a.bootPoll()):
		}
	}
}

// fixClock: the guest clock stays at the snapshot's time and does not correct itself (8–54 s behind on the test
// PC's restores, and in service as far behind as the snapshot is old). adb root, date -u @<host seconds> and adb
// unroot brought it within 0–1 s on the userdebug image.
func (a *Android) fixClock(ctx context.Context, group, serial, t string) (string, error) {
	start := time.Now()
	before, err := a.clockOffset(ctx, t)
	if err != nil {
		return t, err
	}
	fail := func(err error) (string, error) {
		return t, fmt.Errorf("Android clock %d s off: %w", before, err)
	}
	after := before
	// A second try: once on the Windows test PC (13 Dec 2026) date exited 0 on a restored device and the clock stayed
	// -716 s off (-718 before), while the same device's earlier restore had set it (-613 to -1). What date printed is
	// logged, so a next time shows why.
	for try := 1; (after < -1 || after > 1) && try <= 2; try++ {
		if t, err = a.switchADBD(ctx, group, serial, t, "root"); err != nil {
			return fail(err)
		}
		if t, err = a.awaitADBUser(ctx, group, serial, true); err != nil {
			return fail(err)
		}
		said, setErr := a.output(ctx, "set Android clock", a.setClockCommand(t))
		// adbd goes back to its own user even when the clock was not set: a session gets the device as a cold boot leaves it
		if t, err = a.switchADBD(ctx, group, serial, t, "unroot"); err != nil {
			return fail(errors.Join(setErr, err))
		}
		if t, err = a.awaitADBUser(ctx, group, serial, false); err != nil || setErr != nil {
			return fail(errors.Join(setErr, err))
		}
		if after, err = a.clockOffset(ctx, t); err != nil {
			return fail(err)
		}
		if after < -1 || after > 1 {
			logx.For("android").Warn("Android clock not set", "event", "android.snapshot.clock_retry", "device", group, "try", try,
				"offset_s", after, "date_said", strings.TrimSpace(said))
		}
	}
	logx.For("android").Info("Android clock checked", "event", "android.snapshot.clock", "device", group,
		"offset_before_s", before, "offset_after_s", after, "duration_ms", time.Since(start).Milliseconds())
	if after < -1 || after > 1 {
		return t, fmt.Errorf("Android clock still %d s off after setting it", after)
	}
	return t, nil
}

// androidHomeScreen succeeds once the HOME activity is resumed. The snapshot is taken there rather than at
// boot_completed: a snapshot of a launcher still starting would replay that start's work on every restore.
const androidHomeScreen = `h=$(cmd package resolve-activity --brief -a android.intent.action.MAIN -c android.intent.category.HOME | tail -n 1); ` +
	`h=${h%%/*}; [ -n "$h" ] && dumpsys activity activities | grep -F ResumedActivity | grep -qF "$h/"`

func (a *Android) waitHome(ctx context.Context, group, serial string) bool {
	ctx, cancel := context.WithTimeout(ctx, androidHomeWait)
	defer cancel()
	for {
		if t, err := a.bootedTransport(ctx, group, serial); err == nil {
			probe, done := context.WithTimeout(ctx, a.probeTimeout())
			_, err = a.output(probe, "Android home screen", a.guest(t, "sh", "-c", androidHomeScreen))
			done()
			if err == nil {
				return true
			}
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(a.bootPoll()):
		}
	}
}

// snapshotDevice reads a group's one instance, its model and its ADB address.
func (a *Android) snapshotDevice(ctx context.Context, id string) (androidVMInstance, string, string, error) {
	groups, err := a.fleet(ctx)
	if err != nil {
		return androidVMInstance{}, "", "", err
	}
	g := findAndroidVM(groups, id)
	if g == nil || len(g.Instances) != 1 {
		return androidVMInstance{}, "", "", errors.New("Android device must be one Cuttlefish instance")
	}
	inst := g.Instances[0]
	model := a.model(inst)
	if _, ok := a.cfg.Models[model]; !ok {
		return inst, "", "", fmt.Errorf("Android device model for %s is missing from configuration", id)
	}
	serial, err := cuttlefishVM{a}.serial(inst)
	return inst, model, serial, err
}

// takeSpareSnapshot snapshots a spare that just booted. It returns the slot, or 0 when the spare stays a ready device
// without a snapshot (its release then removes it, as without snapshot_reset); an error means the spare is unusable.
func (a *Android) takeSpareSnapshot(ctx context.Context, d Device) (int, error) {
	log := logx.For("android")
	start := time.Now()
	var num int
	var serial string
	var home bool
	var take time.Duration
	err := a.whileSpare(ctx, d.ID, func(ctx context.Context) error {
		unlock, err := a.lock(ctx, d.ID, true)
		if err != nil {
			return err
		}
		defer unlock()
		var inst androidVMInstance
		var model string
		inst, model, serial, err = a.snapshotDevice(ctx, d.ID)
		if err != nil {
			return err
		}
		num = inst.number()
		home = a.waitHome(ctx, d.ID, serial)
		takeStart := time.Now()
		takeCtx, cancel := context.WithTimeout(ctx, androidSnapshotTakeLimit)
		_, err = a.output(takeCtx, "cvd snapshot_take", a.cvdSnapshotTake(d.ID, num))
		cancel()
		take = time.Since(takeStart)
		if err != nil {
			return err
		}
		// --auto_suspend stopped the device while the snapshot was written; it must answer again with the right time
		settle, cancel := context.WithTimeout(ctx, androidSnapshotRestoreLimit)
		defer cancel()
		t, err := a.waitBooted(settle, d.ID, serial)
		if err == nil {
			t, err = a.fixClock(settle, d.ID, serial, t)
		}
		if err == nil {
			_, err = a.bootedTransport(settle, d.ID, serial)
		}
		if err == nil {
			_, err = a.output(settle, "record Android snapshot", a.snapshotRecord(d.ID, model, num))
		}
		return err
	})
	if err == nil {
		log.Info("took the Android spare's snapshot", "event", "android.snapshot.take", "device", d.ID, "slot", num,
			"home_screen", home, "take_ms", take.Milliseconds(), "duration_ms", time.Since(start).Milliseconds())
		return num, nil
	}
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	log.Warn("could not snapshot the Android spare; it stays without one", "event", "android.snapshot.take", "device", d.ID,
		"slot", num, "duration_ms", time.Since(start).Milliseconds(), "err", err.Error())
	// The spare is kept only if it still answers as a cold-booted device does: booted, its own serial, adbd not root.
	return 0, a.whileSpare(ctx, d.ID, func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, androidSnapshotRestoreLimit)
		defer cancel()
		unlock, err := a.lock(ctx, d.ID, true)
		if err != nil {
			return err
		}
		defer unlock()
		if num > 0 {
			if _, err := a.output(ctx, "remove Android snapshot", "rm -rf -- "+a.snapshotPath(num)); err != nil {
				return err
			}
		}
		if serial == "" {
			return errors.New("Android spare has no ADB address")
		}
		_, err = a.awaitADBUser(ctx, d.ID, serial, false)
		return err
	})
}

// retireTransport drops the device's ADB transport before the device is stopped for a reset or parked. ADB can keep a
// TCP endpoint's transport, and its ID, across a reconnect, so a command that picked the ID while the session's lease
// held could otherwise reach the device after the reset, when it may be the next session's; the next boot check
// connects again under a new ID. A transport that ADB still lists fails the reset (the device is then removed).
func (a *Android) retireTransport(ctx context.Context, id, serial string) error {
	a.addresses.Delete(id)
	out, err := a.output(ctx, "adb disconnect", a.disconnectCommand(serial))
	if err != nil {
		return err
	}
	for line := range strings.SplitSeq(out, "\n") {
		if fields := strings.Fields(line); len(fields) > 0 && fields[0] == serial {
			return fmt.Errorf("ADB still lists %s after disconnecting it", serial)
		}
	}
	return nil
}

// restoreDevice brings a device back to its slot's snapshot. The caller holds its device lock and a spare record that
// keeps the pool away from it: a lease, or a fill's reservation.
func (a *Android) restoreDevice(ctx context.Context, id, from string) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, androidSnapshotRestoreLimit)
	defer cancel()
	start := time.Now()
	inst, model, serial, err := a.snapshotDevice(ctx, id)
	if err != nil {
		return 0, err
	}
	num := inst.number()
	state, err := a.output(ctx, "check Android snapshot", a.snapshotCheck(id, model, num))
	if err != nil {
		return num, err
	}
	if state != "ok" {
		return num, fmt.Errorf("the slot's snapshot is %s", state)
	}
	if err := a.retireTransport(ctx, id, serial); err != nil {
		return num, err
	}
	if err := (cuttlefishVM{a}).stop(ctx, id, inst); err != nil {
		return num, err
	}
	stopped := time.Now()
	if _, err := a.output(ctx, "cvd start from snapshot", a.cvdRestore(id, model, num)); err != nil {
		return num, err
	}
	t, err := a.waitBooted(ctx, id, serial)
	if err != nil {
		return num, err
	}
	booted := time.Now()
	if _, err := a.fixClock(ctx, id, serial, t); err != nil {
		return num, err
	}
	// as after any boot: the transport's guest serial must be this group's
	if t, err = a.bootedTransport(ctx, id, serial); err != nil {
		return num, err
	}
	if a.cfg.KeepAwake {
		a.keepAwake(ctx, Device{ID: id}, t)
	}
	a.addresses.Store(id, serial)
	logx.For("android").Info("restored the Android device from its snapshot", "event", "android.snapshot.restore", "device", id,
		"slot", num, "from", from, "stop_ms", stopped.Sub(start).Milliseconds(), "boot_ms", booted.Sub(stopped).Milliseconds(),
		"settle_ms", time.Since(booted).Milliseconds(), "duration_ms", time.Since(start).Milliseconds())
	return num, nil
}

// restoreSpare brings a parked spare back for the pool.
func (a *Android) restoreSpare(ctx context.Context, d Device) error {
	return a.whileSpare(ctx, d.ID, func(ctx context.Context) error {
		unlock, err := a.lock(ctx, d.ID, true)
		if err != nil {
			return err
		}
		defer unlock()
		if _, err = a.restoreDevice(ctx, d.ID, "pool"); err != nil && ctx.Err() == nil {
			logx.For("android").Warn("could not restore the parked Android spare; removing it", "event", "android.snapshot.fallback",
				"device", d.ID, "from", "pool", "reason", "restore failed", "err", err.Error())
		}
		return err
	})
}

// releaseSnapshotDevice returns a released pool device to the pool from its snapshot. It reports false when Release
// is to remove the device as it does without snapshot_reset: the device has no snapshot, the switch or the pool is
// off, or the reset failed (logged with its reason).
func (a *Android) releaseSnapshotDevice(ctx context.Context, d Device) (bool, error) {
	if a.cfg.IsEmulator() {
		return false, nil
	}
	// Records that cannot be read say nothing of whose device this is: removing it could take another session's device.
	if spares, err := a.readSpareRecords(); err != nil {
		return true, err
	} else if spares[d.ID].Slot == 0 {
		return false, nil
	}
	unlock, err := a.lock(ctx, d.ID, true)
	if err != nil {
		return true, err
	}
	locked := true
	unlockOnce := func() {
		if locked {
			locked = false
			unlock()
		}
	}
	defer unlockOnce()
	log := logx.For("android")
	spares, err := a.readSpareRecords()
	if err != nil {
		return true, err
	}
	s, ok := spares[d.ID]
	if !ok || s.Slot == 0 {
		unlockOnce()
		return false, nil
	}
	// The group outlives its sessions, so a repeated or late release (a retry, the reaper) must not touch a device
	// that is back in the pool or leased to another session since.
	if session := leaseSession(ctx); s.Session == "" || session != "" && s.Session != a.group(session) {
		log.Info("Android device is already back in the pool", "event", "android.snapshot.release", "device", d.ID,
			"reason", "not leased to this session")
		return true, nil
	}
	// The lease ends before anything of the device changes: a call for the session that picks the device's ADB transport
	// from here on finds it ending (checkLease), and one that picked it before reaches only the device that is stopped
	// below. The record keeps its session, so the pool leaves the device alone, and a release retried after a crash
	// finds it.
	if err := a.updateSpare(ctx, d.ID, func(s *androidSpare) { s.Ending = true }); err != nil {
		return true, err
	}
	a.discardNFC(d.ID)
	// Nothing of the session reaches the next one: its project copy, UI references, live links and ADB address.
	a.forgetUIRefs(d.ID)
	if _, err := a.output(ctx, "remove Android workspace", "rm -rf -- "+a.workspacePath(d.ID)); err != nil {
		return true, err
	}
	a.addresses.Delete(d.ID)
	if err := os.RemoveAll(a.linksDir(d.ID)); err != nil {
		return true, err
	}
	fallback := func(reason string, err error) (bool, error) {
		args := []any{"event", "android.snapshot.fallback", "device", d.ID, "slot", s.Slot, "from", "release", "reason", reason}
		if err != nil {
			args = append(args, "err", err.Error())
		}
		log.Warn("removing the released Android device instead of restoring it", args...)
		unlockOnce()
		return false, nil
	}
	switch {
	case !a.snapshotReset():
		return fallback("snapshot_reset or the pool is off", nil)
	case s.Model != a.cfg.PoolModel() || s.Runtime != a.runtime():
		return fallback("the pool's model or image build changed", nil)
	}
	start := time.Now()
	// The pool's fill lock serializes this choice with the pool: when it is held, the pool is making a device now and
	// this one is parked; when it is free, holding it while restoring keeps the pool from starting a second device. Both
	// at once left two ready devices for a pool of one, and the pool removed one with its snapshot (test PC, 13 Dec 2026).
	fill, filling, err := a.tryLock(ctx, "pool-fill")
	if err != nil {
		filling = true
	} else if !filling {
		defer fill()
	}
	if filling || a.poolFull(spares) {
		// The pool refilled while the device was leased. Stopped, it holds no memory, and the pool restores it from its
		// snapshot when it next needs a device, instead of booting a new one.
		inst, _, serial, err := a.snapshotDevice(ctx, d.ID)
		if err == nil {
			err = a.retireTransport(ctx, d.ID, serial)
		}
		if err == nil {
			err = cuttlefishVM{a}.stop(ctx, d.ID, inst)
		}
		if err != nil {
			return fallback("could not stop the device to park it", err)
		}
		if err := a.updateSpare(ctx, d.ID, func(s *androidSpare) { s.Session, s.Ready, s.Parked, s.Ending = "", false, true, false }); err != nil {
			return true, err
		}
		log.Info("parked the released Android device until the pool needs it", "event", "android.snapshot.park", "device", d.ID,
			"slot", s.Slot, "duration_ms", time.Since(start).Milliseconds())
		return true, nil
	}
	num, err := a.restoreDevice(ctx, d.ID, "release")
	if err != nil {
		return fallback("restore failed", err)
	}
	if err := a.updateSpare(ctx, d.ID, func(s *androidSpare) { s.Session, s.Ready, s.Slot, s.Ending = "", true, num, false }); err != nil {
		return true, err
	}
	log.Info("returned the released Android device to the pool", "event", "android.snapshot.release", "device", d.ID,
		"slot", num, "duration_ms", time.Since(start).Milliseconds())
	return true, nil
}

func (a *Android) updateSpare(ctx context.Context, id string, change func(*androidSpare)) error {
	unlock, err := a.lock(ctx, "engine", true)
	if err != nil {
		return err
	}
	defer unlock()
	spares, err := a.readSpareRecords()
	if err != nil {
		return err
	}
	s, ok := spares[id]
	if !ok {
		return errors.New("Android spare record disappeared")
	}
	change(&s)
	spares[id] = s
	return a.writeSpareRecords(spares)
}

// poolFull: the pool already has its ready devices without this one.
// poolFull counts ready spares and spares still being made: a device released while the pool boots its next spare is
// parked, not restored (restoring it then left two ready devices for a pool of one and the pool removed the new one, a
// cold boot thrown away; Windows test PC, 13 Dec 2026).
func (a *Android) poolFull(spares androidSpares) bool {
	coming := 0
	for _, s := range spares {
		if s.Session == "" && !s.Parked && !s.Discard && s.Model == a.cfg.PoolModel() && s.Runtime == a.runtime() {
			coming++
		}
	}
	return coming >= a.cfg.Pool.Size
}

// keepParked: a parked device stays while the pool can still restore it.
func (a *Android) keepParked(g *androidVMGroup, s androidSpare) bool {
	if !s.Parked || s.Discard || !a.snapshotReset() || s.Model != a.cfg.PoolModel() || s.Runtime != a.runtime() ||
		g == nil || len(g.Instances) != 1 {
		return false
	}
	inst := g.Instances[0]
	return strings.EqualFold(inst.Status, "stopped") && inst.number() == s.Slot && inst.modelID() == androidModelID(s.Model)
}

// restoreParkedForSession gives a session with no ready spare a parked device back from its snapshot (13-16 s) instead
// of evicting that device for a cold-booted one (about 45 s): on the test PC (13 Dec 2026) two sessions in ten waited
// 43-45 s while a parked device with its snapshot was removed to make room. A failed restore removes the device
// (retired) and the caller goes on as before. The caller holds the engine lock.
func (a *Android) restoreParkedForSession(ctx context.Context, groups []androidVMGroup, spares androidSpares, session, model string) (d Device, retired bool, err error) {
	if !a.snapshotReset() || model != a.cfg.PoolModel() {
		return Device{}, false, nil
	}
	id := ""
	for _, k := range slices.Sorted(maps.Keys(spares)) {
		if a.keepParked(findAndroidVM(groups, k), spares[k]) {
			id = k
			break
		}
	}
	if id == "" {
		return Device{}, false, nil
	}
	log := logx.For("android")
	// While it is restored the device is reserved as the pool reserves one it restores (not parked, not ready, no
	// lease), so every record written is one readSpareRecords accepts, and a crash leaves one the pool removes (an
	// interrupted restore) rather than a lease no session knows of. The lease is written once the device is ready.
	s := spares[id]
	s.Parked, s.Ready, s.Session = false, false, ""
	spares[id] = s
	if err := a.writeSpareRecords(spares); err != nil {
		return Device{}, false, err
	}
	unlock, err := a.lock(ctx, id, true)
	if err == nil {
		_, err = a.restoreDevice(ctx, id, "session")
		unlock()
	}
	if err == nil {
		s.Ready, s.Session = true, session
		spares[id] = s
		err = a.writeSpareRecords(spares)
	}
	if err != nil {
		log.Warn("could not restore the parked Android device for a session; removing it", "event", "android.snapshot.fallback",
			"device", id, "from", "session", "reason", "restore failed", "err", err.Error())
		// Create's deadline may be what ended the restore: the removal gets its own.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		s.Ready, s.Session = false, ""
		spares[id] = s
		return Device{}, true, a.retireSpare(cleanup, spares, id)
	}
	log.Info("leased ready Android device", "event", "pool.take", "device", id, "model", model, "reason", "restored parked spare")
	return Device{ID: id, Name: model, Runtime: s.Runtime, State: "running"}, false, nil
}
