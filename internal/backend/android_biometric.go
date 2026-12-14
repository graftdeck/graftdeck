package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
		return androidStep{}, errors.New("sim_biometric works on the Android Emulator engine only; it needs the Emulator console's fingerprint sensor")
	}
	step := androidEnvironmentStep(func(ctx context.Context, a *Android, d Device, t string) (json.RawMessage, error) {
		logx.For("android").Info("simulating Android biometrics", "event", "android.biometric.action", "device", d.ID, "action", action)
		var message string
		var err error
		switch action {
		case "enroll":
			message, err = a.enrollAndroidFingerprint(ctx, d, t)
		case "unenroll":
			message = "fingerprint removed"
			err = a.clearAndroidFingerprintPIN(ctx, d, t)
		case "match":
			message = "matching fingerprint sent"
			var enrolled bool
			enrolled, err = a.androidFingerprintEnrolled(ctx, t)
			if err == nil && !enrolled {
				err = errors.New("no fingerprint enrolled: enroll first")
			}
			if err == nil {
				err = a.touchAndroidFingerprint(ctx, d, "1")
			}
		case "nomatch":
			message = "nonmatching fingerprint sent"
			err = a.touchAndroidFingerprint(ctx, d, "2")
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

func androidCredentialMismatch(out string) bool {
	return strings.Contains(out, "didn't match") || strings.Contains(out, "has a lock credential") ||
		strings.Contains(out, "Credential can't be null or empty") || strings.Contains(out, "Profile uses unified challenge")
}

func (a *Android) verifyAndroidFingerprintPIN(ctx context.Context, d Device, t string) (bool, error) {
	out, err := a.output(ctx, "verify fingerprint PIN", a.guest(t, "locksettings", "verify", "--old", androidFingerprintPIN)+" 2>&1")
	switch {
	case err == nil && strings.Contains(out, "Lock credential verified successfully"):
		a.biometricPINs.Store(d.ID, true)
		logx.For("android").Info("verified the Android fingerprint PIN", "event", "android.biometric.pin_verified", "device", d.ID)
		return true, nil
	case strings.Contains(out, "user has no password"):
		a.biometricPINs.Delete(d.ID)
		return false, nil
	case androidCredentialMismatch(out):
		a.biometricPINs.Delete(d.ID)
		return false, errAndroidForeignCredential
	case err != nil:
		return false, androidUICommandError("verify the fingerprint PIN", err)
	default:
		return false, errors.New("Android did not confirm the fingerprint PIN")
	}
}

// ensureAndroidFingerprintPIN reports whether this call created the credential.
func (a *Android) ensureAndroidFingerprintPIN(ctx context.Context, d Device, t string) (bool, error) {
	if _, owned := a.biometricPINs.Load(d.ID); owned {
		verified, err := a.verifyAndroidFingerprintPIN(ctx, d, t)
		if verified || err != nil {
			return false, err
		}
	}
	// locksettings refuses set-pin without --old when a credential already exists.
	a.forgetUIRefs(d.ID)
	out, err := a.output(ctx, "set fingerprint PIN", a.guest(t, "locksettings", "set-pin", androidFingerprintPIN)+" 2>&1")
	if androidCredentialMismatch(out) {
		// Ownership lives in memory: after a restart Graftdeck's own PIN looks foreign until it verifies.
		verified, err := a.verifyAndroidFingerprintPIN(ctx, d, t)
		if verified || err != nil {
			return false, err
		}
		return false, errors.New("Android's fingerprint PIN changed while checking it")
	}
	if out == "Pin set to '"+androidFingerprintPIN+"'" {
		a.biometricPINs.Store(d.ID, true)
		logx.For("android").Info("set the Android fingerprint PIN", "event", "android.biometric.pin_set", "device", d.ID)
		return true, androidUICommandError("set the fingerprint PIN", err)
	}
	if err != nil {
		return false, androidUICommandError("set the fingerprint PIN", err)
	}
	return false, errors.New("Android did not confirm setting the fingerprint PIN")
}

func (a *Android) clearAndroidFingerprintPIN(ctx context.Context, d Device, t string) error {
	if _, owned := a.biometricPINs.Load(d.ID); !owned {
		verified, err := a.verifyAndroidFingerprintPIN(ctx, d, t)
		if err != nil {
			return err
		}
		if !verified {
			return errors.New("no Graftdeck-owned lock credential on this device")
		}
	}
	a.forgetUIRefs(d.ID)
	out, err := a.output(ctx, "clear fingerprint PIN", a.guest(t, "locksettings", "clear", "--old", androidFingerprintPIN)+" 2>&1")
	switch {
	case androidCredentialMismatch(out):
		a.biometricPINs.Delete(d.ID)
		return errAndroidForeignCredential
	case strings.Contains(out, "user has no password"):
		// A clear that already reached Android also removed its fingerprints.
	case err != nil:
		return androidUICommandError("clear the fingerprint PIN", err)
	case out != "Lock credential cleared":
		return errors.New("Android did not confirm clearing the fingerprint PIN")
	}
	a.biometricPINs.Delete(d.ID)
	logx.For("android").Info("cleared the Android fingerprint PIN", "event", "android.biometric.pin_cleared", "device", d.ID)
	return nil
}

func (a *Android) androidFingerprintEnrolled(ctx context.Context, t string) (bool, error) {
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
			Prints []struct{ Count int }
		}
		if json.Unmarshal([]byte(line), &sensor) != nil || sensor.Prints == nil {
			continue
		}
		found = true
		for _, user := range sensor.Prints {
			if user.Count > 0 {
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
	enrolled, err := a.androidFingerprintEnrolled(ctx, t)
	if err != nil {
		return "", err
	}
	if enrolled {
		logx.For("android").Info("Android fingerprint is already enrolled", "event", "android.biometric.already_enrolled", "device", d.ID)
		return "fingerprint already enrolled", nil
	}
	pinSet, err := a.ensureAndroidFingerprintPIN(ctx, d, t)
	defer func() {
		if !pinSet || err == nil {
			return
		}
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		transport, cleanupErr := a.transport(clean, d)
		if cleanupErr == nil {
			cleanupErr = a.clearAndroidFingerprintPIN(clean, d, transport)
		}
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
	out, err := a.output(ctx, "open fingerprint enrollment", a.guest(t, "am", "start", "-a", "android.settings.FINGERPRINT_ENROLL", "-p", androidFingerprintSettings)+" 2>&1")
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
	if err := a.advanceAndroidFingerprintWizard(ctx, d); err != nil {
		return "", err
	}
	if err := a.enrollAndroidFingerprintTouches(ctx, d, t); err != nil {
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

func (a *Android) advanceAndroidFingerprintWizard(ctx context.Context, d Device) error {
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
				if err := a.sendInput(ctx, d, androidInput{Type: "type", Text: androidFingerprintPIN, Transport: "screenrecord"}); err != nil {
					return androidUICommandError("enter the fingerprint PIN", err)
				}
				if err := a.sendInput(ctx, d, androidInput{Type: "key", Key: "66", Transport: "screenrecord"}); err != nil {
					return androidUICommandError("submit the fingerprint PIN", err)
				}
				logx.For("android").Info("submitted the Android fingerprint PIN", "event", "android.biometric.pin_submitted", "device", d.ID)
				pinEntered = true
			}
		default:
			if button, label := androidFingerprintButton(screen, "MORE", "I AGREE", "AGREE", "NEXT", "START", "CONTINUE", "OK"); label != "" {
				if err := a.tapAndroidFingerprintButton(ctx, d, button, label); err != nil {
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

func (a *Android) tapAndroidFingerprintButton(ctx context.Context, d Device, button androidUINode, label string) error {
	x, y := button.center()
	if err := a.sendInput(ctx, d, androidInput{Type: "tap", X: &x, Y: &y, Transport: "screenrecord"}); err != nil {
		return fmt.Errorf("Android fingerprint enrollment could not tap %s: %w", label, err)
	}
	logx.For("android").Info("tapped Android fingerprint wizard button", "event", "android.biometric.wizard_tap", "device", d.ID, "button", label)
	return nil
}

func (a *Android) enrollAndroidFingerprintTouches(ctx context.Context, d Device, t string) error {
	for range androidFingerprintMaxTouches {
		nextTouch := time.Now().Add(androidBiometricTouchPause)
		if err := a.touchAndroidFingerprint(ctx, d, "1"); err != nil {
			return err
		}
		screen, err := a.readUI(ctx, d)
		if err != nil {
			return err
		}
		if err := androidFingerprintWizardPackage(screen); err != nil {
			return err
		}
		added, err := a.androidFingerprintEnrolled(ctx, t)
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
			return a.tapAndroidFingerprintButton(ctx, d, button, label)
		}
		if err := androidFingerprintPause(ctx, time.Until(nextTouch)); err != nil {
			return err
		}
	}
	return fmt.Errorf("Android did not add a fingerprint after %d simulated touches", androidFingerprintMaxTouches)
}

func (a *Android) touchAndroidFingerprint(ctx context.Context, d Device, id string) error {
	// Resolve the verified serial again before sending a console command.
	if _, err := a.transport(ctx, d); err != nil {
		return err
	}
	serial, _ := a.addresses.Load(d.ID)
	s, _ := serial.(string)
	if !androidEmulatorSerial.MatchString(s) {
		return errors.New("Android Emulator console is unknown for this device")
	}
	a.forgetUIRefs(d.ID)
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
