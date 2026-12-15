package backend

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/logx"
	"github.com/graftdeck/graftdeck/internal/projects"
	"github.com/graftdeck/graftdeck/internal/store"
)

type Android struct {
	cfg                config.AndroidSettings
	deviceMiB          int
	singleOrganization func() string
	state              string
	groupPrefix        string
	syncGit            bool
	inspectBytes       int64
	addresses          sync.Map // group ID to ADB address
	poolNote           atomic.Pointer[string]
	uiMu               sync.Mutex
	uiRefs             map[string]map[string]androidUINode
	nfcTags            sync.Map     // device IDs to active or most recently presented NFC tags
	scrcpyFetching     atomic.Bool  // a background fetch of the pinned scrcpy server runs
	scrcpyFetchAfter   atomic.Int64 // unix nanoseconds before which a failed fetch is not tried again
	automationHTTP     http.RoundTripper
}

func NewAndroid(cfg config.AndroidSettings, state string, syncGit bool, inspectBytes int64) *Android {
	state, _ = filepath.Abs(state)
	identity := state
	if cfg.IsEmulator() || cfg.IsPhysical() {
		identity += "\x00" + cfg.Engine
	}
	sum := sha256.Sum256([]byte(identity))
	return &Android{cfg: cfg, deviceMiB: config.DefaultAndroidDeviceMiB, state: state, groupPrefix: fmt.Sprintf("gd%x", sum[:6]), syncGit: syncGit, inspectBytes: inspectBytes}
}

// SetDeviceMiB uses the installation's Android pool sizing estimate for cold starts as well.
func (a *Android) SetDeviceMiB(mib int) { a.deviceMiB = mib }

// SetSingleOrganization supplies a fresh identity check for each Gradle build.
func (a *Android) SetSingleOrganization(single func() string) { a.singleOrganization = single }

func (*Android) Name() string               { return "android" }
func (a *Android) DefaultDevice() string    { return a.cfg.DefaultModel }
func (*Android) DefaultBuildScheme() string { return "" }

func (a *Android) Models(context.Context) ([]string, error) { return a.sortedModels(), nil }

func androidModelID(model string) string {
	sum := sha256.Sum256([]byte(model))
	return fmt.Sprintf("m%x", sum[:5])
}

func (a *Android) group(session string) string {
	sum := sha256.Sum256([]byte(session))
	return fmt.Sprintf("%s%x", a.groupPrefix, sum[:10])
}

var androidGroupSuffix = regexp.MustCompile(`^[a-f0-9]{20}$`)

func (a *Android) owns(group string) bool {
	suffix, ok := strings.CutPrefix(group, a.groupPrefix)
	return ok && androidGroupSuffix.MatchString(suffix)
}

func (a *Android) lock(ctx context.Context, name string, wait bool) (func(), error) {
	for {
		unlock, busy, err := a.tryLock(ctx, name)
		if err != nil || !busy {
			return unlock, err
		}
		if !wait {
			return nil, errors.New("android engine is reserving a device or fetching an image; try again after the operation finishes")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (a *Android) tryLock(ctx context.Context, name string) (func(), bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if err := os.MkdirAll(a.state, 0o700); err != nil {
		return nil, false, err
	}
	return store.TryLockFile(filepath.Join(a.state, name+".lock"))
}

const androidCreateLimit = 45 * time.Second

type deviceLockDeadlineKey struct{}

// WithDeviceLockDeadline bounds how long Create may wait for the engine's locks: a session that waits for room must not
// hold up later opens past its own deadline, while the device creation and boot after the locks keep ctx's limits. A
// context value, so wrappers between the session manager and the engine keep it.
func WithDeviceLockDeadline(ctx context.Context, deadline time.Time) context.Context {
	return context.WithValue(ctx, deviceLockDeadlineKey{}, deadline)
}

// roomLock takes an engine lock for a device request. A request that waits for room (WithDeviceLockDeadline) waits for
// the lock only until its deadline and then gets a RoomError, so the session manager reports and queues it; the work
// after the lock keeps ctx's own limits.
func (a *Android) roomLock(ctx context.Context, name string) (func(), error) {
	lockDeadline, bounded := ctx.Value(deviceLockDeadlineKey{}).(time.Time)
	if !bounded {
		return a.lock(ctx, name, true)
	}
	lockCtx, cancel := context.WithDeadline(ctx, lockDeadline)
	defer cancel()
	unlock, err := a.lock(lockCtx, name, true)
	if ctx.Err() == nil && !time.Now().Before(lockDeadline) && (err == nil || errors.Is(err, context.DeadlineExceeded)) {
		if unlock != nil {
			unlock()
		}
		return nil, RoomError("Android engine is reserving a device or fetching an image")
	}
	return unlock, err
}

func (a *Android) Create(ctx context.Context, sessionID string, t Target) (Device, error) {
	ctx, cancel := context.WithTimeout(ctx, androidCreateLimit)
	defer cancel()
	if t.Device == "" {
		t.Device = a.DefaultDevice()
	}
	if _, ok := a.cfg.Models[t.Device]; !ok {
		return Device{}, fmt.Errorf("android device model %q is unknown; list Android models", t.Device)
	}
	if a.cfg.IsPhysical() {
		return a.leasePhone(ctx, sessionID, t)
	}
	image := a.runtime()
	if t.Runtime != "" && t.Runtime != image {
		if !a.cfg.IsEmulator() {
			return Device{}, fmt.Errorf("android uses the configured image build %s", image)
		}
		if emulatorImageAPI(t.Runtime) == 0 {
			return Device{}, errors.New("choose an installed x86_64 Android Emulator system image")
		}
		image = t.Runtime
	}
	// Tell the pool a session is waiting even if this Create came from a separate CLI process.
	sessionUnlock, err := a.roomLock(ctx, "session-create")
	if err != nil {
		return Device{}, err
	}
	defer sessionUnlock()
	unlock, err := a.roomLock(ctx, "engine")
	if err != nil {
		return Device{}, err
	}
	defer unlock()
	spares, err := a.readSpareRecords()
	if err != nil {
		return Device{}, err
	}
	groups, err := a.fleet(ctx)
	if err != nil {
		return Device{}, err
	}
	id := a.group(sessionID)
	if _, recorded := spares[id]; recorded || findAndroidVM(groups, id) != nil || spares.leasedDevice(id) != "" {
		return Device{}, fmt.Errorf("android session group %s already exists", id)
	}
	if image == a.runtime() {
		if d, err := a.takeSpare(ctx, groups, spares, id, t.Device); d.ID != "" || err != nil {
			return d, err
		}
	}
	var releaseStart func()
	for {
		releaseStart, err = a.reserveStart(ctx, id, false)
		var memory androidMemoryLimit
		if errors.As(err, &memory) {
			// A spare can use the memory a different model or image needs before Android is ready.
			num, evictErr := a.evictSpare(ctx, groups, spares, true)
			if evictErr != nil {
				return Device{}, evictErr
			}
			if num != 0 {
				groups, err = a.fleet(ctx)
				if err != nil {
					return Device{}, err
				}
				continue
			}
			err = RoomError(memory.Error())
		}
		if err != nil {
			return Device{}, err
		}
		break
	}
	keepStart := false
	defer func() {
		if !keepStart {
			releaseStart()
		}
	}()
	if image == a.runtime() {
		d, retired, err := a.restoreParkedForSession(ctx, groups, spares, id, t.Device)
		if d.ID != "" || err != nil {
			return d, err
		}
		if retired { // its slot is free now
			if groups, err = a.fleet(ctx); err != nil {
				return Device{}, err
			}
		}
		if err := a.vm().image(ctx); err != nil {
			return Device{}, err
		}
	} else if err := (emulatorVM{a}).checkImage(ctx, image); err != nil {
		return Device{}, err
	}
	num := a.freeSlot(groups)
	if num == 0 {
		num, err = a.evictSpare(ctx, groups, spares, false)
		if err != nil {
			return Device{}, err
		}
	}
	if num == 0 {
		return Device{}, RoomError(fmt.Sprintf("android instance limit reached (%d slots); release a device or configure an available instance range", a.cfg.MaxInstances))
	}
	d, err := a.createGroup(ctx, id, t.Device, num, image)
	keepStart = err == nil // Boot or Release takes over the reservation now.
	return d, err
}

// An unavailable probe leaves session admission under the slot ceiling.
func (a *Android) probeFailed(what string, err error) {
	logx.For("android").Warn("automatic Android capacity could not read the host; using the slot ceiling",
		"event", "android.capacity", "probe", what, "err", err.Error())
}

type androidMemoryLimit string

func (e androidMemoryLimit) Error() string { return string(e) }

func (a *Android) hostLoadRoom(ctx context.Context) error {
	out, err := a.output(ctx, "Android host load", `nproc && exec cat /proc/loadavg`)
	if err != nil {
		return err
	}
	fields := strings.Fields(out)
	if len(fields) < 2 {
		return errors.New("missing CPU count or load average on the Android host")
	}
	cpus, cpuErr := strconv.Atoi(fields[0])
	load, loadErr := strconv.ParseFloat(fields[1], 64)
	if cpuErr != nil || cpus < 1 || loadErr != nil || !(load >= 0) {
		return errors.New("invalid CPU count or load average on the Android host")
	}
	if limit := 2 * float64(cpus); load >= limit {
		return RoomError(fmt.Sprintf("Android host load %.2f must be below %.2f (%d CPUs)", load, limit, cpus))
	}
	return nil
}

func (a *Android) hostRoom(ctx context.Context, pending uint64, pool bool) error {
	auto := a.cfg.Capacity == "auto"
	if !auto && !pool {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, a.probeTimeout())
	defer cancel()
	if auto {
		if err := a.hostLoadRoom(ctx); err != nil {
			var room RoomError
			if errors.As(err, &room) {
				return err
			}
			a.probeFailed("load", err)
			if !pool {
				return nil
			}
			auto = false
		}
	}
	out, err := a.output(ctx, "Android host memory", a.meminfoCommand())
	if err != nil && pool {
		return fmt.Errorf("cannot read host MemAvailable: %w", err)
	}
	if err != nil {
		a.probeFailed("memory", err)
		return nil
	}
	available, err := androidMemAvailableMB(out)
	if err != nil && pool {
		return err
	}
	if err != nil {
		a.probeFailed("memory", err)
		return nil
	}
	need := uint64(0)
	if auto {
		need = uint64(a.deviceMiB) + uint64(a.cfg.ReserveMiB)
	}
	if pool {
		need = max(need, uint64(a.cfg.MemoryMB)+uint64(a.cfg.Pool.ReserveMB))
	}
	if memoryNeeded(available, need, pending) {
		return androidMemoryLimit(fmt.Sprintf("Android host memory has %d MiB available; needs %d MiB including reserve and pending starts", available, need+min(math.MaxUint64-need, pending)))
	}
	return nil
}

func (a *Android) hostStarts() hostStarts { return coldStartsAt(filepath.Dir(a.state)) }

func (a *Android) reserveStart(ctx context.Context, id string, pool bool) (func(), error) {
	expires := time.Now().Add(a.bootTimeout()).Add(androidCreateLimit)
	return a.hostStarts().reserve(ctx, "android:"+id, expires, true, func(pending uint64) (uint64, error) {
		return uint64(a.deviceMiB), a.hostRoom(ctx, pending, pool)
	})
}

func (a *Android) createGroup(ctx context.Context, id, model string, num int, image string) (Device, error) {
	d := Device{ID: id, Name: model, Runtime: image, State: "stopped"}
	var err error
	if image == a.runtime() {
		err = a.vm().create(ctx, id, model, num)
	} else {
		err = (emulatorVM{a}).createWithImage(ctx, id, model, num, image)
	}
	if err == nil {
		err = a.recordGroupOwner(id)
	}
	// The caller records this ID even on failure, so a partial create can be released.
	return d, err
}

func (a *Android) freeSlot(groups []androidVMGroup) int {
	used := map[int]bool{}
	vm := a.vm()
	owned := 0
	for _, group := range groups {
		if a.owns(group.Name) {
			owned++
		}
		for _, inst := range group.Instances {
			if a.owns(group.Name) {
				used[inst.number()] = true
			}
			vm.reservePorts(used, inst.Port)
		}
	}
	if owned < a.cfg.MaxInstances {
		for num := a.cfg.InstanceBase; num < a.cfg.InstanceBase+a.cfg.MaxInstances; num++ {
			if !used[num] {
				return num
			}
		}
	}
	return 0
}

const androidBootPoll = time.Second

func (a *Android) Boot(ctx context.Context, d Device) error { return a.boot(ctx, d, "") }

// boot starts a stopped device; extra (Cuttlefish only) adds shell words to cvd start, the snapshot flags of a pool device.
func (a *Android) boot(ctx context.Context, d Device, extra string) error {
	if a.cfg.IsPhysical() {
		return a.bootPhone(ctx, d)
	}
	ctx, cancel := context.WithTimeout(ctx, a.bootTimeout())
	defer cancel()
	if !a.owns(d.ID) {
		return errors.New("invalid Android session device ID")
	}
	unlock, err := a.lock(ctx, d.ID, true)
	if err != nil {
		return err
	}
	defer unlock()
	// a late boot for a session whose device went back to the pool must not start it (a parked device stays stopped)
	if err := a.checkLease(ctx, d.ID); err != nil {
		return err
	}
	ledger, key := a.hostStarts(), "android:"+d.ID
	releaseStart := sync.OnceFunc(func() { ledger.forget(key) })
	defer releaseStart()
	groups, err := a.fleet(ctx)
	if err != nil {
		return err
	}
	g := findAndroidVM(groups, d.ID)
	if g == nil || len(g.Instances) != 1 {
		return errors.New("Android session must own exactly one " + a.engineName() + " instance")
	}
	vm := a.vm()
	inst := g.Instances[0]
	serial, err := vm.serial(inst)
	if err != nil {
		return err
	}
	started := !strings.EqualFold(inst.Status, "running")
	if started {
		deadline, _ := ctx.Deadline()
		if !ledger.covers(key, deadline) {
			if _, err := a.reserveStart(ctx, d.ID, false); err != nil {
				var memory androidMemoryLimit
				if errors.As(err, &memory) {
					return RoomError(memory.Error())
				}
				return err
			}
		}
		model := a.model(inst)
		if _, ok := a.cfg.Models[model]; !ok {
			return fmt.Errorf("Android device model for %s is missing from configuration", d.ID)
		}
		if extra != "" && !a.cfg.IsEmulator() {
			if _, err := a.output(ctx, "cvd start", a.cvdLaunch(d.ID, model, d.ID, extra)); err != nil {
				return err
			}
		} else if err := vm.start(ctx, d.ID, model, inst); err != nil {
			return err
		}
	}
	needsAwake := started
	var last error
	for {
		var transport string
		transport, last = a.bootedTransport(ctx, d.ID, serial)
		if last == nil {
			releaseStart()
			a.addresses.Store(d.ID, serial)
			if a.cfg.KeepAwake && needsAwake {
				a.keepAwake(ctx, d, transport)
			}
			return nil
		}
		// A device reaching Android boot during this call still needs the session's awake settings.
		needsAwake = true
		if err := vm.bootFailure(d.ID); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for Android sys.boot_completed on %s: %w", serial, errors.Join(ctx.Err(), last))
		case <-time.After(a.bootPoll()):
		}
	}
}

func (a *Android) bootedTransport(ctx context.Context, group, serial string) (string, error) {
	probe, cancel := context.WithTimeout(ctx, a.probeTimeout())
	defer cancel()
	if err := a.vm().connect(probe, group, serial); err != nil {
		return "", err
	}
	t, err := a.deviceTransport(probe, group, serial)
	if err != nil {
		return "", err
	}
	out, err := a.output(probe, "Android boot property", a.bootProperty(t))
	if err == nil && out != "1" {
		err = errors.New("Android boot property is incomplete")
	}
	return t, err
}

// androidAwake keeps a test device usable from the panel: no lock screen (a still device locked itself and a swipe
// through the live screen did not open it; a Windows 11 test PC, 12 Dec 2026), the screen always on, and awake now.
// Each step reports its own exit status, since the script's is only its last one's: once (15 Dec 2026, a Windows
// 11 test PC, a fresh emulator) it ended with 255 after "Lock screen disabled set to true" and did not say which step.
const androidAwake = "locksettings set-disabled true; echo locksettings=$?; svc power stayon true; echo stayon=$?; " +
	"settings put system screen_off_timeout 2147483647; echo timeout=$?; input keyevent KEYCODE_WAKEUP; echo wakeup=$?; " +
	"wm dismiss-keyguard; echo keyguard=$?"

// androidIsolatedSetup is what an isolated Emulator cannot do for itself: it runs these through adb after boot, and
// its adb (-adb-path /bin/false, so no server starts inside its namespace) fails them ("adb command '/bin/false -s
// emulator-5558 shell logcat -G 2M' failed" in its startup log; a Windows 11 test PC, 15 Dec 2026), which left the
// logcat buffer at 256 KiB. The screen timeout is in androidAwake already.
const androidIsolatedSetup = "; logcat -G 2M; echo logbuffer=$?; settings put system accelerometer_rotation 1; echo rotation=$?"

func (a *Android) keepAwake(ctx context.Context, d Device, transport string) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	script := androidAwake
	if a.cfg.IsEmulator() && a.cfg.Emulator.IsolateHostLoopback {
		script += androidIsolatedSetup
	}
	out, err := a.output(ctx, "Android keep awake", a.guest(transport, "sh", "-c", script))
	var failed []string
	for _, line := range strings.Split(out, "\n") {
		if step, code, ok := strings.Cut(strings.TrimSpace(line), "="); ok && code != "0" && strings.IndexFunc(step, func(r rune) bool { return r < 'a' || r > 'z' }) < 0 {
			failed = append(failed, step+"="+code)
		}
	}
	if err != nil || len(failed) > 0 {
		logx.For("android").Warn("could not keep the device awake", "event", "android.awake", "device", d.ID, "failed_steps", strings.Join(failed, " "), "err", errString(err))
	}
}

func (a *Android) Release(ctx context.Context, d Device) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if !a.owns(d.ID) {
		// A device of this installation's other Android engine: a session (or a ready spare) from before the engine
		// was switched. It is not this engine's to run, but it is still this installation's to stop.
		for _, o := range a.otherEngines() {
			if o.owns(d.ID) {
				logx.For("android").Info("releasing a device of the previous Android engine", "event", "android.release",
					"device", d.ID, "engine", o.cfg.Engine)
				return o.retire(ctx, d.ID)
			}
		}
		return errors.New("invalid Android session device ID")
	}
	if a.cfg.IsPhysical() {
		return a.releasePhone(ctx, d)
	}
	// A session's device is its own group or a pool device leased to it. A retried or late release of a pool device
	// that went back to the pool, or on to another session, touches neither its live screen nor the device; nor does
	// one whose records are gone or cannot be read.
	session := leaseSession(ctx)
	if session != "" {
		// the session's screen_compare baselines end with it, also when its pool device already went on
		defer a.removeBaselines(session)
	}
	onDemand := session != "" && d.ID == a.group(session)
	if session != "" && !onDemand {
		// one release of a pool device at a time, from this check to the reset or removal: a retry that overtook the
		// first could stop the next session's live screen or put back a device the first is removing
		unlockRelease, err := a.lock(ctx, "release-"+d.ID, true)
		if err != nil {
			return err
		}
		defer unlockRelease()
		spares, err := a.readSpareRecords()
		if err != nil {
			return err
		}
		if s, ok := spares[d.ID]; !ok || s.Session != a.group(session) {
			logx.For("android").Info("Android device is no longer this session's", "event", "android.release", "device", d.ID,
				"reason", "not leased to this session")
			return nil
		}
	}
	// The live screen's scrcpy server holds an adb forward and sockets into this device: end it before the device
	// goes, also when Release is called without the panel revoking the screen's grants first (the reaper, the CLI).
	stopCtx, stopDone := context.WithTimeout(ctx, config.Dur(a.cfg.Scrcpy.StartTimeout))
	if err := a.stopScrcpy(stopCtx, d); err != nil {
		logx.For("android").Warn("could not stop the live screen before release", "event", "android.scrcpy.cleanup", "device", d.ID, "err", err.Error())
	}
	stopDone()
	// the session's own group never came from the pool: it is removed, also while the pool's records cannot be read
	if !onDemand {
		if returned, err := a.releaseSnapshotDevice(ctx, d); returned {
			return err
		}
	}
	if err := a.releaseGroup(ctx, d); err != nil {
		return err
	}
	spares, err := a.readSpareRecords()
	if _, ok := spares[d.ID]; err != nil || !ok {
		return err
	}
	unlock, err := a.lock(ctx, "engine", true)
	if err != nil {
		return err
	}
	defer unlock()
	spares, err = a.readSpareRecords()
	if err != nil {
		return err
	}
	delete(spares, d.ID)
	return a.writeSpareRecords(spares)
}

func (a *Android) releaseGroup(ctx context.Context, d Device) error {
	unlock, err := a.lock(ctx, d.ID, true)
	if err != nil {
		return err
	}
	defer unlock()
	a.discardNFC(d.ID)
	a.forgetUIRefs(d.ID)
	groups, err := a.fleet(ctx)
	if err != nil {
		return err
	}
	vm := a.vm()
	g := findAndroidVM(groups, d.ID)
	if g != nil {
		if len(g.Instances) != 1 {
			return errors.New("refusing to remove an Android group with multiple instances")
		}
		if err := vm.stop(ctx, d.ID, g.Instances[0]); err != nil {
			return err
		}
	}
	if err := vm.remove(ctx, d.ID, g != nil); err != nil {
		return err
	}
	a.hostStarts().forget("android:" + d.ID)
	ownerErr := errors.Join(a.forgetGroupOwner(d.ID), a.forgetAndroidFingerprintPINs(d.ID))
	remove := a.workspacePath(d.ID)
	if g != nil && !a.cfg.IsEmulator() {
		// A snapshot is bound to its group (a removed group's snapshot could not open the group's home), so the slot's
		// snapshot goes with the group that holds the slot.
		remove += " " + a.snapshotPath(g.Instances[0].number())
	}
	_, err = a.output(ctx, "remove Android workspace", "rm -rf -- "+remove)
	if err != nil {
		return errors.Join(err, ownerErr)
	}
	a.addresses.Delete(d.ID)
	return errors.Join(os.RemoveAll(a.linksDir(d.ID)), ownerErr)
}

func (a *Android) Devices(ctx context.Context) ([]DeviceState, error) {
	groups, err := a.fleet(ctx)
	if err != nil {
		return nil, err
	}
	states := []DeviceState{}
	for _, group := range groups {
		for _, i := range group.Instances {
			id, model := group.Name+":"+i.Name, i.Name
			if a.owns(group.Name) && len(group.Instances) == 1 {
				id, model = group.Name, a.model(i)
			}
			states = append(states, DeviceState{ID: id, Model: model, OS: "Android", State: i.Status,
				Running: strings.EqualFold(i.Status, "running")})
		}
	}
	return states, nil
}

func (a *Android) Sync(ctx context.Context, sessionID, localDir string) (string, error) {
	group, unlock, err := a.leasedProjectGroup(ctx, sessionID)
	if err != nil {
		return "", err
	}
	defer unlock()
	dir, err := a.copyProject(ctx, localDir, a.syncCommand(group))
	if err == nil && !path.IsAbs(dir) {
		err = errors.New("Android workspace did not resolve to an absolute path")
	}
	return path.Join(dir, filepath.Base(localDir)), err
}

// leasedProjectGroup is projectGroup for a copy into the session's workspace. A pool device's workspace is the next
// session's once the device goes back to the pool, so the copy holds the device lock and finds the lease still held:
// a release (which removes the workspace under the same lock) then waits for it, and a copy that waited for a release
// does not write into the next session's workspace.
func (a *Android) leasedProjectGroup(ctx context.Context, sessionID string) (string, func(), error) {
	group, err := a.projectGroup(sessionID)
	if err != nil || group == a.group(sessionID) {
		return group, func() {}, err
	}
	unlock, err := a.lock(ctx, group, true)
	if err != nil {
		return "", nil, err
	}
	if err := a.checkLease(WithLeaseSession(ctx, sessionID), group); err != nil {
		unlock()
		return "", nil, err
	}
	return group, unlock, nil
}

func (a *Android) projectGroup(sessionID string) (string, error) {
	group := a.group(sessionID)
	spares, err := a.readSpareRecords()
	if err != nil {
		return "", err
	}
	if leased := spares.leasedDevice(group); leased != "" {
		group = leased
	}
	return group, nil
}

func (a *Android) SyncProject(ctx context.Context, sessionID, key, localDir string) (string, bool, error) {
	localDir, err := filepath.EvalSymlinks(localDir)
	if err != nil {
		return "", false, err
	}
	var slot string
	if key == "" {
		group, unlock, err := a.leasedProjectGroup(ctx, sessionID)
		if err != nil {
			return "", false, err
		}
		defer unlock()
		slot = group
	} else {
		if !projectWorkspaceKey.MatchString(key) {
			return "", false, errors.New("invalid project workspace key")
		}
		slot = path.Join(projectWorkspaceDir, key)
	}
	out, err := a.copyProject(ctx, localDir, projectMirrorCommand(a.workspacePath(slot), filepath.Base(localDir), key != ""))
	if err != nil {
		return "", false, err
	}
	return readProjectSync(out)
}

func (a *Android) RemoveProjectWorkspace(ctx context.Context, key string) error {
	if !projectWorkspaceKey.MatchString(key) {
		return errors.New("invalid project workspace key")
	}
	cmd := "parent=" + a.workspacePath(projectWorkspaceDir) + "\n" +
		`[ ! -e "$parent" ] || { ` + privateProjectDirectory("parent") + ` && rm -rf -- "$parent"/` + shellQuote(key) + `; }`
	_, err := a.output(ctx, "remove project workspace", cmd)
	return err
}

func (a *Android) copyProject(ctx context.Context, localDir, command string) (string, error) {
	base := filepath.Base(localDir)
	tar := projectTar(ctx, filepath.Dir(localDir), "./"+base, a.syncGit)
	tar.Env = append(os.Environ(), "COPYFILE_DISABLE=1")
	tar.WaitDelay = 2 * time.Second
	r, err := tar.StdoutPipe()
	if err != nil {
		return "", err
	}
	tarErr := &logx.Tail{Limit: 4096}
	tar.Stderr = tarErr
	if err := tar.Start(); err != nil {
		return "", err
	}
	var out bytes.Buffer
	err = a.runCommand(ctx, "sync Android project", command, r, &out, androidCommandBytes)
	r.Close()
	if tarErrCode := tar.Wait(); tarErrCode != nil {
		err = errors.Join(err, fmt.Errorf("tar project: %w: %s", tarErrCode, strings.TrimSpace(tarErr.String())))
	}
	return strings.TrimSpace(out.String()), err
}

func (a *Android) Build(ctx context.Context, _ string, _ Device, dir, _ string, w io.Writer) (res BuildResult, err error) {
	start := time.Now()
	defer func() { res.Duration = time.Since(start) }()
	if err := a.CheckBuildSource(ctx); err != nil {
		return res, err
	}
	if dir == "" {
		return res, errors.New("Android source builds need a synced Gradle project")
	}
	if err := a.stream(ctx, "Gradle assembleDebug", a.buildCommand(dir), w); err != nil {
		return res, err
	}
	out, err := a.capture(ctx, "find debug APK", a.buildProducts(dir), androidCommandBytes)
	if err != nil {
		return res, err
	}
	var apks []string
	for name := range strings.SplitSeq(string(out), "\x00") {
		if name != "" && !strings.Contains(name, "/androidTest/") && !strings.HasSuffix(name, "-androidTest.apk") {
			apks = append(apks, name)
		}
	}
	if len(apks) != 1 {
		return res, fmt.Errorf("Gradle produced %d APKs under build/outputs/apk; assembleDebug must produce one installable APK", len(apks))
	}
	rel := path.Clean(apks[0])
	if !filepath.IsLocal(rel) {
		return res, errors.New("Gradle APK path escapes the project")
	}
	res.App = path.Join(dir, rel)
	limit := a.inspectBytes
	if limit <= 0 {
		limit = projects.DefaultLimits.InspectBytes
	}
	b, err := a.capture(ctx, "read built AndroidManifest.xml", a.builtManifest(res.App), limit)
	if err != nil {
		return res, err
	}
	info, err := projects.ParseAPKManifest(b)
	res.BundleID = info.BundleID
	return res, err
}

// AppFingerprint uses the built or uploaded APK bytes; the local server may not
// be able to open the file when the Android build runs through a remote shell.
func (a *Android) AppFingerprint(ctx context.Context, apk string) (string, error) {
	out, err := a.capture(ctx, "fingerprint APK", "if command -v sha256sum >/dev/null; then exec sha256sum; else exec shasum -a 256; fi < "+shellQuote(apk), androidCommandBytes)
	if err != nil {
		return "", err
	}
	digest, _, _ := strings.Cut(string(out), " ")
	if !projectWorkspaceKey.MatchString(digest) {
		return "", errors.New("invalid APK fingerprint from engine")
	}
	return digest, nil
}

func (a *Android) Exec(context.Context, string, io.Writer) (int, error) {
	return 0, ErrUnsupported{"android", "execute a host command", "use the session's Android input and app tools"}
}

var _ Backend = (*Android)(nil)

// otherEngines are this installation's Android engines of the other virtual kind. Cuttlefish and the Emulator keep
// their records in the same state folder but name their devices with different prefixes (NewAndroid), so after the
// engine is switched the previous engine's devices are no longer this backend's. They still run, and still hold
// memory: a switch with a session open on Cuttlefish left that session unable to close ("invalid Android session
// device ID", retried every 30 s) and its VMs running (the Windows test PC, 14 Dec 2026: 12 crosvm processes).
func (a *Android) otherEngines() []*Android {
	if a.cfg.IsPhysical() {
		return nil
	}
	var out []*Android
	for _, kind := range []string{config.AndroidCuttlefish, config.AndroidEmulatorEngine} {
		if kind == a.cfg.Engine {
			continue
		}
		cfg := a.cfg
		cfg.Engine = kind
		o := NewAndroid(cfg, a.state, a.syncGit, a.inspectBytes)
		o.deviceMiB = a.deviceMiB
		out = append(out, o)
	}
	return out
}

func (a *Android) groupOwnerPath(group string) string {
	return filepath.Join(a.state, group+".owned")
}

// Record ownership only after the engine confirms creation. Two controllers can
// have the same state path, and therefore the same prefix, on separate machines.
func (a *Android) recordGroupOwner(group string) error {
	f, err := os.OpenFile(a.groupOwnerPath(group), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("record ownership of Android group: %w", err)
	}
	return f.Close()
}

func (a *Android) forgetGroupOwner(group string) error {
	err := os.Remove(a.groupOwnerPath(group))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// retire stops and removes one of this engine's device groups, if it is still there.
func (a *Android) legacyOwned(group string) bool {
	if spares, err := a.readSpareRecords(); err == nil {
		if _, ok := spares[group]; ok {
			return true
		}
	}
	info, err := os.Lstat(a.linksDir(group))
	return err == nil && info.IsDir()
}

func (a *Android) retire(ctx context.Context, group string) error {
	ctx, cancel := context.WithTimeout(ctx, a.bootTimeout())
	defer cancel()
	unlock, err := a.lock(ctx, group, true)
	if err != nil {
		return err
	}
	defer unlock()
	owner, err := os.Lstat(a.groupOwnerPath(group))
	if errors.Is(err, os.ErrNotExist) || (err == nil && !owner.Mode().IsRegular()) {
		// Groups made before ownership records existed: this installation's own spare record or live-link folder for
		// the group is local proof enough. Without one the group may be another controller's, so it stays.
		if !a.legacyOwned(group) {
			logx.For("android").Info("leaving a matching group without a local ownership record",
				"event", "android.retire.unowned", "device", group, "engine", a.cfg.Engine)
			return nil
		}
		logx.For("android").Info("retiring a group this installation made before ownership records",
			"event", "android.retire.legacy", "device", group, "engine", a.cfg.Engine)
		err = nil
	}
	if err != nil {
		return fmt.Errorf("verify ownership of Android group: %w", err)
	}
	groups, err := a.fleet(ctx)
	if err != nil {
		return fmt.Errorf("listing the previous Android engine's devices: %w", err)
	}
	for _, g := range groups {
		if g.Name != group {
			continue
		}
		if len(g.Instances) != 1 {
			return errors.New("refusing to retire an Android group with multiple instances")
		}
		vm := a.vm()
		if err := vm.stop(ctx, group, g.Instances[0]); err != nil && !a.stoppedAnyway(ctx, group) {
			return err
		}
		if err := vm.remove(ctx, group, true); err != nil {
			return err
		}
		break
	}
	a.hostStarts().forget("android:" + group)
	return errors.Join(a.forgetGroupOwner(group), a.forgetAndroidFingerprintPINs(group))
}

// stoppedAnyway reads the fleet again after a stop that failed: cvd 1.57.15 stopped the device and then aborted writing
// its log ("Failed to create log file", core dumped; the Windows test PC, 14 Dec 2026), which says nothing of the
// device. A group that is gone or no longer running counts as stopped.
func (a *Android) stoppedAnyway(ctx context.Context, group string) bool {
	groups, err := a.fleet(ctx)
	if err != nil {
		return false
	}
	for _, g := range groups {
		if g.Name != group {
			continue
		}
		for _, inst := range g.Instances {
			if !strings.EqualFold(inst.Status, "stopped") {
				return false
			}
		}
	}
	return true
}

// retireOtherEngines stops every device the installation's other Android engine left running: its ready spares and
// the devices of sessions opened before the switch (those sessions then close as lost). An engine whose tools are not
// installed has no devices to leave, so a failed listing is only logged.
func (a *Android) retireOtherEngines(ctx context.Context) {
	for _, o := range a.otherEngines() {
		groups, err := o.fleet(ctx)
		if err != nil {
			logx.For("android").Debug("no devices of the other Android engine to check", "event", "android.retire",
				"engine", o.cfg.Engine, "err", err.Error())
			continue
		}
		for _, g := range groups {
			if !o.owns(g.Name) {
				continue
			}
			err := o.retire(ctx, g.Name)
			level := logx.For("android").Info
			if err != nil {
				level = logx.For("android").Warn
			}
			level("checked a device of the previous Android engine", "event", "android.retire", "device", g.Name,
				"engine", o.cfg.Engine, "ok", err == nil, "err", fmt.Sprint(err))
		}
	}
}
