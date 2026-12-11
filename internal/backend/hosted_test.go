package backend

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// What the Linux host answers for the hosted macOS (lab, 11 Dec 2026): module loaded, no systemd unit, the conf.
func TestParseHostedStatus(t *testing.T) {
	out := "uptime=up 10 hours, 47 minutes\nMemTotal:=20000000\nMemAvailable:=5000000\nmodule=1\nservice=\n" +
		"param.cpus=4\nparam.ram_mb=7900\nparam.fb_width=1280\nparam.fb_height=800\nparam.fb_dump=/var/tmp/xnu-fb.raw\nfbtime=1796985000\n" +
		"conf.CPUS=4\nconf.RAM_MB=7900\nconf.DISK=\"/lab/xnulinux/macdisk/mac.img\"\n"
	var st HostedStatus
	st.Params, st.Config = map[string]string{}, map[string]string{}
	parseHostedStatus(out, &st)
	if !st.ModuleLoaded || st.Service != "" || st.ScreenSize != "1280x800" || st.Params["ram_mb"] != "7900" || st.ScreenUpdated == nil {
		t.Fatalf("%+v", st)
	}
	if st.Config["DISK"] != "/lab/xnulinux/macdisk/mac.img" || st.LinuxMemMB < 19000 || st.LinuxFreeMB < 4800 {
		t.Fatalf("config/memory: %+v", st)
	}
}

func TestParseXNUToolchain(t *testing.T) {
	out := "macOS 27.2 (26C123)\nXcode 27.2 Build version 27B52 \n4\n8380219392\n1234.5\n" +
		`{"runtimes":[{"name":"iOS 27.2","buildversion":"24B8117","isAvailable":true},{"name":"iOS 27.0","buildversion":"24A1","isAvailable":false}]}`
	ti, err := parseXNUToolchain(out)
	if err != nil {
		t.Fatal(err)
	}
	if ti.Host.CPUs != 4 || ti.Host.MemoryMB < 7900 || ti.Xcode != "Xcode 27.2 Build version 27B52" || !ti.SDKReady || len(ti.Runtimes) != 2 || ti.Runtimes[1].Note != "not available" || ti.XcodeSource == "" {
		t.Fatalf("%+v", ti)
	}
}

func TestX86SimSDKReadinessComesFromItsSDKCheck(t *testing.T) {
	for _, status := range []string{"missing", "ok"} {
		report := "ok      Apple's xcresulttool  Xcode 27.2 (27B52)\n" + status + "   iOS SDK  iPhoneSimulator27.2\n"
		x := NewX86Sim([]string{"sh", "-c", "printf '%s' " + shellQuote(report)}, []string{"false"}, t.TempDir(), time.Minute)
		tc, err := x.Toolchain(t.Context())
		if err != nil || tc.Xcode != "Xcode 27.2 (27B52)" || tc.SDKReady != (status == "ok") {
			t.Fatalf("SDK %s: %+v, %v", status, tc, err)
		}
	}
}

func TestParseDevStatusAndModels(t *testing.T) {
	cs := parseDevStatus("ok      Swift              Swift 6.4.3 (x)\nmissing System packages    libimobiledevice missing\n        -> sudo apt install x\ncheck   Rust               only for Rust apps\nmode: full\n")
	if len(cs) != 3 || cs[1].Status != "missing" || cs[1].Name != "System packages" || cs[1].Fix != "sudo apt install x" {
		t.Fatalf("%+v", cs)
	}
	ms := parseModels("iPhone 18 Pro                      iPhone19,2   1206x2622 @3x\niPad Air 11-inch (M3)              iPad15,3     1640x2360 @2x\nnot a model line\n")
	if len(ms) != 2 || ms[0] != "iPhone 18 Pro" || ms[1] != "iPad Air 11-inch (M3)" {
		t.Fatalf("%v", ms)
	}
}

func TestXcodeAndRuntimesFromX86SimFallbacks(t *testing.T) {
	if m := xcodeRe.FindString("Apple's xcresulttool (from Xcode.xip, in a phone) Xcode 27.2 (27B52): xcresulttool "); m != "Xcode 27.2 (27B52)" {
		t.Fatalf("xcode %q", m)
	}
	rs := runtimesFromDirs("ios-27.2-24B8117-arm64\nnot-a-runtime\ntvos-27.0-24J1-arm64\n")
	if len(rs) != 2 || rs[0].Name != "iOS 27.2" || rs[0].Build != "24B8117" || rs[1].Name != "tvOS 27.0" {
		t.Fatalf("%+v", rs)
	}
}

// The fingerprint command runs with the host's own tools (GNU on Linux, BSD shasum/sort on macOS, the hosted macOS):
// the same files give the same digest, a changed file a different one.
func TestFingerprintCmdOnThisHost(t *testing.T) {
	dir := t.TempDir()
	app := filepath.Join(dir, "My App.app")
	os.MkdirAll(filepath.Join(app, "sub"), 0o755)
	os.WriteFile(filepath.Join(app, "Info.plist"), []byte("a"), 0o644)
	os.WriteFile(filepath.Join(app, "sub", "bin"), []byte("b"), 0o644)
	run := func() string {
		out, err := exec.Command("bash", "-c", fingerprintCmd(app)).Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	a := run()
	if len(a) != 64 || a != run() {
		t.Fatalf("digest %q not stable", a)
	}
	os.WriteFile(filepath.Join(app, "sub", "bin"), []byte("c"), 0o644)
	if run() == a {
		t.Fatal("a changed file kept the digest")
	}
}
