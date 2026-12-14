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

const testEmulatorAPI34 = "system-images;android-34;google_apis;x86_64"

func writeTestEmulatorImage(t *testing.T, a *Android, spec string) {
	t.Helper()
	parts := strings.Split(spec, ";")
	dir := filepath.Join((emulatorVM{a}).sdkPath(), filepath.Join(parts...))
	for _, file := range []string{"system.img", "ramdisk.img", "kernel-ranchu", "userdata.img"} {
		writeAndroidFile(t, filepath.Join(dir, file), []byte("fake disk"), 0o600)
	}
	props := "SystemImage.Abi=" + parts[3] + "\nAndroidVersion.ApiLevel=" + strings.TrimPrefix(parts[1], "android-") +
		"\nSystemImage.TagId=" + parts[2] + "\n"
	writeAndroidFile(t, filepath.Join(dir, "source.properties"), []byte(props), 0o600)
}

func TestAndroidEmulatorDiscoversImagesAndUsesTheChosenRuntime(t *testing.T) {
	a, root := androidEmulatorFixture(t)
	a.cfg.Pool.Size = 1
	a.cfg.Pool.MeminfoPath = filepath.Join(root, "meminfo")
	setAndroidMemAvailable(t, a, 10000000)
	writeTestEmulatorImage(t, a, testEmulatorAPI34)
	older := "system-images;android-29;default;x86_64"
	writeTestEmulatorImage(t, a, older)
	writeTestEmulatorImage(t, a, "system-images;android-33;google_apis;arm64-v8a")
	partial := filepath.Join(a.cfg.Emulator.SDKRoot, "system-images", "android-32", "google_apis", "x86_64", "system.img")
	writeAndroidFile(t, partial, []byte("partial install"), 0o600)

	got, err := a.InstalledEmulatorImages(t.Context())
	want := []Runtime{
		{Name: "Android", Build: a.runtime(), Label: "Android 16 (API 36) · Google Play"},
		{Name: "Android", Build: testEmulatorAPI34, Label: "Android 14 (API 34) · Google APIs"},
		{Name: "Android", Build: older, Label: "Android 10 (API 29) · AOSP"},
	}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("installed images = %+v, %v, want %+v", got, err, want)
	}
	checkAndroidPool(t, a)
	ids := androidFleetIDs(t, a)
	if len(ids) != 1 {
		t.Fatalf("default pool = %v", ids)
	}
	d, err := a.Create(t.Context(), "older-image", Target{Runtime: testEmulatorAPI34})
	if err != nil || d.ID != a.group("older-image") || d.Runtime != testEmulatorAPI34 || d.State != "stopped" {
		t.Fatalf("alternate image reused the default pool or failed: %+v (%v)", d, err)
	}
	home := filepath.Join(a.state, "avd")
	settings := emulatorTestRead(t, filepath.Join(home, d.ID+".avd", "config.ini"))
	registration := emulatorTestRead(t, filepath.Join(home, d.ID+".ini"))
	if !strings.Contains(settings, "image.sysdir.1=system-images/android-34/google_apis/x86_64/\n") ||
		!strings.Contains(settings, "PlayStore.enabled=false\n") || !strings.Contains(registration, "target=android-34\n") {
		t.Fatalf("selected runtime did not reach the AVD: %s\n%s", settings, registration)
	}
	if err := a.Boot(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := a.Release(t.Context(), d); err != nil {
			t.Error(err)
		}
	}()
	def, err := a.Create(t.Context(), "default-image", Target{Runtime: a.runtime()})
	if err != nil || def.ID != ids[0] || def.Runtime != a.runtime() || def.State != "running" {
		t.Fatalf("default image should use the pool: %+v (%v)", def, err)
	}
	if err := a.Release(t.Context(), def); err != nil {
		t.Fatal(err)
	}
	for _, spec := range []string{"system-images;android-32;google_apis;x86_64", "system-images;android-33;google_apis;arm64-v8a",
		"system-images;android-34;..;x86_64", "system-images;android-31;default;x86_64"} {
		if d, err := a.Create(t.Context(), "bad-runtime", Target{Runtime: spec}); err == nil || d.ID != "" {
			t.Errorf("opened unusable runtime %q: %+v (%v)", spec, d, err)
		}
	}
}

func TestAndroidEmulatorSDKManagerCatalogueAndJobs(t *testing.T) {
	a, root := androidEmulatorFixture(t)
	sdk := (emulatorVM{a}).sdkPath()
	tool := filepath.Join(sdk, "cmdline-tools", "latest", "bin", "sdkmanager")
	writeAndroidFile(t, tool, []byte(`#!/bin/sh
set -eu
if [ "$1" = --version ]; then echo 22.0; exit 0; fi
printf '%s\n' "$@" >> "$FAKE_ANDROID_ROOT/sdkmanager-calls"
sdk=${1#--sdk_root=}
case "$2" in
--list)
  printf 'Loading...\r'
  cat <<'LIST'
Installed packages:
  Path | Version | Description | Location
  system-images;android-36;google_apis_playstore;x86_64 | 1 | Installed
Available Packages:
  Path | Version | Description
  system-images;android-35;default;x86_64 | 1 | AOSP
  system-images;android-34;google_apis;x86_64 | 1 | Google APIs
  system-images;android-34;google_apis;x86_64 | 1 | Duplicate
  system-images;android-32;google_apis_playstore;x86_64 | 1 | Google Play
  system-images;android-35;google_apis;arm64-v8a | 1 | Other ABI
  system-images;android-29;google_apis;x86_64 | 1 | Old API
  system-images;android-35;..;x86_64 | 1 | Invalid
  platforms;android-36 | 1 | Platform
Available Updates:
  system-images;android-36;google_apis_playstore;x86_64 | 1 | 2
LIST
  ;;
--install)
  if [ -f "$FAKE_ANDROID_ROOT/no-licence" ]; then
    if IFS= read -r reply; then printf '%s\n' "$reply" > "$FAKE_ANDROID_ROOT/licence-input"; fi
    printf 'Accept? (y/' >&2
    printf 'N): ' >&2
    exec sleep 5
  fi
  [ ! -f "$FAKE_ANDROID_ROOT/skip-install" ] || exit 0
  mkdir -p "$sdk/system-images/android-34/google_apis/x86_64"
  cd "$sdk/system-images/android-34/google_apis/x86_64"
  for file in system.img ramdisk.img kernel-ranchu userdata.img; do echo "fake" > "$file"; done
  printf 'SystemImage.Abi=x86_64\nAndroidVersion.ApiLevel=34\n' > source.properties
  echo 'Installed image'
  ;;
--uninstall)
  rm -rf -- "$sdk/system-images/android-34/google_apis/x86_64"
  echo 'Removed image'
  ;;
*) exit 7 ;;
esac
`), 0o700)

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	available, err := a.AvailableEmulatorImages(ctx)
	var builds []string
	for _, image := range available {
		builds = append(builds, image.Build)
	}
	if want := []string{"system-images;android-32;google_apis_playstore;x86_64", testEmulatorAPI34, "system-images;android-35;default;x86_64"}; err != nil || !slices.Equal(builds, want) {
		t.Fatalf("available = %v, %v, want %v", builds, err, want)
	}
	noLicence := filepath.Join(root, "no-licence")
	writeAndroidFile(t, noLicence, nil, 0o600)
	var out bytes.Buffer
	licenceCtx, stopLicence := context.WithTimeout(ctx, 2*time.Second)
	err = a.InstallEmulatorImage(licenceCtx, testEmulatorAPI34, &out)
	timedOut := licenceCtx.Err() != nil
	stopLicence()
	if timedOut || err == nil || !strings.Contains(err.Error(), androidSDKLicenceURL) || !strings.Contains(err.Error(), "--licenses") ||
		!strings.Contains(err.Error(), shellQuote(tool)) || !strings.Contains(out.String(), "Accept? (y/N)") {
		t.Fatalf("licence failure = %v, output %q", err, &out)
	}
	if _, err := os.Stat(filepath.Join(root, "licence-input")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("sdkmanager received licence input: %v", err)
	}
	if err := os.Remove(noLicence); err != nil {
		t.Fatal(err)
	}
	skipInstall := filepath.Join(root, "skip-install")
	writeAndroidFile(t, skipInstall, nil, 0o600)
	if err := a.InstallEmulatorImage(ctx, testEmulatorAPI34, &out); err == nil || !strings.Contains(err.Error(), "did not install") {
		t.Fatalf("sdkmanager success without installing files = %v", err)
	}
	if err := os.Remove(skipInstall); err != nil {
		t.Fatal(err)
	}
	if err := a.InstallEmulatorImage(ctx, testEmulatorAPI34, &out); err != nil || !strings.Contains(out.String(), "Installed image") {
		t.Fatalf("install = %v, output %q", err, &out)
	}
	installed, err := a.InstalledEmulatorImages(ctx)
	if err != nil || len(installed) != 2 || installed[1].Build != testEmulatorAPI34 {
		t.Fatalf("installed = %v, %v", installed, err)
	}
	if err := a.RemoveEmulatorImage(ctx, a.runtime(), &out); err == nil || !strings.Contains(err.Error(), "default") {
		t.Fatalf("remove default = %v", err)
	}
	d, err := a.Create(ctx, "in-use-image", Target{Runtime: testEmulatorAPI34})
	if err != nil {
		t.Fatal(err)
	}
	reopened := NewAndroid(a.cfg, a.state, false, 0)
	if err := reopened.RemoveEmulatorImage(ctx, testEmulatorAPI34, &out); err == nil || !strings.Contains(err.Error(), "in use") {
		t.Fatalf("remove while preparing = %v", err)
	}
	if err := a.Boot(ctx, d); err != nil {
		t.Fatal(err)
	}
	if err := reopened.RemoveEmulatorImage(ctx, testEmulatorAPI34, &out); err == nil || !strings.Contains(err.Error(), "in use") {
		t.Fatalf("remove while running = %v", err)
	}
	if calls := emulatorTestRead(t, filepath.Join(root, "sdkmanager-calls")); strings.Contains(calls, "--licenses") || strings.Contains(calls, "--uninstall") {
		t.Fatalf("unexpected sdkmanager calls: %s", calls)
	}
	if err := a.Release(ctx, d); err != nil {
		t.Fatal(err)
	}
	if err := reopened.RemoveEmulatorImage(ctx, testEmulatorAPI34, &out); err != nil || !strings.Contains(out.String(), "Removed image") {
		t.Fatalf("remove = %v, output %q", err, &out)
	}
	if installed, err := a.InstalledEmulatorImages(ctx); err != nil || len(installed) != 1 || installed[0].Build != a.runtime() {
		t.Fatalf("installed after removal = %v, %v", installed, err)
	}
	calls := emulatorTestRead(t, filepath.Join(root, "sdkmanager-calls"))
	if !strings.Contains(calls, "--sdk_root="+sdk+"\n--install\n"+testEmulatorAPI34+"\n") ||
		!strings.HasSuffix(calls, "--sdk_root="+sdk+"\n--uninstall\n"+testEmulatorAPI34+"\n") {
		t.Fatalf("incorrect sdkmanager arguments: %s", calls)
	}
}

// Google's command-line tools 24.0 hand sdkmanager to the Android CLI, which installs a package and records its licence
// as accepted without asking (seen on the test PC with Android CLI 1.1.17205650). Graftdeck lists with it, but installs
// only with tools that ask, and says how to get them when the SDK has none.
func TestAndroidEmulatorNeverInstallsThroughTheAndroidCLI(t *testing.T) {
	a, root := androidEmulatorFixture(t)
	sdk := (emulatorVM{a}).sdkPath()
	cli := `#!/bin/sh
set -eu
if [ "$1" = --version ]; then
  echo "WARNING: The SDK Manager CLI tool (sdkmanager) is deprecated. Android CLI will be used instead." >&2
  echo "1.1.17205650 (Android CLI)"; exit 0
fi
printf '%s\n' "$@" >> "$FAKE_ANDROID_ROOT/cli-calls"
sdk=${1#--sdk_root=}
case "$2" in
--list)
  echo "WARNING: The SDK Manager CLI tool (sdkmanager) is deprecated. Android CLI will be used instead." >&2
  cat <<'LIST'
Installed packages:
  system-images/android-36/google_apis_playstore/x86_64    7.0.0    Google Play Intel x86_64 Atom System Image
Available packages:
  add-ons/addon-google_apis-google-10                      2.0.0    Google APIs
  system-images/android-35/google_apis_playstore/x86_64    9.0.0    Google Play Intel x86_64 Atom System Image
  system-images/android-34/google_apis/x86_64              14.0.0   Google APIs Intel x86_64 Atom System Image
  system-images/android-36/android-tv/arm64-v8a            4.0.0    Android TV ARM 64 v8a System Image
LIST
  ;;
--install)
  mkdir -p "$sdk/licenses" && touch "$sdk/licenses/android-sdk-license" ;;
*) ;;
esac
`
	writeAndroidFile(t, filepath.Join(sdk, "cmdline-tools", "latest", "bin", "sdkmanager"), []byte(cli), 0o700)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	available, err := a.AvailableEmulatorImages(ctx)
	var builds []string
	for _, image := range available {
		builds = append(builds, image.Build)
	}
	if want := []string{"system-images;android-35;google_apis_playstore;x86_64", testEmulatorAPI34}; err != nil || !slices.Equal(builds, want) {
		t.Fatalf("available from the Android CLI = %v, %v, want %v", builds, err, want)
	}
	var out bytes.Buffer
	err = a.InstallEmulatorImage(ctx, testEmulatorAPI34, &out)
	var only errAndroidCLIOnly
	if !errors.As(err, &only) || !strings.Contains(err.Error(), androidSDKLicenceURL) || !strings.Contains(err.Error(), "22.0") {
		t.Fatalf("install through the Android CLI = %v", err)
	}
	if calls := emulatorTestRead(t, filepath.Join(root, "cli-calls")); strings.Contains(calls, "--install") {
		t.Fatalf("the Android CLI was asked to install: %s", calls)
	}
	if _, err := os.Stat(filepath.Join(sdk, "licenses", "android-sdk-license")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a licence was recorded: %v", err)
	}
	// With tools that ask beside it (what the installer adds), the install goes through them.
	writeAndroidFile(t, filepath.Join(sdk, "cmdline-tools", "22.0", "bin", "sdkmanager"), []byte(`#!/bin/sh
set -eu
if [ "$1" = --version ]; then echo "WARNING: The SDK Manager CLI tool (sdkmanager) is deprecated. Use Android CLI instead." >&2; echo 22.0; exit 0; fi
printf '%s\n' "$@" >> "$FAKE_ANDROID_ROOT/classic-calls"
sdk=${1#--sdk_root=}
dir="$sdk/system-images/android-34/google_apis/x86_64"
mkdir -p "$dir" && cd "$dir"
for file in system.img ramdisk.img kernel-ranchu userdata.img; do echo fake > "$file"; done
printf 'SystemImage.Abi=x86_64\nAndroidVersion.ApiLevel=34\n' > source.properties
`), 0o700)
	if err := a.InstallEmulatorImage(ctx, testEmulatorAPI34, &out); err != nil {
		t.Fatalf("install with tools that ask = %v, output %q", err, &out)
	}
	if calls := emulatorTestRead(t, filepath.Join(root, "classic-calls")); !strings.Contains(calls, "--install\n"+testEmulatorAPI34) {
		t.Fatalf("classic sdkmanager calls = %q", calls)
	}
	if calls := emulatorTestRead(t, filepath.Join(root, "cli-calls")); strings.Contains(calls, "--install") {
		t.Fatalf("the Android CLI was asked to install: %s", calls)
	}
}
