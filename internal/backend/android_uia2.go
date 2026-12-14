package backend

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/logx"
	"github.com/graftdeck/graftdeck/internal/store"
)

const (
	uia2Package = "io.appium.uiautomator2.server"
	uia2Runner  = uia2Package + ".test/androidx.test.runner.AndroidJUnitRunner"
)

var _ AutomationServer = (*Android)(nil)

func (a *Android) StartAutomation(ctx context.Context, d Device, o AutomationOptions) (Automation, error) {
	if err := validateAutomationPort(o.HostPort); err != nil {
		return Automation{}, err
	}
	if !a.owns(d.ID) {
		return Automation{}, errors.New("invalid Android session device ID")
	}
	cfg := a.cfg.Automation
	start, cancel := context.WithTimeout(ctx, config.Dur(cfg.StartTimeout))
	defer cancel()
	root := filepath.Join(a.state, "automation")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return Automation{}, err
	}
	unlock, busy, err := store.TryLockFile(filepath.Join(root, d.ID+".uia2.lock"))
	if err != nil {
		return Automation{}, err
	}
	if busy {
		return Automation{}, errors.New("UiAutomator2 is already starting or running on this device")
	}
	transport, err := a.prepareUIA2(start, d, root, cfg)
	if err != nil {
		unlock()
		return Automation{}, err
	}

	adb := func(args ...string) string {
		return "exec " + a.adbArgs(append([]string{"-t", transport}, args...)...)
	}
	logx.For("android").Info("Starting UiAutomator2 instrumentation", "event", "android.uia2.instrument", "device", d.ID)
	process := runAutomationProcess(ctx, func(life context.Context) error {
		tail := &logx.Tail{Limit: 4096}
		err := a.runCommand(life, "UiAutomator2 instrumentation", a.guest(transport,
			"am", "instrument", "-w", "-e", "disableAnalytics", "true", uia2Runner), nil, tail, androidCommandBytes)
		logx.For("android").Debug("UiAutomator2 instrumentation exited", "event", "android.uia2.exit", "device", d.ID, "err", errString(err), "output", tail.String())
		return fmt.Errorf("instrumentation ended: %v: %s", err, tail.String())
	})
	var forward string
	stop := process.stopper(func(clean context.Context) error {
		defer unlock()
		logx.For("android").Info("Stopping UiAutomator2", "event", "android.uia2.stop", "device", d.ID, "forward", forward)
		if session := leaseSession(ctx); session != "" {
			clean = WithLeaseSession(clean, session)
		}
		forceStop, cancel := context.WithTimeout(clean, 5*time.Second)
		stopErr := a.stopUIA2(forceStop, d, transport)
		cancel()
		// Remove our listener even if the device lease expired. The transport ID
		// scopes the removal, and --no-rebind below prevents taking another listener.
		var removeErr error
		if forward != "" {
			_, removeErr = a.output(clean, "UiAutomator2 remove forward", adb("forward", "--remove", forward))
		}
		err := errors.Join(removeErr, stopErr)
		if err != nil {
			logx.For("android").Warn("UiAutomator2 cleanup failed", "event", "android.uia2.cleanup", "device", d.ID, "err", err.Error())
		}
		return err
	})
	requested := "tcp:" + strconv.Itoa(o.HostPort)
	logx.For("android").Info("Forwarding UiAutomator2 port", "event", "android.uia2.forward", "device", d.ID, "local", requested)
	out, err := a.output(start, "UiAutomator2 forward", adb("forward", "--no-rebind", requested, "tcp:6790"))
	if err != nil {
		return Automation{}, stopAutomationAfterFailure(ctx, stop, err)
	}
	port := o.HostPort
	if port == 0 {
		port, err = strconv.Atoi(out)
		if err != nil || port < 1 || port > 65535 {
			return Automation{}, stopAutomationAfterFailure(ctx, stop, fmt.Errorf("ADB returned an invalid UiAutomator2 port %q", truncate(out, 80)))
		}
	}
	forward = "tcp:" + strconv.Itoa(port)
	base := automationURL(port)
	logx.For("android").Info("Waiting for UiAutomator2 status", "event", "android.uia2.poll", "device", d.ID, "port", port)
	base, err = waitAutomation(start, process, a.automationHTTP, base, base+"/wd/hub")
	if err != nil {
		logx.For("android").Warn("UiAutomator2 startup failed", "event", "android.uia2.failed", "device", d.ID, "port", port, "err", err.Error())
		return Automation{}, stopAutomationAfterFailure(ctx, stop, err)
	}
	logx.For("android").Info("UiAutomator2 ready", "event", "android.uia2.ready", "device", d.ID, "port", port)
	return Automation{BaseURL: base, Stop: stop}, nil
}

func (a *Android) prepareUIA2(ctx context.Context, d Device, root string, cfg config.Automation) (string, error) {
	if a.cfg.IsPhysical() {
		// Physical phones survive release. Keep their lease stable through APK installation.
		unlock, err := a.lock(ctx, d.ID, true)
		if err != nil {
			return "", err
		}
		defer unlock()
	}
	transport, err := a.transport(ctx, d)
	if err != nil {
		return "", err
	}
	files := []string{
		"apks/appium-uiautomator2-server-v" + cfg.Version + ".apk",
		"apks/appium-uiautomator2-server-debug-androidTest.apk",
	}
	var cache string
	for i, pkg := range []string{uia2Package, uia2Package + ".test"} {
		out, err := a.output(ctx, "UiAutomator2 installed version", a.guest(transport, "dumpsys", "package", pkg))
		if err != nil {
			return "", err
		}
		installed := uia2InstalledVersion(out)
		if installed == cfg.Version {
			logx.For("android").Info("UiAutomator2 APK already installed", "event", "android.uia2.install_skip", "device", d.ID, "package", pkg, "version", cfg.Version)
			continue
		}
		if cache == "" {
			logx.For("android").Info("Preparing pinned UiAutomator2 APKs", "event", "android.uia2.cache", "version", cfg.Version)
			cache, err = cacheAutomationPackage(ctx, filepath.Join(root, "uia2"), cfg, a.automationHTTP,
				func(name string) bool { return name == files[0] || name == files[1] }, files...)
			if err != nil {
				return "", fmt.Errorf("preparing UiAutomator2 APKs: %w", err)
			}
		}
		apk := filepath.Join(cache, files[i])
		// Android test APKs can omit versionName. Compare the installed APK
		// with the pinned copy so an older runner is never mistaken for this one.
		if i == 1 && (installed == "" || installed == "null") && a.uia2InstalledAPKMatches(ctx, transport, pkg, apk) {
			logx.For("android").Info("UiAutomator2 runner APK already installed", "event", "android.uia2.install_skip", "device", d.ID, "package", pkg, "version", cfg.Version)
			continue
		}
		args := []string{"-t", transport, "install", "-r", "-g"}
		if i == 1 {
			args = append(args, "-t") // allow a test-only APK
		}
		logx.For("android").Info("Installing UiAutomator2 APK", "event", "android.uia2.install", "device", d.ID, "package", pkg, "version", cfg.Version)
		out, err = a.output(ctx, "UiAutomator2 install", "exec "+a.adbArgs(append(args, apk)...))
		if err := adbSuccess("UiAutomator2 install", out, err); err != nil {
			return "", err
		}
	}
	return transport, a.checkLease(ctx, d.ID)
}

func (a *Android) uia2InstalledAPKMatches(ctx context.Context, transport, pkg, apk string) bool {
	out, err := a.output(ctx, "UiAutomator2 runner path", a.guest(transport, "pm", "path", pkg))
	path, ok := strings.CutPrefix(out, "package:")
	if err != nil || !ok || !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "\r\n") {
		return false
	}
	out, err = a.output(ctx, "UiAutomator2 runner digest", a.guest(transport, "sha256sum", path))
	fields := strings.Fields(out)
	if err != nil || len(fields) == 0 {
		return false
	}
	f, err := os.Open(apk)
	if err != nil {
		return false
	}
	defer f.Close()
	digest := sha256.New()
	_, err = io.Copy(digest, f)
	return err == nil && strings.EqualFold(fields[0], fmt.Sprintf("%x", digest.Sum(nil)))
}

func uia2InstalledVersion(output string) string {
	for line := range strings.SplitSeq(output, "\n") {
		if version, ok := strings.CutPrefix(strings.TrimSpace(line), "versionName="); ok {
			return version
		}
	}
	return ""
}

func (a *Android) stopUIA2(ctx context.Context, d Device, transport string) error {
	if a.cfg.IsPhysical() {
		unlock, err := a.lock(ctx, d.ID, true)
		if err != nil {
			return err
		}
		defer unlock()
	}
	if err := a.checkLease(ctx, d.ID); err != nil {
		return err
	}
	_, err := a.output(ctx, "UiAutomator2 force-stop", a.stopApp(transport, uia2Package))
	return err
}
