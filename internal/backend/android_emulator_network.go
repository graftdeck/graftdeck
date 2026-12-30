package backend

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// emulatorResolvConf is where the host's DNS servers are looked up, in this order.
var emulatorResolvConf = []string{"/etc/resolv.conf", "/run/systemd/resolve/resolv.conf"}

func (v emulatorVM) launchArgs(ctx context.Context, group string, port int, resolvPaths ...string) ([]string, error) {
	e := v.a.cfg.Emulator
	// Every session owns a writable AVD. Cold boots avoid loading or saving snapshots, and
	// -wipe-data initializes its private data image even if this reservation previously failed to boot.
	args := []string{v.emulatorPath(), "-avd", group, "-no-window", "-no-audio", "-no-boot-anim",
		"-no-snapshot", "-wipe-data", "-gpu", e.GPU, "-port", strconv.Itoa(port)}
	args = append(args, e.ExtraArgs...)
	if !e.IsolateHostLoopback {
		return args, nil
	}
	pasta, err := exec.LookPath("pasta")
	if err != nil {
		return nil, errors.New("Android Emulator loopback isolation requires pasta (install the passt package)")
	}
	dns := emulatorNameservers(resolvPaths...)
	if len(dns) == 0 {
		return nil, errors.New("Android Emulator loopback isolation requires a non-loopback DNS resolver in /etc/resolv.conf or /run/systemd/resolve/resolv.conf")
	}
	probe, cancel := context.WithTimeout(ctx, v.a.probeTimeout())
	defer cancel()
	help, err := v.a.output(probe, "check pasta options", "exec "+androidWords(pasta, "--help")+" 2>&1")
	options := strings.Fields(help)
	supported := slices.Contains(options, "--config-net") && slices.Contains(options, "--no-map-gw")
	var exit *exec.ExitError
	// Older pasta versions print usage and exit 1 even for an explicit --help.
	if err != nil && !(supported && errors.As(err, &exit) && exit.ExitCode() == 1) {
		return nil, err
	}
	if !supported {
		return nil, errors.New("pasta help is missing --config-net or --no-map-gw")
	}
	// Host connections enter the private namespace through only the console and ADB ports.
	// Disable automatic forwards in both directions and the outbound gateway-to-loopback mapping.
	wrapped := []string{pasta, "--foreground", "--stderr", "--config-net", "--no-map-gw",
		"--dns", "none", "-t", fmt.Sprintf("127.0.0.1/%d", port), "-t", fmt.Sprintf("127.0.0.1/%d", port+1),
		"-u", "none", "-T", "none", "-U", "none"}
	if slices.Contains(options, "--host-lo-to-ns-lo") {
		// Older pasta versions (including Ubuntu 24.04) forward loopback to loopback by default.
		wrapped = append(wrapped, "--host-lo-to-ns-lo")
	}
	// The Emulator and its netsimd (the virtual radios) find each other through netsim.ini in XDG_RUNTIME_DIR. Each
	// device gets a folder of its own, so none reuses the shared host daemon or another device's. NETSIM_INSTANCE did
	// not do that: only netsimd reads it. The Emulator looked for netsim.ini, found nothing ("Unable to connect to
	// packet streamer, no bluetooth emulation available"), netsimd ended after 15 s without a device, and Android's
	// Bluetooth crashed two or three times in every boot, at times with "Bluetooth keeps stopping" over the app
	// (Emulator 37.3.10, Android 15, the Windows test PC, 30 Dec 2026). Wi-Fi stays on the Emulator's own network, as
	// it was while netsimd could not be reached: that one uses -dns-server and the isolation above.
	home, err := v.home()
	if err != nil {
		return nil, err
	}
	wrapped = append(wrapped, "--", "env", "XDG_RUNTIME_DIR="+emulatorRuntimeDir(home, group))
	// Inside the namespace the Emulator finds no ADB server and starts its own on the namespace's 127.0.0.1:5037,
	// which a guest app then reaches at 10.0.2.2:5037 and uses to get a shell on its own device (a Windows 11 test PC,
	// 15 Dec 2026: adb fork-server children of qemu in each device's namespace). Give it an adb that never starts one;
	// Graftdeck registers the device with the host's server itself.
	return append(append(wrapped, args...), "-feature", "-WiFiPacketStream", "-dns-server", strings.Join(dns, ","), "-adb-path", "/bin/false"), nil
}

// emulatorRuntimeDir is an isolated Emulator's XDG_RUNTIME_DIR; it goes with the device's control folder.
func emulatorRuntimeDir(home, group string) string {
	return filepath.Join(emulatorControl(home, group), "run")
}

// An isolated emulator cannot use a host loopback resolver. Ubuntu's resolved
// exposes the upstream addresses separately when resolv.conf points to its stub.
func emulatorNameservers(paths ...string) []string {
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var dns []string
		for line := range strings.Lines(string(data)) {
			fields := strings.Fields(line)
			if len(fields) < 2 || fields[0] != "nameserver" {
				continue
			}
			addr, err := netip.ParseAddr(fields[1])
			addr = addr.Unmap()
			if err == nil && addr.IsGlobalUnicast() && !slices.Contains(dns, addr.String()) {
				dns = append(dns, addr.String())
				if len(dns) == 4 { // Emulator -dns-server accepts at most four addresses.
					break
				}
			}
		}
		if len(dns) > 0 {
			return dns
		}
	}
	return nil
}

func (v emulatorVM) connect(ctx context.Context, group, serial string) error {
	home, err := v.home()
	if err != nil {
		return err
	}
	r, err := readReservation(emulatorControl(home, group))
	if err != nil {
		return err
	}
	if !r.IsolatedLoopback {
		// A non-isolated Emulator notifies the host ADB server itself.
		return nil
	}
	if r.Group != group || serial != emulatorSerial(r.Port) {
		return errors.New("Android Emulator ADB endpoint changed before registration")
	}
	// The host server must initiate the connection, including above ADB's auto-scan range.
	// Use the same notification the emulator would send to keep its emulator-N identity.
	port := os.Getenv("ANDROID_ADB_SERVER_PORT")
	if port == "" {
		port = "5037"
	}
	ctx, cancel := context.WithTimeout(ctx, v.a.probeTimeout())
	defer cancel()
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort("localhost", port))
	if err != nil {
		return fmt.Errorf("connect to local ADB server for Android Emulator: %w", err)
	}
	deadline, _ := ctx.Deadline()
	err = conn.SetWriteDeadline(deadline)
	if err == nil {
		err = notifyADBEmulator(conn, r.Port)
	}
	_ = conn.Close()
	if err != nil {
		return err
	}
	return v.awaitRegisteredTransport(ctx, group, serial)
}

func (v emulatorVM) awaitRegisteredTransport(ctx context.Context, group, serial string) error {
	tick := time.NewTicker(min(v.a.bootPoll(), 100*time.Millisecond))
	defer tick.Stop()
	for {
		_, err := v.a.deviceTransport(ctx, group, serial)
		if !errors.Is(err, errADBOffline) {
			return err
		}
		select {
		case <-ctx.Done():
			return errors.Join(ctx.Err(), err)
		case <-tick.C:
		}
	}
}

func notifyADBEmulator(w io.Writer, consolePort int) error {
	request := "host:emulator:" + strconv.Itoa(consolePort+1)
	if _, err := fmt.Fprintf(w, "%04x%s", len(request), request); err != nil {
		return fmt.Errorf("notify local ADB server of Android Emulator: %w", err)
	}
	// This ADB service has no response. The caller checks for the device transport.
	return nil
}
