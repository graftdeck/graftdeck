package backend

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAndroidEmulatorIsolatedLaunchArgs(t *testing.T) {
	a, root := androidEmulatorFixture(t)
	a.cfg.Emulator.ExtraArgs = []string{"-feature", "-Vulkan"}
	a.cfg.Shell[0] = "/bin/sh"
	v := emulatorVM{a}
	emulator := []string{v.emulatorPath(), "-avd", "owned-avd", "-no-window", "-no-audio", "-no-boot-anim",
		"-no-snapshot", "-wipe-data", "-gpu", "lavapipe", "-port", "5682", "-feature", "-Vulkan"}
	bin := filepath.Join(root, "bin ' host")
	pasta := filepath.Join(bin, "pasta")
	stub, upstream := filepath.Join(root, "stub.conf"), filepath.Join(root, "upstream.conf")
	writeAndroidFile(t, stub, []byte("nameserver 127.0.0.53\nnameserver ::1\nnameserver ::ffff:127.0.0.3\n"), 0o600)
	writeAndroidFile(t, upstream, []byte("nameserver 10.255.255.254\nnameserver 10.255.255.254\nnameserver 2001:db8::53\n"), 0o600)
	t.Setenv("PATH", bin)
	a.cfg.Emulator.IsolateHostLoopback = true
	if args, err := v.launchArgs(t.Context(), "owned-avd", 5682); len(args) != 0 || err == nil || !strings.Contains(err.Error(), "passt") {
		t.Fatalf("isolated launch without pasta = %q, %v", args, err)
	}

	for _, test := range []struct{ name, option, exitCode string }{{"legacy usage", "", "1"}, {"explicit loopback forwarding", "--host-lo-to-ns-lo", "0"}} {
		t.Run(test.name, func(t *testing.T) {
			writeAndroidFile(t, pasta, []byte("#!/bin/sh\nprintf '%s\\n' --config-net --no-map-gw '   "+test.option+"  example help' >&2\nexit "+test.exitCode+"\n"), 0o700)
			want := []string{pasta, "--foreground", "--stderr", "--config-net", "--no-map-gw", "--dns", "none",
				"-t", "127.0.0.1/5682", "-t", "127.0.0.1/5683", "-u", "none", "-T", "none", "-U", "none"}
			if test.option != "" {
				want = append(want, test.option)
			}
			want = append(append(append(want, "--", "env", "NETSIM_INSTANCE=5682"), emulator...), "-dns-server", "10.255.255.254,2001:db8::53", "-adb-path", "/bin/false")
			if args, err := v.launchArgs(t.Context(), "owned-avd", 5682, stub, upstream); err != nil || !slices.Equal(args, want) {
				t.Fatalf("isolated launch = %q, %v\nwant %q", args, err, want)
			}
		})
	}
	if args, err := v.launchArgs(t.Context(), "owned-avd", 5682, stub); len(args) != 0 || err == nil || !strings.Contains(err.Error(), "non-loopback DNS") {
		t.Fatalf("isolated launch with only loopback DNS = %q, %v", args, err)
	}
	if err := os.Remove(pasta); err != nil {
		t.Fatal(err)
	}
	a.cfg.Emulator.IsolateHostLoopback = false
	if args, err := v.launchArgs(t.Context(), "owned-avd", 5682); err != nil || !slices.Equal(args, emulator) {
		t.Fatalf("legacy launch = %q, %v\nwant %q", args, err, emulator)
	}
}

func TestAndroidEmulatorNotifiesADBWithItsEmulatorPort(t *testing.T) {
	var wire bytes.Buffer
	if err := notifyADBEmulator(&wire, 5682); err != nil || wire.String() != "0012host:emulator:5683" {
		t.Fatalf("ADB notification = %q, %v", wire.String(), err)
	}
}

func TestAndroidEmulatorAwaitsVerifiedRegistration(t *testing.T) {
	a, root := androidEmulatorFixture(t)
	v := emulatorVM{a}
	home, err := v.home()
	if err != nil {
		t.Fatal(err)
	}
	const group, serial = "owned-avd", "emulator-5682"
	path := filepath.Join(root, "emu-5682")
	writeAndroidFile(t, path, []byte(emulatorAVD(home, group)), 0600)
	writeAndroidFile(t, filepath.Join(root, "emu-register-next-5682"), nil, 0600)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := v.awaitRegisteredTransport(ctx, group, serial); err != nil {
		t.Fatalf("awaiting offline-to-online registration: %v", err)
	}
	calls := androidCallLines(t, root)
	if got := strings.Join(calls, "\n"); !strings.Contains(got, "adb devices -l\nadb devices -l\nadb -s emulator-5682 emu avd path") {
		t.Fatalf("did not verify registered transport after polling: %q", calls)
	}
	writeAndroidFile(t, path, []byte(emulatorAVD(home, "different-avd")), 0600)
	if err := v.awaitRegisteredTransport(ctx, group, serial); err == nil || !strings.Contains(err.Error(), "does not belong") {
		t.Fatalf("allowed a different AVD to take the transport: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	offline, stop := context.WithTimeout(t.Context(), 250*time.Millisecond)
	defer stop()
	if err := v.awaitRegisteredTransport(offline, group, serial); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("offline registration error: %v", err)
	}
}

func TestAndroidEmulatorPoolRejectsLegacySpareWhenIsolationIsEnabled(t *testing.T) {
	a, _ := androidEmulatorFixture(t)
	a.cfg.Pool.Size = 1
	a.cfg.Pool.MeminfoPath = filepath.Join(t.TempDir(), "meminfo")
	setAndroidMemAvailable(t, a, 10000000)
	checkAndroidPool(t, a)
	groups, err := a.fleet(t.Context())
	if err != nil || len(groups) != 1 {
		t.Fatalf("legacy spare fleet = %+v, %v", groups, err)
	}
	defer func() {
		if err := a.Release(t.Context(), Device{ID: groups[0].Name}); err != nil {
			t.Error(err)
		}
	}()
	spares, err := a.readSpareRecords()
	if err != nil || !spares[groups[0].Name].Ready {
		t.Fatalf("legacy spare records = %+v, %v", spares, err)
	}
	a.cfg.Emulator.IsolateHostLoopback = true
	d, err := a.takeSpare(t.Context(), groups, spares, a.group("new-session"), a.cfg.PoolModel())
	if err != nil || d.ID != "" || spares[groups[0].Name].Session != "" {
		t.Fatalf("leased a legacy spare after enabling isolation: %+v, %v", d, err)
	}
}
