package backend

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// xnulinux has real simctl, so apps, device states and app logs come from it. It has no device UI to relay (no live
// screen with touch) and no agent audit; the panel shows its screenshots instead and says why.

func (x *XNULinux) ListApps(ctx context.Context, d Device) ([]App, error) {
	out, err := x.must(ctx, "xcrun simctl listapps "+shellQuote(d.ID)+" | plutil -convert json -o - -")
	if err != nil {
		return nil, err
	}
	return parseListApps([]byte(jsonPart(out)))
}

func (x *XNULinux) Terminate(ctx context.Context, d Device, bundleID string) error {
	if err := validBundleID(bundleID); err != nil {
		return err
	}
	_, err := x.must(ctx, "xcrun simctl terminate "+shellQuote(d.ID)+" "+shellQuote(bundleID))
	return err
}

func (x *XNULinux) Uninstall(ctx context.Context, d Device, bundleID string) error {
	if err := validBundleID(bundleID); err != nil {
		return err
	}
	_, err := x.must(ctx, "xcrun simctl uninstall "+shellQuote(d.ID)+" "+shellQuote(bundleID))
	return err
}

// Devices lists the hosted macOS's simulators (simctl list devices -j).
func (x *XNULinux) Devices(ctx context.Context) ([]DeviceState, error) {
	out, err := x.must(ctx, "xcrun simctl list devices -j")
	if err != nil {
		return nil, err
	}
	return parseSimctlDevices([]byte(jsonPart(out)))
}

func parseSimctlDevices(b []byte) ([]DeviceState, error) {
	var r struct {
		Devices map[string][]struct {
			UDID         string `json:"udid"`
			Name         string `json:"name"`
			State        string `json:"state"`
			IsAvailable  bool   `json:"isAvailable"`
			DeviceTypeID string `json:"deviceTypeIdentifier"`
		} `json:"devices"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	var out []DeviceState
	for rt, l := range r.Devices {
		os := rt[strings.LastIndex(rt, ".")+1:] // com.apple.CoreSimulator.SimRuntime.iOS-27-2 -> iOS-27-2
		for _, d := range l {
			if !d.IsAvailable {
				continue
			}
			out = append(out, DeviceState{ID: d.UDID, Model: d.Name, OS: os, State: d.State, Running: d.State == "Booted"})
		}
	}
	return out, nil
}

// AppLog streams the app's unified log from the simulator (`log stream` limited to the app's process). Without follow
// it shows the last hour.
func (x *XNULinux) AppLog(ctx context.Context, d Device, bundleID string, lines int, follow bool, w io.Writer) error {
	if err := validBundleID(bundleID); err != nil {
		return err
	}
	// the process name is the app's executable: read it from the installed app's Info.plist
	exe, err := x.must(ctx, fmt.Sprintf(`p=$(xcrun simctl get_app_container %s %s app) && /usr/libexec/PlistBuddy -c 'Print :CFBundleExecutable' "$p/Info.plist"`,
		shellQuote(d.ID), shellQuote(bundleID)))
	if err != nil {
		return err
	}
	pred := shellQuote(fmt.Sprintf(`process == "%s"`, strings.TrimSpace(exe)))
	cmd := fmt.Sprintf("xcrun simctl spawn %s log show --last 1h --style compact --predicate %s | tail -n %d", shellQuote(d.ID), pred, lines)
	if follow {
		cmd = fmt.Sprintf("xcrun simctl spawn %s log stream --style compact --predicate %s", shellQuote(d.ID), pred)
	}
	_, _, err = x.run(ctx, cmd, nil, w)
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// jsonPart cuts the JSON object out of output that may carry noise lines (Metal clients in the hosted macOS print some).
func jsonPart(s string) string {
	i, j := strings.Index(s, "{"), strings.LastIndex(s, "}")
	if i < 0 || j < i {
		return s
	}
	return s[i : j+1]
}

var (
	_ AppManager   = (*XNULinux)(nil)
	_ DeviceLister = (*XNULinux)(nil)
	_ AppLogger    = (*XNULinux)(nil)
)

func (x *XNULinux) Models(ctx context.Context) ([]string, error) {
	out, err := x.must(ctx, "xcrun simctl list devicetypes -j")
	if err != nil {
		return nil, err
	}
	var r struct {
		DeviceTypes []struct {
			Name          string `json:"name"`
			ProductFamily string `json:"productFamily"`
		} `json:"devicetypes"`
	}
	if err := json.Unmarshal([]byte(jsonPart(out)), &r); err != nil {
		return nil, err
	}
	var ms []string
	for _, d := range r.DeviceTypes {
		if d.ProductFamily == "iPhone" || d.ProductFamily == "iPad" {
			ms = append(ms, d.Name)
		}
	}
	return ms, nil
}

func (x *XNULinux) StartDevice(ctx context.Context, id string) error {
	if !udidRe.MatchString(id) {
		return fmt.Errorf("device %q is not a UDID", id)
	}
	return x.Boot(ctx, Device{ID: id})
}

func (x *XNULinux) StopDevice(ctx context.Context, id string) error {
	if !udidRe.MatchString(id) {
		return fmt.Errorf("device %q is not a UDID", id)
	}
	_, err := x.must(ctx, "xcrun simctl shutdown "+shellQuote(id))
	return err
}

// Toolchain: the hosted macOS's Xcode, runtimes, CPUs and memory.
func (x *XNULinux) Toolchain(ctx context.Context) (ToolchainInfo, error) {
	if x.VMApple != nil {
		// the guest's own checks come first, and are shown also while it is stopped
		checks := x.vmappleChecks(ctx)
		ti, err := x.hostedToolchain(ctx)
		if err != nil {
			ti = ToolchainInfo{Runtimes: []Runtime{}, XcodeSource: "the Xcode installed in the hosted macOS"}
			checks = append(checks, Check{Name: "Hosted macOS Xcode", Status: "check", Detail: "macOS does not answer over SSH: " + truncate(err.Error(), 300)})
		}
		ti.Checks = append(checks, ti.Checks...)
		return ti, nil
	}
	return x.hostedToolchain(ctx)
}

func (x *XNULinux) hostedToolchain(ctx context.Context) (ToolchainInfo, error) {
	out, err := x.must(ctx, `echo "macOS $(sw_vers -productVersion) ($(sw_vers -buildVersion))"; xcodebuild -version | tr '\n' ' '; echo; sysctl -n hw.ncpu hw.memsize; `+
		`vm_stat | awk '/page size/{ps=$8} /Pages free/{f=$3} /Pages inactive/{i=$3} END{gsub(/\./,"",f); gsub(/\./,"",i); print (f+i)*ps/1048576}'; xcrun simctl list runtimes -j`)
	if err != nil {
		return ToolchainInfo{}, err
	}
	return parseXNUToolchain(out)
}

func parseXNUToolchain(out string) (ToolchainInfo, error) {
	ti := ToolchainInfo{Runtimes: []Runtime{}, XcodeSource: "the Xcode installed in the hosted macOS"}
	head, rest, _ := strings.Cut(out, "{")
	l := strings.Split(strings.TrimSpace(head), "\n")
	if len(l) < 5 {
		return ti, fmt.Errorf("unexpected answer from the hosted macOS: %s", truncate(out, 200))
	}
	ti.Host.OS, ti.Xcode = strings.TrimSpace(l[0]), strings.TrimSpace(l[1])
	ti.SDKReady = strings.HasPrefix(ti.Xcode, "Xcode ")
	ti.Version = ti.Host.OS
	fmt.Sscan(l[2], &ti.Host.CPUs)
	var mem float64
	fmt.Sscan(l[3], &mem)
	ti.Host.MemoryMB = mem / 1048576
	fmt.Sscan(l[4], &ti.Host.FreeMB)
	var rt struct {
		Runtimes []struct {
			Name         string `json:"name"`
			BuildVersion string `json:"buildversion"`
			IsAvailable  bool   `json:"isAvailable"`
		} `json:"runtimes"`
	}
	if err := json.Unmarshal([]byte(jsonPart("{"+rest)), &rt); err != nil {
		return ti, err
	}
	for _, r := range rt.Runtimes {
		note := ""
		if !r.IsAvailable {
			note = "not available"
		}
		ti.Runtimes = append(ti.Runtimes, Runtime{Name: r.Name, Build: r.BuildVersion, Note: note})
	}
	return ti, nil
}

var (
	_ Catalog       = (*XNULinux)(nil)
	_ DeviceControl = (*XNULinux)(nil)
	_ Toolchain     = (*XNULinux)(nil)
)

func (x *XNULinux) AppFingerprint(ctx context.Context, app string) (string, error) {
	out, err := x.must(ctx, fingerprintCmd(app))
	return strings.TrimSpace(out), err
}

var _ Fingerprinter = (*XNULinux)(nil)
