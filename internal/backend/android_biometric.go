package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/logx"
)

const (
	androidFingerprintPIN         = "1111"
	androidFingerprintSettings    = "com.android.settings"
	androidFingerprintWizardSteps = 12
	androidFingerprintMaxTouches  = 20
)

var (
	androidBiometricTouchPause  = 1200 * time.Millisecond
	errAndroidForeignCredential = errors.New("the device has a screen lock credential that Graftdeck did not set")
)

func prepareAndroidBiometric(a *Android, args map[string]any) (androidStep, error) {
	if err := androidEnvironmentArgs("sim_biometric", args, "action", "kind"); err != nil {
		return androidStep{}, err
	}
	action, _, err := argString(args, "action")
	if err != nil {
		return androidStep{}, err
	}
	switch action {
	case "enroll", "unenroll", "match", "nomatch":
	default:
		return androidStep{}, errors.New("Android sim_biometric action must be enroll, unenroll, match or nomatch")
	}
	kind, _, err := argString(args, "kind")
	if err != nil {
		return androidStep{}, err
	}
	switch kind {
	case "", "touch":
	case "face", "optic":
		return androidStep{}, errors.New("the Android Emulator simulates a fingerprint sensor only; use kind touch")
	default:
		return androidStep{}, errors.New("Android sim_biometric kind must be touch, face, optic or empty")
	}
	if !a.cfg.IsEmulator() {
		return androidStep{}, ErrUnsupported{"android", "simulate a fingerprint", "sim_biometric works on the Android Emulator engine only; it needs the Emulator console's fingerprint sensor"}
	}
	step := androidEnvironmentStep(func(ctx context.Context, a *Android, d Device, t string) (json.RawMessage, error) {
		// CallDeviceTool holds the Android state's per-device file lock through the wizard and its rollback.
		logx.For("android").Info("simulating Android biometrics", "event", "android.biometric.action", "device", d.ID, "action", action)
		var message string
		var err error
		switch action {
		case "enroll":
			message, err = a.enrollAndroidFingerprint(ctx, d, t)
		case "unenroll":
			message = "fingerprint removed"
			var owner androidFingerprintOwner
			owner, err = a.androidFingerprintOwner(ctx, d, t)
			if err == nil {
				err = a.clearAndroidFingerprintPIN(ctx, t, owner, false)
			}
		case "match":
			message = "matching fingerprint sent"
			var user string
			var enrolled bool
			user, err = a.androidFingerprintUser(ctx, t)
			if err == nil {
				enrolled, err = a.androidFingerprintEnrolled(ctx, t, user)
			}
			if err == nil && !enrolled {
				err = errors.New("no fingerprint enrolled: enroll first")
			}
			if err == nil {
				err = a.touchAndroidFingerprint(ctx, d, t, "1", "")
			}
		case "nomatch":
			message = "nonmatching fingerprint sent"
			err = a.touchAndroidFingerprint(ctx, d, t, "2", "")
		}
		if err != nil {
			logx.For("android").Warn("Android biometric action failed", "event", "android.biometric.failed",
				"device", d.ID, "action", action, "err", err.Error())
			return nil, err
		}
		return androidResult(false, message)
	})
	if action == "enroll" {
		step.budget = androidHoldMax // the Settings wizard and sensor need several UI dumps
	}
	return step, nil
}

func (a *Android) androidFingerprintEnrolled(ctx context.Context, t, user string) (bool, error) {
	out, err := a.output(ctx, "read fingerprint enrollment", a.guest(t, "dumpsys", "fingerprint"))
	if err != nil {
		return false, androidUICommandError("read fingerprint enrollment", err)
	}
	// dumpsys prints a JSON object per sensor interleaved with plain-text diagnostics.
	var found bool
	for line := range strings.SplitSeq(out, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "{") {
			continue
		}
		var sensor struct {
			Prints []struct {
				ID    *int
				Count int
			}
		}
		if json.Unmarshal([]byte(line), &sensor) != nil || sensor.Prints == nil {
			continue
		}
		found = true
		for _, prints := range sensor.Prints {
			if prints.ID != nil && strconv.Itoa(*prints.ID) == user && prints.Count > 0 {
				return true, nil
			}
		}
	}
	if !found {
		return false, errors.New("Android fingerprint service did not report its enrollment count")
	}
	return false, nil
}

func (a *Android) enrollAndroidFingerprint(ctx context.Context, d Device, t string) (message string, err error) {
	owner, err := a.androidFingerprintOwner(ctx, d, t)
	if err != nil {
		return "", err
	}
	enrolled, err := a.androidFingerprintEnrolled(ctx, t, owner.User)
	if err != nil {
		return "", err
	}
	if enrolled {
		state, err := a.readAndroidFingerprintPIN(owner)
		if err != nil {
			return "", err
		}
		if state == androidPINPending {
			return "", a.pendingAndroidFingerprintPINError(owner)
		}
		logx.For("android").Info("Android fingerprint is already enrolled", "event", "android.biometric.already_enrolled", "device", d.ID)
		return "fingerprint already enrolled", nil
	}
	rollback, err := a.ensureAndroidFingerprintPIN(ctx, t, owner)
	defer func() {
		if !rollback || err == nil {
			return
		}
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		cleanupErr := a.rollbackAndroidFingerprintPIN(clean, d, owner)
		if cleanupErr != nil {
			err = errors.Join(err, fmt.Errorf("rolling back the Android fingerprint PIN: %w", cleanupErr))
		}
	}()
	if err != nil {
		return "", err
	}
	// the wizard takes the screen: the app that was in front comes back afterwards, as a test that enrolls and then taps
	// its app's Unlock expects (the Windows test PC, 15 Dec 2026 01:10: the enrollment left Settings in front)
	front, frontErr := a.ForegroundApp(ctx, d)
	a.forgetUIRefs(d.ID)
	out, err := a.output(ctx, "open fingerprint enrollment", a.guest(t, "am", "start", "--user", owner.User, "-a", "android.settings.FINGERPRINT_ENROLL", "-p", androidFingerprintSettings)+" 2>&1")
	if err != nil {
		return "", androidUICommandError("open fingerprint enrollment", err)
	}
	if strings.Contains(out, "Error:") || strings.Contains(out, "Exception") {
		return "", errors.New("Android could not open fingerprint enrollment")
	}
	logx.For("android").Info("opened Android fingerprint enrollment", "event", "android.biometric.wizard_open", "device", d.ID)
	if err := a.waitAndroidSettingsInFront(ctx, d); err != nil {
		return "", err
	}
	if err := a.advanceAndroidFingerprintWizard(ctx, d, t, owner.User); err != nil {
		return "", err
	}
	if err := a.enrollAndroidFingerprintTouches(ctx, d, t, owner.User); err != nil {
		return "", err
	}
	if frontErr == nil && front.ID != "" && front.ID != androidFingerprintSettings {
		if err := a.Launch(ctx, d, front.ID); err != nil {
			// the fingerprint is enrolled: keep it (and its PIN); only the way back failed
			logx.For("android").Warn("the app did not come back after fingerprint enrollment", "event", "android.biometric.return", "device", d.ID, "package", front.ID, "err", err.Error())
			return "fingerprint enrolled; " + front.ID + " did not come back to the front", nil
		}
		logx.For("android").Info("brought the app back after fingerprint enrollment", "event", "android.biometric.return", "device", d.ID, "package", front.ID)
	}
	return "fingerprint enrolled", nil
}

// androidWizardOpenWait bounds the wait for Settings' enrollment screen after am start.
var androidWizardOpenWait = 10 * time.Second

// androidWizardReadRetries is how many more times the enrollment reads the screen after a touch when a read fails.
const androidWizardReadRetries = 3

// waitAndroidSettingsInFront waits until the enrollment screen is in front before the wizard is judged: right after am
// start the app under test is still on screen, and the UiAutomator2 server of an Appium session answers 500 while the
// windows change (the Windows test PC, 15 Dec 2026, 00:59 and 01:01: "expected Settings in front, found package
// dev.graftdeck.helloagent", "could not read the UiAutomator2 hierarchy: HTTP 500"). Another app still in front when
// the wait ends stops the enrollment.
func (a *Android) waitAndroidSettingsInFront(ctx context.Context, d Device) error {
	deadline := time.Now().Add(androidWizardOpenWait)
	for {
		screen, err := a.readUI(ctx, d)
		if err == nil {
			if err = androidFingerprintWizardPackage(screen); err == nil {
				return nil
			}
		}
		if ctx.Err() != nil || !time.Now().Before(deadline) {
			return err
		}
		if err := androidFingerprintPause(ctx, androidPollEvery); err != nil {
			return err
		}
	}
}

func (a *Android) advanceAndroidFingerprintWizard(ctx context.Context, d Device, t, user string) error {
	pinEntered := false
	var readErr error
	for range androidFingerprintWizardSteps {
		screen, err := a.readUI(ctx, d)
		if err != nil {
			// a page of the wizard is changing: read it again on the next step
			if readErr = err; ctx.Err() != nil {
				return err
			}
			if err := androidFingerprintPause(ctx, androidPollEvery); err != nil {
				return err
			}
			continue
		}
		if err := androidFingerprintWizardPackage(screen); err != nil {
			return err
		}
		switch {
		case androidFingerprintPrompt(screen, "touch the sensor"):
			logx.For("android").Info("Android fingerprint enrollment is ready for touches", "event", "android.biometric.sensor_ready", "device", d.ID)
			return nil
		case androidFingerprintPrompt(screen, "re-enter your pin") || androidFingerprintPrompt(screen, "enter your pin to continue"):
			if !pinEntered {
				if err := a.androidFingerprintWizardInput(ctx, d, t, user, "enter the fingerprint PIN", androidInput{Type: "type", Text: androidFingerprintPIN}); err != nil {
					return err
				}
				if err := a.androidFingerprintWizardInput(ctx, d, t, user, "submit the fingerprint PIN", androidInput{Type: "key", Key: "66"}); err != nil {
					return err
				}
				logx.For("android").Info("submitted the Android fingerprint PIN", "event", "android.biometric.pin_submitted", "device", d.ID)
				pinEntered = true
			}
		default:
			if button, label := androidFingerprintButton(screen, "MORE", "I AGREE", "AGREE", "NEXT", "START", "CONTINUE", "OK"); label != "" {
				if err := a.tapAndroidFingerprintButton(ctx, d, t, user, button, label); err != nil {
					return err
				}
			}
		}
		if err := androidFingerprintPause(ctx, androidPollEvery); err != nil {
			return err
		}
	}
	if readErr != nil {
		return fmt.Errorf("Android fingerprint enrollment wizard did not reach Touch the sensor: %w", readErr)
	}
	return errors.New("Android fingerprint enrollment wizard did not reach Touch the sensor")
}

func androidFingerprintWizardPackage(screen androidUIScreen) error {
	for pkg := range screen.packages {
		if pkg != androidFingerprintSettings {
			return fmt.Errorf("Android fingerprint enrollment expected Settings in front, found package %q", pkg)
		}
	}
	if _, ok := screen.packages[androidFingerprintSettings]; !ok {
		return errors.New("Android fingerprint enrollment could not confirm Settings is in front")
	}
	return nil
}

// WindowManager prints the window's identity in both the focus pointer and its
// WindowState header. Its title is app-controlled and carries no ownership information.
var androidFingerprintWindow = regexp.MustCompile(`^Window\{([[:xdigit:]]+)\s`)

// androidFocusLines keeps the lines of a window dump that say which window has the focus, for the log.
func androidFocusLines(dump string) string {
	var keep []string
	for line := range strings.SplitSeq(dump, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "mCurrentFocus=") || strings.HasPrefix(line, "mFocusedApp=") || strings.HasPrefix(line, "mTopFocusedDisplayId=") {
			keep = append(keep, line)
		}
	}
	return truncate(strings.Join(keep, "; "), 600)
}

func androidFingerprintFocusedWindow(dump string) (pkg, user, ownerUID string) {
	var focus string
	for line := range strings.SplitSeq(dump, "\n") {
		key, value, _ := strings.Cut(strings.TrimSpace(line), "=")
		switch key {
		case "mTopFocusedDisplayId":
			if strings.TrimSpace(value) != "0" {
				return "", "", ""
			}
		case "mCurrentFocus":
			window := androidFingerprintWindow.FindStringSubmatch(strings.TrimSpace(value))
			if len(window) == 0 || focus != "" {
				return "", "", ""
			}
			focus = window[1]
		}
	}
	if focus == "" {
		return "", "", ""
	}
	var matched bool
	for line := range strings.SplitSeq(dump, "\n") {
		line = strings.TrimSpace(line)
		if header, rest, ok := strings.Cut(line, " "); ok && header == "Window" && strings.HasPrefix(rest, "#") {
			_, window, _ := strings.Cut(rest, " ")
			matched = strings.HasPrefix(window, "Window{"+focus+" ")
		}
		if !matched || !strings.HasPrefix(line, "mOwnerUid=") {
			continue
		}
		var owner string
		for _, field := range strings.Fields(line) {
			if value, ok := strings.CutPrefix(field, "mOwnerUid="); ok {
				owner = value
			}
			if value, ok := strings.CutPrefix(field, "package="); ok {
				pkg = value
			}
		}
		uid, err := strconv.ParseUint(owner, 10, 32)
		if err == nil && uid > 0 && pkg != "" {
			return pkg, strconv.FormatUint(uid/100000, 10), owner
		}
		return "", "", ""
	}
	return "", "", ""
}

func (a *Android) requireAndroidFingerprintFocus(ctx context.Context, t, user string) error {
	settingsUID, err := a.appUID(ctx, t, androidFingerprintSettings, "--user", user)
	if err != nil {
		return androidUICommandError("verify the Settings UID before fingerprint enrollment input", err)
	}
	// On the Windows test PC (15 Dec 2026 11:19, the published v0.9.0-rc.13) this check found no focused window it
	// could match before an input after the first sensor touch, and the enrollment stopped. The dump was not kept, so
	// why is not known (a page of the wizard changing is one possibility). Read again before giving up and log what the
	// unconfirmed dumps showed; a window of another app still stops the enrollment at once.
	var out, pkg, focusedUser, uid, firstFocus string
	try := 0
	for ; ; try++ {
		out, err = a.output(ctx, "read fingerprint wizard focus", a.guest(t, "dumpsys", "window"))
		if err != nil {
			return androidUICommandError("read the focused window before fingerprint enrollment input", err)
		}
		pkg, focusedUser, uid = androidFingerprintFocusedWindow(out)
		if pkg == "" && try == 0 {
			firstFocus = androidFocusLines(out)
		}
		if pkg != "" || try >= androidWizardReadRetries || ctx.Err() != nil {
			break
		}
		if err := androidFingerprintPause(ctx, androidPollEvery); err != nil {
			return err
		}
	}
	if pkg != "" && try > 0 {
		logx.For("android").Info("confirmed the fingerprint wizard's focus after reading it again", "event", "android.biometric.focus_reread",
			"retries", try, "first_focus", firstFocus)
	}
	switch {
	case pkg == "":
		logx.For("android").Warn("could not confirm the fingerprint wizard's focused window", "event", "android.biometric.focus_unknown",
			"focus", androidFocusLines(out))
		return errors.New("Android fingerprint enrollment could not confirm Settings owns the focused window")
	case pkg != androidFingerprintSettings || focusedUser != user:
		return fmt.Errorf("Android fingerprint enrollment lost Settings focus for user %s: focused package %q (user %s)", user, pkg, focusedUser)
	case uid != settingsUID:
		return fmt.Errorf("Android fingerprint enrollment lost Settings focus for user %s: focused UID %s differs from Settings UID %s", user, uid, settingsUID)
	}
	return nil
}

func (a *Android) androidFingerprintWizardInput(ctx context.Context, d Device, t, user, action string, event androidInput) error {
	args, err := event.args()
	if err != nil {
		return err
	}
	a.forgetUIRefs(d.ID)
	if err := a.requireAndroidFingerprintFocus(ctx, t, user); err != nil {
		return err
	}
	_, err = a.output(ctx, "fingerprint wizard input", a.inputCommand(t, args))
	return androidUICommandError(action, err)
}

func androidFingerprintPrompt(screen androidUIScreen, prompt string) bool {
	for _, node := range screen.nodes {
		if node.pkg == androidFingerprintSettings && node.displayed &&
			(strings.Contains(strings.ToLower(node.text), prompt) || strings.Contains(strings.ToLower(node.desc), prompt)) {
			return true
		}
	}
	return false
}

func androidFingerprintButton(screen androidUIScreen, labels ...string) (androidUINode, string) {
	for _, label := range labels {
		for _, node := range screen.nodes {
			if node.pkg == androidFingerprintSettings && node.displayed && node.onScreen && node.clickable && !node.disabled &&
				(strings.EqualFold(strings.TrimSpace(node.text), label) || strings.EqualFold(strings.TrimSpace(node.desc), label)) {
				return node, label
			}
		}
	}
	return androidUINode{}, ""
}

func (a *Android) tapAndroidFingerprintButton(ctx context.Context, d Device, t, user string, button androidUINode, label string) error {
	x, y := button.center()
	if err := a.androidFingerprintWizardInput(ctx, d, t, user, "tap "+label, androidInput{Type: "tap", X: &x, Y: &y}); err != nil {
		return err
	}
	logx.For("android").Info("tapped Android fingerprint wizard button", "event", "android.biometric.wizard_tap", "device", d.ID, "button", label)
	return nil
}

func (a *Android) enrollAndroidFingerprintTouches(ctx context.Context, d Device, t, user string) error {
	for range androidFingerprintMaxTouches {
		nextTouch := time.Now().Add(androidBiometricTouchPause)
		if err := a.touchAndroidFingerprint(ctx, d, t, "1", user); err != nil {
			return err
		}
		// The Windows test PC's Emulator answered "could not read the UiAutomator2 hierarchy: HTTP 500" to the read
		// after the first touch (15 Dec 2026 10:44 and 14 Dec 21:59, 2 of 63 enrollments); why was not captured (the
		// wizard's page may still be changing, as when it opens). Read again before giving up, and log a rescue.
		screen, err := a.readUI(ctx, d)
		var first error
		retry := 0
		for ; err != nil && retry < androidWizardReadRetries; retry++ {
			if first == nil {
				first = err
			}
			if ctx.Err() != nil {
				return err
			}
			if perr := androidFingerprintPause(ctx, androidPollEvery); perr != nil {
				return perr
			}
			screen, err = a.readUI(ctx, d)
		}
		if err != nil {
			if first != nil {
				logx.For("android").Warn("could not read the fingerprint wizard after a touch", "event", "android.biometric.reread_failed",
					"device", d.ID, "retries", retry, "first_err", truncate(first.Error(), 300))
			}
			return err
		}
		if first != nil {
			logx.For("android").Info("read the fingerprint wizard again after a touch", "event", "android.biometric.reread",
				"device", d.ID, "retries", retry, "first_err", truncate(first.Error(), 300))
		}
		if err := androidFingerprintWizardPackage(screen); err != nil {
			return err
		}
		added, err := a.androidFingerprintEnrolled(ctx, t, user)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			logx.For("android").Warn("could not read fingerprint count during enrollment", "event", "android.biometric.count_failed",
				"device", d.ID, "err", err.Error())
		}
		if added {
			button, label := androidFingerprintButton(screen, "DONE")
			if label == "" {
				final, found, err := a.androidPoll(ctx, d, 5*time.Second, func(screen androidUIScreen) bool {
					if androidFingerprintWizardPackage(screen) != nil {
						return true
					}
					button, label = androidFingerprintButton(screen, "DONE")
					return label != ""
				})
				if err != nil {
					return err
				}
				if err := androidFingerprintWizardPackage(final); err != nil {
					return err
				}
				if !found {
					return errors.New("Android added a fingerprint but the enrollment wizard did not show DONE")
				}
			}
			return a.tapAndroidFingerprintButton(ctx, d, t, user, button, label)
		}
		if err := androidFingerprintPause(ctx, time.Until(nextTouch)); err != nil {
			return err
		}
	}
	return fmt.Errorf("Android did not add a fingerprint after %d simulated touches", androidFingerprintMaxTouches)
}

func (a *Android) touchAndroidFingerprint(ctx context.Context, d Device, t, id, wizardUser string) error {
	// Resolve the verified serial again before sending a console command.
	current, err := a.transport(ctx, d)
	if err != nil {
		return err
	}
	if current != t {
		return errors.New("Android Emulator transport changed before the fingerprint touch")
	}
	serial, _ := a.addresses.Load(d.ID)
	s, _ := serial.(string)
	if !androidEmulatorSerial.MatchString(s) {
		return errors.New("Android Emulator console is unknown for this device")
	}
	a.forgetUIRefs(d.ID)
	if wizardUser != "" {
		if err := a.requireAndroidFingerprintFocus(ctx, t, wizardUser); err != nil {
			return err
		}
	}
	out, err := a.output(ctx, "touch fingerprint sensor", "exec "+a.adbArgs("-s", s, "emu", "finger", "touch", id))
	if err != nil {
		return err
	}
	if strings.Contains(out, "KO") {
		return fmt.Errorf("Android Emulator console refused the fingerprint touch: %s", out)
	}
	logx.For("android").Info("touched Android fingerprint sensor", "event", "android.biometric.touch", "device", d.ID, "finger", id)
	return nil
}

func androidFingerprintPause(ctx context.Context, delay time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(delay):
		return nil
	}
}
