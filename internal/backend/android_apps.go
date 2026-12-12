package backend

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/png"
	"io"
	"net"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"graftdeck/internal/projects"
)

func (a *Android) serial(num int) string {
	return net.JoinHostPort(a.cfg.ADBHost, strconv.Itoa(a.cfg.ADBPortBase+num-1))
}

func (a *Android) transport(ctx context.Context, d Device) (string, error) {
	if !a.owns(d.ID) {
		return "", errors.New("invalid Android session device ID")
	}
	addr, ok := a.addresses.Load(d.ID)
	if !ok {
		groups, err := a.fleet(ctx)
		if err != nil {
			return "", err
		}
		group := cvdFind(groups, d.ID)
		if group == nil || len(group.Instances) != 1 {
			return "", errors.New("Android session device is missing")
		}
		num := group.Instances[0].number()
		if num <= 0 || num > 65536-a.cfg.ADBPortBase {
			return "", errors.New("invalid Android instance number")
		}
		addr = a.serial(num)
		a.addresses.Store(d.ID, addr)
	}
	serial := addr.(string)
	t, err := a.deviceTransport(ctx, d.ID, serial)
	if errors.Is(err, errADBOffline) {
		if _, e := a.output(ctx, "adb reconnect", a.connect(serial)); e != nil {
			return "", errors.Join(err, e)
		}
		return a.deviceTransport(ctx, d.ID, serial)
	}
	return t, err
}

var errADBOffline = errors.New("Android ADB device is offline")

// Use a transport ID after checking the guest serial so reusing a Cuttlefish
// port for a different group cannot retarget a command already in flight.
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
			guest, err := a.output(ctx, "ADB guest serial", a.serialProperty(id))
			if err != nil {
				return "", err
			}
			if guest != group {
				return "", fmt.Errorf("ADB endpoint %s does not belong to Android session device %s", serial, group)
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
	t, err := a.transport(ctx, d)
	if err != nil {
		return err
	}
	out, err := a.output(ctx, "adb install", a.installAPK(t, apk))
	return adbSuccess("install", out, err)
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
		err = fmt.Errorf("Android launch of %s failed: %s", pkg, truncate(out, 600))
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
	pid, err := a.output(ctx, "Android app PID", a.appPID(t, pkg))
	if err != nil {
		return fmt.Errorf("could not find a running PID for Android package %s: %w", pkg, err)
	}
	if !positiveAndroidNumber(pid) {
		return fmt.Errorf("no running process for Android package %s", pkg)
	}
	if lines <= 0 {
		lines = 200
	}
	return a.stream(ctx, "Android logcat", a.appLogCommand(t, pid, min(lines, 10000), follow), w)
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
