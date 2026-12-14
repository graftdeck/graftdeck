package backend

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
)

// physicalFixture is the fake adb with phones instead of Cuttlefish groups. Each phone is "serial state transport
// ro.serialno organization"; its adb line comes from a phone-<serial> file the test can change.
func physicalFixture(t *testing.T, phones ...string) (*Android, string) {
	t.Helper()
	base, root := androidFixture(t)
	cfg := base.cfg
	cfg.Engine = config.AndroidPhysicalEngine
	cfg.Models = map[string]string{"Pixel 8": "", "Galaxy S24": ""}
	cfg.DefaultModel = "Pixel 8"
	cfg.BootTimeout = "2s"
	cfg.Phones = nil
	for _, line := range phones {
		f := strings.Fields(line)
		cfg.Phones = append(cfg.Phones, config.AndroidPhone{Serial: f[0], SerialNo: f[3], Model: "Pixel 8", Organization: f[4]})
		setPhone(t, root, f[0], f[1]+" "+f[2]+" "+f[3])
	}
	return NewAndroid(cfg, filepath.Join(root, "local"), false, 4096), root
}

func setPhone(t *testing.T, root, serial, line string) {
	t.Helper()
	writeAndroidFile(t, filepath.Join(root, "phone-"+serial), []byte(line+"\n"), 0o600)
}

func orgCtx(t *testing.T, org string) context.Context { return WithLeaseOrganization(t.Context(), org) }

func leasedSerial(t *testing.T, a *Android, d Device) string {
	t.Helper()
	leases, err := a.readPhoneLeases()
	if err != nil {
		t.Fatal(err)
	}
	return leases[d.ID].Serial
}

func TestLegacyPhysicalLeaseQuarantinesOnlyItsPhone(t *testing.T) {
	const endpoint = "10.0.0.5:5555"
	a, root := physicalFixture(t, endpoint+" device 11 WRONG o_a", "BBB2 device 12 BBB2 o_a")
	// The old address now points to a different phone. Its current configuration is not proof of the old lease's identity.
	legacy := Device{ID: a.group("legacy")}
	writeAndroidFile(t, a.phoneLeasesPath(), []byte(fmt.Sprintf(`{%q:{"serial":%q,"org":"o_a","model":"Pixel 8","apps":[%q]}}`, legacy.ID, endpoint, testPackage)), 0o600)
	pkgs := filepath.Join(root, "pkgs-11")
	writeAndroidFile(t, pkgs, []byte(testPackage+"\n"), 0o600)
	ctx := orgCtx(t, "o_a")
	target := Target{Device: "Pixel 8"}
	other, err := a.Create(ctx, "other", target)
	if err != nil {
		t.Fatalf("the other phone could not be leased: %v", err)
	}
	if got := leasedSerial(t, a, other); got != "BBB2" {
		t.Fatalf("leased the quarantined endpoint instead of the other phone: %s", got)
	}
	if _, err := a.Create(ctx, "next", target); err == nil {
		t.Fatal("leased the quarantined phone")
	}
	if err := a.Boot(ctx, legacy); err == nil || !strings.Contains(err.Error(), "quarantined") {
		t.Fatalf("boot of the quarantined phone: %v", err)
	}
	if err := a.Release(ctx, legacy); err == nil || !strings.Contains(err.Error(), "quarantined") {
		t.Fatalf("release without verified identity: %v", err)
	}
	info, err := a.Toolchain(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(info.Checks, func(c Check) bool {
		return strings.HasSuffix(c.Name, "…5555") && c.Status == "check" && strings.Contains(c.Detail, "quarantined") && c.Fix != ""
	}) {
		t.Fatalf("quarantine is missing from the phone's check: %+v", info.Checks)
	}
	leases, err := a.readPhoneLeases()
	if err != nil || !slices.Equal(leases[legacy.ID].Apps, []string{testPackage}) {
		t.Fatalf("cleanup list after upgrade: %+v, %v", leases[legacy.ID], err)
	}
	// An operator verifies the original identity independently and restores it to the record.
	if err := a.updatePhoneLease(ctx, legacy.ID, func(l *phoneLease) error { l.SerialNo = "ORIGINAL"; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := a.Release(ctx, legacy); err == nil || !strings.Contains(err.Error(), "another ro.serialno") {
		t.Fatalf("release using a phone at the old address with a different serial: %v", err)
	}
	if b, err := os.ReadFile(pkgs); err != nil || string(b) != testPackage+"\n" {
		t.Fatalf("cleanup touched the wrong phone: %q, %v", b, err)
	}
	setPhone(t, root, endpoint, "device 11 ORIGINAL")
	if err := a.Release(ctx, legacy); err != nil {
		t.Fatalf("release after verification: %v", err)
	}
	if b, err := os.ReadFile(pkgs); err != nil || len(b) != 0 {
		t.Fatalf("legacy app was left on the verified phone: %q, %v", b, err)
	}
	leases, err = a.readPhoneLeases()
	if _, held := leases[legacy.ID]; err != nil || held || leases[other.ID].Serial != "BBB2" {
		t.Fatalf("leases after recovery: %+v, %v", leases, err)
	}
}

func TestPhysicalPhoneLeasesStayInTheirOrganization(t *testing.T) {
	a, _ := physicalFixture(t,
		"AAA1 device 11 AAA1 o_a", "BBB2 device 12 BBB2 o_b", "CCC3 unauthorized 13 CCC3 o_a")
	if models, err := a.Models(t.Context()); err != nil || strings.Join(models, ",") != "Pixel 8" {
		t.Fatalf("models with phones: %v %v", models, err)
	}
	if _, err := a.Create(t.Context(), "s0", Target{Device: "Pixel 8"}); err == nil || !strings.Contains(err.Error(), "no organization") {
		t.Fatalf("a session without an organization: %v", err)
	}
	d1, err := a.Create(orgCtx(t, "o_a"), "s1", Target{Device: "Pixel 8"})
	if err != nil || leasedSerial(t, a, d1) != "AAA1" || !a.owns(d1.ID) {
		t.Fatalf("org A lease: %+v %v", d1, err)
	}
	// org A's other phone needs a person; org B's online phone is never offered
	if _, err := a.Create(orgCtx(t, "o_a"), "s2", Target{Device: "Pixel 8"}); err == nil ||
		!strings.Contains(err.Error(), "unauthorized") || !strings.Contains(err.Error(), "Allow USB debugging") {
		t.Fatalf("org A with only an unauthorized phone left: %v", err)
	}
	d4, err := a.Create(orgCtx(t, "o_b"), "s4", Target{Device: "Pixel 8"})
	if err != nil || leasedSerial(t, a, d4) != "BBB2" {
		t.Fatalf("org B lease: %+v %v", d4, err)
	}
	if err := a.Boot(WithLeaseSession(t.Context(), "s4"), d4); err != nil {
		t.Fatal(err)
	}
	if devices, err := a.Devices(t.Context()); err != nil || len(devices) != 2 ||
		!slices.ContainsFunc(devices, func(d DeviceState) bool { return d.ID == d4.ID && d.Running && d.Model == "Pixel 8" }) {
		t.Fatalf("devices: %+v %v", devices, err)
	}
	if err := a.Release(WithLeaseSession(t.Context(), "s1"), d1); err != nil {
		t.Fatal(err)
	}
	// AAA1 is free again, and still org A's only
	if _, err := a.Create(orgCtx(t, "o_b"), "s5", Target{Device: "Pixel 8"}); err == nil || !strings.Contains(err.Error(), "no free") {
		t.Fatalf("org B took a phone that is not its own: %v", err)
	}
	if _, err := a.Create(orgCtx(t, "o_c"), "s8", Target{Device: "Pixel 8"}); err == nil || !strings.Contains(err.Error(), "your organization has no Pixel 8 phone") {
		t.Fatalf("an organization without phones: %v", err)
	}
	if d, err := a.Create(orgCtx(t, "o_a"), "s6", Target{Device: "Pixel 8"}); err != nil || leasedSerial(t, a, d) != "AAA1" {
		t.Fatalf("org A lease after release: %+v %v", d, err)
	}
	if _, err := a.Create(orgCtx(t, "o_a"), "s7", Target{Device: "Pixel 8", Runtime: "Android 15"}); err == nil {
		t.Fatal("a runtime was accepted for a physical phone")
	}
}

func TestPhysicalPhoneReleaseUninstallsOnlySessionApps(t *testing.T) {
	a, root := physicalFixture(t, "AAA1 device 11 AAA1 o_a", "BBB2 device 12 BBB2 o_b")
	pkgs := filepath.Join(root, "pkgs-11")
	writeAndroidFile(t, pkgs, []byte("com.owner.app\n"), 0o600)
	apk := filepath.Join(root, "app.apk")
	prebuilt, err := os.ReadFile("../projects/testdata/android.apk")
	if err != nil {
		t.Fatal(err)
	}
	writeAndroidFile(t, apk, prebuilt, 0o600)
	// Interrupted automation can leave forwards behind. The other phone's forwards and unrelated forwards stay.
	const keptForwards = "BBB2 tcp:40124 localabstract:scrcpy_5e6f7a8b\nBBB2 tcp:40127 tcp:6790\nAAA1 tcp:40128 tcp:8080\n"
	writeAndroidFile(t, filepath.Join(root, "forwards"),
		[]byte("AAA1 tcp:40123 localabstract:scrcpy_1a2b3c4d\nAAA1 tcp:40125 tcp:6790\nAAA1 localabstract:automation tcp:6790\n"+keptForwards), 0o600)
	ctx := WithLeaseSession(orgCtx(t, "o_a"), "s1")
	d, err := a.Create(ctx, "s1", Target{Device: "Pixel 8"})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Boot(ctx, d); err != nil {
		t.Fatal(err)
	}
	if err := a.Install(ctx, d, apk); err != nil {
		t.Fatal(err)
	}
	if err := a.Install(ctx, d, apk); err != nil { // again: recorded once
		t.Fatal(err)
	}
	if leases, _ := a.readPhoneLeases(); !slices.Equal(leases[d.ID].Apps, []string{testPackage}) {
		t.Fatalf("recorded apps: %v", leases[d.ID].Apps)
	}
	if err := a.Release(ctx, d); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(pkgs); string(b) != "com.owner.app\n" {
		t.Fatalf("apps left on the phone: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "forwards")); string(b) != keptForwards {
		t.Fatalf("forwards after release: %q", b)
	}
	calls, _ := os.ReadFile(filepath.Join(root, "calls"))
	for _, want := range []string{"adb -t 11 uninstall " + testPackage, "adb -t 11 forward --remove tcp:40123",
		`adb -t 11 shell 'am' 'force-stop' 'io.appium.uiautomator2.server'`,
		`adb -t 11 shell 'sh' '-c' 'rm -f -- "$1" "$1".*.jar' 'sh' '/data/local/tmp/graftdeck-scrcpy.jar'`} {
		if !strings.Contains(string(calls), want+"\n") {
			t.Fatalf("release did not run %q:\n%s", want, calls)
		}
	}
	if strings.Contains(string(calls), "uninstall com.owner.app") || strings.Contains(string(calls), "forward --remove-all") {
		t.Fatalf("release touched what is not the session's:\n%s", calls)
	}
	if leases, _ := a.readPhoneLeases(); len(leases) != 0 {
		t.Fatalf("leases after release: %+v", leases)
	}

	// The owner installed the same app meanwhile: a session that installs it again replaces it, but leaves it
	writeAndroidFile(t, pkgs, []byte("com.owner.app\n"+testPackage+"\n"), 0o600)
	os.Remove(filepath.Join(root, "calls"))
	ctx = WithLeaseSession(orgCtx(t, "o_a"), "s2")
	d, err = a.Create(ctx, "s2", Target{Device: "Pixel 8"})
	if err == nil {
		err = a.Boot(ctx, d)
	}
	if err == nil {
		err = a.Install(ctx, d, apk)
	}
	if err == nil {
		err = a.Release(ctx, d)
	}
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(pkgs); string(b) != "com.owner.app\n"+testPackage+"\n" {
		t.Fatalf("the owner's app was uninstalled: %q", b)
	}
}

func TestPhysicalPhoneProblemsAreReported(t *testing.T) {
	a, root := physicalFixture(t, "AAA1 device 11 AAA1 o_a", "BBB2 unauthorized 12 BBB2 o_a", "CCC3 offline 13 CCC3 o_b",
		"DDD4 no-permissions 14 DDD4 o_b", "10.0.0.5:5555 device 15 EEE5 o_b")
	os.Remove(filepath.Join(root, "phone-10.0.0.5:5555")) // a Wi-Fi phone adb has not connected
	ti, err := a.Toolchain(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"AAA1": "ok free · online", "BBB2": "check free · unauthorized", "CCC3": "check free · offline",
		"DDD4": "check free · no permissions", "…5555": "check free · not connected"}
	for _, c := range ti.Checks {
		for serial, w := range want {
			if strings.HasSuffix(c.Name, serial) {
				if got := c.Status + " " + c.Detail; !strings.HasPrefix(got, w) || (c.Status != "ok" && c.Fix == "") {
					t.Fatalf("check %s = %q (fix %q), want %q", c.Name, got, c.Fix, w)
				}
				if strings.Contains(c.Detail+c.Name, "o_a") || strings.Contains(c.Detail+c.Name, "o_b") {
					t.Fatalf("check names an organization: %+v", c)
				}
				delete(want, serial)
			}
		}
	}
	if len(want) != 0 || slices.ContainsFunc(ti.Checks, func(c Check) bool { return c.Name == androidPoolCheck }) {
		t.Fatalf("checks missing %v or a pool check for phones: %+v", want, ti.Checks)
	}
	if facts, err := a.Health(t.Context()); err != nil || facts["engine"] != "physical" {
		t.Fatalf("a phone that needs a person makes the engine unhealthy: %v %v", facts, err)
	}
	// a phone has no image: fetching one fetches only the live screen's server, and never runs cvd
	a.cfg.Scrcpy.Enabled = "off"
	if a.ImageBuild() != "" || a.FetchImage(t.Context(), &strings.Builder{}) != nil {
		t.Fatal("physical phones have an image to fetch")
	}
	if calls, _ := os.ReadFile(filepath.Join(root, "calls")); strings.Contains(string(calls), "cvd") {
		t.Fatalf("cvd ran for phones:\n%s", calls)
	}

	ctx := WithLeaseSession(orgCtx(t, "o_a"), "s1")
	d, err := a.Create(ctx, "s1", Target{Device: "Pixel 8"})
	if err != nil || leasedSerial(t, a, d) != "AAA1" {
		t.Fatalf("lease: %v", err)
	}
	// unauthorized after its lease: Boot fails at once instead of waiting out boot_timeout
	setPhone(t, root, "AAA1", "unauthorized 11 AAA1")
	start := time.Now()
	if err := a.Boot(ctx, d); err == nil || !strings.Contains(err.Error(), "unauthorized") || time.Since(start) > time.Second {
		t.Fatalf("boot of an unauthorized phone: %v after %s", err, time.Since(start))
	}
	// offline: waited for until boot_timeout, and said so
	setPhone(t, root, "AAA1", "offline 11 AAA1")
	if err := a.Boot(ctx, d); err == nil || !strings.Contains(err.Error(), "offline") || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("boot of an offline phone: %v", err)
	}
	// another phone answering on the configured serial (a moved Wi-Fi address) is refused
	setPhone(t, root, "AAA1", "device 11 ZZZ9")
	if err := a.Boot(ctx, d); err == nil || !strings.Contains(err.Error(), "not the configured phone") {
		t.Fatalf("boot of a phone with another ro.serialno: %v", err)
	}
	// a Wi-Fi phone is connected by adb connect and checked by its own ro.serialno
	writeAndroidFile(t, filepath.Join(root, "wifi-10.0.0.5:5555"), []byte("device 15 EEE5\n"), 0o600)
	ctxB := WithLeaseSession(orgCtx(t, "o_b"), "s2")
	dB, err := a.Create(ctxB, "s2", Target{Device: "Pixel 8"})
	if err != nil || leasedSerial(t, a, dB) != "10.0.0.5:5555" {
		t.Fatalf("Wi-Fi lease: %v", err)
	}
	if err := a.Boot(ctxB, dB); err != nil {
		t.Fatal(err)
	}
}

func TestPhysicalPhoneLeaseCheckAppliesAfterRelease(t *testing.T) {
	a, root := physicalFixture(t, "AAA1 device 11 AAA1 o_a")
	ctx1 := WithLeaseSession(orgCtx(t, "o_a"), "s1")
	d1, err := a.Create(ctx1, "s1", Target{Device: "Pixel 8"})
	if err == nil {
		err = a.Boot(ctx1, d1)
	}
	if err == nil {
		err = a.Launch(ctx1, d1, testPackage)
	}
	if err != nil {
		t.Fatal(err)
	}
	// another session's context never reaches this session's phone
	if err := a.Launch(WithLeaseSession(t.Context(), "s9"), d1, testPackage); !errors.Is(err, errAndroidLeaseEnded) {
		t.Fatalf("another session drove the phone: %v", err)
	}
	// a release that cannot clean the phone (it went offline) keeps it out of use, and no session call reaches it
	writeAndroidFile(t, filepath.Join(root, "pkgs-11"), nil, 0o600)
	apk := filepath.Join(root, "app.apk")
	prebuilt, _ := os.ReadFile("../projects/testdata/android.apk")
	writeAndroidFile(t, apk, prebuilt, 0o600)
	if err := a.Install(ctx1, d1, apk); err != nil {
		t.Fatal(err)
	}
	setPhone(t, root, "AAA1", "offline 11 AAA1")
	if err := a.Release(ctx1, d1); err == nil || !strings.Contains(err.Error(), "stays out of use") {
		t.Fatalf("release of an offline phone: %v", err)
	}
	setPhone(t, root, "AAA1", "device 11 AAA1")
	if err := a.Launch(ctx1, d1, testPackage); !errors.Is(err, errAndroidLeaseEnded) {
		t.Fatalf("a call during the release reached the phone: %v", err)
	}
	if _, err := a.Create(orgCtx(t, "o_a"), "s2", Target{Device: "Pixel 8"}); err == nil {
		t.Fatal("a phone whose release had not finished was leased")
	}
	if ti, _ := a.Toolchain(t.Context()); !slices.ContainsFunc(ti.Checks, func(c Check) bool {
		return strings.HasPrefix(c.Detail, "releasing (1 app(s) left to uninstall)")
	}) {
		t.Fatalf("checks do not show the pending release: %+v", ti.Checks)
	}
	// the retried release finishes; the phone goes to the next session, and the old session still cannot reach it
	if err := a.Release(ctx1, d1); err != nil {
		t.Fatal(err)
	}
	ctx2 := WithLeaseSession(orgCtx(t, "o_a"), "s2")
	d2, err := a.Create(ctx2, "s2", Target{Device: "Pixel 8"})
	if err == nil {
		err = a.Boot(ctx2, d2)
	}
	if err != nil {
		t.Fatal(err)
	}
	for name, call := range map[string]func() error{
		"launch":          func() error { return a.Launch(ctx1, d1, testPackage) },
		"install":         func() error { return a.Install(ctx1, d1, apk) },
		"old id":          func() error { return a.Launch(t.Context(), d1, testPackage) },
		"new id, old ctx": func() error { return a.Launch(ctx1, d2, testPackage) },
		"screenshot":      func() error { return a.Screenshot(ctx1, d1, &strings.Builder{}) },
	} {
		if err := call(); !errors.Is(err, errAndroidLeaseEnded) {
			t.Fatalf("%s after release: %v", name, err)
		}
	}
	if err := a.Launch(ctx2, d2, testPackage); err != nil {
		t.Fatalf("the new session's own call: %v", err)
	}
}

// One phone listed under its USB serial and its Wi-Fi address (same ro.serialno) is leased once: configuration
// refuses such a list, and a lease does not rely on it, nor on the configuration staying as it was when it was made.
func TestPhysicalPhoneIsLeasedOnceByItsSerialNo(t *testing.T) {
	a, root := physicalFixture(t, "AAA1 device 11 AAA1 o_a", "10.0.0.5:5555 device 15 AAA1 o_b")
	d, err := a.Create(orgCtx(t, "o_a"), "s1", Target{Device: "Pixel 8"})
	if err != nil || leasedSerial(t, a, d) != "AAA1" {
		t.Fatalf("lease over USB: %v", err)
	}
	if d, err := a.Create(orgCtx(t, "o_b"), "s2", Target{Device: "Pixel 8"}); err == nil || !strings.Contains(err.Error(), "no free") {
		t.Fatalf("the phone leased over USB was leased again over Wi-Fi to another organization: %+v %v", d, err)
	}
	// the configuration now lists the phone by its Wi-Fi address only (another process, the same leases)
	cfg := a.cfg
	cfg.Phones = []config.AndroidPhone{{Serial: "10.0.0.5:5555", SerialNo: "AAA1", Model: "Pixel 8", Organization: "o_a"}}
	b := NewAndroid(cfg, filepath.Join(root, "local"), false, 4096)
	if d, err := b.Create(orgCtx(t, "o_a"), "s3", Target{Device: "Pixel 8"}); err == nil || !strings.Contains(err.Error(), "no free") {
		t.Fatalf("a leased phone was leased again under its other serial: %+v %v", d, err)
	}
}

// A release cleans the phone its session used: when a Wi-Fi address goes to another phone and the configuration
// follows, the old lease does not reach the phone now at that address (whose owner has the same app).
func TestPhysicalPhoneReleaseCleansOnlyTheLeasedPhone(t *testing.T) {
	a, root := physicalFixture(t, "10.0.0.5:5555 device 15 EEE5 o_a")
	writeAndroidFile(t, filepath.Join(root, "pkgs-15"), nil, 0o600)
	apk := filepath.Join(root, "app.apk")
	prebuilt, err := os.ReadFile("../projects/testdata/android.apk")
	if err != nil {
		t.Fatal(err)
	}
	writeAndroidFile(t, apk, prebuilt, 0o600)
	ctx := WithLeaseSession(orgCtx(t, "o_a"), "s1")
	d, err := a.Create(ctx, "s1", Target{Device: "Pixel 8"})
	if err == nil {
		err = a.Boot(ctx, d)
	}
	if err == nil {
		err = a.Install(ctx, d, apk)
	}
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(root, "pkgs-16")
	writeAndroidFile(t, other, []byte(testPackage+"\n"), 0o600)
	setPhone(t, root, "10.0.0.5:5555", "device 16 ZZZ9")
	a.cfg.Phones[0].SerialNo = "ZZZ9"
	if err := a.Release(ctx, d); err == nil || !strings.Contains(err.Error(), "stays out of use") {
		t.Fatalf("release through an address now another phone's: %v", err)
	}
	if b, _ := os.ReadFile(other); string(b) != testPackage+"\n" {
		t.Fatalf("the release uninstalled the other phone's app: %q", b)
	}
	if leases, _ := a.readPhoneLeases(); !leases[d.ID].Ending {
		t.Fatalf("the lease was freed without its cleanup: %+v", leases)
	}
}

func TestPhysicalPhoneReleaseCleansAutomationBeforeUninstallFailure(t *testing.T) {
	a, root := physicalFixture(t, "AAA1 device 11 AAA1 o_a")
	ctx := WithLeaseSession(orgCtx(t, "o_a"), "s1")
	d, err := a.Create(ctx, "s1", Target{Device: "Pixel 8"})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.updatePhoneLease(ctx, d.ID, func(l *phoneLease) error {
		l.Apps = []string{testPackage}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	writeAndroidFile(t, filepath.Join(root, "pkgs-11"), []byte(testPackage+"\n"), 0o600)
	writeAndroidFile(t, filepath.Join(root, "fail-uninstall"), nil, 0o600)
	forwards := filepath.Join(root, "forwards")
	writeAndroidFile(t, forwards, []byte("AAA1 tcp:8211 tcp:6790\n"), 0o600)
	if err := a.Release(ctx, d); err == nil || !strings.Contains(err.Error(), "DELETE_FAILED_INTERNAL_ERROR") {
		t.Fatalf("release did not report failed uninstall: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "uia2-force-stop-11")); err != nil {
		t.Fatalf("failed uninstall prevented UiAutomator2 stop: %v", err)
	}
	if got := readAutomationFile(t, forwards); got != "" {
		t.Fatalf("failed uninstall left a UiAutomator2 forward: %q", got)
	}
}

// An install that has recorded its app but not yet run adb install when its session closes: the release waits for it
// and then uninstalls the app, so it never stays on the phone for the next session (a phone keeps its ADB transport
// after release). Each way a session installs an app is covered.
func TestPhysicalPhoneReleaseWaitsForAnInstall(t *testing.T) {
	prebuilt, err := os.ReadFile("../projects/testdata/android.apk")
	if err != nil {
		t.Fatal(err)
	}
	// each one writes its files, then returns the call that installs
	for name, prepare := range map[string]func(t *testing.T, root string) func(*Android, context.Context, Device) error{
		"install": func(t *testing.T, root string) func(*Android, context.Context, Device) error {
			apk := filepath.Join(root, "app.apk")
			writeAndroidFile(t, apk, prebuilt, 0o600)
			return func(a *Android, ctx context.Context, d Device) error { return a.Install(ctx, d, apk) }
		},
		"instrumentation": func(t *testing.T, root string) func(*Android, context.Context, Device) error {
			dir := filepath.Join(root, "upload")
			instrumentationAPK(t, filepath.Join(dir, "app.apk"), testPackage)
			instrumentationAPK(t, filepath.Join(dir, "test.apk"), "com.example.grafttest")
			return func(a *Android, ctx context.Context, d Device) error {
				_, err := a.Test(ctx, d, TestRequest{Workspace: dir, App: "app.apk", Bundle: "test.apk", MaxBytes: 4096}, io.Discard)
				return err
			}
		},
		"maestro": func(t *testing.T, root string) func(*Android, context.Context, Device) error {
			dir := filepath.Join(root, "upload")
			writeAndroidFile(t, filepath.Join(dir, "flow.yaml"), []byte("appId: "+testPackage+"\n---\n- launchApp\n"), 0o600)
			writeAndroidFile(t, filepath.Join(dir, "app.apk"), prebuilt, 0o600)
			return func(a *Android, ctx context.Context, d Device) error {
				_, err := a.Test(ctx, d, TestRequest{Workspace: dir, Flow: "flow.yaml", App: "app.apk", MaxBytes: 1 << 20}, io.Discard)
				return err
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			a, root := physicalFixture(t, "AAA1 device 11 AAA1 o_a")
			maestro := filepath.Join(root, "maestro")
			writeAndroidFile(t, maestro, []byte(fakeMaestro), 0o700)
			t.Setenv("MAESTRO_ARGS", filepath.Join(root, "maestro-args"))
			t.Setenv("MAESTRO_DEBUG", filepath.Join(root, "maestro-debug"))
			a.cfg.Maestro, a.cfg.SourceBuilds = maestro, "on"
			pkgs := filepath.Join(root, "pkgs-11")
			writeAndroidFile(t, pkgs, nil, 0o600)
			ctx := WithLeaseSession(orgCtx(t, "o_a"), "s1")
			d, err := a.Create(ctx, "s1", Target{Device: "Pixel 8"})
			if err == nil {
				err = a.Boot(ctx, d)
			}
			if err != nil {
				t.Fatal(err)
			}
			run := prepare(t, root)
			writeAndroidFile(t, filepath.Join(root, "install-hold"), nil, 0o600)
			goOn := func() { _ = os.WriteFile(filepath.Join(root, "install-go"), nil, 0o600) }
			t.Cleanup(goOn) // the fake adb never waits out its limit
			done := make(chan error, 1)
			go func() { done <- run(a, ctx, d) }()
			started := filepath.Join(root, "install-started")
			for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
				if _, err := os.Stat(started); err == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("adb install did not begin")
				}
			}
			// the session closes while adb install is under way
			closing, cancel := context.WithTimeout(ctx, time.Second)
			early := a.Release(closing, d)
			cancel()
			goOn()
			select {
			case err := <-done:
				t.Logf("%s: %v", name, err) // the instrumentation run itself fails on the fake adb; the install is what counts
			case <-time.After(15 * time.Second):
				t.Fatal("the install did not finish")
			}
			if err := a.Release(ctx, d); err != nil {
				t.Fatal(err)
			}
			if b, _ := os.ReadFile(pkgs); len(b) != 0 || early == nil {
				t.Fatalf("release during an install: %v; apps on the phone after release: %q", early, b)
			}
			if calls, _ := os.ReadFile(filepath.Join(root, "calls")); !strings.Contains(string(calls), "adb -t 11 uninstall "+testPackage+"\n") {
				t.Fatalf("the release did not uninstall the session's app:\n%s", calls)
			}
			if leases, _ := a.readPhoneLeases(); len(leases) != 0 {
				t.Fatalf("leases after release: %+v", leases)
			}
		})
	}
}

// A phone request that waits for room waits for the engine lock only until its room deadline, then gets a RoomError
// the session manager queues and reports; without a room deadline it waits as before and gets its phone.
func TestPhysicalPhoneLeaseLockWaitEndsAtTheRoomDeadline(t *testing.T) {
	a, _ := physicalFixture(t, "AAA1 device 11 AAA1 o_a")
	unlock, err := a.lock(t.Context(), "engine", true)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	ctx := WithDeviceLockDeadline(orgCtx(t, "o_a"), time.Now().Add(300*time.Millisecond))
	_, err = a.Create(ctx, "s1", Target{Device: "Pixel 8"})
	var room RoomError
	if !errors.As(err, &room) || time.Since(start) > 5*time.Second {
		t.Fatalf("lease with the engine busy = %v after %s, want a RoomError at the deadline", err, time.Since(start))
	}
	time.AfterFunc(200*time.Millisecond, unlock)
	if d, err := a.Create(orgCtx(t, "o_a"), "s2", Target{Device: "Pixel 8"}); err != nil || leasedSerial(t, a, d) != "AAA1" {
		t.Fatalf("lease without a room deadline = %+v, %v", d, err)
	}
}
