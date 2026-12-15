package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/logx"
	"github.com/graftdeck/graftdeck/internal/projects"
)

// Physical phones (backend.android.engine "physical"): phones attached to the engine host over USB or paired Wi-Fi
// adb. A phone cannot be reset like a virtual device: its owner's accounts, files and apps stay on it. So each phone
// belongs to one organization (backend.android.phones) and is leased only to that organization's sessions; a lease
// records the apps its session installed, and its release uninstalls exactly those and what Graftdeck put on the
// phone (the scrcpy server, its ADB forwards) before the phone is free again. Nothing powers, boots or resets a phone.

type leaseOrganizationKey struct{}

// WithLeaseOrganization carries the organization of the session a device is created for, for engines whose devices
// belong to one organization (physical phones).
func WithLeaseOrganization(ctx context.Context, org string) context.Context {
	return context.WithValue(ctx, leaseOrganizationKey{}, org)
}

// LeaseOrganization is the organization WithLeaseOrganization carries ("" without one).
func LeaseOrganization(ctx context.Context) string {
	org, _ := ctx.Value(leaseOrganizationKey{}).(string)
	return org
}

// phoneLease is a phone in a session, keyed by the session's own group ID (Android.group).
type phoneLease struct {
	Serial string `json:"serial"`
	// SerialNo is the ro.serialno of the phone leased: the phone itself, whichever adb serial reaches it. A phone is
	// leased once by it, and only a transport that reports it reaches the lease, even after the configuration changed.
	SerialNo string `json:"serialno"`
	Org      string `json:"org"`
	Model    string `json:"model"`
	// Apps the session installed that the phone did not have before; release uninstalls them.
	Apps []string `json:"apps,omitempty"`
	// Ending: the release has begun. No session call reaches the phone any more, and it is not leased again until its
	// cleanup has finished.
	Ending bool `json:"ending,omitempty"`
}

type phoneLeases map[string]phoneLease

const phoneQuarantineFix = "Verify the original phone's identity and add its ro.serialno to the lease in phones.json before retrying release, or clean the phone manually and remove the lease record"

var errPhoneQuarantined = errors.New("phone is quarantined: its legacy lease has no verified serialno. " + phoneQuarantineFix)

func (a *Android) phoneLeasesPath() string { return filepath.Join(a.state, "phones.json") }

func (a *Android) readPhoneLeases() (phoneLeases, error) {
	leases := phoneLeases{}
	data, err := os.ReadFile(a.phoneLeasesPath())
	if errors.Is(err, os.ErrNotExist) {
		return leases, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read phone leases: %w", err)
	}
	if err := json.Unmarshal(data, &leases); err != nil || leases == nil {
		return nil, errors.New("invalid phone leases")
	}
	serials, phones := map[string]bool{}, map[string]bool{}
	for group, l := range leases {
		if !a.owns(group) || l.Serial == "" || l.Org == "" || l.Model == "" || serials[l.Serial] || phones[l.SerialNo] {
			return nil, errors.New("invalid phone lease")
		}
		serials[l.Serial] = true
		if l.SerialNo != "" {
			phones[l.SerialNo] = true
		}
		for _, pkg := range l.Apps {
			if !projects.ValidAndroidPackage(pkg) {
				return nil, errors.New("invalid phone lease app")
			}
		}
	}
	return leases, nil
}

// writePhoneLeases replaces the records atomically, under the engine lock, so another process reads the whole old or
// new set; a lease must survive a crash of this process.
func (a *Android) writePhoneLeases(leases phoneLeases) error {
	if err := os.MkdirAll(a.state, 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(leases)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(a.state, ".phones-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(data)
	if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), a.phoneLeasesPath()); err != nil {
		return err
	}
	dir, err := os.Open(a.state)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

// updatePhoneLease changes one lease under the engine lock; a lease that is gone is errAndroidLeaseEnded.
func (a *Android) updatePhoneLease(ctx context.Context, group string, change func(*phoneLease) error) error {
	unlock, err := a.lock(ctx, "engine", true)
	if err != nil {
		return err
	}
	defer unlock()
	leases, err := a.readPhoneLeases()
	if err != nil {
		return err
	}
	l, ok := leases[group]
	if !ok {
		return errAndroidLeaseEnded
	}
	if err := change(&l); err != nil {
		return err
	}
	leases[group] = l
	return a.writePhoneLeases(leases)
}

func (a *Android) configuredPhone(serial string) (config.AndroidPhone, bool) {
	for _, p := range a.cfg.Phones {
		if p.Serial == serial {
			return p, true
		}
	}
	return config.AndroidPhone{}, false
}

// phoneReservations holds leases by ADB endpoint and by phone identity. A legacy endpoint or its configured identity
// can reserve a phone for quarantine, but neither can supply proof of its historical identity for cleanup.
func (a *Android) phoneReservations(leases phoneLeases) (bySerial, byIdentity map[string]phoneLease) {
	bySerial, byIdentity = map[string]phoneLease{}, map[string]phoneLease{}
	for _, l := range leases {
		bySerial[l.Serial] = l
		if l.SerialNo != "" {
			byIdentity[l.SerialNo] = l
		}
	}
	for _, l := range leases {
		if l.SerialNo == "" {
			byIdentity[l.Serial] = l
			if p, ok := a.configuredPhone(l.Serial); ok {
				byIdentity[p.PhoneSerialNo()] = l
			}
		}
	}
	return bySerial, byIdentity
}

// networkPhone: a paired Wi-Fi phone that adb reaches by host:port, which adb connect can bring back. A USB phone and
// one adb finds by mDNS come by themselves.
func networkPhone(serial string) bool { return strings.Contains(serial, ":") }

// phoneSerialHint names a phone in messages by the end of its serial, enough for the person who configured it.
func phoneSerialHint(serial string) string {
	if len(serial) <= 4 {
		return serial
	}
	return "…" + serial[len(serial)-4:]
}

// phoneStates reads adb's device list: serial → state (device, unauthorized, offline, no permissions, recovery, …).
func (a *Android) phoneStates(ctx context.Context) (map[string]string, error) {
	out, err := a.output(ctx, "adb devices", a.transports())
	if err != nil {
		return nil, err
	}
	states := map[string]string{}
	for line := range strings.SplitSeq(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || line == "List of devices attached" || strings.HasPrefix(line, "*") {
			continue
		}
		state := fields[1]
		if state == "no" && len(fields) > 2 && fields[2] == "permissions" {
			state = "no permissions"
		}
		states[fields[0]] = state
	}
	return states, nil
}

// phoneState is one phone's adb state; a Wi-Fi phone that adb does not list is connected once first.
func (a *Android) phoneState(ctx context.Context, serial string) (string, error) {
	states, err := a.phoneStates(ctx)
	if err != nil || states[serial] != "" || !networkPhone(serial) {
		return states[serial], err
	}
	if _, err := a.output(ctx, "adb connect", a.connect(serial)); err != nil {
		logx.For("android").Info("could not connect a Wi-Fi phone", "event", "android.phone.connect", "phone", phoneSerialHint(serial), "err", err.Error())
	}
	states, err = a.phoneStates(ctx)
	return states[serial], err
}

// phoneProblem says what a phone's adb state means and what a person does about it; ok is true for a usable phone.
func phoneProblem(serial, state string) (ok bool, detail, fix string) {
	switch state {
	case "device":
		return true, "online", ""
	case "unauthorized":
		return false, "unauthorized: the phone has not allowed USB debugging from this computer",
			"Unlock the phone and accept \"Allow USB debugging?\" with \"Always allow from this computer\" ticked"
	case "offline":
		return false, "offline: adb sees the phone but cannot talk to it",
			"Reconnect the phone (Wi-Fi: adb connect " + serial + "); if it stays offline, adb kill-server and try again"
	case "no permissions":
		return false, "no permissions: this user cannot open the phone's USB device",
			"Add a udev rule for the phone (or the android-sdk-platform-tools-common package) and put this user in the plugdev group"
	case "":
		if networkPhone(serial) {
			return false, "not connected", "Pair the phone once (adb pair <address> on the phone's Wireless debugging screen), then adb connect " + serial
		}
		return false, "not attached", "Plug the phone in over USB with USB debugging turned on"
	}
	return false, "in " + state + " mode", "Restart the phone into Android"
}

func phoneStateError(serial, state string) error {
	_, detail, fix := phoneProblem(serial, state)
	return fmt.Errorf("phone %s is %s; %s", phoneSerialHint(serial), detail, fix)
}

// leasePhone leases a free configured phone of the model to a session of the phone's own organization. Only phones adb
// lists as online are leased; a session never waits for a phone a person has to plug in or authorize.
func (a *Android) leasePhone(ctx context.Context, sessionID string, t Target) (Device, error) {
	org := LeaseOrganization(ctx)
	if org == "" {
		return Device{}, errors.New("a physical phone is leased only to a session of the organization it belongs to; this session has no organization")
	}
	if t.Runtime != "" {
		return Device{}, errors.New("a physical phone runs its own Android version; leave the runtime empty")
	}
	unlock, err := a.roomLock(ctx, "engine")
	if err != nil {
		return Device{}, err
	}
	defer unlock()
	leases, err := a.readPhoneLeases()
	if err != nil {
		return Device{}, err
	}
	id := a.group(sessionID)
	if _, ok := leases[id]; ok {
		return Device{}, fmt.Errorf("android session group %s already exists", id)
	}
	// A lease holds its phone by ro.serialno as well as by adb serial: a configuration that since lists the phone under
	// another serial (its Wi-Fi address instead of USB) does not lease it again, nor another phone under its serial.
	serials, phones := a.phoneReservations(leases)
	var own, free []config.AndroidPhone
	for _, p := range a.cfg.Phones {
		if p.Organization == org && p.Model == t.Device {
			own = append(own, p)
			if serials[p.Serial].Serial == "" && phones[p.PhoneSerialNo()].Serial == "" {
				free = append(free, p)
			}
		}
	}
	switch {
	case len(own) == 0:
		return Device{}, fmt.Errorf("your organization has no %s phone", t.Device)
	case len(free) == 0:
		return Device{}, fmt.Errorf("no free %s phone for your organization: each one is leased or quarantined", t.Device)
	}
	var problems []string
	for _, p := range free {
		state, err := a.phoneState(ctx, p.Serial)
		if err != nil {
			return Device{}, err
		}
		if state != "device" {
			problems = append(problems, phoneStateError(p.Serial, state).Error())
			continue
		}
		leases[id] = phoneLease{Serial: p.Serial, SerialNo: p.PhoneSerialNo(), Org: org, Model: p.Model}
		if err := a.writePhoneLeases(leases); err != nil {
			return Device{}, err
		}
		logx.For("android").Info("leased a physical phone", "event", "android.phone.lease", "device", id, "model", p.Model,
			"phone", phoneSerialHint(p.Serial))
		return Device{ID: id, Name: p.Model, Runtime: a.runtime(), State: "running"}, nil
	}
	return Device{}, fmt.Errorf("no %s phone of your organization is ready: %s", t.Device, strings.Join(problems, "; "))
}

// bootPhone checks that the session's phone answers: online in adb, its own ro.serialno, and Android booted
// (sys.boot_completed). A phone that needs a person (unauthorized, no permissions) fails at once; an offline one is
// waited for until boot_timeout, as a phone that reconnects or restarts comes back by itself.
func (a *Android) bootPhone(ctx context.Context, d Device) error {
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
	if err := a.checkLease(ctx, d.ID); err != nil {
		return err
	}
	leases, err := a.readPhoneLeases()
	if err != nil {
		return err
	}
	serial := leases[d.ID].Serial
	var last error
	for {
		probe, cancelProbe := context.WithTimeout(ctx, a.probeTimeout())
		state, err := a.phoneState(probe, serial)
		switch {
		case err != nil:
			last = err
		case state == "unauthorized" || state == "no permissions":
			cancelProbe()
			return phoneStateError(serial, state)
		case state != "device":
			last = phoneStateError(serial, state)
		default:
			_, last = a.bootedTransport(probe, d.ID, serial)
		}
		cancelProbe()
		if last == nil {
			a.addresses.Store(d.ID, serial)
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for the phone: %w", errors.Join(ctx.Err(), last))
		case <-time.After(a.bootPoll()):
		}
	}
}

// releasePhone ends the lease first (no session call reaches the phone after that), stops the live screen, removes
// the apps the session installed and what Graftdeck put on the phone, then frees the phone. A cleanup that fails keeps
// the lease, ending, so the phone is never leased with another session's apps; the release is retried.
func (a *Android) releasePhone(ctx context.Context, d Device) error {
	if session := leaseSession(ctx); session != "" && d.ID != a.group(session) {
		logx.For("android").Info("phone is not this session's", "event", "android.release", "device", d.ID)
		return nil
	}
	var lease phoneLease
	err := a.updatePhoneLease(ctx, d.ID, func(l *phoneLease) error {
		if l.SerialNo == "" {
			return errPhoneQuarantined
		}
		l.Ending = true
		lease = *l
		return nil
	})
	if errors.Is(err, errAndroidLeaseEnded) {
		return nil // released before
	}
	if err != nil {
		return err
	}
	stopCtx, stopDone := context.WithTimeout(ctx, config.Dur(a.cfg.Scrcpy.StartTimeout))
	if err := a.stopScrcpy(stopCtx, d); err != nil {
		logx.For("android").Warn("could not stop the live screen before release", "event", "android.scrcpy.cleanup", "device", d.ID, "err", err.Error())
	}
	stopDone()
	// a sync, a scrcpy start or a boot in flight holds the device lock: the cleanup comes after it
	unlock, err := a.lock(ctx, d.ID, true)
	if err != nil {
		return err
	}
	defer unlock()
	a.forgetUIRefs(d.ID)
	if err := a.cleanPhone(ctx, d.ID, lease); err != nil {
		return fmt.Errorf("phone %s stays out of use until its release finishes: %w", phoneSerialHint(lease.Serial), err)
	}
	if _, err := a.output(ctx, "remove Android workspace", "rm -rf -- "+a.workspacePath(d.ID)); err != nil {
		return err
	}
	a.addresses.Delete(d.ID)
	if err := os.RemoveAll(a.linksDir(d.ID)); err != nil {
		return err
	}
	engineUnlock, err := a.lock(ctx, "engine", true)
	if err != nil {
		return err
	}
	defer engineUnlock()
	leases, err := a.readPhoneLeases()
	if err != nil {
		return err
	}
	delete(leases, d.ID)
	logx.For("android").Info("released a physical phone", "event", "android.phone.release", "device", d.ID,
		"phone", phoneSerialHint(lease.Serial), "uninstalled", len(lease.Apps))
	return a.writePhoneLeases(leases)
}

// cleanPhone uninstalls the session's apps, stops UiAutomator2, and removes the scrcpy server and automation forwards.
// It reaches the phone without the lease check, which the ending lease now fails, and verifies the transport first.
func (a *Android) cleanPhone(ctx context.Context, group string, lease phoneLease) error {
	t, err := a.deviceTransport(ctx, group, lease.Serial)
	if errors.Is(err, errADBOffline) && networkPhone(lease.Serial) {
		if _, e := a.output(ctx, "adb connect", a.connect(lease.Serial)); e == nil {
			t, err = a.deviceTransport(ctx, group, lease.Serial)
		}
	}
	if err != nil {
		return err
	}
	automationErr := a.cleanPhoneAutomation(ctx, group, lease.Serial, t)
	for _, pkg := range lease.Apps {
		installed, err := a.phoneHasPackage(ctx, t, pkg)
		if err != nil {
			return errors.Join(automationErr, err)
		}
		if installed {
			out, err := a.output(ctx, "adb uninstall", a.uninstallApp(t, pkg))
			if err := adbSuccess("uninstall", out, err); err != nil {
				return errors.Join(automationErr, err)
			}
		}
		if err := a.updatePhoneLease(ctx, group, func(l *phoneLease) error {
			l.Apps = slices.DeleteFunc(l.Apps, func(p string) bool { return p == pkg })
			return nil
		}); err != nil {
			return errors.Join(automationErr, err)
		}
	}
	return automationErr
}

func (a *Android) cleanPhoneAutomation(ctx context.Context, group, serial, t string) error {
	recordErr := a.clearUIA2Endpoint(ctx, group)
	_, stopErr := a.output(ctx, "UiAutomator2 force-stop", a.stopApp(t, uia2Package))
	// A cut-short startup can leave a scrcpy or UiAutomator2 forward behind. Scope removal to this phone's transport.
	list, err := a.output(ctx, "list ADB forwards", "exec "+a.adbArgs("forward", "--list"))
	if err != nil {
		return errors.Join(recordErr, stopErr, err)
	}
	var forwardErr error
	for line := range strings.SplitSeq(list, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[0] != serial {
			continue
		}
		port, tcp := strings.CutPrefix(fields[1], "tcp:")
		if fields[2] == "tcp:6790" || (strings.HasPrefix(fields[2], "localabstract:scrcpy_") && tcp && scrcpyValidPort(port)) {
			_, err := a.output(ctx, "remove automation forward", a.scrcpyADB(t, "forward", "--remove", fields[1]))
			forwardErr = errors.Join(forwardErr, err)
		}
	}
	// the verified server Graftdeck keeps on the phone and any per-run copy a cut-short start left
	_, err = a.output(ctx, "remove scrcpy server", a.guest(t, "sh", "-c", `rm -f -- "$1" "$1".*.jar`, "sh", a.cfg.Scrcpy.DeviceServer))
	return errors.Join(recordErr, stopErr, forwardErr, err)
}

// phoneHasPackage: pm's filter matches substrings, so the exact name is looked for in its list.
func (a *Android) phoneHasPackage(ctx context.Context, transport, pkg string) (bool, error) {
	out, err := a.output(ctx, "list phone packages", a.packages(transport, pkg))
	if err != nil {
		return false, err
	}
	for line := range strings.SplitSeq(out, "\n") {
		if strings.TrimSpace(line) == "package:"+pkg {
			return true, nil
		}
	}
	return false, nil
}

// notePhoneInstall records, before an install, that the session installs pkg, so its release uninstalls it. An app the
// phone already had is its owner's: it is replaced by the install but not uninstalled (Graftdeck cannot put the earlier
// version back). Any doubt refuses the install.
func (a *Android) notePhoneInstall(ctx context.Context, group, transport, pkg string) error {
	if !a.cfg.IsPhysical() {
		return nil
	}
	if err := androidPackageError(pkg); err != nil {
		return err
	}
	installed, err := a.phoneHasPackage(ctx, transport, pkg)
	if err != nil {
		return fmt.Errorf("could not check the phone's apps before installing: %w", err)
	}
	return a.updatePhoneLease(ctx, group, func(l *phoneLease) error {
		switch {
		case l.Ending:
			return errAndroidLeaseEnded
		case slices.Contains(l.Apps, pkg):
		case installed:
			logx.For("android").Warn("the phone had this app before the session: it stays after release", "event", "android.phone.install",
				"device", group, "package", pkg)
		default:
			l.Apps = append(l.Apps, pkg)
		}
		return nil
	})
}

// phoneChecks: every configured phone and its state, for the Engines page. Organizations are left out: the last
// checks are shared with every caller of the backends tool.
func (a *Android) phoneChecks(ctx context.Context) []Check {
	probe, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	states, err := a.phoneStates(probe)
	if err != nil {
		return []Check{{Name: "Phones", Status: "missing", Detail: "adb could not list devices (" + err.Error() + ")", Fix: "adb start-server"}}
	}
	leases, err := a.readPhoneLeases()
	if err != nil {
		return []Check{{Name: "Phones", Status: "missing", Detail: err.Error()}}
	}
	serials, phones := a.phoneReservations(leases)
	seen := map[string]bool{}
	checks := make([]Check, 0, len(a.cfg.Phones))
	for _, p := range a.cfg.Phones {
		ok, detail, fix := phoneProblem(p.Serial, states[p.Serial])
		l, leased := serials[p.Serial]
		if !leased {
			l, leased = phones[p.PhoneSerialNo()]
		}
		name := "Phone " + p.Model + " " + phoneSerialHint(p.Serial)
		if leased && l.SerialNo == "" {
			seen[l.Serial] = true
			checks = append(checks, quarantinedPhoneCheck(name, l))
			continue
		}
		use := "free"
		if l.Ending {
			use = fmt.Sprintf("releasing (%d app(s) left to uninstall)", len(l.Apps))
		} else if leased {
			use = "in a session"
		}
		c := Check{Name: name, Status: "ok", Detail: use + " · " + detail, Fix: fix}
		if !ok {
			c.Status = "check"
		}
		checks = append(checks, c)
	}
	for _, group := range slices.Sorted(maps.Keys(leases)) {
		l := leases[group]
		if l.SerialNo == "" && !seen[l.Serial] {
			checks = append(checks, quarantinedPhoneCheck("Phone "+l.Model+" "+phoneSerialHint(l.Serial), l))
		}
	}
	return checks
}

func quarantinedPhoneCheck(name string, l phoneLease) Check {
	return Check{Name: name, Status: "check", Detail: fmt.Sprintf("quarantined: legacy lease has no verified serialno (%d app(s) left to uninstall)", len(l.Apps)), Fix: phoneQuarantineFix}
}

// physicalVM is the androidVM of physical phones: the "groups" are the leases, each with its phone as the instance
// (named model ID + "n" + serial, so Android.model finds its model). Phones are never created, started or stopped.
type physicalVM struct{ a *Android }

func (v physicalVM) list(ctx context.Context) ([]androidVMGroup, error) {
	leases, err := v.a.readPhoneLeases()
	if err != nil {
		return nil, err
	}
	states, err := v.a.phoneStates(ctx)
	if err != nil {
		return nil, err
	}
	groups := make([]androidVMGroup, 0, len(leases))
	for group, l := range leases {
		status := states[l.Serial]
		switch {
		case l.SerialNo == "":
			status = "quarantined"
		case l.Ending:
			status = "releasing"
		case status == "device":
			status = "running"
		case status == "":
			status = "not attached"
		}
		groups = append(groups, androidVMGroup{Name: group, Instances: []androidVMInstance{{Name: androidModelID(l.Model) + "n" + l.Serial, Status: status}}})
	}
	slices.SortFunc(groups, func(x, y androidVMGroup) int { return strings.Compare(x.Name, y.Name) })
	return groups, nil
}

var errPhoneLifecycle = errors.New("a physical phone is leased as it is: Graftdeck does not create, start or stop it")

func (physicalVM) image(context.Context) error                       { return nil }
func (physicalVM) create(context.Context, string, string, int) error { return errPhoneLifecycle }
func (physicalVM) start(context.Context, string, string, androidVMInstance) error {
	return errPhoneLifecycle
}
func (physicalVM) bootFailure(string) error                              { return nil }
func (physicalVM) stop(context.Context, string, androidVMInstance) error { return errPhoneLifecycle }
func (physicalVM) remove(context.Context, string, bool) error            { return errPhoneLifecycle }
func (physicalVM) reservePorts(map[int]bool, int)                        {}

func (v physicalVM) serial(inst androidVMInstance) (string, error) {
	_, serial, _ := strings.Cut(inst.Name, "n")
	if _, ok := v.a.configuredPhone(serial); !ok {
		return "", errors.New("the session's phone is no longer configured")
	}
	return serial, nil
}

func (v physicalVM) connect(ctx context.Context, _, serial string) error {
	if !networkPhone(serial) {
		return nil
	}
	_, err := v.a.output(ctx, "adb connect", v.a.connect(serial))
	return err
}

// verifyTransport checks the phone's own serial number: a Wi-Fi address can move to another phone. It is the one the
// lease was made with, not the configured one: the release cleans the phone the session used, never one a changed
// configuration now names under that serial.
func (v physicalVM) verifyTransport(ctx context.Context, group, serial, transport string) error {
	if _, ok := v.a.configuredPhone(serial); !ok {
		return fmt.Errorf("phone %s is not configured", phoneSerialHint(serial))
	}
	leases, err := v.a.readPhoneLeases()
	if err != nil {
		return err
	}
	l, ok := leases[group]
	if !ok || l.Serial != serial {
		return errAndroidLeaseEnded
	}
	if l.SerialNo == "" {
		return errPhoneQuarantined
	}
	got, err := v.a.output(ctx, "ADB phone serial", v.a.serialProperty(transport))
	if err != nil {
		return err
	}
	if got != l.SerialNo {
		return fmt.Errorf("ADB endpoint %s is not the configured phone (it reports another ro.serialno)", phoneSerialHint(serial))
	}
	return nil
}
