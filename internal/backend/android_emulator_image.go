package backend

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/graftdeck/graftdeck/internal/config"
)

type emulatorImage struct {
	dir, api, abi, tag, name string
}

func androidLocalPath(value string) string {
	if rest, ok := strings.CutPrefix(value, "~/"); ok {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, rest)
	}
	return filepath.Clean(value)
}

// sdkPath is the Emulator's SDK: its own sdk_root, else the Android SDK Gradle builds use (backend.android.sdk_dir),
// else the environment's or ~/Android/Sdk. Two settings for one SDK sent a test on the Windows PC (13 Dec 2026) to
// ~/Android/Sdk although sdk_dir named the SDK.
func (v emulatorVM) sdkPath() string {
	if v.a.cfg.Emulator.SDKRoot == "" && v.a.cfg.SDKDir != "" {
		return androidLocalPath(v.a.cfg.SDKDir)
	}
	return androidLocalPath(v.a.cfg.Emulator.SDKPath())
}

func (v emulatorVM) emulatorPath() string { return filepath.Join(v.sdkPath(), "emulator", "emulator") }
func (v emulatorVM) adbPath() string      { return filepath.Join(v.sdkPath(), "platform-tools", "adb") }

func (v emulatorVM) sdkmanager(args ...string) string {
	line := "sdkmanager --sdk_root=" + shellQuote(v.sdkPath())
	for _, arg := range args {
		line += " " + shellQuote(arg)
	}
	return line
}

func (v emulatorVM) licensesFix() string { return v.sdkmanager() + " --licenses" }

func (v emulatorVM) installFix(packages ...string) string {
	return v.sdkmanager() + " --install " + androidWords(packages...)
}

func emulatorExecutable(file string) error {
	info, err := os.Stat(file)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("%s must be an executable file", file)
	}
	return nil
}

func (v emulatorVM) image(ctx context.Context) error {
	return v.checkImage(ctx, v.a.runtime())
}

func (v emulatorVM) checkImage(ctx context.Context, spec string) error {
	for _, tool := range []struct{ file, pkg string }{{v.emulatorPath(), "emulator"}, {v.adbPath(), "platform-tools"}} {
		if err := emulatorExecutable(tool.file); err != nil {
			return fmt.Errorf("Android SDK tool unavailable: %w; run %s", err, v.installFix(tool.pkg))
		}
	}
	_, err := v.readSystemImage(ctx, spec)
	if err != nil {
		return fmt.Errorf("Android Emulator system image %q unavailable: %w; run %s", spec, err, v.installFix(spec))
	}
	return nil
}

var emulatorAPINumber = regexp.MustCompile(`^[1-9][0-9]{0,3}$`)
var emulatorPackageAPI = regexp.MustCompile("^android-([0-9]+)(?:[-._]|$)")
var emulatorTagLabel = regexp.MustCompile(`^[A-Za-z0-9_. -]{1,80}$`)

func (v emulatorVM) systemImage(ctx context.Context) (emulatorImage, error) {
	return v.readSystemImage(ctx, v.a.runtime())
}

func (v emulatorVM) readSystemImage(ctx context.Context, spec string) (emulatorImage, error) {
	if !config.ValidAndroidSystemImage(spec) {
		return emulatorImage{}, errors.New("invalid Android system image package path")
	}
	parts := strings.Split(spec, ";")
	img := emulatorImage{dir: filepath.Join(parts...), tag: parts[2]}
	root := filepath.Join(v.sdkPath(), img.dir)
	for _, file := range []string{"system.img", "ramdisk.img"} {
		if err := emulatorImageFile(filepath.Join(root, file)); err != nil {
			return emulatorImage{}, err
		}
	}
	// Older images ship userdata.img; current ones (API 35's Google Play image, Windows test PC, 13 Dec 2026) ship a
	// data folder that the Emulator turns into the device's user data.
	if err := emulatorImageFile(filepath.Join(root, "userdata.img")); err != nil {
		if fi, derr := os.Lstat(filepath.Join(root, "data")); derr != nil || !fi.IsDir() {
			return emulatorImage{}, err
		}
	}
	if err := emulatorImageFile(filepath.Join(root, "kernel-ranchu")); err != nil {
		if alt := emulatorImageFile(filepath.Join(root, "kernel-ranchu-64")); alt != nil {
			return emulatorImage{}, err
		}
	}
	props, err := readEmulatorProperties(ctx, filepath.Join(root, "source.properties"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return emulatorImage{}, err
	}
	img.abi, img.api, img.name = props["SystemImage.Abi"], props["AndroidVersion.ApiLevel"], props["SystemImage.TagDisplay"]
	if reported := props["SystemImage.TagId"]; reported != "" && reported != img.tag {
		return emulatorImage{}, errors.New("system image metadata tag disagrees with the SDK package")
	}
	if img.abi == "" || img.api == "" {
		build, err := readEmulatorProperties(ctx, filepath.Join(root, "build.prop"))
		if err != nil {
			return emulatorImage{}, err
		}
		if img.abi == "" {
			img.abi = build["ro.product.cpu.abi"]
		}
		if img.api == "" {
			img.api = build["ro.build.version.sdk"]
		}
	}
	if img.abi != parts[3] || !emulatorAPINumber.MatchString(img.api) {
		return emulatorImage{}, errors.New("system image metadata has an invalid API or an ABI that disagrees with the SDK package")
	}
	if api := emulatorPackageAPI.FindStringSubmatch(parts[1]); api != nil && api[1] != img.api {
		return emulatorImage{}, fmt.Errorf("system image metadata API %s disagrees with SDK package API %s", img.api, api[1])
	}
	if !emulatorTagLabel.MatchString(img.name) {
		img.name = img.tag
	}
	return img, nil
}

func emulatorImageFile(file string) error {
	info, err := os.Stat(file)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return fmt.Errorf("invalid system image file %s", file)
	}
	return nil
}

func readEmulatorProperties(ctx context.Context, file string) (map[string]string, error) {
	info, err := os.Stat(file)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > androidCommandBytes {
		return nil, fmt.Errorf("invalid emulator metadata file %s", file)
	}
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	props := make(map[string]string)
	scanner := bufio.NewScanner(io.LimitReader(f, androidCommandBytes))
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		key, val, ok := strings.Cut(scanner.Text(), "=")
		if ok && !strings.HasPrefix(strings.TrimSpace(key), "#") {
			props[strings.TrimSpace(key)] = strings.TrimSpace(val)
		}
	}
	return props, scanner.Err()
}

func (v emulatorVM) sdkChecks(ctx context.Context) []Check {
	root := v.sdkPath()
	rootCheck := Check{Name: "SDK root", Status: "ok", Detail: root}
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		rootCheck.Status, rootCheck.Detail, rootCheck.Fix = "missing",
			"Android SDK directory missing: "+root+". Set sdk_root to your SDK or create this directory and install Google's command-line tools there.",
			"mkdir -p -- "+shellQuote(root)
	}
	checks := []Check{rootCheck}
	for _, tool := range []struct{ name, file, pkg string }{
		{"emulator", v.emulatorPath(), "emulator"},
		{"platform-tools/adb", v.adbPath(), "platform-tools"},
	} {
		check := Check{Name: tool.name, Status: "ok", Detail: tool.file}
		if err := emulatorExecutable(tool.file); err != nil {
			check.Status, check.Detail, check.Fix = "missing", err.Error(), v.installFix(tool.pkg)
		}
		checks = append(checks, check)
	}
	check := Check{Name: "Android image", Status: "ok"}
	if img, err := v.systemImage(ctx); err != nil {
		check.Status, check.Detail, check.Fix = "missing", err.Error(), v.installFix(v.a.runtime())
	} else {
		check.Detail = fmt.Sprintf("API %s (%s) in %s", img.api, img.abi, filepath.Join(root, img.dir))
	}
	return append(checks, check, Check{Name: "Android SDK licences", Status: "check",
		Detail: "Review and accept Google's Android SDK licences yourself with " + v.licensesFix(), Fix: v.licensesFix()})
}
