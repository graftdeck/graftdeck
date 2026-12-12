package backend

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"graftdeck/internal/config"
	"graftdeck/internal/logx"
	"graftdeck/internal/projects"
	"graftdeck/internal/store"
)

type Android struct {
	cfg          config.Android
	state        string
	groupPrefix  string
	syncGit      bool
	inspectBytes int64
	addresses    sync.Map // group ID to ADB address
	poolNote     atomic.Pointer[string]
	uiMu         sync.Mutex
	uiRefs       map[string]map[string]androidUITap
}

func NewAndroid(cfg config.Android, state string, syncGit bool, inspectBytes int64) *Android {
	state, _ = filepath.Abs(state)
	sum := sha256.Sum256([]byte(state))
	return &Android{cfg: cfg, state: state, groupPrefix: fmt.Sprintf("gd%x", sum[:6]), syncGit: syncGit, inspectBytes: inspectBytes}
}

func (*Android) Name() string               { return "android" }
func (a *Android) DefaultDevice() string    { return a.cfg.DefaultModel }
func (*Android) DefaultBuildScheme() string { return "" }

func (a *Android) Models(context.Context) ([]string, error) {
	names := make([]string, 0, len(a.cfg.Models))
	for name := range a.cfg.Models {
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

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

type cvdInstance struct {
	Name   string `json:"instance_name"`
	Status string `json:"status"`
	Port   int    `json:"adb_port"`
}

type cvdGroup struct {
	Name      string        `json:"group_name"`
	Instances []cvdInstance `json:"instances"`
}

func (i cvdInstance) modelID() string {
	id, _, _ := strings.Cut(i.Name, "n")
	return id
}

func (i cvdInstance) number() int {
	_, text, _ := strings.Cut(i.Name, "n")
	n, _ := strconv.Atoi(text)
	return n
}

func (a *Android) model(i cvdInstance) string {
	for name := range a.cfg.Models {
		if androidModelID(name) == i.modelID() {
			return name
		}
	}
	return "Cuttlefish"
}

func (a *Android) fleet(ctx context.Context) ([]cvdGroup, error) {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	out, err := a.output(ctx, "cvd fleet", a.fleetCommand())
	if err != nil {
		return nil, err
	}
	var fleet struct {
		Groups []cvdGroup `json:"groups"`
	}
	if err := json.Unmarshal([]byte(out), &fleet); err != nil {
		return nil, fmt.Errorf("android cvd fleet JSON: %w", err)
	}
	if fleet.Groups == nil {
		return nil, errors.New("android cvd fleet returned no groups array")
	}
	for _, g := range fleet.Groups {
		if g.Name == "" || len(g.Instances) == 0 {
			return nil, errors.New("android cvd fleet returned an invalid group")
		}
	}
	return fleet.Groups, nil
}

func cvdFind(groups []cvdGroup, group string) *cvdGroup {
	for i := range groups {
		if groups[i].Name == group {
			return &groups[i]
		}
	}
	return nil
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

func (a *Android) Create(ctx context.Context, sessionID string, t Target) (Device, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	if t.Device == "" {
		t.Device = a.DefaultDevice()
	}
	if _, ok := a.cfg.Models[t.Device]; !ok {
		return Device{}, fmt.Errorf("android device model %q is unknown; list Android models", t.Device)
	}
	if t.Runtime != "" && t.Runtime != a.cfg.Build {
		return Device{}, fmt.Errorf("android uses the configured image build %s", a.cfg.Build)
	}
	// Tell the pool a session is waiting even if this Create came from a separate CLI process.
	sessionUnlock, err := a.lock(ctx, "session-create", true)
	if err != nil {
		return Device{}, err
	}
	defer sessionUnlock()
	unlock, err := a.lock(ctx, "engine", true)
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
	if _, recorded := spares[id]; recorded || cvdFind(groups, id) != nil || spares.leasedDevice(id) != "" {
		return Device{}, fmt.Errorf("android session group %s already exists", id)
	}
	if d, err := a.takeSpare(ctx, groups, spares, id, t.Device); d.ID != "" || err != nil {
		return d, err
	}
	if _, err := a.output(ctx, "image check", a.imageProbe()); err != nil {
		return Device{}, fmt.Errorf("Android image missing or inaccessible in %s; run graftdeck android-image fetch: %w", a.cfg.ImageDir, err)
	}
	num := a.freeSlot(groups)
	if num == 0 {
		num, err = a.evictSpare(ctx, groups, spares)
		if err != nil {
			return Device{}, err
		}
	}
	if num == 0 {
		return Device{}, fmt.Errorf("android instance limit reached (%d slots); release a device or configure an available instance range", a.cfg.MaxInstances)
	}
	return a.createGroup(ctx, id, t.Device, num)
}

func (a *Android) createGroup(ctx context.Context, id, model string, num int) (Device, error) {
	d := Device{ID: id, Name: model, Runtime: a.cfg.Build, State: "stopped"}
	_, err := a.output(ctx, "cvd create", a.cvdCreate(id, model, num))
	// The caller records this ID even on failure, so a partial create can be released.
	return d, err
}

func (a *Android) freeSlot(groups []cvdGroup) int {
	used := map[int]bool{}
	owned := 0
	for _, group := range groups {
		if a.owns(group.Name) {
			owned++
		}
		for _, inst := range group.Instances {
			if a.owns(group.Name) {
				used[inst.number()] = true
			}
			if inst.Port > 0 {
				// Cuttlefish reports its native port even when ADB is reached through a forwarded port.
				used[inst.Port-config.DefaultAndroidADBPort+1] = true
				used[inst.Port-a.cfg.ADBPortBase+1] = true
			}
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

func (a *Android) Boot(ctx context.Context, d Device) error {
	ctx, cancel := context.WithTimeout(ctx, config.Dur(a.cfg.BootTimeout))
	defer cancel()
	if !a.owns(d.ID) {
		return errors.New("invalid Android session device ID")
	}
	unlock, err := a.lock(ctx, d.ID, true)
	if err != nil {
		return err
	}
	defer unlock()
	groups, err := a.fleet(ctx)
	if err != nil {
		return err
	}
	g := cvdFind(groups, d.ID)
	if g == nil || len(g.Instances) != 1 {
		return errors.New("Android session must own exactly one Cuttlefish instance")
	}
	inst := g.Instances[0]
	num := inst.number()
	if num <= 0 || num > 65536-a.cfg.ADBPortBase {
		return errors.New("invalid Android instance number in cvd fleet")
	}
	started := !strings.EqualFold(inst.Status, "running")
	if started {
		model := a.model(inst)
		if _, ok := a.cfg.Models[model]; !ok {
			return fmt.Errorf("Android device model for %s is missing from configuration", d.ID)
		}
		if _, err := a.output(ctx, "cvd start", a.cvdStart(d.ID, model)); err != nil {
			return err
		}
	}
	serial := a.serial(num)
	needsAwake := started
	var last error
	for {
		var transport string
		transport, last = a.bootedTransport(ctx, d.ID, serial)
		if last == nil {
			a.addresses.Store(d.ID, serial)
			if a.cfg.KeepAwake && needsAwake {
				a.keepAwake(ctx, d, transport)
			}
			return nil
		}
		// A device reaching Android boot during this call still needs the session's awake settings.
		needsAwake = true
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for Android sys.boot_completed on %s: %w", serial, errors.Join(ctx.Err(), last))
		case <-time.After(androidBootPoll):
		}
	}
}

func (a *Android) bootedTransport(ctx context.Context, group, serial string) (string, error) {
	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := a.output(probe, "adb connect", a.connect(serial)); err != nil {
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
const androidAwake = "locksettings set-disabled true; svc power stayon true; " +
	"settings put system screen_off_timeout 2147483647; input keyevent KEYCODE_WAKEUP; wm dismiss-keyguard"

func (a *Android) keepAwake(ctx context.Context, d Device, transport string) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if _, err := a.output(ctx, "Android keep awake", a.guest(transport, "sh", "-c", androidAwake)); err != nil {
		logx.For("android").Warn("could not keep the device awake", "event", "android.awake", "device", d.ID, "err", err.Error())
	}
}

func (a *Android) Release(ctx context.Context, d Device) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if !a.owns(d.ID) {
		return errors.New("invalid Android session device ID")
	}
	// The live screen's scrcpy server holds an adb forward and sockets into this device: end it before the device
	// goes, also when Release is called without the panel revoking the screen's grants first (the reaper, the CLI).
	stopCtx, stopDone := context.WithTimeout(ctx, config.Dur(a.cfg.Scrcpy.StartTimeout))
	if err := a.stopScrcpy(stopCtx, d); err != nil {
		logx.For("android").Warn("could not stop the live screen before release", "event", "android.scrcpy.cleanup", "device", d.ID, "err", err.Error())
	}
	stopDone()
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
	a.forgetUIRefs(d.ID)
	groups, err := a.fleet(ctx)
	if err != nil {
		return err
	}
	if g := cvdFind(groups, d.ID); g != nil {
		if len(g.Instances) != 1 {
			return errors.New("refusing to remove an Android group with multiple instances")
		}
		switch strings.ToLower(g.Instances[0].Status) {
		case "stopped", "boot failed", "prepare failed", "cancelled":
			// CVD stop requires an active instance.
		default:
			// an unreachable device (its launcher gone, e.g. killed with the service that started it) takes cvd stop
			// longer than 25 s to give up on and clean up (a Windows 11 test PC, 12 Dec 2026), so it gets most of the budget
			limit := 25 * time.Second
			if strings.EqualFold(g.Instances[0].Status, "unreachable") {
				limit = 90 * time.Second
			}
			stopCtx, stop := context.WithTimeout(ctx, limit)
			_, err := a.output(stopCtx, "cvd stop", a.groupCommand(d.ID, "stop"))
			stop()
			if err != nil {
				return err
			}
		}
		if _, err := a.output(ctx, "cvd remove", a.groupCommand(d.ID, "remove")); err != nil {
			return err
		}
	}
	_, err = a.output(ctx, "remove Android workspace", "rm -rf -- "+a.workspacePath(d.ID))
	if err != nil {
		return err
	}
	a.addresses.Delete(d.ID)
	return os.RemoveAll(a.linksDir(d.ID))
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
	group := a.group(sessionID)
	spares, err := a.readSpareRecords()
	if err != nil {
		return "", err
	}
	if leased := spares.leasedDevice(group); leased != "" {
		group = leased
	}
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
	err = a.runCommand(ctx, "sync Android project", a.syncCommand(group), r, &out, 4096)
	r.Close()
	if tarErrCode := tar.Wait(); tarErrCode != nil {
		err = errors.Join(err, fmt.Errorf("tar project: %w: %s", tarErrCode, strings.TrimSpace(tarErr.String())))
	}
	dir := strings.TrimSpace(out.String())
	if err == nil && !path.IsAbs(dir) {
		err = errors.New("Android workspace did not resolve to an absolute path")
	}
	return path.Join(dir, base), err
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

func (a *Android) Exec(context.Context, string, io.Writer) (int, error) {
	return 0, ErrUnsupported{"android", "execute a host command", "use the session's Android input and app tools"}
}

var _ Backend = (*Android)(nil)
