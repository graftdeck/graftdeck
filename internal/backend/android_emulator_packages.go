package backend

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/logx"
)

const androidSDKLicenceURL = "https://developer.android.com/studio/terms"

// EmulatorDefaultImage is empty on other Android engines.
func (a *Android) EmulatorDefaultImage() string {
	if a.cfg.IsEmulator() {
		return a.runtime()
	}
	return ""
}

// emulatorImageAPI identifies the numeric x86_64 SDK packages that can be selected alongside the configured image.
func emulatorImageAPI(spec string) int {
	if !config.ValidAndroidSystemImage(spec) {
		return 0
	}
	parts := strings.Split(spec, ";")
	api, _ := strings.CutPrefix(parts[1], "android-")
	if parts[3] != "x86_64" || !emulatorAPINumber.MatchString(api) {
		return 0
	}
	level, _ := strconv.Atoi(api)
	return level
}

func emulatorRuntime(spec string) Runtime {
	label := emulatorImageLabel(spec)
	if label == "" {
		label = spec
	}
	return Runtime{Name: "Android", Build: spec, Label: label}
}

func sortEmulatorImages(images []Runtime, defaultImage string) {
	priority := func(spec string) int {
		switch {
		case spec == defaultImage:
			return 0
		case strings.Contains(spec, ";google_apis_playstore;"):
			return 1
		case strings.Contains(spec, ";google_apis;"):
			return 2
		default:
			return 3
		}
	}
	slices.SortFunc(images, func(a, b Runtime) int {
		return cmp.Or(cmp.Compare(priority(a.Build), priority(b.Build)),
			cmp.Compare(emulatorImageAPI(b.Build), emulatorImageAPI(a.Build)), cmp.Compare(a.Build, b.Build))
	})
}

// InstalledEmulatorImages reads the SDK directly so manually added and just-installed images are usable immediately.
func (a *Android) InstalledEmulatorImages(ctx context.Context) ([]Runtime, error) {
	defaultImage := a.EmulatorDefaultImage()
	if defaultImage == "" {
		return nil, ErrUnsupported{Backend: a.Name(), Op: "list Android Emulator images"}
	}
	v := emulatorVM{a}
	images := []Runtime{}
	if _, err := v.systemImage(ctx); err == nil {
		images = append(images, emulatorRuntime(defaultImage))
	}
	root := filepath.Join(v.sdkPath(), "system-images")
	platforms, err := os.ReadDir(root)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, platform := range platforms {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		api, ok := strings.CutPrefix(platform.Name(), "android-")
		if !platform.IsDir() || !ok || !emulatorAPINumber.MatchString(api) {
			continue
		}
		tags, err := os.ReadDir(filepath.Join(root, platform.Name()))
		if errors.Is(err, os.ErrNotExist) {
			continue // sdkmanager can remove a platform directory during discovery
		}
		if err != nil {
			return nil, err
		}
		for _, tag := range tags {
			spec := strings.Join([]string{"system-images", platform.Name(), tag.Name(), "x86_64"}, ";")
			if !tag.IsDir() || spec == defaultImage || emulatorImageAPI(spec) == 0 {
				continue
			}
			if _, err := v.readSystemImage(ctx, spec); err == nil {
				images = append(images, emulatorRuntime(spec))
			}
		}
	}
	sortEmulatorImages(images, defaultImage)
	return images, ctx.Err()
}

func (v emulatorVM) sdkManagerCommand(ctx context.Context, args ...string) *exec.Cmd {
	root := v.sdkPath()
	tools := filepath.Join(root, "cmdline-tools")
	bin := filepath.Join(tools, "latest", "bin", "sdkmanager")
	if emulatorExecutable(bin) != nil {
		// Manually managed SDKs may have versioned command-line tools or sdkmanager on PATH.
		bin = "sdkmanager"
		dirs, _ := os.ReadDir(tools)
		for i := len(dirs) - 1; i >= 0; i-- {
			candidate := filepath.Join(tools, dirs[i].Name(), "bin", "sdkmanager")
			if dirs[i].IsDir() && emulatorExecutable(candidate) == nil {
				bin = candidate
				break
			}
		}
	}
	cmd := exec.CommandContext(ctx, bin, append([]string{"--sdk_root=" + root}, args...)...)
	cmd.Env = append(cmd.Environ(), "LC_ALL=C")
	cmd.WaitDelay = 2 * time.Second
	// A nil Stdin reads from the null device. sdkmanager can never get consent from this process.
	return cmd
}

func (a *Android) AvailableEmulatorImages(ctx context.Context) ([]Runtime, error) {
	if a.EmulatorDefaultImage() == "" {
		return nil, ErrUnsupported{Backend: a.Name(), Op: "list Android Emulator images"}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := (emulatorVM{a}).sdkManagerCommand(ctx, "--list")
	var stdout bytes.Buffer
	capture := &androidOutput{out: &stdout, left: androidStreamBytes, cancel: cancel}
	stderr := &logx.Tail{Limit: 4096}
	cmd.Stdout, cmd.Stderr = capture, stderr
	if err := cmd.Run(); err != nil {
		if capture.exceeded {
			err = androidOutputLimitError{op: "sdkmanager --list", max: androidStreamBytes}
		} else if ctx.Err() != nil {
			err = ctx.Err()
		}
		return nil, fmt.Errorf("sdkmanager --list: %w %s", err, strings.TrimSpace(stderr.String()))
	}
	images := []Runtime{}
	seen := map[string]bool{}
	available := false
	for line := range strings.SplitSeq(strings.ReplaceAll(stdout.String(), "\r", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "Available Packages:" {
			available = true
			continue
		}
		if line == "Available Updates:" {
			break
		}
		spec, _, row := strings.Cut(line, "|")
		spec = strings.TrimSpace(spec)
		if available && row && emulatorImageAPI(spec) >= 30 && !seen[spec] {
			images = append(images, emulatorRuntime(spec))
			seen[spec] = true
		}
	}
	if !available && strings.TrimSpace(stderr.String()) != "" {
		return nil, fmt.Errorf("could not read available Android images: %s", strings.TrimSpace(stderr.String()))
	}
	sortEmulatorImages(images, "")
	return images, nil
}

// CanManageEmulatorImage also permits reinstalling a previously configured image with a different ABI or API name.
func (a *Android) CanManageEmulatorImage(spec string) bool {
	image := a.EmulatorDefaultImage()
	return image != "" && (emulatorImageAPI(spec) > 0 || spec == image && config.ValidAndroidSystemImage(spec))
}

func (a *Android) InstallEmulatorImage(ctx context.Context, spec string, out io.Writer) error {
	if !a.CanManageEmulatorImage(spec) {
		return errors.New("invalid Android Emulator image package")
	}
	unlock, err := a.lock(ctx, "emulator-sdk", true)
	if err != nil {
		return err
	}
	defer unlock()
	imageUnlock, err := a.lock(ctx, "emulator-install-"+spec, true)
	if err != nil {
		return err
	}
	defer imageUnlock()
	v := emulatorVM{a}
	if _, err := v.readSystemImage(ctx, spec); err == nil {
		return nil // SDK updates must not rewrite files a running AVD uses
	}
	if err := v.checkImageUnused(ctx, spec); err != nil {
		return err
	}
	if err := v.changeSDKImage(ctx, "--install", spec, out); err != nil {
		return err
	}
	if _, err := v.readSystemImage(ctx, spec); err != nil {
		return fmt.Errorf("sdkmanager did not install a usable Android image %q: %w", spec, err)
	}
	return nil
}

func (a *Android) RemoveEmulatorImage(ctx context.Context, spec string, out io.Writer) error {
	if !a.CanManageEmulatorImage(spec) {
		return errors.New("invalid Android Emulator image package")
	}
	if spec == a.runtime() {
		return errors.New("cannot remove the configured default Android image")
	}
	sdkUnlock, err := a.lock(ctx, "emulator-sdk", true)
	if err != nil {
		return err
	}
	defer sdkUnlock()
	// The engine lock covers both the reservation check and removal, so a session cannot create an AVD in between.
	unlock, err := a.lock(ctx, "engine", true)
	if err != nil {
		return err
	}
	defer unlock()
	v := emulatorVM{a}
	if err := v.checkImageUnused(ctx, spec); err != nil {
		return err
	}
	dir := filepath.Join(v.sdkPath(), filepath.Join(strings.Split(spec, ";")...))
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return nil // safe to retry removal
	} else if err != nil {
		return err
	}
	if err := v.changeSDKImage(ctx, "--uninstall", spec, out); err != nil {
		return err
	}
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return err
		}
		return fmt.Errorf("sdkmanager did not remove Android image %q", spec)
	}
	return nil
}

func (v emulatorVM) checkImageUnused(ctx context.Context, spec string) error {
	home, err := v.home()
	if err != nil {
		return err
	}
	dirs, err := os.ReadDir(filepath.Join(home, ".graftdeck"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	want := filepath.Join(strings.Split(spec, ";")...)
	for _, dir := range dirs {
		group := dir.Name()
		if !dir.IsDir() || !v.a.owns(group) {
			continue
		}
		record, err := readReservation(emulatorControl(home, group))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if err := record.verify(ctx, home, group); err != nil {
			return err
		}
		// The AVD configuration records the package for both old and new reservations.
		props, err := readEmulatorProperties(ctx, filepath.Join(emulatorAVD(home, group), "config.ini"))
		if err != nil {
			return err
		}
		imageDir := filepath.Clean(props["image.sysdir.1"])
		if filepath.IsAbs(imageDir) {
			imageDir, err = filepath.Rel(v.sdkPath(), imageDir)
			if err != nil {
				return err
			}
		}
		if !config.ValidAndroidSystemImage(strings.ReplaceAll(filepath.ToSlash(imageDir), "/", ";")) {
			return fmt.Errorf("cannot verify the Android image used by device %s", group)
		}
		if imageDir == want {
			return fmt.Errorf("Android image %q is in use by device %s; close its session and retry", spec, group)
		}
	}
	return nil
}

var emulatorLicencePrompt = regexp.MustCompile(`(?i)accept\?\s*\(y/n\)|licen[cs]es?\b[^\r\n]{0,240}\bnot (?:been )?(?:yet )?accepted`)

type emulatorSDKOutput struct {
	tail    logx.Tail
	out     io.Writer
	cancel  context.CancelFunc
	licence bool
}

func (w *emulatorSDKOutput) Write(p []byte) (int, error) {
	// Include the previous tail in case a prompt is split across writes.
	if emulatorLicencePrompt.MatchString(w.tail.String() + string(p)) {
		w.licence = true
		w.cancel()
	}
	_, _ = w.tail.Write(p)
	return w.out.Write(p)
}

func (v emulatorVM) changeSDKImage(ctx context.Context, action, spec string, out io.Writer) error {
	procCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := v.sdkManagerCommand(procCtx, action, spec)
	if out == nil {
		out = io.Discard
	}
	output := &emulatorSDKOutput{tail: logx.Tail{Limit: 4096}, out: out, cancel: cancel}
	capture := &androidOutput{out: output, left: androidStreamBytes, cancel: cancel}
	cmd.Stdout, cmd.Stderr = capture, capture
	err := cmd.Run()
	switch {
	case action == "--install" && output.licence:
		manual := shellQuote(cmd.Path) + " --sdk_root=" + shellQuote(v.sdkPath()) + " --licenses"
		return fmt.Errorf("Android SDK licence acceptance required. Review %s and accept it yourself by rerunning the installer or running %s on the engine host, then retry", androidSDKLicenceURL, manual)
	case capture.exceeded:
		return androidOutputLimitError{op: "sdkmanager " + action, max: androidStreamBytes}
	case ctx.Err() != nil:
		return ctx.Err()
	case err != nil:
		return fmt.Errorf("sdkmanager %s: %w %s", action, err, strings.TrimSpace(output.tail.String()))
	default:
		return nil
	}
}
