package backend

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// HostedOS is a backend that runs a whole operating system the operator may want to see and check: xnulinux runs a
// real macOS as a module of its Linux host. Its status comes from the Linux host (module, configuration, service),
// its screen from the framebuffer the module dumps (fb_dump), drawn by xnulinux's own fb2png.py.
type HostedOS interface {
	HostedStatus(ctx context.Context) (HostedStatus, error)
	// HostedScreen writes a PNG of the hosted system's screen.
	HostedScreen(ctx context.Context, w io.Writer) error
	// HostedLog is the last lines of the host kernel's log about the hosted system (xnu.ko and its service).
	HostedLog(ctx context.Context, lines int) (string, error)
}

type HostedStatus struct {
	LinuxHost     string            `json:"linux_host"`
	LinuxUp       string            `json:"linux_uptime,omitempty"`
	LinuxMemMB    float64           `json:"linux_mem_total_mb,omitempty"`
	LinuxFreeMB   float64           `json:"linux_mem_available_mb,omitempty"`
	ModuleLoaded  bool              `json:"module_loaded"`
	Service       string            `json:"service,omitempty"` // the systemd unit's state ("" when there is none)
	Params        map[string]string `json:"params"`            // xnu.ko parameters that matter (cpus, ram_mb, fb_*)
	Config        map[string]string `json:"config"`            // /etc/xnulinux.conf
	GuestReach    bool              `json:"guest_reachable"`
	GuestOS       string            `json:"guest_os,omitempty"`
	GuestUptime   string            `json:"guest_uptime,omitempty"`
	ScreenSize    string            `json:"screen,omitempty"`
	ScreenUpdated *time.Time        `json:"screen_updated,omitempty"`
	Notes         []string          `json:"notes,omitempty"`
}

// linuxHost runs a command on the Linux host that carries the hosted macOS (its ssh target: LinuxHost, else Jump).
func (x *XNULinux) linuxHost(ctx context.Context, cmd string, w io.Writer) (string, error) {
	target := x.LinuxHost
	if target == "" {
		target = x.Jump
	}
	if target == "" {
		return "", ErrUnsupported{Backend: "xnulinux", Op: "reach the Linux host", Why: "backend.xnulinux.linux_host (or jump) is not set"}
	}
	args := append(append([]string{}, x.SSHOpts...), "-o", "BatchMode=yes", "-o", "ConnectTimeout=15", target, cmd)
	c := exec.CommandContext(ctx, x.SSHBin, args...)
	c.WaitDelay = 10 * time.Second
	var out, errb bytes.Buffer
	if w != nil {
		c.Stdout = w
	} else {
		c.Stdout = &out
	}
	c.Stderr = &errb
	err := c.Run()
	if err != nil {
		return out.String(), fmt.Errorf("linux host %s: %v: %s", target, err, truncate(strings.TrimSpace(errb.String()), 300))
	}
	return out.String(), nil
}

func (x *XNULinux) HostedStatus(ctx context.Context) (HostedStatus, error) {
	if x.VMApple != nil {
		return x.vmappleHostedStatus(ctx)
	}
	st := HostedStatus{LinuxHost: x.LinuxHost, Params: map[string]string{}, Config: map[string]string{}}
	if st.LinuxHost == "" {
		st.LinuxHost = x.Jump
	}
	p := "/sys/module/xnu/parameters"
	svc := "echo"
	if x.Service != "" {
		svc = "systemctl is-active " + shellQuote(x.Service)
	}
	cmd := fmt.Sprintf(`echo "uptime=$(uptime -p)"; awk '/MemTotal|MemAvailable/{print $1"="$2}' /proc/meminfo; `+
		`lsmod | grep -qw '^xnu' && echo module=1 || echo module=0; echo "service=$(%s 2>/dev/null)"; `+
		`for k in cpus ram_mb fb_width fb_height fb_dump fb_dump_ms mode gpu_model; do [ -r %s/$k ] && echo "param.$k=$(cat %s/$k)"; done; `+
		`f=$(cat %s/fb_dump 2>/dev/null); [ -n "$f" ] && [ -e "$f" ] && echo "fbtime=$(stat -c %%Y "$f")"; `+
		`grep -v '^[[:space:]]*#' %s 2>/dev/null | grep '=' | sed 's/^/conf./'`, svc, p, p, p, shellQuote(x.ConfFile))
	out, err := x.linuxHost(ctx, cmd, nil)
	if err != nil {
		return st, err
	}
	parseHostedStatus(out, &st)
	// the hosted macOS itself
	gctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if g, err := x.must(gctx, `echo "macOS $(sw_vers -productVersion) ($(sw_vers -buildVersion))"; uptime`); err == nil {
		l := strings.SplitN(strings.TrimSpace(g), "\n", 2)
		st.GuestReach, st.GuestOS = true, l[0]
		if len(l) > 1 {
			st.GuestUptime = strings.TrimSpace(l[1])
		}
	} else {
		st.Notes = append(st.Notes, "the hosted macOS does not answer over SSH: "+truncate(err.Error(), 200))
	}
	if !st.ModuleLoaded {
		st.Notes = append(st.Notes, "the xnu module is not loaded on the Linux host: the hosted macOS is not running")
	}
	return st, nil
}

func parseHostedStatus(out string, st *HostedStatus) {
	for _, l := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(l), "=")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch {
		case k == "uptime":
			st.LinuxUp = v
		case k == "MemTotal:":
			n, _ := strconv.ParseFloat(v, 64)
			st.LinuxMemMB = n / 1024
		case k == "MemAvailable:":
			n, _ := strconv.ParseFloat(v, 64)
			st.LinuxFreeMB = n / 1024
		case k == "module":
			st.ModuleLoaded = v == "1"
		case k == "service":
			st.Service = v
		case k == "fbtime":
			if n, err := strconv.ParseInt(v, 10, 64); err == nil {
				t := time.Unix(n, 0).UTC()
				st.ScreenUpdated = &t
			}
		case strings.HasPrefix(k, "param."):
			st.Params[strings.TrimPrefix(k, "param.")] = v
		case strings.HasPrefix(k, "conf."):
			st.Config[strings.TrimPrefix(k, "conf.")] = strings.Trim(v, `"'`)
		}
	}
	if w, h := st.Params["fb_width"], st.Params["fb_height"]; w != "" && h != "" && w != "0" {
		st.ScreenSize = w + "x" + h
	}
}

// HostedScreen draws the module's framebuffer dump with xnulinux's fb2png.py on the Linux host and streams the PNG.
func (x *XNULinux) HostedScreen(ctx context.Context, w io.Writer) error {
	if x.VMApple != nil {
		return x.vmappleScreen(ctx, w)
	}
	if x.ToolsDir == "" {
		return ErrUnsupported{Backend: "xnulinux", Op: "show the hosted screen", Why: "backend.xnulinux.tools_dir is not set"}
	}
	p := "/sys/module/xnu/parameters"
	cmd := fmt.Sprintf(`f=$(cat %s/fb_dump) && W=$(cat %s/fb_width) && H=$(cat %s/fb_height) && [ -n "$f" ] && [ "$W" != 0 ] || { echo "no framebuffer dump (xnu.ko fb_dump, fb_width)" >&2; exit 3; }; `+
		`o=$(mktemp /tmp/graftdeck-fb.XXXXXX.png) && python3 %s "$f" "$W" "$H" "$o" && cat "$o"; rc=$?; rm -f "$o"; exit $rc`, p, p, p, shellQuote(x.ToolsDir+"/fb2png.py"))
	var buf bytes.Buffer
	if _, err := x.linuxHost(ctx, cmd, &buf); err != nil {
		return err
	}
	if !bytes.HasPrefix(buf.Bytes(), []byte("\x89PNG")) {
		return errors.New("fb2png did not produce a PNG")
	}
	_, err := w.Write(buf.Bytes())
	return err
}

var _ HostedOS = (*XNULinux)(nil)

// Extras: the hosted macOS (status from the Linux host and from macOS itself).
func (x *XNULinux) Extras(ctx context.Context) (map[string]any, error) {
	st, err := x.HostedStatus(ctx)
	out := map[string]any{"hosted": st}
	if err != nil {
		out["errors"] = []string{err.Error()}
	}
	return out, nil
}

var _ Extras = (*XNULinux)(nil)

// HostedLog reads the Linux host's kernel log lines of the hosted system (xnu.ko writes the hosted kernel's console
// there) and, when the service runs under systemd, its journal.
func (x *XNULinux) HostedLog(ctx context.Context, lines int) (string, error) {
	if lines <= 0 || lines > 2000 {
		lines = 200
	}
	if x.VMApple != nil {
		return x.vmappleLog(ctx, lines)
	}
	svc := ""
	if x.Service != "" {
		svc = fmt.Sprintf(`; echo "--- journal of %[1]s ---"; journalctl -u %[1]s -n %[2]d --no-pager 2>&1 | tail -n %[2]d`, shellQuote(x.Service), lines)
	}
	cmd := fmt.Sprintf(`(sudo -n dmesg --ctime 2>/dev/null || dmesg 2>&1) | grep -i -E 'xnu|fki|darwin' | tail -n %d%s`, lines, svc)
	return x.linuxHost(ctx, cmd, nil)
}
