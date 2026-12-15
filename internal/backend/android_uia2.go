package backend

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/logx"
	"github.com/graftdeck/graftdeck/internal/store"
)

const (
	uia2Package = "io.appium.uiautomator2.server"
	uia2Runner  = uia2Package + ".test/androidx.test.runner.AndroidJUnitRunner"
)

var _ AutomationServer = (*Android)(nil)

type uia2Server struct {
	Base  string `json:"base"`
	Lease string `json:"lease"`
}

func (a *Android) StartAutomation(ctx context.Context, d Device, o AutomationOptions) (Automation, error) {
	session := leaseSession(ctx)
	if session == "" {
		return Automation{}, errors.New("Android automation requires a lease session")
	}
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
	record := filepath.Join(root, d.ID+".uia2.json")
	unlockRecord, err := lockAutomation(start, record+".lock")
	if err != nil {
		return Automation{}, err
	}
	unlock, busy, err := store.TryLockFile(filepath.Join(root, d.ID+".uia2.lock"))
	if err == nil && !busy {
		// A previous process may have exited without clearing its endpoint.
		err = removeUIA2Record(record)
		if err != nil {
			unlock()
		}
	}
	unlockRecord()
	if err != nil {
		return Automation{}, err
	}
	if busy {
		return Automation{}, errors.New("UiAutomator2 is already starting or running on this device")
	}
	unlockPhone := func() {}
	if a.cfg.IsPhysical() {
		unlockPhone, err = a.lock(start, d.ID, true)
		if err != nil {
			unlock()
			return Automation{}, err
		}
	}
	transport, err := a.prepareUIA2(start, d, root, cfg)
	if err != nil {
		unlockPhone()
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
	cleanup := func(clean context.Context, starting bool) error {
		logx.For("android").Info("Stopping UiAutomator2", "event", "android.uia2.stop", "device", d.ID, "forward", forward)
		recordErr := a.clearUIA2Endpoint(clean, d.ID)
		clean = WithLeaseSession(clean, session)
		forceStop, cancel := context.WithTimeout(clean, 5*time.Second)
		stopErr := a.stopUIA2(forceStop, d, transport)
		cancel()
		if a.cfg.IsPhysical() && errors.Is(stopErr, errAndroidLeaseEnded) {
			// The phone release owns cleanup once it marks the lease ending.
			if !starting {
				return recordErr
			}
			// Startup still holds the phone lock, so it can remove its own forward
			// before release does its scan and returns the phone.
			stopErr = nil
		}
		var removeErr error
		if forward != "" {
			_, removeErr = a.output(clean, "UiAutomator2 remove forward", adb("forward", "--remove", forward))
		}
		err := errors.Join(recordErr, removeErr, stopErr)
		if err != nil {
			logx.For("android").Warn("UiAutomator2 cleanup failed", "event", "android.uia2.cleanup", "device", d.ID, "err", err.Error())
		}
		return err
	}
	fail := func(err error) (Automation, error) {
		// Transfer both locks to cleanup so a timed-out caller cannot release
		// the phone while the failed start is still being torn down.
		stop := process.stopper(func(clean context.Context) error {
			defer unlock()
			defer unlockPhone()
			return cleanup(clean, true)
		})
		return Automation{}, stopAutomationAfterFailure(ctx, stop, err)
	}
	requested := "tcp:" + strconv.Itoa(o.HostPort)
	logx.For("android").Info("Forwarding UiAutomator2 port", "event", "android.uia2.forward", "device", d.ID, "local", requested)
	out, err := a.output(start, "UiAutomator2 forward", adb("forward", "--no-rebind", requested, "tcp:6790"))
	if err != nil {
		return fail(err)
	}
	port := o.HostPort
	if port == 0 {
		port, err = strconv.Atoi(out)
		if err != nil || port < 1 || port > 65535 {
			return fail(fmt.Errorf("ADB returned an invalid UiAutomator2 port %q", truncate(out, 80)))
		}
	}
	forward = "tcp:" + strconv.Itoa(port)
	base := automationURL(port)
	logx.For("android").Info("Waiting for UiAutomator2 status", "event", "android.uia2.poll", "device", d.ID, "port", port)
	base, err = waitAutomation(start, process, a.automationHTTP, base, base+"/wd/hub")
	if err != nil {
		logx.For("android").Warn("UiAutomator2 startup failed", "event", "android.uia2.failed", "device", d.ID, "port", port, "err", err.Error())
		return fail(err)
	}
	if err := a.checkLease(start, d.ID); err != nil {
		return fail(err)
	}
	if err := writeUIA2Record(start, record, uia2Server{Base: base, Lease: session}); err != nil {
		return fail(err)
	}
	unlockPhone()
	stop := process.stopper(func(clean context.Context) error {
		defer unlock()
		if a.cfg.IsPhysical() {
			unlockPhone, err := a.lock(clean, d.ID, true)
			if err != nil {
				return err
			}
			defer unlockPhone()
		}
		return cleanup(clean, false)
	})
	logx.For("android").Info("UiAutomator2 ready", "event", "android.uia2.ready", "device", d.ID, "port", port)
	return Automation{BaseURL: base, Stop: stop}, nil
}

func writeUIA2Record(ctx context.Context, path string, server uia2Server) error {
	unlock, err := lockAutomation(ctx, path+".lock")
	if err != nil {
		return err
	}
	defer unlock()
	// Readers and writers share the record lock. A crashed writer also loses
	// the lifetime lock, so readers will ignore any partial record it leaves.
	data, err := json.Marshal(server)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

func removeUIA2Record(path string) error {
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (a *Android) clearUIA2Endpoint(ctx context.Context, id string) error {
	path := filepath.Join(a.state, "automation", id+".uia2.json")
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	unlock, err := lockAutomation(ctx, path+".lock")
	if err != nil {
		return err
	}
	defer unlock()
	return removeUIA2Record(path)
}

func (a *Android) readRunningUIA2Hierarchy(ctx context.Context, id string) (data []byte, running bool, err error) {
	root := filepath.Join(a.state, "automation")
	path := filepath.Join(root, id+".uia2.json")
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	unlockRecord, err := lockAutomation(ctx, path+".lock")
	if err != nil {
		return nil, false, err
	}
	defer unlockRecord()
	unlock, busy, err := store.TryLockFile(filepath.Join(root, id+".uia2.lock"))
	if err != nil {
		return nil, false, err
	}
	if !busy {
		unlock()
		return nil, false, nil // the process that owned the endpoint is gone
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil // the endpoint closed while we waited for the record lock
	}
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	const maxRecord = 4096
	raw, err := io.ReadAll(io.LimitReader(f, maxRecord+1))
	if err != nil {
		return nil, false, err
	}
	var server uia2Server
	if len(raw) > maxRecord || json.Unmarshal(raw, &server) != nil || !validUIA2Base(server.Base) {
		return nil, false, errors.New("invalid UiAutomator2 endpoint record")
	}
	data, err = a.readUIA2Hierarchy(ctx, server)
	return data, true, err
}

func validUIA2Base(base string) bool {
	root := strings.TrimSuffix(base, "/wd/hub")
	value, ok := strings.CutPrefix(root, "http://127.0.0.1:")
	port, err := strconv.Atoi(value)
	return ok && err == nil && port > 0 && validateAutomationPort(port) == nil && root == automationURL(port)
}

func (a *Android) readUIA2Hierarchy(ctx context.Context, server uia2Server) ([]byte, error) {
	if session := leaseSession(ctx); session == "" || session != server.Lease {
		return nil, errors.New("the UiAutomator2 server belongs to a different Android lease session")
	}
	client := &http.Client{Transport: a.automationHTTP, CheckRedirect: refuseRedirect, Timeout: config.Dur(a.cfg.SnapshotWait)}
	var sessions struct {
		Value []struct{ ID string }
	}
	limit := int64(a.cfg.SnapshotBytes)
	if err := readUIA2Response(ctx, client, server.Base+"/sessions", "list UiAutomator2 sessions", limit, &sessions); err != nil {
		return nil, err
	}
	if len(sessions.Value) == 0 || sessions.Value[0].ID == "" {
		return nil, errors.New("the Appium session's UiAutomator2 server has no session yet")
	}
	var source struct{ Value string }
	endpoint := server.Base + "/session/" + url.PathEscape(sessions.Value[0].ID) + "/source"
	if err := readUIA2Response(ctx, client, endpoint, "read the UiAutomator2 hierarchy", limit, &source); err != nil {
		return nil, err
	}
	return []byte(source.Value), nil
}

func readUIA2Response(ctx context.Context, client *http.Client, endpoint, action string, limit int64, value any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return androidUICommandError(action, err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return androidUICommandError(action, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Android could not %s: HTTP %d%s", action, resp.StatusCode, uia2ErrorDetail(resp.Body))
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return androidUICommandError(action, err)
	}
	if int64(len(body)) > limit {
		return fmt.Errorf("Android could not %s: response exceeds %d bytes", action, limit)
	}
	if err := json.Unmarshal(body, value); err != nil {
		return fmt.Errorf("Android could not %s: invalid JSON response", action)
	}
	return nil
}

// uia2ErrorDetail is what a UiAutomator2 server said with a failed answer: its W3C error and message (the stack trace
// is left out), else the start of the body. The Windows test PC's Emulator answered a hierarchy read with HTTP 500
// after fingerprint touches (14 and 15 Dec 2026) and the error said nothing more, so the cause was never captured.
func uia2ErrorDetail(body io.Reader) string {
	data, _ := io.ReadAll(io.LimitReader(body, 16<<10))
	var reply struct {
		Value struct{ Error, Message string }
	}
	if json.Unmarshal(data, &reply) == nil {
		if said := strings.TrimSpace(reply.Value.Error + " " + reply.Value.Message); said != "" {
			return ": " + truncate(said, 300)
		}
	}
	if said := strings.TrimSpace(string(data)); said != "" && utf8.ValidString(said) {
		return ": " + truncate(said, 200)
	}
	return ""
}

func (a *Android) prepareUIA2(ctx context.Context, d Device, root string, cfg config.Automation) (string, error) {
	transport, err := a.transport(ctx, d)
	if err != nil {
		return "", err
	}
	files := []string{
		"apks/appium-uiautomator2-server-v" + cfg.Version + ".apk",
		"apks/appium-uiautomator2-server-debug-androidTest.apk",
	}
	logx.For("android").Info("Preparing pinned UiAutomator2 APKs", "event", "android.uia2.cache", "version", cfg.Version)
	cache, err := cacheAutomationPackage(ctx, filepath.Join(root, "uia2"), cfg, a.automationHTTP,
		func(name string) bool { return name == files[0] || name == files[1] }, files...)
	if err != nil {
		return "", fmt.Errorf("preparing UiAutomator2 APKs: %w", err)
	}
	for i, pkg := range []string{uia2Package, uia2Package + ".test"} {
		out, err := a.output(ctx, "UiAutomator2 installed version", a.guest(transport, "dumpsys", "package", pkg))
		if err != nil {
			return "", err
		}
		installed := uia2InstalledVersion(out)
		apk := filepath.Join(cache, files[i])
		// Android test APKs can omit versionName. Compare the installed APK
		// with the pinned copy so an older runner is never mistaken for this one.
		if versionMatches := installed == cfg.Version || i == 1 && (installed == "" || installed == "null"); versionMatches &&
			a.uia2InstalledAPKMatches(ctx, transport, pkg, apk) {
			logx.For("android").Info("UiAutomator2 APK already installed", "event", "android.uia2.install_skip", "device", d.ID, "package", pkg, "version", cfg.Version)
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
	installed := a.androidInstalledAPKDigest(ctx, transport, pkg)
	if installed == "" {
		return false
	}
	f, err := os.Open(apk)
	if err != nil {
		return false
	}
	defer f.Close()
	digest := sha256.New()
	_, err = io.Copy(digest, f)
	return err == nil && strings.EqualFold(installed, fmt.Sprintf("%x", digest.Sum(nil)))
}

func (a *Android) androidInstalledAPKDigest(ctx context.Context, transport, pkg string) string {
	out, err := a.output(ctx, "installed APK path", a.guest(transport, "pm", "path", pkg))
	path, ok := strings.CutPrefix(out, "package:")
	if err != nil || !ok || !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "\r\n") {
		return ""
	}
	out, err = a.output(ctx, "installed APK digest", a.guest(transport, "sha256sum", path))
	fields := strings.Fields(out)
	if err != nil || len(fields) == 0 {
		return ""
	}
	return fields[0]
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
	if err := a.checkLease(ctx, d.ID); err != nil {
		return err
	}
	_, err := a.output(ctx, "UiAutomator2 force-stop", a.stopApp(transport, uia2Package))
	return err
}
