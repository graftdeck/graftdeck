package backend

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/graftdeck/graftdeck/internal/config"
)

func TestAndroidModelsLeadWithTheFastestScreenAndSayTheirSize(t *testing.T) {
	a := &Android{cfg: config.AndroidSettings{Android: config.Default().Backend.Android.Android}}
	a.cfg.Models = map[string]string{"Big": "width=2000,height=2000,dpi=400", "Phone": "", "Mid": "dpi=300,width=1000,height=1000", "Broken": "width=x"}
	if got := strings.Join(a.sortedModels(), ","); got != "Broken,Phone,Mid,Big" {
		t.Fatalf("order %s: the image's own size (and an unreadable size) come first, then by screen area", got)
	}
	notes := a.ModelNotes()
	if notes["Phone"] != "the image's default size" || notes["Mid"] != "1000 × 1000 · 300 dpi" || notes["Big"] != "2000 × 2000 · 400 dpi" {
		t.Fatalf("notes %v", notes)
	}
	a.cfg.Engine = config.AndroidEmulatorEngine
	a.cfg.Emulator.Profiles = map[string]config.AndroidEmulatorProfile{"Phone": {DeviceName: "pixel_7", Width: 1080, Height: 2400, Density: 420}}
	a.cfg.Models = map[string]string{"Phone": ""}
	if got := a.ModelNotes()["Phone"]; got != "Pixel 7 · 1080 × 2400 · 420 dpi" {
		t.Fatalf("an Emulator model is named by its AVD profile and takes its size from it, got %q", got)
	}
	for id, want := range map[string]string{"pixel_fold": "Pixel Fold", "pixel_9_pro_fold": "Pixel 9 Pro Fold", "pixel_3_xl": "Pixel 3 XL", "": ""} {
		if got := emulatorDeviceLabel(id); got != want {
			t.Errorf("emulatorDeviceLabel(%q) = %q, want %q", id, got, want)
		}
	}
}

func TestAndroidImageLabels(t *testing.T) {
	for spec, want := range map[string]string{
		"system-images;android-36;google_apis_playstore;x86_64": "Android 16 (API 36) · Google Play",
		"system-images;android-34;google_apis;x86_64":           "Android 14 (API 34) · Google APIs",
		"system-images;android-35-ext14;default;arm64-v8a":      "Android 15 (API 35) · AOSP",
		"system-images;android-99;aosp_atd;x86_64":              "Android API 99 · aosp_atd",
		"system-images;android-Baklava;google_apis;x86_64":      "",
		"not-an-image": "",
	} {
		if got := emulatorImageLabel(spec); got != want {
			t.Errorf("emulatorImageLabel(%q) = %q, want %q", spec, got, want)
		}
	}
	if got := cuttlefishImageLabel("/img/current\nAndroid 17 · security patch 2026-12-05"); got != "Android 17 · security patch 2026-12-05" {
		t.Fatalf("cuttlefish label %q", got)
	}
	if got := cuttlefishImageLabel("Android 17 looking path"); got != "" {
		t.Fatalf("the first line is the image's path, never its label: %q", got)
	}
}

// The image probe reads the release from the fetched build's misc_info.txt, as found in a Cuttlefish image
// fetched on 12 Dec 2026 (aosp-android-latest-release, build 17174557).
func TestAndroidImageProbeReportsTheRelease(t *testing.T) {
	a, _ := androidFixture(t)
	writeAndroidFile(t, filepath.Join(a.cfg.ImageDir, "misc_info.txt"), []byte("avb_system_add_hashtree_footer_args=--hash_algorithm sha256 --prop com.android.build.system.os_version:17 "+
		"--prop com.android.build.system.fingerprint:Android/generic_system/generic:17/CP4A.261205.010/17174557:userdebug/test-keys "+
		"--prop com.android.build.system.security_patch:2026-12-05\n"), 0o600)
	tc, err := a.Toolchain(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, rt := range tc.Runtimes {
		if rt.Name == "Android" {
			if rt.Label != "Android 17 · security patch 2026-12-05" || strings.Contains(rt.Note, "\n") {
				t.Fatalf("runtime %+v", rt)
			}
			return
		}
	}
	t.Fatalf("no Android runtime in %+v", tc.Runtimes)
}
