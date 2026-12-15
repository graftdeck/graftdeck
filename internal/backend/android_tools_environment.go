package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

func androidEnvironmentTools() []androidTool {
	return []androidTool{
		{ToolDef{Name: "sim_ui", Description: "Read or change Android appearance (light or dark), content_size (x86sim Dynamic Type names, increment or decrement), or reduce_motion (enabled or disabled). Omit value to read a setting, or omit both arguments to read all three.",
			InputSchema: schema(`{"type":"object","properties":{"setting":{"type":"string","enum":["appearance","content_size","reduce_motion"]},"value":{"type":"string"}},"dependentRequired":{"value":["setting"]}}`)}, prepareAndroidUISettings},
		{ToolDef{Name: "sim_privacy", Description: "Grant or revoke a runtime permission the Android app declares. bundle_id is the package name. service takes camera, microphone, location, location-always, contacts, photos, calendar, media-library, motion, bluetooth, or an explicit android.permission.* name. Reset takes service=all (or omit service) and requires an image with package-scoped permission reset.",
			InputSchema: schema(`{"type":"object","properties":{"action":{"type":"string","enum":["grant","revoke","reset"]},"service":{"type":"string"},"bundle_id":{"type":"string"}},"required":["action","bundle_id"],"if":{"properties":{"action":{"enum":["grant","revoke"]}}},"then":{"required":["service"]}}`)}, prepareAndroidPrivacy},
		{ToolDef{Name: "sim_locale", Description: "Read the Android system locale and language order. Setting languages or locale through ADB is unavailable.",
			InputSchema: schema(`{"type":"object","properties":{}}`), Annotations: androidReads}, prepareAndroidLocale},
		{ToolDef{Name: "sim_timezone", Description: "Read the Android time zone or set zone to an Olson/IANA name such as Europe/Paris. Android's automatic time zone detection can change it again.",
			InputSchema: schema(`{"type":"object","properties":{"zone":{"type":"string"}}}`)}, prepareAndroidTimezone},
		{ToolDef{Name: "sim_shake", Description: "Simulate a shake by briefly changing acceleration, then restore the prior sensor value. Android Emulator engine only. The app must detect shakes from the accelerometer.",
			InputSchema: schema(`{"type":"object","properties":{}}`)}, prepareAndroidShake},
		{ToolDef{Name: "sim_biometric", Description: "Enroll or remove a simulated fingerprint, or send a matching or nonmatching fingerprint to the app's prompt (BiometricPrompt, FingerprintManager). Android Emulator engine only (not Cuttlefish or phones). Use kind touch or omit kind. enroll sets the screen-lock PIN 1111 (a fingerprint needs one), walks Settings' enrollment and brings the app that was in front back; unenroll clears that PIN. match answers a prompt that is on screen: open it in the app first (tap its unlock button), then send match or nomatch.",
			InputSchema: schema(`{"type":"object","properties":{"action":{"type":"string","enum":["enroll","unenroll","match","nomatch"]},"kind":{"type":"string","enum":["touch","face","optic",""]}},"required":["action"]}`)}, prepareAndroidBiometric},
	}
}

// The dispatcher holds the device lock. transport also verifies the endpoint
// and checks the lease again after discovery.
func androidEnvironmentStep(run func(context.Context, *Android, Device, string) (json.RawMessage, error)) androidStep {
	return androidStep{run: func(ctx context.Context, a *Android, d Device) (json.RawMessage, error) {
		transport, err := a.transport(ctx, d)
		if err != nil {
			return nil, err
		}
		return run(ctx, a, d, transport)
	}}
}

func androidEnvironmentArgs(tool string, args map[string]any, allowed ...string) error {
	for name := range args {
		if !slices.Contains(allowed, name) {
			return fmt.Errorf("Android %s has no %s argument", tool, name)
		}
	}
	return nil
}

var errAndroidPhysicalSettings = errors.New("environment changes are unavailable on a physical Android phone because Graftdeck does not restore its settings on release")

// Approximate Dynamic Type with Android font_scale. iOS large is the default
// (1.0), and the accessibility sizes span 1.4 to Android's 2.0 maximum in Settings.
// Keep the list in scale order for increment and decrement.
var androidFontSizes = []struct {
	name  string
	scale float64
}{
	{"extra-small", 0.85}, {"small", 0.9}, {"medium", 0.95}, {"large", 1},
	{"extra-large", 1.1}, {"extra-extra-large", 1.2}, {"extra-extra-extra-large", 1.3},
	{"accessibility-medium", 1.4}, {"accessibility-large", 1.5},
	{"accessibility-extra-large", 1.65}, {"accessibility-extra-extra-large", 1.8},
	{"accessibility-extra-extra-extra-large", 2},
}

var androidAnimationScales = []string{"animator_duration_scale", "transition_animation_scale", "window_animation_scale"}

func prepareAndroidUISettings(a *Android, args map[string]any) (androidStep, error) {
	if err := androidEnvironmentArgs("sim_ui", args, "setting", "value"); err != nil {
		return androidStep{}, err
	}
	setting, hasSetting, err := argString(args, "setting")
	if err != nil {
		return androidStep{}, err
	}
	value, hasValue, err := argString(args, "value")
	if err != nil {
		return androidStep{}, err
	}
	if hasValue && a.cfg.IsPhysical() {
		return androidStep{}, errAndroidPhysicalSettings
	}
	var scale float64
	switch setting {
	case "":
		if hasSetting || hasValue {
			return androidStep{}, errors.New("Android sim_ui setting must be appearance, content_size or reduce_motion")
		}
	case "appearance":
		if hasValue && value != "light" && value != "dark" {
			return androidStep{}, errors.New("Android sim_ui appearance value must be light or dark")
		}
	case "content_size":
		if hasValue && value != "increment" && value != "decrement" {
			for _, size := range androidFontSizes {
				if size.name == value {
					scale = size.scale
					break
				}
			}
			if scale == 0 {
				return androidStep{}, fmt.Errorf("Android sim_ui has no content_size %q", value)
			}
		}
	case "reduce_motion":
		if hasValue && value != "enabled" && value != "disabled" {
			return androidStep{}, errors.New("Android sim_ui reduce_motion value must be enabled or disabled")
		}
	default:
		return androidStep{}, fmt.Errorf("Android sim_ui has no setting %q", setting)
	}
	return androidEnvironmentStep(func(ctx context.Context, a *Android, d Device, transport string) (json.RawMessage, error) {
		if !hasValue {
			return a.androidUISettings(ctx, transport, setting)
		}
		a.forgetUIRefs(d.ID)
		result := value
		var err error
		switch setting {
		case "appearance":
			mode := "no"
			if value == "dark" {
				mode = "yes"
			}
			_, err = a.output(ctx, "set Android appearance", a.guest(transport, "cmd", "uimode", "night", mode))
		case "content_size":
			want := scale
			if value == "increment" || value == "decrement" {
				current, readErr := a.androidFontScale(ctx, transport)
				if readErr != nil {
					return nil, readErr
				}
				want = androidRelativeFontScale(current, value)
			}
			result = strconv.FormatFloat(want, 'f', -1, 64)
			_, err = a.output(ctx, "set Android font scale", a.guest(transport, "settings", "put", "system", "font_scale", result))
		case "reduce_motion":
			animationScale := "1"
			if value == "enabled" {
				animationScale = "0"
			}
			err = a.setAndroidAnimationScales(ctx, transport, animationScale)
		}
		if err != nil {
			return nil, err
		}
		return androidResult(false, setting+": "+result)
	}), nil
}

func androidRelativeFontScale(current float64, direction string) float64 {
	if direction == "increment" {
		for _, size := range androidFontSizes {
			if size.scale > current {
				return size.scale
			}
		}
	} else {
		for _, size := range slices.Backward(androidFontSizes) {
			if size.scale < current {
				return size.scale
			}
		}
	}
	return current
}

func (a *Android) androidFontScale(ctx context.Context, transport string) (float64, error) {
	out, err := a.output(ctx, "read Android font scale", a.guest(transport, "settings", "get", "system", "font_scale"))
	if err != nil {
		return 0, err
	}
	if out == "null" {
		return 1, nil
	}
	scale, err := strconv.ParseFloat(out, 64)
	if err != nil || scale <= 0 || math.IsNaN(scale) || math.IsInf(scale, 0) {
		return 0, fmt.Errorf("invalid Android font scale %q", out)
	}
	return scale, nil
}

func (a *Android) readAndroidAnimationScales(ctx context.Context, transport string) ([]string, error) {
	var values []string
	for _, key := range androidAnimationScales {
		out, err := a.output(ctx, "read Android "+key, a.guest(transport, "settings", "get", "global", key))
		if err != nil {
			return nil, err
		}
		values = append(values, out)
	}
	return values, nil
}

func (a *Android) setAndroidAnimationScales(ctx context.Context, transport, scale string) error {
	original, err := a.readAndroidAnimationScales(ctx, transport)
	if err != nil {
		return err
	}
	for i, key := range androidAnimationScales {
		if _, err := a.output(ctx, "set Android "+key, a.guest(transport, "settings", "put", "global", key, scale)); err != nil {
			// Keep the device locked and undo writes on the same transport even
			// if the caller canceled between writes.
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
			for j := i; j >= 0; j-- {
				key := androidAnimationScales[j]
				command := a.guest(transport, "settings", "put", "global", key, original[j])
				if original[j] == "null" {
					command = a.guest(transport, "settings", "delete", "global", key)
				}
				if _, restoreErr := a.output(cleanup, "restore Android "+key, command); restoreErr != nil {
					err = errors.Join(err, restoreErr)
				}
			}
			return err
		}
	}
	return nil
}

func (a *Android) androidUISettings(ctx context.Context, transport, setting string) (json.RawMessage, error) {
	var values []string
	if setting == "" || setting == "appearance" {
		out, err := a.output(ctx, "read Android appearance", a.guest(transport, "cmd", "uimode", "night"))
		if err != nil {
			return nil, err
		}
		mode := strings.TrimPrefix(out, "Night mode: ")
		switch mode {
		case "yes":
			mode = "dark"
		case "no":
			mode = "light"
		case "auto", "custom":
		default:
			return nil, fmt.Errorf("unknown Android night mode %q", out)
		}
		values = append(values, "appearance: "+mode)
	}
	if setting == "" || setting == "content_size" {
		scale, err := a.androidFontScale(ctx, transport)
		if err != nil {
			return nil, err
		}
		values = append(values, fmt.Sprintf("content_size: font_scale=%g", scale))
	}
	if setting == "" || setting == "reduce_motion" {
		scales, err := a.readAndroidAnimationScales(ctx, transport)
		if err != nil {
			return nil, err
		}
		mode := "enabled"
		for _, out := range scales {
			if scale, err := strconv.ParseFloat(out, 64); err != nil || scale != 0 {
				mode = "disabled"
				break
			}
		}
		values = append(values, "reduce_motion: "+mode)
	}
	return androidResult(false, strings.Join(values, "\n"))
}

// Map broad iOS services to the primary Android runtime permission. Photos and
// media-library use Android 13+ media permissions. Explicit names can target
// legacy storage, write access, approximate location, or Bluetooth scanning.
var androidPrivacyPermissions = map[string]string{
	"camera":          "CAMERA",
	"microphone":      "RECORD_AUDIO",
	"location":        "ACCESS_FINE_LOCATION",
	"location-always": "ACCESS_BACKGROUND_LOCATION",
	"contacts":        "READ_CONTACTS",
	"photos":          "READ_MEDIA_IMAGES",
	"calendar":        "READ_CALENDAR",
	"media-library":   "READ_MEDIA_AUDIO",
	"motion":          "ACTIVITY_RECOGNITION",
	"bluetooth":       "BLUETOOTH_CONNECT",
}

var androidPermissionName = regexp.MustCompile(`^android\.permission\.[A-Z][A-Z0-9_]*$`)

func prepareAndroidPrivacy(a *Android, args map[string]any) (androidStep, error) {
	if err := androidEnvironmentArgs("sim_privacy", args, "action", "service", "bundle_id"); err != nil {
		return androidStep{}, err
	}
	if a.cfg.IsPhysical() {
		return androidStep{}, errAndroidPhysicalSettings
	}
	action, _, err := argString(args, "action")
	if err != nil {
		return androidStep{}, err
	}
	if action != "grant" && action != "revoke" && action != "reset" {
		return androidStep{}, errors.New("Android sim_privacy action must be grant, revoke or reset")
	}
	pkg, err := preparePackage(args)
	if err != nil {
		return androidStep{}, err
	}
	service, hasService, err := argString(args, "service")
	if err != nil {
		return androidStep{}, err
	}
	permission := service
	if action == "reset" {
		if hasService && service != "all" {
			return androidStep{}, fmt.Errorf("Android sim_privacy cannot reset service %q individually. Use service=all for a package-scoped reset", service)
		}
	} else if name, ok := androidPrivacyPermissions[service]; ok {
		permission = "android.permission." + name
	} else if !androidPermissionName.MatchString(service) {
		return androidStep{}, fmt.Errorf("Android sim_privacy has no service %q. Use a mapped service or an explicit android.permission.* name", service)
	}
	return androidEnvironmentStep(func(ctx context.Context, a *Android, d Device, transport string) (json.RawMessage, error) {
		words := []string{action, pkg, permission}
		if action == "reset" {
			help, err := a.output(ctx, "read Android package manager commands", a.guest(transport, "pm", "help"))
			if err != nil {
				return nil, err
			}
			// Stock AOSP resets every app and can ignore a trailing package.
			// Require an explicit package operand in the image's pm help.
			if !slices.ContainsFunc(strings.Split(help, "\n"), func(line string) bool {
				return slices.Equal(strings.Fields(line), []string{"reset-permissions", "PACKAGE"}) ||
					slices.Equal(strings.Fields(line), []string{"reset-permissions", "<PACKAGE>"})
			}) {
				return nil, errors.New("Android sim_privacy reset requires package-scoped pm reset-permissions support. This image does not advertise it")
			}
			words = []string{"reset-permissions", pkg}
		}
		a.forgetUIRefs(d.ID)
		if _, err := a.output(ctx, "Android permissions "+action, a.guest(transport, "pm", words...)); err != nil {
			return nil, err
		}
		return androidResult(false, strings.Join(words, " "))
	}), nil
}

func prepareAndroidLocale(a *Android, args map[string]any) (androidStep, error) {
	// cmd locale set-app-locales changes only one app. The framework owns the
	// system locale and sending a broadcast would only notify listeners.
	if err := androidEnvironmentArgs("sim_locale", args); err != nil {
		if a.cfg.IsPhysical() {
			return androidStep{}, errAndroidPhysicalSettings
		}
		return androidStep{}, fmt.Errorf("%w. ADB can report the system locale only", err)
	}
	return androidEnvironmentStep(func(ctx context.Context, a *Android, _ Device, transport string) (json.RawMessage, error) {
		locale, err := a.output(ctx, "read Android system locale", a.guest(transport, "getprop", "persist.sys.locale"))
		if err != nil {
			return nil, err
		}
		if locale == "" {
			locale, err = a.output(ctx, "read Android default locale", a.guest(transport, "getprop", "ro.product.locale"))
			if err != nil {
				return nil, err
			}
		}
		languages, err := a.output(ctx, "read Android languages", a.guest(transport, "settings", "get", "system", "system_locales"))
		if err != nil {
			return nil, err
		}
		if locale == "" {
			locale = "unavailable"
		}
		if languages == "" || languages == "null" {
			languages = locale
		}
		return androidResult(false, fmt.Sprintf("locale: %s\nlanguages: %s", locale, languages))
	}), nil
}

var androidZoneName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_+-]*(/[A-Za-z][A-Za-z0-9_+-]*)*$`)

func prepareAndroidTimezone(a *Android, args map[string]any) (androidStep, error) {
	if err := androidEnvironmentArgs("sim_timezone", args, "zone"); err != nil {
		return androidStep{}, err
	}
	zone, hasZone, err := argString(args, "zone")
	if err != nil {
		return androidStep{}, err
	}
	if hasZone {
		if a.cfg.IsPhysical() {
			return androidStep{}, errAndroidPhysicalSettings
		}
		if zone == "host" {
			return androidStep{}, errors.New("Android sim_timezone has no host zone shortcut. Pass an Olson/IANA name")
		}
		if !androidZoneName.MatchString(zone) || zone == "Local" {
			return androidStep{}, errors.New("Android sim_timezone zone must be an Olson/IANA name such as Europe/Paris")
		}
		if _, err := time.LoadLocation(zone); err != nil {
			return androidStep{}, fmt.Errorf("unknown Olson/IANA time zone %q", zone)
		}
	}
	return androidEnvironmentStep(func(ctx context.Context, a *Android, _ Device, transport string) (json.RawMessage, error) {
		if hasZone {
			help, err := a.output(ctx, "read Android alarm commands", a.guest(transport, "cmd", "alarm", "help"))
			if err != nil && !strings.Contains(help+err.Error(), "Can't find service: alarm") {
				return nil, err
			}
			cmd := a.guest(transport, "setprop", "persist.sys.timezone", zone)
			for line := range strings.SplitSeq(help, "\n") {
				fields := strings.Fields(line)
				if len(fields) > 0 && fields[0] == "set-timezone" {
					cmd = a.guest(transport, "cmd", "alarm", "set-timezone", zone)
					break
				}
			}
			if _, err := a.output(ctx, "set Android time zone", cmd); err != nil {
				return nil, err
			}
		}
		current, err := a.output(ctx, "read Android time zone", a.guest(transport, "getprop", "persist.sys.timezone"))
		if err != nil {
			return nil, err
		}
		if hasZone && current != zone {
			return nil, fmt.Errorf("Android time zone is %q after requesting %q", current, zone)
		}
		if current == "" {
			current = "unavailable"
		}
		return androidResult(false, "timezone: "+current)
	}), nil
}

func prepareAndroidShake(a *Android, args map[string]any) (androidStep, error) {
	if err := androidEnvironmentArgs("sim_shake", args); err != nil {
		return androidStep{}, err
	}
	if a.cfg.IsPhysical() {
		return androidStep{}, errAndroidPhysicalSettings
	}
	if !a.cfg.IsEmulator() {
		return androidStep{}, errors.New("sim_shake works on the Android Emulator engine only. It needs the Emulator console's acceleration sensor")
	}
	return androidEnvironmentStep(func(ctx context.Context, a *Android, d Device, _ string) (json.RawMessage, error) {
		// Like geo fix, the Emulator console is reached by the verified serial.
		if err := a.shakeAndroidEmulator(ctx, d); err != nil {
			return nil, err
		}
		return androidResult(false, "simulated a shake with the Android Emulator accelerometer")
	}), nil
}

func (a *Android) shakeAndroidEmulator(ctx context.Context, d Device) (resultErr error) {
	serial, _ := a.addresses.Load(d.ID)
	s, _ := serial.(string)
	if !androidEmulatorSerial.MatchString(s) {
		return errors.New("Android Emulator console is unknown for this device")
	}
	sensor := func(ctx context.Context, args ...string) (string, error) {
		cmd := "exec " + a.adbArgs(append([]string{"-s", s, "emu", "sensor"}, args...)...)
		out, err := a.output(ctx, "Android Emulator acceleration sensor", cmd)
		if err == nil && strings.Contains(out, "KO") {
			err = fmt.Errorf("Android Emulator console refused the acceleration command: %s", out)
		}
		return out, err
	}
	out, err := sensor(ctx, "get", "acceleration")
	if err != nil {
		return err
	}
	line, _, _ := strings.Cut(out, "\n")
	value, ok := strings.CutPrefix(strings.TrimSpace(line), "acceleration = ")
	axes := strings.Split(value, ":")
	if !ok || len(axes) != 3 {
		return errors.New("could not read the Android Emulator's current acceleration")
	}
	for i, axis := range axes {
		n, err := strconv.ParseFloat(axis, 64)
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
			return errors.New("could not read the Android Emulator's current acceleration")
		}
		axes[i] = strconv.FormatFloat(n, 'g', -1, 64)
	}
	// Keep the device locked through restoration even if the caller cancels.
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_, err := a.transport(cleanup, d)
		if current, _ := a.addresses.Load(d.ID); err == nil && current != s {
			err = errors.New("the Android Emulator console endpoint changed")
		}
		if err == nil {
			_, err = sensor(cleanup, "set", "acceleration", strings.Join(axes, ":"))
		}
		if err != nil {
			resultErr = errors.Join(resultErr, fmt.Errorf("restore Android Emulator acceleration: %w", err))
		}
	}()
	a.forgetUIRefs(d.ID)
	// Alternate roughly 3 g peaks long enough for apps to sample them.
	for _, peak := range []string{"30:0:0", "-30:0:0", "30:0:0"} {
		if _, err := sensor(ctx, "set", "acceleration", peak); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return nil
}
