package backend

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/logx"
)

const androidKVMRefresh = "\nPlan a session refresh after you drain active work. Restarting the user manager interrupts Graftdeck, running devices and other services under this account."

const androidKVMProbe = `[ -c /dev/kvm ] && ( : <> /dev/kvm ) && printf 'read/write access\n'`

const androidSDKInstructions = "install the Android SDK command-line tools and the project's SDK platform and build-tools, accept the SDK licences yourself with sdkmanager --licenses, then set backend.android.sdk_dir (on the Android host)"

func (a *Android) CheckBuildSource(ctx context.Context) error {
	allowed := a.cfg.SourceBuilds == "on" || (a.cfg.SourceBuilds == "single-team" && a.singleOrganization != nil && a.singleOrganization() != "")
	if !allowed {
		return ErrUnsupported{"android", "build from source", "backend.android.source_builds does not permit running Gradle here. Upload a prebuilt APK."}
	}
	if a.cfg.SDKDir == "" {
		return ErrUnsupported{"android", "build from source", androidSDKInstructions}
	}
	if a.cfg.IsEmulator() {
		if _, err := a.output(ctx, "SDK platforms check", "sdk="+shellPath(a.cfg.SDKDir)+` && [ -d "$sdk/platforms" ]`); err != nil {
			return fmt.Errorf("Android SDK platforms missing in %s; %s: %w", a.cfg.SDKDir, androidSDKInstructions, err)
		}
		return nil
	}
	if _, err := a.output(ctx, "SDK check", a.sdkProbe()); err != nil {
		return fmt.Errorf("Android SDK platforms or accepted licences missing in %s; %s: %w", a.cfg.SDKDir, androidSDKInstructions, err)
	}
	return nil
}

func (a *Android) checks(ctx context.Context) ([]Check, bool) {
	var checks []Check
	probe := func(name, line, missing, fix string) {
		timeout := 4 * time.Second
		if a.cfg.IsEmulator() {
			timeout = a.probeTimeout()
		}
		pctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		detail, err := a.output(pctx, name, line)
		c := Check{Name: name, Status: "ok", Detail: detail}
		if err != nil {
			c.Status, c.Detail, c.Fix = "missing", missing+" ("+err.Error()+")", fix
		}
		checks = append(checks, c)
	}
	if a.cfg.IsEmulator() {
		v := emulatorVM{a}
		checks = v.sdkChecks(ctx)
		probe("/dev/kvm", androidKVMProbe,
			"/dev/kvm is missing or cannot be opened read/write. WSL2 needs nested virtualization and may need wsl --shutdown after configuration.",
			`(sudo modprobe kvm_amd || sudo modprobe kvm_intel) && sudo usermod -aG kvm "$(id -un)"`+androidKVMRefresh)
	} else if a.cfg.IsPhysical() {
		probe("adb", a.adbArgs("version"), "adb version command failed", "Install Android's platform-tools (adb) on the engine host")
		checks = append(checks, a.phoneChecks(ctx)...)
	} else {
		a.cuttlefishChecks(probe)
	}
	scrcpy := Check{Name: "scrcpy server", Status: "ok", Detail: a.cfg.Scrcpy.Version}
	if a.cfg.Scrcpy.Enabled == "off" {
		scrcpy.Status, scrcpy.Detail = "check", "Disabled in backend.android.scrcpy"
	} else if _, err := a.verifiedScrcpyServer(); err != nil {
		scrcpy.Status, scrcpy.Detail, scrcpy.Fix = "missing", err.Error(), androidScrcpyFetchFix
	}
	checks = append(checks, scrcpy)
	sdkCheck, timeout := "Android SDK", 4*time.Second
	if a.cfg.IsEmulator() {
		sdkCheck, timeout = "Android SDK for builds", a.probeTimeout()
	}
	pctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	sdkErr := a.CheckBuildSource(pctx)
	if sdkErr == nil {
		checks = append(checks, Check{Name: sdkCheck, Status: "ok", Detail: a.cfg.SDKDir})
	} else {
		checks = append(checks, Check{Name: sdkCheck, Status: "check", Detail: sdkErr.Error()})
	}
	return checks, sdkErr == nil
}

func (a *Android) cuttlefishChecks(probe func(name, line, missing, fix string)) {
	// Cuttlefish's packages come from Google's own apt repository, which install-android.sh adds (Graftdeck's
	// scripts folder and every release carry it)
	helper := `sudo bash install-android.sh "$(id -un)"`
	probe("cvd", a.cvdArgs("version"), "cvd version command failed", helper)
	probe("adb", a.adbArgs("version"), "adb version command failed", helper)
	probe("/dev/kvm", androidKVMProbe,
		"/dev/kvm is missing or cannot be opened read/write",
		// a running service keeps the groups it started with: seen on a Windows 11 test PC (12 Dec 2026) until its user manager
		// was restarted
		`sudo modprobe kvm_amd || sudo modprobe kvm_intel; sudo usermod -aG kvm,cvdnetwork,render "$(id -un)"`+androidKVMRefresh)
	// cuttlefish-host-resources makes the tap devices every device needs; when another WSL distro's copy of it
	// stopped, it took them away from all distros (one network for all), and cvd start failed with "Failed to
	// validate tap interface: cvd-wtap-01" (a Windows 11 test PC, 12 Dec 2026)
	probe("Cuttlefish network", `ip -o link show type tun | grep -q 'cvd-' && printf 'tap devices ready\n'`,
		"Cuttlefish's tap devices are missing", "sudo systemctl restart cuttlefish-host-resources")
	probe("Android image", a.imageProbe(), "could not use the configured Cuttlefish image in "+a.cfg.ImageDir, "graftdeck android-image fetch")
}

func (a *Android) Health(ctx context.Context) (map[string]string, error) {
	checks, _ := a.checks(ctx)
	facts := map[string]string{"backend": a.Name(), "build": a.runtime()}
	if a.cfg.IsEmulator() || a.cfg.IsPhysical() {
		facts["engine"] = a.cfg.Engine
	}
	var problems []error
	for _, c := range checks {
		facts[c.Name] = c.Detail
		if c.Status == "missing" && c.Name != "scrcpy server" {
			problems = append(problems, fmt.Errorf("%s: %s; fix: %s", c.Name, c.Detail, c.Fix))
		}
	}
	if len(problems) > 0 && a.cfg.IsEmulator() {
		problems = append(problems, errors.New(facts["Android SDK licences"]))
	}
	return facts, errors.Join(problems...)
}

func (a *Android) Toolchain(ctx context.Context) (ToolchainInfo, error) {
	checks, sdk := a.checks(ctx)
	if a.cfg.Pool.Size == 0 && !a.cfg.IsPhysical() {
		// Switching the Android engine needs the pool at 0 and nothing turns it back on, so it can stay off unseen
		// (the Windows test PC after its switch to the Emulator, 13 Dec 2026).
		checks = append(checks, Check{Status: "optional", Name: androidPoolCheck,
			Detail: "Off: every new Android session boots its device first (31–37 s with Google's Emulator and 39–46 s with " +
				"Cuttlefish on the test PC); with one ready device it was ready in about 0.2 s",
			Fix: "Set Pool size to 1 or more under Engines and restart Graftdeck. Each ready device keeps its memory (about 3–3.5 GB)."})
	}
	t := ToolchainInfo{SDKReady: sdk, Checks: checks, Runtimes: []Runtime{}}
	for _, c := range checks {
		switch {
		case c.Status != "ok":
		case c.Name == "cvd":
			t.Version = strings.SplitN(c.Detail, "\n", 2)[0]
		case c.Name == "Android image":
			rt := Runtime{Name: "Android", Build: a.runtime(), Note: c.Detail, Label: cuttlefishImageLabel(c.Detail)}
			if a.cfg.IsEmulator() {
				rt.Label = emulatorImageLabel(a.runtime())
			} else {
				rt.Note, _, _ = strings.Cut(c.Detail, "\n")
			}
			t.Runtimes = append(t.Runtimes, rt)
		}
	}
	return t, nil
}

const androidPoolCheck = "Ready Android devices"

func (a *Android) ImageBuild() string {
	if a.cfg.IsEmulator() || a.cfg.IsPhysical() {
		return ""
	}
	return a.cfg.Build
}
func (a *Android) ImageFetchTimeout() time.Duration { return config.Dur(a.cfg.FetchTimeout) }

func (a *Android) FetchImage(ctx context.Context, w io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, a.ImageFetchTimeout())
	defer cancel()
	// The scrcpy server is a host file checked before every use; fetching it touches no running device. It comes first,
	// so it also arrives while devices run (a ready spare always does: with the pool on, the image check below refused
	// and the server was never fetched; a Windows 11 test PC, 12 Dec 2026) and on the Emulator engine.
	fetchErr := a.fetchScrcpyServer(ctx, w)
	if a.cfg.IsPhysical() {
		// a phone has no image: only the live screen's server is fetched
		if w != nil && fetchErr == nil && a.cfg.Scrcpy.Enabled != "off" {
			fmt.Fprintf(w, "scrcpy server verified (%s)\n", a.cfg.Scrcpy.Version)
		}
		return fetchErr
	}
	if a.cfg.IsEmulator() {
		if w != nil {
			switch {
			case a.cfg.Scrcpy.Enabled == "off":
				fmt.Fprintln(w, "scrcpy server disabled")
			case fetchErr == nil:
				fmt.Fprintf(w, "scrcpy server verified (%s)\n", a.cfg.Scrcpy.Version)
			default:
				fmt.Fprintln(w, "scrcpy server unavailable")
			}
			v := emulatorVM{a}
			fmt.Fprintf(w, "SDK packages require manual installation. Run %s, then %s\n", v.licensesFix(), v.installFix("emulator", "platform-tools", a.runtime()))
		}
		return fetchErr
	}
	if err := fetchErr; err != nil {
		if a.cfg.Scrcpy.Enabled == "on" {
			return err
		}
		logx.For("android").Warn("could not fetch scrcpy server", "event", "android.scrcpy.fetch", "err", err.Error())
		if w != nil {
			_, _ = fmt.Fprintf(w, "scrcpy server unavailable (%v). Retry with %s.\n", err, androidScrcpyFetchFix)
		}
	}
	unlock, err := a.lock(ctx, "engine", false)
	if err != nil {
		return err
	}
	defer unlock()
	groups, err := a.fleet(ctx)
	if err != nil {
		return err
	}
	for _, g := range groups {
		if a.owns(g.Name) {
			return errors.New("close all Android sessions before updating the image (with backend.android.pool.size above 0, set it to 0 and restart Graftdeck first: a ready spare is a running device)")
		}
	}
	if w != nil {
		_, _ = fmt.Fprintf(w, "Fetching Android image %s\n", a.cfg.Build)
	}
	return a.stream(ctx, "cvd fetch", a.fetchCommand(), w)
}
