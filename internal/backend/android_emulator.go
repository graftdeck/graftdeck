package backend

import (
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

	"graftdeck/internal/config"
)

type emulatorVM struct{ a *Android }

type emulatorReservation struct {
	Instance string `json:"instance"`
	Port     int    `json:"port"`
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
	img, err := v.systemImage(ctx)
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
	record := emulatorReservation{androidModelID(model) + "n" + strconv.Itoa(slot), v.a.cfg.Emulator.ConsolePort(slot)}
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if err := writeEmulatorFile(filepath.Join(control, "reservation.tmp"), data); err != nil {
		return err
	}
	// Publish the complete record together so concurrent fleet readers never see a partial reservation.
	if err := os.Rename(filepath.Join(control, "reservation.tmp"), filepath.Join(control, "reservation.json")); err != nil {
		return err
	}
	if err := os.Mkdir(avd, 0o700); err != nil {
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
	return writeEmulatorFile(ini, fmt.Appendf(nil, "avd.ini.encoding=UTF-8\npath=%s\ntarget=android-%s\n", avd, img.api))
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
		file, err := os.Open(filepath.Join(control, "reservation.json"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(io.LimitReader(file, androidCommandBytes))
		file.Close()
		var record emulatorReservation
		if err != nil || json.Unmarshal(data, &record) != nil || !emulatorInstanceName.MatchString(record.Instance) || !emulatorPortValid(record.Port) {
			return nil, fmt.Errorf("invalid Android Emulator reservation for %s", group)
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
		}
		groups = append(groups, androidVMGroup{Name: group, Instances: []androidVMInstance{{Name: record.Instance, Port: record.Port, Status: state}}})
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
	// Every session owns a writable AVD. Cold boots avoid loading or saving snapshots, and
	// -wipe-data initializes its private data image even if this reservation previously failed to boot.
	args := []string{v.emulatorPath(), "-avd", group, "-no-window", "-no-audio", "-no-boot-anim",
		"-no-snapshot", "-wipe-data", "-gpu", v.a.cfg.Emulator.GPU, "-port", strconv.Itoa(inst.Port)}
	args = append(args, v.a.cfg.Emulator.ExtraArgs...)
	marker := filepath.Join(control, "scoped")
	if err := os.Remove(marker); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if v.a.cfg.SystemdScope == "auto" {
		probe, cancel := context.WithTimeout(ctx, v.a.probeTimeout())
		_, err := v.a.output(probe, "check user systemd", "command -v systemd-run >/dev/null && systemctl --user show-environment >/dev/null")
		cancel()
		if err == nil {
			args = append([]string{"systemd-run", "--user", "--scope", "--quiet", "--collect", "--unit=" + emulatorScope(group), "--"}, args...)
			if err := os.WriteFile(marker, nil, 0o600); err != nil {
				return err
			}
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

func (v emulatorVM) connect(context.Context, string) error {
	// The Emulator registers with the local ADB server itself. adb connect would give it a second identity.
	return nil
}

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
	running, err := emulatorRunning(control)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !running {
		return err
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
	if _, err := os.Stat(filepath.Join(control, "scoped")); err != nil {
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

func (v emulatorVM) waitStopped(ctx context.Context, control string) error {
	ctx, cancel := context.WithTimeout(ctx, config.Dur(v.a.cfg.Emulator.StopGrace))
	defer cancel()
	for {
		running, err := emulatorRunning(control)
		if err != nil || !running {
			return err
		}
		select {
		case <-ctx.Done():
			running, err := emulatorRunning(control)
			if err != nil || !running {
				return err
			}
			return fmt.Errorf("waiting for Android Emulator to stop: %w", ctx.Err())
		case <-time.After(v.a.bootPoll()):
		}
	}
}

func (v emulatorVM) remove(_ context.Context, group string, _ bool) error {
	home, err := v.home()
	if err != nil {
		return err
	}
	control := emulatorControl(home, group)
	running, err := emulatorRunning(control)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if running {
		return errors.New("refusing to remove a running Android Emulator AVD")
	}
	if err := os.Remove(filepath.Join(home, group+".ini")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.RemoveAll(emulatorAVD(home, group)); err != nil {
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
	return fmt.Errorf("Android Emulator exited before completing boot; see %s", filepath.Join(control, "startup.log"))
}
