package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
)

type cuttlefishVM struct{ a *Android }

func (v cuttlefishVM) list(ctx context.Context) ([]androidVMGroup, error) {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	out, err := v.a.output(ctx, "cvd fleet", v.a.fleetCommand())
	if err != nil {
		return nil, err
	}
	var fleet struct {
		Groups []androidVMGroup `json:"groups"`
	}
	if err := json.Unmarshal([]byte(out), &fleet); err != nil {
		return nil, fmt.Errorf("android cvd fleet JSON: %w", err)
	}
	if fleet.Groups == nil {
		return nil, errors.New("android cvd fleet returned no groups array")
	}
	for _, g := range fleet.Groups {
		if g.Name == "" || len(g.Instances) == 0 {
			return nil, errors.New("android cvd fleet returned an invalid group")
		}
	}
	return fleet.Groups, nil
}

func (v cuttlefishVM) image(ctx context.Context) error {
	if _, err := v.a.output(ctx, "image check", v.a.imageProbe()); err != nil {
		return fmt.Errorf("Android image missing or inaccessible in %s; run graftdeck android-image fetch: %w", v.a.cfg.ImageDir, err)
	}
	return nil
}

func (v cuttlefishVM) create(ctx context.Context, group, model string, num int) error {
	_, err := v.a.output(ctx, "cvd create", v.a.cvdCreate(group, model, num))
	return err
}

func (v cuttlefishVM) start(ctx context.Context, group, model string, _ androidVMInstance) error {
	_, err := v.a.output(ctx, "cvd start", v.a.cvdStart(group, model))
	return err
}

func (cuttlefishVM) bootFailure(string) error { return nil }

func (v cuttlefishVM) stop(ctx context.Context, group string, inst androidVMInstance) error {
	a := v.a
	switch strings.ToLower(inst.Status) {
	case "stopped", "boot failed", "prepare failed", "cancelled":
		// CVD stop requires an active instance.
	default:
		// an unreachable device (its launcher gone, e.g. killed with the service that started it) takes cvd stop
		// longer than 25 s to give up on and clean up (a Windows 11 test PC, 12 Dec 2026), so it gets most of the budget
		limit := 25 * time.Second
		if strings.EqualFold(inst.Status, "unreachable") {
			limit = 90 * time.Second
		}
		stopCtx, stop := context.WithTimeout(ctx, limit)
		_, err := a.output(stopCtx, "cvd stop", a.groupCommand(group, "stop"))
		stop()
		if err != nil {
			return err
		}
	}
	return nil
}

func (v cuttlefishVM) remove(ctx context.Context, group string, listed bool) error {
	if !listed {
		return nil
	}
	_, err := v.a.output(ctx, "cvd remove", v.a.groupCommand(group, "remove"))
	return err
}

func (v cuttlefishVM) reservePorts(used map[int]bool, port int) {
	if port > 0 {
		// Cuttlefish reports its native port even when ADB is reached through a forwarded port.
		used[port-config.DefaultAndroidADBPort+1] = true
		used[port-v.a.cfg.ADBPortBase+1] = true
	}
}

func (v cuttlefishVM) serial(inst androidVMInstance) (string, error) {
	a := v.a
	num := inst.number()
	if num <= 0 || num > 65536-a.cfg.ADBPortBase {
		return "", errors.New("invalid Android instance number in cvd fleet")
	}
	return net.JoinHostPort(a.cfg.ADBHost, strconv.Itoa(a.cfg.ADBPortBase+num-1)), nil
}

func (v cuttlefishVM) connect(ctx context.Context, _, serial string) error {
	_, err := v.a.output(ctx, "adb connect", v.a.connect(serial))
	return err
}

func (v cuttlefishVM) verifyTransport(ctx context.Context, group, serial, transport string) error {
	guest, err := v.a.output(ctx, "ADB guest serial", v.a.serialProperty(transport))
	if err != nil {
		return err
	}
	if guest != group {
		return fmt.Errorf("ADB endpoint %s does not belong to Android session device %s", serial, group)
	}
	return nil
}

func (a *Android) cvdArgs(args ...string) string {
	return androidWords(append(append([]string{}, a.cfg.CVD...), args...)...)
}

func (a *Android) groupCommand(group, action string, args ...string) string {
	return a.cvdArgs(append([]string{"--group_name=" + group, action}, args...)...)
}

func (a *Android) cvdCreate(group, model string, num int) string {
	return "image=" + a.imagePath() + " && " +
		"exec " + a.cvdArgs("--group_name="+group, "--instance_name="+androidModelID(model)+"n"+strconv.Itoa(num),
		"create", "--nostart", "--num_instances=1", "--base_instance_num="+strconv.Itoa(num)) +
		` --host_path="$image" --product_path="$image"`
}

func (a *Android) cvdStart(group, model string) string { return a.cvdLaunch(group, model, group, "") }

// cvdLaunch starts a group in the systemd scope graftdeck-android-<unit>; extra is appended to cvd's arguments as shell
// words.
func (a *Android) cvdLaunch(group, model, unit, extra string) string {
	args := []string{"--daemon=true", fmt.Sprintf("--cpus=%d", a.cfg.CPUs), fmt.Sprintf("--memory_mb=%d", a.cfg.MemoryMB),
		"--serial_number=" + group, "--start_webrtc=false", "--report_anonymous_usage_stats=n"}
	if display := a.cfg.Models[model]; display != "" {
		args = append(args, "--display0="+display)
	}
	// The device's processes stay in the cgroup of whatever starts them: under Graftdeck's own service a restart of
	// the service killed the device (a Windows 11 test PC, 12 Dec 2026: crosvm gone, cvd fleet "Unreachable"). With a user
	// systemd, the start runs in a scope of its own instead, as x86sim's devices do.
	line := `scope=; `
	if a.cfg.SystemdScope == "auto" {
		line += `if command -v systemd-run >/dev/null 2>&1 && systemctl --user show-environment >/dev/null 2>&1; then ` +
			`scope="systemd-run --user --scope --quiet --collect --unit=graftdeck-android-` + unit + `"; fi; `
	}
	switch a.cfg.CrosvmSandbox {
	case "off":
		args = append(args, "--enable_sandbox=false")
	case "auto":
		// crosvm's minijail cannot bind-mount /usr/lib in WSL2 ("cannot mount '/usr/lib' as '/var/empty/usr/lib' with
		// flags 0x1001: Invalid argument", then VIRTUAL_DEVICE_BOOT_FAILED; a Windows 11 test PC, 12 Dec 2026); elsewhere it stays on
		line += `case "$(uname -r)" in *[Mm]icrosoft*|*WSL*) set -- --enable_sandbox=false;; *) set --;; esac; `
		return line + `exec $scope ` + a.groupCommand(group, "start", args...) + extra + ` "$@"`
	}
	return line + `exec $scope ` + a.groupCommand(group, "start", args...) + extra
}

func (a *Android) fleetCommand() string { return "exec " + a.cvdArgs("fleet") }
