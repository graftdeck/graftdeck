package backend

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"graftdeck/internal/config"
)

const androidSDKInstructions = "install the Android SDK command-line tools and the project's SDK platform and build-tools, accept the SDK licences yourself with sdkmanager --licenses, then set backend.android.sdk_dir (on the Android host)"

func (a *Android) CheckBuildSource(ctx context.Context) error {
	if a.cfg.SDKDir == "" {
		return ErrUnsupported{"android", "build from source", androidSDKInstructions}
	}
	if _, err := a.output(ctx, "SDK check", a.sdkProbe()); err != nil {
		return fmt.Errorf("Android SDK platforms or accepted licences missing in %s; %s: %w", a.cfg.SDKDir, androidSDKInstructions, err)
	}
	return nil
}

func (a *Android) checks(ctx context.Context) ([]Check, bool) {
	var checks []Check
	probe := func(name, line, missing, fix string) {
		pctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		detail, err := a.output(pctx, name, line)
		c := Check{Name: name, Status: "ok", Detail: detail}
		if err != nil {
			c.Status, c.Detail, c.Fix = "missing", missing+" ("+err.Error()+")", fix
		}
		checks = append(checks, c)
	}
	// Cuttlefish's packages come from Google's own apt repository, which install-android.sh adds (Graftdeck's
	// scripts folder and every release carry it)
	helper := `sudo bash install-android.sh "$(id -un)"`
	probe("cvd", a.cvdArgs("version"), "cvd version command failed", helper)
	probe("adb", a.adbArgs("version"), "adb version command failed", helper)
	probe("/dev/kvm", `[ -c /dev/kvm ] && ( : <> /dev/kvm ) && printf 'read/write access\n'`,
		"/dev/kvm is missing or cannot be opened read/write",
		// a running service keeps the groups it started with: seen on a Windows 11 test PC (12 Dec 2026) until its user manager
		// was restarted
		`sudo modprobe kvm_amd || sudo modprobe kvm_intel; sudo usermod -aG kvm,cvdnetwork,render "$(id -un)" && `+
			`sudo systemctl restart "user@$(id -u)" (or restart WSL with wsl --shutdown) so the service gets the groups`)
	// cuttlefish-host-resources makes the tap devices every device needs; when another WSL distro's copy of it
	// stopped, it took them away from all distros (one network for all), and cvd start failed with "Failed to
	// validate tap interface: cvd-wtap-01" (a Windows 11 test PC, 12 Dec 2026)
	probe("Cuttlefish network", `ip -o link show type tun | grep -q 'cvd-' && printf 'tap devices ready\n'`,
		"Cuttlefish's tap devices are missing", "sudo systemctl restart cuttlefish-host-resources")
	probe("Android image", a.imageProbe(), "could not use the configured Cuttlefish image in "+a.cfg.ImageDir, "graftdeck android-image fetch")
	pctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	sdkErr := a.CheckBuildSource(pctx)
	if sdkErr == nil {
		checks = append(checks, Check{Name: "Android SDK", Status: "ok", Detail: a.cfg.SDKDir})
	} else {
		checks = append(checks, Check{Name: "Android SDK", Status: "check", Detail: sdkErr.Error()})
	}
	return checks, sdkErr == nil
}

func (a *Android) Health(ctx context.Context) (map[string]string, error) {
	checks, _ := a.checks(ctx)
	facts := map[string]string{"backend": a.Name(), "build": a.cfg.Build}
	var problems []error
	for _, c := range checks {
		facts[c.Name] = c.Detail
		if c.Status == "missing" {
			problems = append(problems, fmt.Errorf("%s: %s; fix: %s", c.Name, c.Detail, c.Fix))
		}
	}
	return facts, errors.Join(problems...)
}

func (a *Android) Toolchain(ctx context.Context) (ToolchainInfo, error) {
	checks, sdk := a.checks(ctx)
	t := ToolchainInfo{SDKReady: sdk, Checks: checks, Runtimes: []Runtime{}}
	for _, c := range checks {
		switch {
		case c.Status != "ok":
		case c.Name == "cvd":
			t.Version = strings.SplitN(c.Detail, "\n", 2)[0]
		case c.Name == "Android image":
			t.Runtimes = append(t.Runtimes, Runtime{Name: "Android", Build: a.cfg.Build, Note: c.Detail})
		}
	}
	return t, nil
}

func (a *Android) ImageBuild() string               { return a.cfg.Build }
func (a *Android) ImageFetchTimeout() time.Duration { return config.Dur(a.cfg.FetchTimeout) }

func (a *Android) FetchImage(ctx context.Context, w io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, a.ImageFetchTimeout())
	defer cancel()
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
			return errors.New("close all Android sessions before updating the image")
		}
	}
	if w != nil {
		_, _ = fmt.Fprintf(w, "Fetching Android image %s\n", a.cfg.Build)
	}
	return a.stream(ctx, "cvd fetch", a.fetchCommand(), w)
}
