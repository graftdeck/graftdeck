package backend

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/png"
	"io"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/logx"
	"github.com/graftdeck/graftdeck/internal/projects"
)

// errAndroidLeaseEnded: with snapshot_reset a pool device outlives its session and goes back to the pool, and on to
// the next session, under the same ID.
var errAndroidLeaseEnded = errors.New("this Android device no longer belongs to the session: the session was closed")

// checkLease refuses a call made for a session (WithLeaseSession) on a pool device that is no longer leased to that
// session: a call that waited for the device lock while its session closed and the device was restored for the pool
// (or for another organization's session) must not reach it. Calls without a session are the pool's own work, and a
// device outside the pool goes away with its session.
func (a *Android) checkLease(ctx context.Context, id string) error {
	session := leaseSession(ctx)
	if a.cfg.IsPhysical() {
		// A phone is never a session's own device: every call needs its lease, held by this session when one is named.
		leases, err := a.readPhoneLeases()
		if err != nil {
			return err
		}
		l, ok := leases[id]
		if !ok || (session != "" && id != a.group(session)) {
			return errAndroidLeaseEnded
		}
		if l.SerialNo == "" {
			return errPhoneQuarantined
		}
		if l.Ending {
			return errAndroidLeaseEnded
		}
		return nil
	}
	if session == "" {
		return nil
	}
	spares, err := a.readSpareRecords()
	if err != nil {
		return err
	}
	if s, ok := spares[id]; ok && (s.Session != a.group(session) || s.Ending) {
		return errAndroidLeaseEnded
	}
	return nil
}

// transport is the way every session call reaches its device over ADB, so it checks the session's lease, before and
// again after it picks the ADB transport: a release ends the lease before it stops the device, and a transport the
// device had before it stopped does not reach it again, so a transport picked while the lease held never reaches the
// next session.
func (a *Android) transport(ctx context.Context, d Device) (string, error) {
	if !a.owns(d.ID) {
		return "", errors.New("invalid Android session device ID")
	}
	if err := a.checkLease(ctx, d.ID); err != nil {
		return "", err
	}
	t, err := a.pickTransport(ctx, d)
	if err == nil {
		err = a.checkLease(ctx, d.ID)
	}
	if err != nil {
		return "", err
	}
	return t, nil
}

func (a *Android) pickTransport(ctx context.Context, d Device) (string, error) {
	addr, ok := a.addresses.Load(d.ID)
	if !ok {
		groups, err := a.fleet(ctx)
		if err != nil {
			return "", err
		}
		group := findAndroidVM(groups, d.ID)
		if group == nil || len(group.Instances) != 1 {
			return "", errors.New("Android session device is missing")
		}
		addr, err = a.vm().serial(group.Instances[0])
		if err != nil {
			return "", err
		}
		a.addresses.Store(d.ID, addr)
	}
	serial := addr.(string)
	t, err := a.deviceTransport(ctx, d.ID, serial)
	if errors.Is(err, errADBOffline) {
		if e := a.vm().connect(ctx, d.ID, serial); e != nil {
			return "", errors.Join(err, e)
		}
		return a.deviceTransport(ctx, d.ID, serial)
	}
	return t, err
}

var errADBOffline = errors.New("Android ADB device is offline")

// Use a transport ID after checking ownership so a reused port cannot retarget a command already in flight.
func (a *Android) deviceTransport(ctx context.Context, group, serial string) (string, error) {
	devices, err := a.output(ctx, "adb devices", a.transports())
	if err != nil {
		return "", err
	}
	for line := range strings.SplitSeq(devices, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[0] != serial || fields[1] != "device" {
			continue
		}
		for _, field := range fields[2:] {
			id, ok := strings.CutPrefix(field, "transport_id:")
			if !ok || !positiveAndroidNumber(id) {
				continue
			}
			if err := a.vm().verifyTransport(ctx, group, serial, id); err != nil {
				return "", err
			}
			return id, nil
		}
	}
	return "", fmt.Errorf("%w: %s", errADBOffline, serial)
}

func positiveAndroidNumber(s string) bool {
	n, err := strconv.ParseUint(s, 10, 64)
	return err == nil && n > 0
}

func androidPackageError(pkg string) error {
	if !projects.ValidAndroidPackage(pkg) {
		return fmt.Errorf("invalid Android package name %q", pkg)
	}
	return nil
}

func (a *Android) Install(ctx context.Context, d Device, apk string) error {
	if !strings.EqualFold(path.Ext(apk), ".apk") || !path.IsAbs(apk) {
		return errors.New("Android installs APK files only; upload an .apk")
	}
	var pkgs []string
	if a.cfg.IsPhysical() {
		limit := a.inspectBytes
		if limit <= 0 {
			limit = projects.DefaultLimits.InspectBytes
		}
		pkg, err := a.testAPKPackage(ctx, apk, limit)
		if err != nil {
			return err
		}
		pkgs = []string{pkg}
	}
	_, err := a.installing(ctx, d, pkgs, func(t string) error {
		out, err := a.output(ctx, "adb install", a.installAPK(t, apk))
		return adbSuccess("install", out, err)
	})
	return err
}

// installing reaches the session's device and runs install, the adb installs of the packages pkgs, over its transport,
// which it returns. On a phone it holds the device lock from the lease check through the install record to the end
// of install: a phone keeps its ADB transport after its release (nothing stops it), so an install that paused after
// its record would land after the release's cleanup had found the app absent, and stay on the phone for its next
// session. The release takes the same lock before it cleans the phone, so an install either finishes first, and is
// uninstalled, or finds the lease ended.
func (a *Android) installing(ctx context.Context, d Device, pkgs []string, install func(transport string) error) (string, error) {
	if a.cfg.IsPhysical() {
		if !a.owns(d.ID) {
			return "", errors.New("invalid Android session device ID")
		}
		unlock, err := a.lock(ctx, d.ID, true)
		if err != nil {
			return "", err
		}
		defer unlock()
	}
	t, err := a.transport(ctx, d)
	if err != nil {
		return "", err
	}
	for _, pkg := range pkgs {
		if err := a.notePhoneInstall(ctx, d.ID, t, pkg); err != nil {
			return "", err
		}
	}
	return t, install(t)
}

func adbSuccess(op, out string, err error) error {
	if err != nil {
		return err
	}
	if !strings.HasSuffix(out, "Success") {
		return fmt.Errorf("Android %s failed: %s", op, truncate(out, 600))
	}
	return nil
}

var activityClass = regexp.MustCompile(`^\.?[A-Za-z_$][A-Za-z0-9_$.]*$`)

func (a *Android) Launch(ctx context.Context, d Device, pkg string) error {
	if err := androidPackageError(pkg); err != nil {
		return err
	}
	t, err := a.transport(ctx, d)
	if err != nil {
		return err
	}
	out, err := a.output(ctx, "resolve Android launcher activity", a.resolveApp(t, pkg))
	if err != nil {
		return err
	}
	component := out[strings.LastIndexByte(out, '\n')+1:]
	name, ok := strings.CutPrefix(strings.TrimSpace(component), pkg+"/")
	if !ok || !activityClass.MatchString(name) {
		return fmt.Errorf("no launcher activity found for Android package %s", pkg)
	}
	out, err = a.output(ctx, "launch Android app", a.startApp(t, pkg+"/"+name))
	if err == nil && !strings.Contains(out, "Status: ok") {
		// am start -W stops waiting with "Status: timeout" while a slow first launch is still drawing: on a Windows 11
		// test PC (13 Dec 2026) it gave up after 51 s and the app was on screen a moment later. A launch whose process
		// runs has started. Why that launch took so long is not known yet, so each one is logged with am's wait.
		if strings.Contains(out, "Status: timeout") {
			if pid, pidErr := a.output(ctx, "Android app PID", a.appPID(t, pkg)); pidErr == nil && strings.TrimSpace(pid) != "" {
				wait := ""
				for _, line := range strings.Split(out, "\n") {
					if v, ok := strings.CutPrefix(strings.TrimSpace(line), "WaitTime:"); ok {
						wait = strings.TrimSpace(v)
					}
				}
				logx.For("android").Warn("app launch outlasted am start's wait; its process runs", "event", "android.launch",
					"device", d.ID, "package", pkg, "am_wait_ms", wait)
				return nil
			}
		}
		err = fmt.Errorf("Android launch of %s failed: %s", pkg, truncate(out, 600))
		// A release drops the device's ADB connection first, so a launch under way when its session closes ends with
		// "Starting: Intent ..." and no status: say so rather than leave a failed launch to explain (test PC, 13 Dec 2026).
		if !strings.Contains(out, "Status:") && errors.Is(a.checkLease(ctx, d.ID), errAndroidLeaseEnded) {
			err = fmt.Errorf("Android launch of %s stopped: %w", pkg, errAndroidLeaseEnded)
		}
	}
	return err
}

func (a *Android) Terminate(ctx context.Context, d Device, pkg string) error {
	if err := androidPackageError(pkg); err != nil {
		return err
	}
	t, err := a.transport(ctx, d)
	if err != nil {
		return err
	}
	_, err = a.output(ctx, "stop Android app", a.stopApp(t, pkg))
	return err
}

func (a *Android) Uninstall(ctx context.Context, d Device, pkg string) error {
	if err := androidPackageError(pkg); err != nil {
		return err
	}
	t, err := a.transport(ctx, d)
	if err != nil {
		return err
	}
	out, err := a.output(ctx, "adb uninstall", a.uninstallApp(t, pkg))
	return adbSuccess("uninstall", out, err)
}

func (a *Android) ListApps(ctx context.Context, d Device) ([]App, error) {
	t, err := a.transport(ctx, d)
	if err != nil {
		return nil, err
	}
	apps := []App{}
	for _, kind := range []struct{ flag, label string }{{"-3", "User"}, {"-s", "System"}} {
		out, err := a.output(ctx, "list Android packages", a.packages(t, kind.flag))
		if err != nil {
			return nil, err
		}
		var packages []string
		for line := range strings.SplitSeq(out, "\n") {
			pkg, ok := strings.CutPrefix(strings.TrimSpace(line), "package:")
			if ok && projects.ValidAndroidPackage(pkg) {
				packages = append(packages, pkg)
			}
		}
		sort.Strings(packages)
		for _, pkg := range packages {
			apps = append(apps, App{BundleID: pkg, Type: kind.label, Name: pkg})
		}
	}
	return apps, nil
}

// androidResumed is the activity in front in `dumpsys activity activities`: topResumedActivity from Android 10,
// mResumedActivity before it, "ResumedActivity:" in a task's own lines. Its package is group 1.
var androidResumed = regexp.MustCompile(`(?m)(?:topResumedActivity|mResumedActivity|ResumedActivity:)\s*[=:]?\s*ActivityRecord\{\S+ u\d+ ([A-Za-z0-9_.]+)/`)

// ForegroundApp reads the activity in front and the home screen's package (the HOME intent's activity): the home
// screen in front means no app is. The package's process gives the PID.
func (a *Android) ForegroundApp(ctx context.Context, d Device) (ForegroundApp, error) {
	t, err := a.transport(ctx, d)
	if err != nil {
		return ForegroundApp{}, err
	}
	top, err := a.output(ctx, "Android foreground activity", a.guest(t, "dumpsys", "activity", "activities"))
	if err != nil {
		return ForegroundApp{}, err
	}
	m := androidResumed.FindStringSubmatch(top)
	if m == nil {
		return ForegroundApp{}, nil // nothing resumed: the screen is off or the system is between activities
	}
	pkg := m[1]
	home, err := a.output(ctx, "Android home screen", a.guest(t, "cmd", "package", "resolve-activity", "--brief",
		"-a", "android.intent.action.MAIN", "-c", "android.intent.category.HOME"))
	if err != nil {
		return ForegroundApp{}, err
	}
	if lines := strings.Split(home, "\n"); strings.HasPrefix(strings.TrimSpace(lines[len(lines)-1]), pkg+"/") {
		return ForegroundApp{}, nil
	}
	if androidPackageError(pkg) != nil {
		return ForegroundApp{}, nil
	}
	app := ForegroundApp{ID: pkg}
	if pid, err := a.output(ctx, "Android app PID", a.appPID(t, pkg)); err == nil && positiveAndroidNumber(pid) {
		app.PID, _ = strconv.Atoi(pid)
	}
	return app, nil
}

func (a *Android) AppLog(ctx context.Context, d Device, pkg string, lines int, follow bool, w io.Writer) error {
	if err := androidPackageError(pkg); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	t, err := a.transport(ctx, d)
	if err != nil {
		return err
	}
	if lines <= 0 {
		lines = 200
	}
	lines = min(lines, 10000)
	pid, err := a.output(ctx, "Android app PID", a.appPID(t, pkg))
	if err == nil && positiveAndroidNumber(pid) {
		return a.stream(ctx, "Android logcat", a.appLogCommand(t, pid, lines, follow), w)
	}
	if follow {
		if err == nil {
			err = errors.New("no process")
		}
		return fmt.Errorf("could not find a running PID for Android package %s: %w", pkg, err)
	}
	// An app that is not running has no PID; its earlier lines are still in logcat under its user ID. Without this the
	// app log saved when a session closed was empty after an instrumented test run, which leaves the app stopped
	// (Emulator on the Windows test PC, 13 Dec 2026: "could not find a running PID", no app log in the export).
	// logcat's own --uid filter answers nothing to adb's shell user (API 35 Emulator, same day), so the dump carries
	// each line's UID and only the app's lines are kept here.
	uid, uerr := a.appUID(ctx, t, pkg)
	if uerr != nil {
		return fmt.Errorf("Android package %s is not running, and its earlier log could not be found: %w", pkg, uerr)
	}
	keep := &uidLines{uid: uid, keep: lines}
	if err := a.stream(ctx, "Android logcat", a.appUIDLogCommand(t), keep); err != nil {
		return err
	}
	for _, line := range keep.last() {
		if _, err := io.WriteString(w, line+"\n"); err != nil {
			return err
		}
	}
	return nil
}

// uidLines keeps the newest lines of one user ID from `logcat -v threadtime -v uid`, whose third field is the UID.
type uidLines struct {
	uid   string
	keep  int
	part  []byte
	lines []string
}

func (u *uidLines) Write(p []byte) (int, error) {
	u.part = append(u.part, p...)
	for {
		i := bytes.IndexByte(u.part, '\n')
		if i < 0 {
			break
		}
		u.add(string(u.part[:i]))
		u.part = u.part[i+1:]
	}
	return len(p), nil
}

func (u *uidLines) add(line string) {
	if f := strings.Fields(line); len(f) > 3 && f[2] == u.uid {
		u.lines = append(u.lines, strings.TrimRight(line, "\r"))
		if len(u.lines) > 2*u.keep {
			u.lines = append([]string(nil), u.lines[len(u.lines)-u.keep:]...)
		}
	}
}

func (u *uidLines) last() []string {
	if len(u.part) > 0 {
		u.add(string(u.part))
		u.part = nil
	}
	return u.lines[max(0, len(u.lines)-u.keep):]
}

// appUID is the package's Linux user ID from `cmd package list packages -U`, which also lists packages that only
// contain the name (a test package), so only the exact package counts.
func (a *Android) appUID(ctx context.Context, transport, pkg string, options ...string) (string, error) {
	args := append([]string{"package", "list", "packages", "-U"}, options...)
	out, err := a.output(ctx, "Android app UID", a.guest(transport, "cmd", append(args, pkg)...))
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(out, "\n") {
		name, uid, ok := strings.Cut(strings.TrimSpace(line), " uid:")
		if ok && name == "package:"+pkg && positiveAndroidNumber(uid) {
			return uid, nil
		}
	}
	return "", fmt.Errorf("package %s is not installed", pkg)
}

func (a *Android) Screenshot(ctx context.Context, d Device, w io.Writer) error {
	t, err := a.transport(ctx, d)
	if err != nil {
		return err
	}
	b, err := a.capture(ctx, "Android screenshot", a.screenCommand(t), int64(a.cfg.MaxFrameBytes))
	if err != nil {
		return err
	}
	if _, err := png.DecodeConfig(bytes.NewReader(b)); err != nil {
		return fmt.Errorf("adb screencap did not return a PNG: %w", err)
	}
	_, err = w.Write(b)
	return err
}

var (
	_ AppManager   = (*Android)(nil)
	_ DeviceLister = (*Android)(nil)
	_ AppLogger    = (*Android)(nil)
	_ Catalog      = (*Android)(nil)
	_ Toolchain    = (*Android)(nil)
	_ ImageFetcher = (*Android)(nil)
)
