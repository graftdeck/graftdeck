package backend

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/logx"
)

type emulatorVM struct{ a *Android }

type emulatorReservation struct {
	Instance         string         `json:"instance"`
	Port             int            `json:"port"`
	Group            string         `json:"group"`
	API              string         `json:"api"`
	Control          emulatorFileID `json:"control"`
	AVD              emulatorFileID `json:"avd"`
	Registration     emulatorFileID `json:"registration"`
	Scope            string         `json:"scope,omitempty"`
	IsolatedLoopback bool           `json:"isolated_loopback,omitempty"`
}

// Record the actual files, including the canonical registry location. A
// restored directory with the expected name is not proof of ownership.
type emulatorFileID struct {
	Path string `json:"path"`
	Dev  uint64 `json:"dev"`
	Ino  uint64 `json:"ino"`
}

func emulatorID(path string, dir bool) (emulatorFileID, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return emulatorFileID{}, err
	}
	if (dir && !info.IsDir()) || (!dir && !info.Mode().IsRegular()) {
		return emulatorFileID{}, fmt.Errorf("unexpected Emulator file type at %s", path)
	}
	stat := info.Sys().(*syscall.Stat_t)
	return emulatorFileID{path, uint64(stat.Dev), uint64(stat.Ino)}, nil
}

func (id emulatorFileID) matches(path string, dir bool) bool {
	current, err := emulatorID(path, dir)
	return err == nil && id == current
}

func (r emulatorReservation) save(control string) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	tmp := filepath.Join(control, "reservation.tmp")
	if err := writeEmulatorFile(tmp, data); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(control, "reservation.json")); err != nil {
		return err
	}
	dir, err := os.Open(control)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

func readReservation(control string) (emulatorReservation, error) {
	var r emulatorReservation
	path := filepath.Join(control, "reservation.json")
	info, err := os.Lstat(path)
	if err != nil {
		return r, err
	}
	if !info.Mode().IsRegular() || info.Size() > androidCommandBytes {
		return r, errors.New("invalid Android Emulator reservation file")
	}
	f, err := os.Open(path)
	if err != nil {
		return r, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, androidCommandBytes+1))
	if err != nil || len(data) > androidCommandBytes || json.Unmarshal(data, &r) != nil || !emulatorInstanceName.MatchString(r.Instance) || !emulatorPortValid(r.Port) {
		return r, fmt.Errorf("invalid Android Emulator reservation for %s", filepath.Base(control))
	}
	return r, nil
}

func (r emulatorReservation) registration() []byte {
	return fmt.Appendf(nil, "avd.ini.encoding=UTF-8\npath=%s\ntarget=android-%s\n", r.AVD.Path, r.API)
}

func (r emulatorReservation) verify(ctx context.Context, home, group string) error {
	control, avd, ini := emulatorControl(home, group), emulatorAVD(home, group), filepath.Join(home, group+".ini")
	refused := fmt.Errorf("cannot verify Android Emulator ownership for %s; reconcile the reservation and private AVD before retrying", group)
	if r.Group != group || !emulatorAPINumber.MatchString(r.API) || r.Scope != "" && r.Scope != emulatorScope(group) ||
		!r.Control.matches(control, true) || !r.AVD.matches(avd, true) || !r.Registration.matches(ini, false) {
		return refused
	}
	// The Emulator can update hardware settings. Its device ID must stay put.
	cfg := filepath.Join(avd, "config.ini")
	if _, err := emulatorID(cfg, false); err != nil {
		return refused
	}
	props, err := readEmulatorProperties(ctx, cfg)
	if err != nil || props["AvdId"] != group {
		return refused
	}
	// The hard link pins the registration inode even if the registry is
	// replaced. It also distinguishes a newly created AVD at a reused inode.
	anchor, err := emulatorID(filepath.Join(avd, ".graftdeck-registration"), false)
	if err != nil || anchor.Dev != r.Registration.Dev || anchor.Ino != r.Registration.Ino {
		return refused
	}
	file, err := os.Open(ini)
	if err != nil {
		return err
	}
	defer file.Close()
	want := r.registration()
	data, err := io.ReadAll(io.LimitReader(file, int64(len(want)+1)))
	if err != nil || !bytes.Equal(data, want) {
		return refused
	}
	return nil
}

var emulatorInstanceName = regexp.MustCompile(`^m[0-9a-f]{10}n[1-9][0-9]{0,4}$`)

func emulatorPortValid(port int) bool {
	return port >= config.AndroidEmulatorFirstPort && port <= config.AndroidEmulatorLastPort && port%2 == 0
}

func emulatorSerial(port int) string { return "emulator-" + strconv.Itoa(port) }

func (v emulatorVM) serial(inst androidVMInstance) (string, error) {
	if !emulatorPortValid(inst.Port) {
		return "", errors.New("invalid Android Emulator console port")
	}
	return emulatorSerial(inst.Port), nil
}

func (v emulatorVM) reservePorts(used map[int]bool, port int) {
	base := v.a.cfg.Emulator.ConsolePortBase
	if emulatorPortValid(port) && port >= base {
		used[(port-base)/2+1] = true
	}
}

func canonicalEmulatorPath(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if !errors.Is(err, os.ErrNotExist) || filepath.Dir(path) == path {
		return resolved, err
	}
	// A private AVD home may not exist yet. Resolve its existing parents before creating it.
	parent, err := canonicalEmulatorPath(filepath.Dir(path))
	return filepath.Join(parent, filepath.Base(path)), err
}

func (v emulatorVM) home() (string, error) {
	home, err := canonicalEmulatorPath(androidLocalPath(v.a.cfg.Emulator.AVDPath(v.a.state)))
	if err != nil {
		return "", err
	}
	personal, err := canonicalEmulatorPath(androidLocalPath("~/.android/avd"))
	if err != nil {
		return "", err
	}
	if strings.ContainsAny(home, "\r\n") {
		return "", errors.New("Android Emulator AVD home must be a single-line path")
	}
	if home == personal || strings.HasPrefix(home, personal+string(filepath.Separator)) {
		return "", errors.New("Android Emulator AVD home must be separate from ~/.android/avd")
	}
	return home, nil
}

func emulatorControl(home, group string) string {
	return filepath.Join(home, ".graftdeck", group)
}
func emulatorAVD(home, group string) string { return filepath.Join(home, group+".avd") }

func emulatorPrivateDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0o022 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return fmt.Errorf("Android Emulator directory must be owned by this user and writable only by its owner: %s", dir)
	}
	return nil
}

func (v emulatorVM) create(ctx context.Context, group, model string, slot int) error {
	return v.createWithImage(ctx, group, model, slot, v.a.runtime())
}

func (v emulatorVM) createWithImage(ctx context.Context, group, model string, slot int, spec string) (result error) {
	if !config.ValidAndroidSystemImage(spec) {
		return errors.New("invalid Android Emulator system image package")
	}
	unlock, busy, err := v.a.tryLock(ctx, "emulator-install-"+spec)
	if err != nil {
		return err
	}
	if busy {
		return fmt.Errorf("Android image %q is being installed; retry when the job finishes", spec)
	}
	defer unlock()
	img, err := v.readSystemImage(ctx, spec)
	if err != nil {
		return err
	}
	home, err := v.home()
	if err != nil {
		return err
	}
	control := emulatorControl(home, group)
	for _, dir := range []string{home, filepath.Dir(control)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		if err := emulatorPrivateDir(dir); err != nil {
			return err
		}
	}
	avd, ini := emulatorAVD(home, group), filepath.Join(home, group+".ini")
	for _, file := range []string{avd, ini} {
		if _, err := os.Lstat(file); !errors.Is(err, os.ErrNotExist) {
			if err != nil {
				return err
			}
			return fmt.Errorf("Android Emulator AVD path already exists: %s", file)
		}
	}
	if err := os.Mkdir(control, 0o700); err != nil {
		return err
	}
	record := emulatorReservation{Group: group, Instance: androidModelID(model) + "n" + strconv.Itoa(slot), Port: v.a.cfg.Emulator.ConsolePort(slot), API: img.api}
	// Until publication only this call knows which exclusive creates succeeded.
	// Roll back individual entries in reverse order, never an unlisted tree.
	var created []emulatorFileID
	track := func(path string, dir bool) (emulatorFileID, error) {
		id, err := emulatorID(path, dir)
		if err == nil {
			created = append(created, id)
		}
		return id, err
	}
	defer func() {
		if result == nil {
			return
		}
		// A directory sync can fail after the complete record became visible.
		if _, err := os.Lstat(filepath.Join(control, "reservation.json")); !errors.Is(err, os.ErrNotExist) {
			return
		}
		for i := len(created) - 1; i >= 0; i-- {
			id := created[i]
			if !id.matches(id.Path, id.Path == avd || id.Path == control) {
				result = errors.Join(result, errors.New("partial AVD changed during creation; reconcile manually"))
				return
			}
			if err := os.Remove(id.Path); err != nil {
				result = errors.Join(result, err)
				return
			}
		}
	}()
	if record.Control, err = track(control, true); err != nil {
		return err
	}
	if err := os.Mkdir(avd, 0700); err != nil {
		return err
	}
	if record.AVD, err = track(avd, true); err != nil {
		return err
	}
	p := v.a.cfg.Emulator.Profiles[model]
	arch := img.abi
	switch arch {
	case "arm64-v8a":
		arch = "arm64"
	case "armeabi-v7a":
		arch = "arm"
	}
	// A numeric skin uses the profile's display dimensions without requiring downloaded skin files.
	settings := fmt.Sprintf(`AvdId=%[1]s
avd.ini.displayname=%[1]s
abi.type=%[2]s
hw.cpu.arch=%[3]s
hw.cpu.ncore=%[4]d
hw.ramSize=%[5]d
hw.device.name=%[6]s
hw.lcd.width=%[7]d
hw.lcd.height=%[8]d
hw.lcd.density=%[9]d
hw.sdCard=no
skin.name=%[7]dx%[8]d
skin.path=%[7]dx%[8]d
image.sysdir.1=%[10]s/
tag.id=%[11]s
tag.display=%[12]s
PlayStore.enabled=%[13]t
hw.gpu.enabled=yes
hw.gpu.mode=%[14]s
`, group, img.abi, arch, v.a.cfg.CPUs, v.a.cfg.MemoryMB, p.DeviceName, p.Width, p.Height, p.Density,
		filepath.ToSlash(img.dir), img.tag, img.name, img.tag == "google_apis_playstore", v.a.cfg.Emulator.GPU)
	if err := writeEmulatorFile(filepath.Join(avd, "config.ini"), []byte(settings)); err != nil {
		return err
	}
	if _, err := track(filepath.Join(avd, "config.ini"), false); err != nil {
		return err
	}
	anchor := filepath.Join(avd, ".graftdeck-registration")
	if err := writeEmulatorFile(anchor, record.registration()); err != nil {
		return err
	}
	if _, err := track(anchor, false); err != nil {
		return err
	}
	if err := os.Link(anchor, ini); err != nil {
		return err
	}
	if record.Registration, err = track(ini, false); err != nil {
		return err
	}
	if err := record.verify(ctx, home, group); err != nil {
		return err
	}
	return record.save(control)
}

func writeEmulatorFile(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	return errors.Join(err, file.Sync(), file.Close())
}

// The detached launcher inherits this lock. Its supervising shell holds the file
// open while the emulator (or systemd-run) is running, including across CLI exits.
func emulatorLifeLock(control string) (*os.File, bool, error) {
	file, err := os.OpenFile(filepath.Join(control, "running.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, err
	}
	err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err != nil {
		file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, true, nil
		}
		return nil, false, err
	}
	return file, false, nil
}

func emulatorRunning(control string) (bool, error) {
	file, running, err := emulatorLifeLock(control)
	if file != nil {
		file.Close()
	}
	return running, err
}

// A scope can survive both the launcher and all copies of its lock.
// Only a successful, empty query proves that systemd has collected it.
func (v emulatorVM) scopeGone(ctx context.Context, control string, r emulatorReservation) error {
	if r.Scope == "" {
		// Older launchers recorded the scope separately.
		if _, err := os.Lstat(filepath.Join(control, "scoped")); errors.Is(err, os.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
	}
	probe, cancel := context.WithTimeout(ctx, v.a.probeTimeout())
	defer cancel()
	scope := emulatorScope(filepath.Base(control))
	out, err := v.a.output(probe, "check Android Emulator scope", "exec "+androidWords("systemctl", "--user", "list-units", "--all", "--no-legend", "--plain", "--no-pager", "--full", scope))
	if err != nil {
		return fmt.Errorf("cannot confirm Android Emulator scope %s is gone: %w", scope, err)
	}
	if out != "" && !r.IsolatedLoopback && v.moveNetsim(probe, scope) {
		// systemd stops a scope once it is empty
		select {
		case <-probe.Done():
		case <-time.After(v.a.bootPoll()):
		}
		if out, err = v.a.output(probe, "check Android Emulator scope", "exec "+androidWords("systemctl", "--user", "list-units", "--all", "--no-legend", "--plain", "--no-pager", "--full", scope)); err != nil {
			return fmt.Errorf("cannot confirm Android Emulator scope %s is gone: %w", scope, err)
		}
	}
	if out != "" {
		return fmt.Errorf("Android Emulator scope %s still present; keeping reservation", scope)
	}
	return nil
}

// moveNetsim moves the Emulator's netsimd out of a stopped device's scope into a scope of its own. The first Emulator
// that runs starts netsimd, which every later Emulator on the host shares; it lives in that first device's scope and
// keeps the scope from being collected after the device stops, while a newer device (a refilled pool spare) still
// uses it (seen on the Windows test PC, 13 Dec 2026: "scope disappearance unconfirmed", the reservation kept). It moves
// only when netsimd is all that is left in the scope, and reports whether it moved anything.
func (v emulatorVM) moveNetsim(ctx context.Context, scope string) bool {
	script := `cg=$(systemctl --user show -p ControlGroup --value ` + shellQuote(scope) + `) && [ -n "$cg" ] || exit 0
pids=$(cat "${GRAFTDECK_CGROUP_ROOT:-/sys/fs/cgroup}$cg/cgroup.procs" 2>/dev/null) && [ -n "$pids" ] || exit 0
for p in $pids; do [ "$(cat "${GRAFTDECK_PROC_ROOT:-/proc}/$p/comm" 2>/dev/null)" = netsimd ] || exit 0; done
for p in $pids; do
  busctl --user call org.freedesktop.systemd1 /org/freedesktop/systemd1 org.freedesktop.systemd1.Manager StartTransientUnit 'ssa(sv)a(sa(sv))' "graftdeck-android-netsimd-$p.scope" fail 1 PIDs au 1 "$p" 0 >/dev/null || exit 1
  echo "$p"
done`
	out, err := v.a.output(ctx, "move netsimd out of a stopped Android Emulator scope", script)
	moved := strings.TrimSpace(out)
	if err != nil || moved == "" {
		if err != nil {
			logx.For("android").Warn("could not move netsimd out of a stopped device's scope", "event", "android.netsimd.move", "scope", scope, "err", err.Error())
		}
		return false
	}
	logx.For("android").Info("moved the Emulator's shared netsimd out of a stopped device's scope", "event", "android.netsimd.move",
		"scope", scope, "pids", strings.Fields(moved))
	return true
}

func (v emulatorVM) list(ctx context.Context) ([]androidVMGroup, error) {
	home, err := v.home()
	if err != nil {
		return nil, err
	}
	root := filepath.Join(home, ".graftdeck")
	dirs, err := os.ReadDir(root)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var groups []androidVMGroup
	activePorts := map[int]bool{}
	for _, dir := range dirs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		group := dir.Name()
		if !dir.IsDir() || !v.a.owns(group) {
			continue
		}
		control := emulatorControl(home, group)
		record, err := readReservation(control)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		running, err := emulatorRunning(control)
		if errors.Is(err, os.ErrNotExist) {
			continue // Release may have removed it since ReadDir.
		}
		if err != nil {
			return nil, err
		}
		state := "Stopped"
		if running {
			state = "Running"
			activePorts[record.Port] = true
		} else if err := v.scopeGone(ctx, control, record); err != nil {
			// Keep the slot reserved without offering a running spare or
			// blocking cleanup of other devices when the scope is uncertain.
			state = "Unconfirmed"
		}
		groups = append(groups, androidVMGroup{Name: group, Instances: []androidVMInstance{{
			Name: record.Instance, Port: record.Port, Status: state, isolatedLoopback: record.IsolatedLoopback,
		}}})
	}
	probe, cancel := context.WithTimeout(ctx, v.a.probeTimeout())
	defer cancel()
	out, err := v.a.output(probe, "adb devices", v.a.transports())
	if err != nil {
		// Managed reservations are still useful for cleanup with an unavailable SDK or ADB.
		return groups, ctx.Err()
	}
	for line := range strings.SplitSeq(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		p, ok := strings.CutPrefix(fields[0], "emulator-")
		port, err := strconv.Atoi(p)
		if ok && err == nil && emulatorPortValid(port) && fields[0] == emulatorSerial(port) && !activePorts[port] {
			// External emulators occupy ports but never count as owned or get stopped.
			groups = append(groups, androidVMGroup{Name: fields[0], Instances: []androidVMInstance{{Name: fields[0], Port: port, Status: fields[1]}}})
		}
	}
	return groups, nil
}

func (v emulatorVM) start(ctx context.Context, group, _ string, inst androidVMInstance) error {
	home, err := v.home()
	if err != nil {
		return err
	}
	// The Emulator can search other registries when an AVD is absent. Only launch our own registration.
	ini, err := readEmulatorProperties(ctx, filepath.Join(home, group+".ini"))
	if err != nil {
		return err
	}
	if ini["path"] != emulatorAVD(home, group) {
		return errors.New("Android Emulator registration does not point to its private AVD")
	}
	if err := emulatorPrivateDir(ini["path"]); err != nil {
		return err
	}
	control := emulatorControl(home, group)
	record, err := readReservation(control)
	if err != nil {
		return err
	}
	if err := record.verify(ctx, home, group); err != nil {
		return err
	}
	if record.Instance != inst.Name || record.Port != inst.Port {
		return errors.New("Android Emulator reservation changed before launch")
	}
	lock, running, err := emulatorLifeLock(control)
	if err != nil || running {
		return err
	}
	defer lock.Close()
	probe, cancel := context.WithTimeout(ctx, v.a.probeTimeout())
	_, err = v.a.output(probe, "start local ADB server", v.a.transports())
	cancel()
	if err != nil {
		return err
	}
	args, err := v.launchArgs(ctx, group, inst.Port, emulatorResolvConf...)
	if err != nil {
		return err
	}
	if err := v.scopeGone(ctx, control, record); err != nil {
		return err
	}
	if v.a.cfg.Emulator.IsolateHostLoopback { // empty, without the record of an earlier start's netsimd
		run := emulatorRuntimeDir(home, group)
		if err := errors.Join(os.RemoveAll(run), os.Mkdir(run, 0o700)); err != nil {
			return err
		}
	}
	scope := ""
	if v.a.cfg.SystemdScope == "auto" {
		probe, cancel := context.WithTimeout(ctx, v.a.probeTimeout())
		_, err := v.a.output(probe, "check user systemd", "command -v systemd-run >/dev/null && systemctl --user show-environment >/dev/null")
		cancel()
		if err == nil {
			args = append([]string{"systemd-run", "--user", "--scope", "--quiet", "--collect", "--unit=" + emulatorScope(group), "--"}, args...)
			scope = emulatorScope(group)
		}
	}
	if record.Scope != scope || record.IsolatedLoopback != v.a.cfg.Emulator.IsolateHostLoopback {
		record.Scope = scope
		record.IsolatedLoopback = v.a.cfg.Emulator.IsolateHostLoopback
		if err := record.save(control); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Keep bounded startup diagnostics in the reservation even if the CLI that launched it exits.
	line := androidWords(args...) + " 2>&1 | { head -c " + strconv.Itoa(v.a.cfg.Emulator.LogMaxBytes) + "; cat >/dev/null; } >startup.log"
	cmd := exec.Command(v.a.cfg.Shell[0], "-c", "umask 077; "+line)
	cmd.Dir = control
	cmd.Env = append(os.Environ(), "ANDROID_AVD_HOME="+home, "ANDROID_SDK_ROOT="+v.sdkPath(), "ANDROID_HOME="+v.sdkPath())
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.ExtraFiles = []*os.File{lock}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start Android Emulator: %w", err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func emulatorScope(group string) string { return "graftdeck-android-" + group + ".scope" }

func (v emulatorVM) verifyTransport(ctx context.Context, group, serial, _ string) error {
	home, err := v.home()
	if err != nil {
		return err
	}
	// The console belongs to the host emulator, independent of the guest's ro.serialno.
	out, err := v.a.output(ctx, "Android Emulator AVD path", "exec "+v.a.adbArgs("-s", serial, "emu", "avd", "path"))
	if err != nil {
		return err
	}
	out = strings.TrimSpace(strings.TrimSuffix(strings.ReplaceAll(out, "\r\n", "\n"), "\nOK"))
	if !filepath.IsAbs(out) || filepath.Clean(out) != emulatorAVD(home, group) {
		return fmt.Errorf("ADB endpoint %s does not belong to Android Emulator session device %s", serial, group)
	}
	return nil
}

func (v emulatorVM) stop(ctx context.Context, group string, inst androidVMInstance) error {
	home, err := v.home()
	if err != nil {
		return err
	}
	control := emulatorControl(home, group)
	record, err := readReservation(control)
	if err != nil {
		return err
	}
	if err := record.verify(ctx, home, group); err != nil {
		return err
	}
	if record.Instance != inst.Name || record.Port != inst.Port {
		return errors.New("Android Emulator reservation changed before stop")
	}
	running, err := emulatorRunning(control)
	if err != nil {
		return err
	}
	if !running {
		return v.scopeGone(ctx, control, record)
	}
	serial, err := v.serial(inst)
	if err != nil {
		return err
	}
	probe, cancel := context.WithTimeout(ctx, v.a.probeTimeout())
	killErr := v.verifyTransport(probe, group, serial, "")
	if killErr == nil {
		_, killErr = v.a.output(probe, "stop Android Emulator", "exec "+v.a.adbArgs("-s", serial, "emu", "kill"))
	}
	cancel()
	waitErr := v.waitStopped(ctx, control)
	if waitErr == nil {
		return nil
	}
	if !errors.Is(waitErr, errEmulatorLauncherBusy) || ctx.Err() != nil {
		return errors.Join(killErr, waitErr)
	}
	if record.Scope == "" {
		return errors.Join(errors.New("Android Emulator is still running without a reachable user systemd scope"), killErr, waitErr)
	}
	probe, cancel = context.WithTimeout(ctx, v.a.probeTimeout())
	_, scopeErr := v.a.output(probe, "kill Android Emulator scope",
		"exec "+androidWords("systemctl", "--user", "kill", "--signal=KILL", emulatorScope(group)))
	cancel()
	if waitErr := v.waitStopped(ctx, control); waitErr != nil {
		return errors.Join(killErr, scopeErr, waitErr)
	}
	return nil
}

var errEmulatorLauncherBusy = errors.New("Android Emulator launcher still holds the running lock")

func (v emulatorVM) waitStopped(ctx context.Context, control string) error {
	record, err := readReservation(control)
	if err != nil {
		return err
	}
	wait, cancel := context.WithTimeout(ctx, config.Dur(v.a.cfg.Emulator.StopGrace))
	defer cancel()
	for {
		running, err := emulatorRunning(control)
		if err != nil {
			return err
		}
		if !running {
			// Allow systemd to collect the transient unit after the launcher exits.
			err = v.scopeGone(wait, control, record)
			if err == nil {
				return nil
			}
		}
		select {
		case <-wait.Done():
			if !running {
				return fmt.Errorf("scope disappearance unconfirmed: %w", err)
			}
			return errors.Join(errEmulatorLauncherBusy, wait.Err())
		case <-time.After(v.a.bootPoll()):
		}
	}
}

func (v emulatorVM) remove(ctx context.Context, group string, listed bool) error {
	home, err := v.home()
	if err != nil {
		return err
	}
	control := emulatorControl(home, group)
	if !listed {
		for _, p := range []string{control, emulatorAVD(home, group), filepath.Join(home, group+".ini")} {
			if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("unlisted Android Emulator files for %s; reconcile manually", group)
			}
		}
		return nil
	}
	record, err := readReservation(control)
	if err != nil {
		return err
	}
	if err := record.verify(ctx, home, group); err != nil {
		return err
	}
	lock, running, err := emulatorLifeLock(control)
	if err != nil {
		return err
	}
	if running {
		return errors.New("refusing to remove a running Android Emulator AVD")
	}
	defer lock.Close()
	if err := v.scopeGone(ctx, control, record); err != nil {
		return err
	}
	if err := record.verify(ctx, home, group); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Remove(record.Registration.Path); err != nil {
		return err
	}
	if err := os.RemoveAll(record.AVD.Path); err != nil {
		return err
	}
	return os.RemoveAll(control)
}

func (v emulatorVM) bootFailure(group string) error {
	home, err := v.home()
	if err != nil {
		return err
	}
	control := emulatorControl(home, group)
	running, err := emulatorRunning(control)
	if err != nil || running {
		return err
	}
	r, err := readReservation(control)
	if err != nil {
		return err
	}
	if err := v.scopeGone(context.Background(), control, r); err != nil {
		return err
	}
	return fmt.Errorf("Android Emulator exited before completing boot; see %s", filepath.Join(control, "startup.log"))
}
