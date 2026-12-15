package backend

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
)

func androidEmulatorFixture(t *testing.T) (*Android, string) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("FAKE_ANDROID_ROOT", root)
	sdk := filepath.Join(root, "sdk ' local")
	cfg := config.Default().Backend.Android
	cfg.Capacity = "fixed"
	cfg.Engine = config.AndroidEmulatorEngine
	cfg.Workspace = filepath.Join(root, "workspace")
	cfg.Emulator.SDKRoot = sdk
	cfg.Emulator.IsolateHostLoopback = false // existing fake ADB and Emulator use no host sockets
	cfg.Emulator.BootTimeout = "4s"
	cfg.Emulator.BootPoll = "25ms"
	cfg.Emulator.StopGrace = "200ms"
	cfg.Emulator.ProbeTimeout = "1s"
	cfg.Scrcpy.Enabled = "off"
	cfg.SystemdScope = "off"
	source, err := os.ReadFile("testdata/android/emulator.sh")
	if err != nil {
		t.Fatal(err)
	}
	writeAndroidFile(t, filepath.Join(sdk, "emulator", "emulator"), source, 0o700)
	adb, err := filepath.Abs("testdata/android/adb.sh")
	if err != nil {
		t.Fatal(err)
	}
	writeAndroidFile(t, filepath.Join(sdk, "platform-tools", "adb"),
		[]byte("#!/bin/sh\nexec sh "+shellQuote(adb)+" "+shellQuote(root)+" \"$@\"\n"), 0o700)
	a := NewAndroid(cfg, filepath.Join(root, "state"), true, 0)
	image := emulatorTestImageDir(a)
	for _, file := range []string{"userdata.img", "system.img", "ramdisk.img", "kernel-ranchu"} {
		writeAndroidFile(t, filepath.Join(image, file), []byte("fake disk"), 0o600)
	}
	writeAndroidFile(t, filepath.Join(image, "source.properties"),
		[]byte("SystemImage.Abi=x86_64\nAndroidVersion.ApiLevel=36\nSystemImage.TagId=google_apis_playstore\nSystemImage.TagDisplay=Google Play\n"), 0o600)
	return a, root
}

func emulatorTestImageDir(a *Android) string {
	return filepath.Join(a.cfg.Emulator.SDKRoot, strings.ReplaceAll(a.cfg.Emulator.SystemImage, ";", "/"))
}

func emulatorTestRead(t *testing.T, file string) string {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestAndroidEmulatorLifecycleUsesPrivateAVDs(t *testing.T) {
	a, root := androidEmulatorFixture(t)
	a.cfg.InstanceBase, a.cfg.Emulator.ConsolePortBase = 2, 5560
	a.cfg.Emulator.ExtraArgs = []string{"-feature", "-Vulkan"}
	d, err := a.Create(t.Context(), "emulator-one", Target{Device: "Tablet"})
	if err != nil || d.Runtime != a.cfg.Emulator.SystemImage || d.State != "stopped" {
		t.Fatalf("Create = %+v, %v", d, err)
	}
	home, err := filepath.EvalSymlinks(filepath.Join(a.state, "avd"))
	if err != nil {
		t.Fatal(err)
	}
	avd := filepath.Join(home, d.ID+".avd")
	ini := emulatorTestRead(t, filepath.Join(home, d.ID+".ini"))
	if want := "avd.ini.encoding=UTF-8\npath=" + avd + "\ntarget=android-36\n"; ini != want {
		t.Fatalf("AVD registration = %q, want %q", ini, want)
	}
	avdConfig := emulatorTestRead(t, filepath.Join(avd, "config.ini"))
	for _, line := range []string{"abi.type=x86_64", "hw.cpu.arch=x86_64", "hw.cpu.ncore=2", "hw.ramSize=4096",
		"hw.device.name=pixel_tablet", "hw.lcd.density=240", "hw.sdCard=no", "skin.name=1600x1000",
		"image.sysdir.1=system-images/android-36/google_apis_playstore/x86_64/", "PlayStore.enabled=true"} {
		if !strings.Contains("\n"+avdConfig, "\n"+line+"\n") {
			t.Errorf("AVD config is missing %q", line)
		}
	}
	if err := a.Boot(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	d2 := startFakeAndroid(t, a, "emulator-two", "Phone")
	// A new backend process resolves the reservation from disk before using the shared ADB path.
	reopened := NewAndroid(a.cfg, a.state, a.syncGit, a.inspectBytes)
	apps, err := reopened.ListApps(t.Context(), d)
	if err != nil || len(apps) != 2 {
		t.Fatalf("ListApps after reopening = %+v, %v", apps, err)
	}
	devices, err := reopened.Devices(t.Context())
	if err != nil || len(devices) != 2 || !devices[0].Running || !devices[1].Running {
		t.Fatalf("Devices = %+v, %v", devices, err)
	}
	writeAndroidFile(t, filepath.Join(avd, "userdata-qemu.img"), []byte("tenant data"), 0o600)
	if err := reopened.Release(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{avd, filepath.Join(home, d.ID+".ini"), filepath.Join(root, "emu-5562")} {
		if _, err := os.Stat(f); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s survived release: %v", f, err)
		}
	}
	if err := reopened.Release(t.Context(), d2); err != nil {
		t.Fatal(err)
	}
	if err := reopened.Release(t.Context(), d); err != nil {
		t.Fatalf("retry release: %v", err)
	}
	calls := emulatorTestRead(t, filepath.Join(root, "calls"))
	for _, want := range []string{
		"emulator -avd " + d.ID + " -no-window -no-audio -no-boot-anim -no-snapshot -wipe-data -gpu lavapipe -port 5562 -feature -Vulkan",
		"emulator -avd " + d2.ID + " -no-window -no-audio -no-boot-anim -no-snapshot -wipe-data -gpu lavapipe -port 5564 -feature -Vulkan",
		"adb -s emulator-5562 emu kill", "adb -s emulator-5564 emu kill",
		"adb -t 5562 shell 'getprop' 'sys.boot_completed'",
	} {
		if !strings.Contains(calls, want+"\n") {
			t.Errorf("missing command %q in %s", want, calls)
		}
	}
	for _, unexpected := range []string{"adb connect ", "cvd ", "-read-only", "ro.serialno"} {
		if strings.Contains(calls, unexpected) {
			t.Errorf("unexpected command or argument %q in %s", unexpected, calls)
		}
	}
}

func TestAndroidEmulatorChecksAreManual(t *testing.T) {
	a, root := androidEmulatorFixture(t)
	v := emulatorVM{a}
	if err := os.Rename(v.sdkPath(), filepath.Join(root, "sdk.saved")); err != nil {
		t.Fatal(err)
	}
	writeAndroidFile(t, filepath.Join(root, "bin", "sdkmanager"), []byte("#!/bin/sh\ntouch \"$FAKE_ANDROID_ROOT/sdkmanager-ran\"\n"), 0o700)
	t.Setenv("PATH", filepath.Join(root, "bin")+":"+os.Getenv("PATH"))
	t.Run("packages", func(t *testing.T) {
		info, err := a.Toolchain(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		checks := map[string]Check{}
		for _, check := range info.Checks {
			checks[check.Name] = check
		}
		sdk := "sdkmanager --sdk_root=" + shellQuote(v.sdkPath())
		for name, expected := range map[string]string{
			"SDK root":           "mkdir -p -- " + shellQuote(v.sdkPath()),
			"emulator":           sdk + " --install 'emulator'",
			"platform-tools/adb": sdk + " --install 'platform-tools'",
			"Android image":      sdk + " --install '" + a.runtime() + "'",
		} {
			if got := checks[name]; got.Status != "missing" || got.Fix != expected {
				t.Errorf("%s = %+v, want missing and %q", name, got, expected)
			}
		}
		if got := checks["Android SDK licences"]; got.Status != "check" || got.Fix != sdk+" --licenses" {
			t.Fatalf("licence check = %+v", got)
		}
		if checks["cvd"].Name != "" || checks["/dev/kvm"].Name == "" {
			t.Fatalf("unexpected engine checks: %+v", checks)
		}
		_, healthErr := a.Health(t.Context())
		if healthErr == nil || !strings.Contains(healthErr.Error(), sdk+" --licenses") {
			t.Fatalf("doctor health = %v", healthErr)
		}
		var out strings.Builder
		if err := a.FetchImage(t.Context(), &out); err != nil || !strings.Contains(out.String(), "--install 'emulator' 'platform-tools'") || !strings.Contains(out.String(), "scrcpy server disabled") {
			t.Fatalf("FetchImage = %v, %s", err, out.String())
		}
		if a.ImageBuild() != "" {
			t.Fatal("Emulator advertises an image fetch in the panel")
		}
		if _, err := os.Stat(filepath.Join(root, "sdkmanager-ran")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("sdkmanager was invoked: %v", err)
		}
	})
	if err := os.Rename(filepath.Join(root, "sdk.saved"), v.sdkPath()); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(v.sdkPath(), "platforms"), 0o700); err != nil {
		t.Fatal(err)
	}
	a.SetSingleOrganization(func() string { return "only" })
	a.cfg.SDKDir = v.sdkPath()
	if err := a.CheckBuildSource(t.Context()); err != nil {
		t.Fatal(err)
	}
	if command := a.buildCommand(root); !strings.Contains(command, "-Pandroid.builder.sdkDownload=false") {
		t.Fatalf("Gradle SDK auto-download is not disabled: %q", command)
	}
	if _, err := os.Stat(filepath.Join(v.sdkPath(), "licenses")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a licences folder was created: %v", err)
	}
	info, err := a.Toolchain(t.Context())
	if err != nil || !info.SDKReady || len(info.Runtimes) != 1 || info.Runtimes[0].Build != a.runtime() {
		t.Fatalf("installed image toolchain = %+v, %v", info, err)
	}
	if err := os.Remove(filepath.Join(emulatorTestImageDir(a), "kernel-ranchu")); err != nil {
		t.Fatal(err)
	}
	info, err = a.Toolchain(t.Context())
	if err != nil || len(info.Runtimes) != 0 {
		t.Fatalf("image with missing kernel = %+v, %v", info.Runtimes, err)
	}
	for _, check := range info.Checks {
		if check.Name == "Android image" && check.Status == "missing" && strings.Contains(check.Fix, "--install '"+a.runtime()+"'") {
			return
		}
	}
	t.Fatalf("missing image kernel check = %+v", info.Checks)
}

func TestAndroidEmulatorNeverUsesOrKillsForeignPort(t *testing.T) {
	a, root := androidEmulatorFixture(t)
	foreign := filepath.Join(root, "emu-5554")
	writeAndroidFile(t, foreign, []byte("/foreign/avd\n"), 0o600)
	d := startFakeAndroid(t, a, "uses-other-port", "Phone")
	file := filepath.Join(root, "emu-5556")
	original := emulatorTestRead(t, file)
	writeAndroidFile(t, file, []byte("/foreign/same-port.avd\n"), 0o600)
	if _, err := a.ListApps(t.Context(), d); err == nil || !strings.Contains(err.Error(), "does not belong") {
		t.Fatalf("foreign ADB transport was not refused: %v", err)
	}
	if err := a.Release(t.Context(), d); err == nil {
		t.Fatal("release removed an AVD whose launcher is still active")
	}
	if calls := emulatorTestRead(t, filepath.Join(root, "calls")); strings.Contains(calls, "emu kill") {
		t.Fatalf("foreign emulator received a kill: %s", calls)
	}
	writeAndroidFile(t, file, []byte(original), 0o600)
	if err := a.Release(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	if data := emulatorTestRead(t, foreign); data != "/foreign/avd\n" {
		t.Fatalf("external emulator port changed: %q", data)
	}
}

func TestAndroidEmulatorScopeStopsLingeringDevice(t *testing.T) {
	a, root := androidEmulatorFixture(t)
	a.cfg.SystemdScope = "auto"
	path := filepath.Join(root, "bin")
	t.Setenv("PATH", path+":"+os.Getenv("PATH"))
	writeAndroidFile(t, filepath.Join(path, "systemd-run"), []byte(`#!/bin/sh
set -eu
printf '%s\n' "systemd-run $*" >> "$FAKE_ANDROID_ROOT/calls"
test "$1 $2 $3 $4" = '--user --scope --quiet --collect'
shift 6
exec "$@"
`), 0o700)
	writeAndroidFile(t, filepath.Join(path, "systemctl"), []byte(`#!/bin/sh
set -eu
printf '%s\n' "systemctl $*" >> "$FAKE_ANDROID_ROOT/calls"
case "$2" in
    show-environment) exit 0;;
    list-units) if test -f "$FAKE_ANDROID_ROOT/emu-5554"; then echo active; fi;;
    kill)
        test "$1" = --user
        test "$3" = --signal=KILL
        name=${4%.scope}
        name=${name#graftdeck-android-}
        case "$(cat "$FAKE_ANDROID_ROOT/emu-5554")" in */"$name".avd) rm "$FAKE_ANDROID_ROOT/emu-5554";; *) exit 32;; esac;;
    *) exit 33;;
esac
`), 0o700)
	writeAndroidFile(t, filepath.Join(root, "linger"), nil, 0o600)
	d := startFakeAndroid(t, a, "scoped", "Phone")
	if err := a.Release(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	calls := emulatorTestRead(t, filepath.Join(root, "calls"))
	for _, want := range []string{"systemd-run --user --scope --quiet --collect --unit=" + emulatorScope(d.ID),
		"adb -s emulator-5554 emu kill", "systemctl --user kill --signal=KILL " + emulatorScope(d.ID)} {
		if !strings.Contains(calls, want) {
			t.Errorf("missing %q in %s", want, calls)
		}
	}
}

func TestAndroidEmulatorPoolLeasesAndDestroysSpare(t *testing.T) {
	a, root := androidEmulatorFixture(t)
	a.cfg.Pool.Size = 1
	a.cfg.Pool.MeminfoPath = filepath.Join(root, "meminfo")
	setAndroidMemAvailable(t, a, 10000000)
	checkAndroidPool(t, a)
	ids := androidFleetIDs(t, a)
	if len(ids) != 1 {
		t.Fatalf("spare fleet = %v", ids)
	}
	d, err := a.Create(t.Context(), "lease", Target{})
	if err != nil || d.ID != ids[0] {
		t.Fatalf("lease = %+v, %v, want %s", d, err, ids[0])
	}
	if err := a.Release(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	checkAndroidPool(t, a)
	newIDs := androidFleetIDs(t, a)
	if len(newIDs) != 1 || newIDs[0] == d.ID {
		t.Fatalf("replacement fleet = %v", newIDs)
	}
	if err := a.Release(t.Context(), Device{ID: newIDs[0]}); err != nil {
		t.Fatal(err)
	}
}

func TestAndroidEmulatorBuildMetadataAndLaunchFailure(t *testing.T) {
	a, root := androidEmulatorFixture(t)
	image := emulatorTestImageDir(a)
	a.cfg.Emulator.SystemImage = "system-images;android-35;google_apis;arm64-v8a"
	old := filepath.Join(image, "source.properties")
	if err := os.Remove(old); err != nil {
		t.Fatal(err)
	}
	newDir := emulatorTestImageDir(a)
	if err := os.MkdirAll(filepath.Dir(newDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(image, newDir); err != nil {
		t.Fatal(err)
	}
	writeAndroidFile(t, filepath.Join(newDir, "build.prop"), []byte("ro.product.cpu.abi=arm64-v8a\nro.build.version.sdk=35\n"), 0o600)
	writeAndroidFile(t, filepath.Join(root, "fail-start"), nil, 0o600)
	d, err := a.Create(t.Context(), "partial-boot", Target{})
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(a.state, "avd")
	if out := emulatorTestRead(t, filepath.Join(home, d.ID+".ini")); !strings.Contains(out, "target=android-35") {
		t.Fatalf("API not read from build.prop: %s", out)
	}
	if out := emulatorTestRead(t, filepath.Join(home, d.ID+".avd", "config.ini")); !strings.Contains(out, "hw.cpu.arch=arm64\n") {
		t.Fatalf("ABI not read from build.prop: %s", out)
	}
	err = a.Boot(t.Context(), d)
	startup := filepath.Join(home, ".graftdeck", d.ID, "startup.log")
	if err == nil || !strings.Contains(err.Error(), "exited before completing boot") ||
		!strings.Contains(emulatorTestRead(t, startup), "fake emulator cannot start") {
		t.Fatalf("launcher failure = %v (log %s)", err, startup)
	}
	if err := a.Release(t.Context(), d); err != nil {
		t.Fatalf("release after failed launch: %v", err)
	}
}

func TestAndroidEmulatorRejectsAliasOfPersonalAVDHome(t *testing.T) {
	a, root := androidEmulatorFixture(t)
	t.Setenv("HOME", root)
	personal := filepath.Join(root, ".android", "avd")
	if err := os.MkdirAll(personal, 0o700); err != nil {
		t.Fatal(err)
	}
	a.cfg.Emulator.AVDHome = filepath.Join(root, "alias")
	if err := os.Symlink(personal, a.cfg.Emulator.AVDHome); err != nil {
		t.Fatal(err)
	}
	_, err := a.Create(t.Context(), "personal-home-alias", Target{})
	if err == nil || !strings.Contains(err.Error(), "must be separate") {
		t.Fatalf("Create with alias of personal AVD home = %v", err)
	}
	if files, err := os.ReadDir(personal); err != nil || len(files) != 0 {
		t.Fatalf("personal AVD directory changed: %v, %v", files, err)
	}
}

func TestAndroidEmulatorRefusesRedirectedRegistration(t *testing.T) {
	a, root := androidEmulatorFixture(t)
	d, err := a.Create(t.Context(), "redirected-registration", Target{})
	if err != nil {
		t.Fatal(err)
	}
	writeAndroidFile(t, filepath.Join(a.state, "avd", d.ID+".ini"), []byte("path=/other/avd\n"), 0o600)
	if err := a.Boot(t.Context(), d); err == nil || !strings.Contains(err.Error(), "does not point to its private AVD") {
		t.Fatalf("boot with redirected registration failed to refuse it: %v", err)
	}
	calls := emulatorTestRead(t, filepath.Join(root, "calls"))
	if strings.Contains(calls, "emulator -avd") {
		t.Fatalf("emulator was launched with a redirected registration: %s", calls)
	}
	if err := a.Release(t.Context(), d); err == nil {
		t.Fatal("release removed a redirected registration")
	}
}

func TestAndroidEmulatorSourcePolicy(t *testing.T) {
	a, root := androidEmulatorFixture(t)
	a.cfg.SDKDir = a.cfg.Emulator.SDKRoot
	if err := os.MkdirAll(filepath.Join(a.cfg.SDKDir, "platforms"), 0700); err != nil {
		t.Fatal(err)
	}
	writeAndroidFile(t, filepath.Join(root, "gradlew"), []byte("#!/bin/sh\ntouch ran\n"), 0700)
	_, err := a.Build(t.Context(), "", Device{}, root, "", io.Discard)
	if _, stat := os.Stat(filepath.Join(root, "ran")); !errors.Is(stat, os.ErrNotExist) || err == nil || !strings.Contains(err.Error(), "source_builds") {
		t.Fatalf("Gradle without proof of a single organization: %v, marker: %v", err, stat)
	}
	org := "one"
	a.SetSingleOrganization(func() string { return org })
	for _, tc := range []struct {
		mode, sole string
		allowed    bool
	}{{"single-team", "one", true}, {"single-team", "", false}, {"off", "one", false}, {"on", "", true}} {
		a.cfg.SourceBuilds, org = tc.mode, tc.sole
		if err := a.CheckBuildSource(t.Context()); (err == nil) != tc.allowed {
			t.Errorf("%+v: %v", tc, err)
		}
	}
}

func TestAndroidEmulatorPackageAPI(t *testing.T) {
	for _, pkg := range []string{"android-35", "android-35-ext14"} {
		a, _ := androidEmulatorFixture(t)
		src := emulatorTestImageDir(a)
		a.cfg.Emulator.SystemImage = strings.Replace(a.cfg.Emulator.SystemImage, "android-36", pkg, 1)
		dst := emulatorTestImageDir(a)
		if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(src, dst); err != nil {
			t.Fatal(err)
		}
		if _, err := (emulatorVM{a}).systemImage(t.Context()); err == nil || !strings.Contains(err.Error(), "API") {
			t.Errorf("%s accepted API 36: %v", pkg, err)
		}
	}
}

func TestAndroidEmulatorKVMAdvice(t *testing.T) {
	a, _ := androidEmulatorFixture(t)
	a.cfg.Shell = []string{"false", "-c"}
	checks, _ := a.checks(t.Context())
	for _, c := range checks {
		if c.Name == "/dev/kvm" {
			if strings.Contains(c.Fix, "systemctl restart") || !strings.Contains(c.Fix, "drain") || !strings.Contains(c.Fix, "services") || !strings.Contains(c.Fix, "usermod") {
				t.Errorf("unsafe KVM instructions: %s", c.Fix)
			}
			return
		}
	}
	t.Fatal("missing KVM check")
}

func TestAndroidEmulatorReplacementCleanup(t *testing.T) {
	for _, suffix := range []string{".ini", ".avd", "partial", "missing record", "foreign id"} {
		t.Run(suffix, func(t *testing.T) {
			a, _ := androidEmulatorFixture(t)
			v := emulatorVM{a}
			home, err := v.home()
			if err != nil {
				t.Fatal(err)
			}
			group := a.group("replacement")
			ini, avd := filepath.Join(home, group+".ini"), emulatorAVD(home, group)
			control := emulatorControl(home, group)
			if suffix == "partial" {
				writeAndroidFile(t, filepath.Join(control, "reservation.tmp"), nil, 0600)
				writeAndroidFile(t, ini, []byte("foreign"), 0600)
				writeAndroidFile(t, filepath.Join(avd, "data"), []byte("foreign"), 0600)
			} else {
				if _, err := a.Create(t.Context(), "replacement", Target{}); err != nil {
					t.Fatal(err)
				}
				if suffix == "foreign id" {
					writeAndroidFile(t, filepath.Join(avd, "config.ini"), []byte("AvdId=restored\n"), 0600)
				} else if suffix == "missing record" {
					if err := os.Remove(filepath.Join(control, "reservation.json")); err != nil {
						t.Fatal(err)
					}
				} else {
					original := filepath.Join(home, group+suffix)
					if err := os.Rename(original, original+".saved"); err != nil {
						t.Fatal(err)
					}
					if suffix == ".avd" {
						writeAndroidFile(t, filepath.Join(avd, "data"), []byte("foreign"), 0600)
					} else {
						writeAndroidFile(t, ini, []byte(emulatorTestRead(t, ini+".saved")), 0600)
					}
				}
			}
			if err := a.Release(t.Context(), Device{ID: group}); err == nil {
				t.Error("ambiguous cleanup succeeded")
			}
			for _, p := range []string{ini, avd, control} {
				if _, err := os.Stat(p); err != nil {
					t.Errorf("lost %s: %v", p, err)
				}
			}
		})
	}
}

func TestAndroidEmulatorScopeWithoutLauncher(t *testing.T) {
	for _, reply := range []string{"echo active", "exit 1", "echo unknown"} {
		a, root := androidEmulatorFixture(t)
		d, err := a.Create(t.Context(), "orphan", Target{})
		if err != nil {
			t.Fatal(err)
		}
		bin := filepath.Join(root, "bin")
		t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
		writeAndroidFile(t, filepath.Join(bin, "systemctl"), []byte("#!/bin/sh\n"+reply+"\n"), 0700)
		home, _ := (emulatorVM{a}).home()
		control := emulatorControl(home, d.ID)
		if reply == "echo active" {
			writeAndroidFile(t, filepath.Join(control, "scoped"), nil, 0600)
		} else {
			record, err := readReservation(control)
			if err != nil {
				t.Fatal(err)
			}
			record.Scope = emulatorScope(d.ID)
			if err := record.save(control); err != nil {
				t.Fatal(err)
			}
		}
		if err := (emulatorVM{a}).waitStopped(t.Context(), control); err == nil {
			t.Errorf("reported stopped without systemd confirmation for %s", reply)
		}
		reopened := NewAndroid(a.cfg, a.state, true, 0)
		devices, err := reopened.Devices(t.Context())
		if err != nil || len(devices) != 1 || devices[0].State != "Unconfirmed" {
			t.Fatalf("unconfirmed scope: %+v %v", devices, err)
		}
		if err := reopened.Release(t.Context(), d); err == nil {
			t.Errorf("release with unconfirmed scope (%s) succeeded", reply)
		}
		if _, err := os.Stat(emulatorAVD(home, d.ID)); err != nil {
			t.Error(err)
		}
	}
}

// Run explicitly on a Linux host with a user manager. Restart only this
// test's transient service. The fake SDK's long-running process deliberately
// closes the inherited lock, leaving the real scope as the only evidence.
func TestAndroidEmulatorLinuxServiceRestart(t *testing.T) {
	if runtime.GOOS != "linux" || os.Getenv("GRAFTDECK_TEST_SYSTEMD") != "1" {
		t.Skip("requires an opt-in Linux user systemd manager")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	if root := os.Getenv("GRAFTDECK_TEST_LAUNCHER"); root != "" {
		if _, err := os.Stat(filepath.Join(root, "emu-5554")); err == nil {
			return
		}
		var cfg config.AndroidSettings
		if err := json.Unmarshal([]byte(emulatorTestRead(t, filepath.Join(root, "settings"))), &cfg); err != nil {
			t.Fatal(err)
		}
		a := NewAndroid(cfg, filepath.Join(root, "state"), true, 0)
		if err := a.Boot(ctx, Device{ID: a.group("systemd")}); err != nil {
			t.Fatal(err)
		}
		return
	}
	a, root := androidEmulatorFixture(t)
	a.cfg.SystemdScope = "auto"
	a.cfg.Emulator.ProbeTimeout = "5s"
	a.cfg.Emulator.BootTimeout = "15s"
	v := emulatorVM{a}
	bin := v.emulatorPath()
	script := strings.Replace(emulatorTestRead(t, bin), "set -eu", "set -eu\nexec 3>&-", 1)
	writeAndroidFile(t, bin, []byte(script), 0700)
	data, err := json.Marshal(a.cfg)
	if err != nil {
		t.Fatal(err)
	}
	writeAndroidFile(t, filepath.Join(root, "settings"), data, 0600)
	d, err := a.Create(ctx, "systemd", Target{})
	if err != nil {
		t.Fatal(err)
	}
	service := "graftdeck-test-" + d.ID + ".service"
	scope := emulatorScope(d.ID)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	run := func(name string, args ...string) {
		t.Helper()
		if out, err := exec.CommandContext(ctx, name, args...).CombinedOutput(); err != nil {
			t.Fatalf("%s %v: %s (%v)", name, args, out, err)
		}
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		_ = exec.CommandContext(cleanup, "systemctl", "--user", "stop", service, scope).Run()
	}()
	run("systemd-run", "--user", "--unit="+service, "--property=Type=oneshot", "--property=RemainAfterExit=yes", "--setenv=GRAFTDECK_TEST_SYSTEMD=1", "--setenv=GRAFTDECK_TEST_LAUNCHER="+root, "--setenv=FAKE_ANDROID_ROOT="+root, exe, "-test.run=^TestAndroidEmulatorLinuxServiceRestart$", "-test.timeout=25s")
	run("systemctl", "--user", "is-active", "--quiet", scope)
	run("systemctl", "--user", "restart", service)
	run("systemctl", "--user", "is-active", "--quiet", scope)
	home, err := v.home()
	if err != nil {
		t.Fatal(err)
	}
	control := emulatorControl(home, d.ID)
	if busy, err := emulatorRunning(control); err != nil || busy {
		t.Fatalf("launcher lock survived restart: %t %v", busy, err)
	}
	reopened := NewAndroid(a.cfg, a.state, true, 0)
	if err := reopened.Release(ctx, d); err == nil {
		t.Fatal("release removed a live scope")
	}
	if _, err := os.Stat(emulatorAVD(home, d.ID)); err != nil {
		t.Fatal(err)
	}
	run("systemctl", "--user", "stop", scope)
	if err := reopened.Release(ctx, d); err != nil {
		t.Fatal(err)
	}
}

// Current system images (API 35's Google Play image) have a data folder instead of userdata.img: the Emulator makes the
// user data from it. One of the two is needed.
func TestAndroidEmulatorImageWithADataFolder(t *testing.T) {
	a, _ := androidEmulatorFixture(t)
	image := emulatorTestImageDir(a)
	if err := os.Remove(filepath.Join(image, "userdata.img")); err != nil {
		t.Fatal(err)
	}
	vm := emulatorVM{a: a}
	if _, err := vm.systemImage(t.Context()); err == nil || !strings.Contains(err.Error(), "userdata.img") {
		t.Fatalf("an image with neither userdata.img nor data/ was accepted: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(image, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	if img, err := vm.systemImage(t.Context()); err != nil || img.api != "36" {
		t.Fatalf("an image with a data folder: %+v, %v", img, err)
	}
}

// The Emulator uses the Android SDK that Gradle builds use when it has no SDK of its own.
func TestAndroidEmulatorUsesTheBuildSDKWithoutItsOwn(t *testing.T) {
	a, _ := androidEmulatorFixture(t)
	own := a.cfg.Emulator.SDKRoot
	a.cfg.SDKDir = filepath.Join(t.TempDir(), "build-sdk")
	if got := (emulatorVM{a}).sdkPath(); got != androidLocalPath(own) {
		t.Fatalf("with its own sdk_root: %q, want %q", got, own)
	}
	a.cfg.Emulator.SDKRoot = ""
	if got := (emulatorVM{a}).sdkPath(); got != a.cfg.SDKDir {
		t.Fatalf("without sdk_root: %q, want sdk_dir %q", got, a.cfg.SDKDir)
	}
}

// The first Emulator starts netsimd, which later Emulators share; when that first device stops while a newer one still
// runs, netsimd keeps the old scope alive. It is moved into a scope of its own so the old scope is collected; any
// other process left in a scope keeps the reservation.
func TestAndroidEmulatorScopeMovesSharedNetsimdOut(t *testing.T) {
	for _, tc := range []struct {
		name, comm string
		gone       bool
	}{
		{"only netsimd left", "netsimd", true},
		{"another process left", "qemu-system-x86_64", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, root := androidEmulatorFixture(t)
			// scopeGone runs four fake commands under one probe deadline: the fixture's 1 s ran out under a parallel
			// -race run (context deadline exceeded after 1.21 s, 15 Dec 2026) while 20 runs alone passed
			a.cfg.Emulator.ProbeTimeout = "10s"
			path := filepath.Join(root, "bin")
			t.Setenv("PATH", path+":"+os.Getenv("PATH"))
			t.Setenv("GRAFTDECK_CGROUP_ROOT", filepath.Join(root, "cg"))
			t.Setenv("GRAFTDECK_PROC_ROOT", filepath.Join(root, "proc"))
			writeAndroidFile(t, filepath.Join(root, "cg", "app.slice", "dev.scope", "cgroup.procs"), []byte("4242\n"), 0o600)
			writeAndroidFile(t, filepath.Join(root, "proc", "4242", "comm"), []byte(tc.comm+"\n"), 0o600)
			writeAndroidFile(t, filepath.Join(root, "scope-present"), nil, 0o600)
			writeAndroidFile(t, filepath.Join(path, "systemctl"), []byte(`#!/bin/sh
printf '%s\n' "systemctl $*" >> "$FAKE_ANDROID_ROOT/calls"
case "$2" in
    list-units) if test -f "$FAKE_ANDROID_ROOT/scope-present"; then echo "$9 loaded active running"; fi;;
    show) echo /app.slice/dev.scope;;
    *) exit 33;;
esac
`), 0o700)
			writeAndroidFile(t, filepath.Join(path, "busctl"), []byte(`#!/bin/sh
printf '%s\n' "busctl $*" >> "$FAKE_ANDROID_ROOT/calls"
rm -f "$FAKE_ANDROID_ROOT/scope-present"
`), 0o700)
			control := filepath.Join(root, "control", "gddevice")
			err := emulatorVM{a}.scopeGone(t.Context(), control, emulatorReservation{Scope: emulatorScope("gddevice")})
			calls := emulatorTestRead(t, filepath.Join(root, "calls"))
			moved := strings.Contains(calls, "StartTransientUnit ssa(sv)a(sa(sv)) graftdeck-android-netsimd-4242.scope fail 1 PIDs au 1 4242 0")
			if tc.gone && (err != nil || !moved) {
				t.Fatalf("netsimd was not moved out or the scope not confirmed gone: %v\n%s", err, calls)
			}
			if !tc.gone && (err == nil || !strings.Contains(err.Error(), "keeping reservation") || moved) {
				t.Fatalf("a scope with another process was treated as gone: %v\n%s", err, calls)
			}
		})
	}
}

// With the pool at 0 (an engine switch needs that and nothing turns it back on), Engines says that every session
// boots its device and how to keep ready ones; with a pool it says nothing.
func TestAndroidToolchainNamesAPoolThatIsOff(t *testing.T) {
	for _, size := range []int{0, 1} {
		a, _ := androidEmulatorFixture(t)
		a.cfg.Pool.Size = size
		info, err := a.Toolchain(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var found *Check
		for i, c := range info.Checks {
			if c.Name == androidPoolCheck {
				found = &info.Checks[i]
			}
		}
		if size == 0 && (found == nil || found.Status != "optional" || !strings.Contains(found.Fix, "Pool size to 1")) {
			t.Fatalf("pool off: check %+v", found)
		}
		if size > 0 && found != nil {
			t.Fatalf("pool on still names the pool: %+v", found)
		}
	}
}

// An isolated Emulator's own post-boot adb commands fail (its adb never starts a server), so Graftdeck runs the ones
// that matter itself: the 2 MiB logcat buffer and auto-rotation (a Windows 11 test PC, 15 Dec 2026).
func TestAndroidIsolatedEmulatorGetsItsPostBootSetup(t *testing.T) {
	for _, isolated := range []bool{false, true} {
		a, root := androidEmulatorFixture(t)
		name := "isolated-setup-off"
		if isolated {
			name = "isolated-setup-on"
		}
		d := startFakeAndroid(t, a, name, "")
		transport, err := a.transport(t.Context(), d)
		if err != nil {
			t.Fatal(err)
		}
		awake := filepath.Join(root, "awake")
		_ = os.Remove(awake)
		a.cfg.Emulator.IsolateHostLoopback = isolated
		a.keepAwake(t.Context(), d, transport)
		got, _ := os.ReadFile(awake)
		has := strings.Contains(string(got), "logcat -G 2M") && strings.Contains(string(got), "settings put system accelerometer_rotation 1")
		if has != isolated || !strings.Contains(string(got), "svc power stayon true") {
			t.Errorf("isolated=%v: post-boot commands %q", isolated, got)
		}
	}
}
