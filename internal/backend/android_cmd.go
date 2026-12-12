package backend

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path"
	"strconv"
	"strings"
	"time"

	"graftdeck/internal/logx"
)

// Cuttlefish and Android command lines are kept here. Shell prefixes take one
// POSIX shell command. adb shell also takes one quoted command for the guest.
func androidWords(args ...string) string {
	words := make([]string, len(args))
	for i, arg := range args {
		words[i] = shellQuote(arg)
	}
	return strings.Join(words, " ")
}

func (a *Android) cvdArgs(args ...string) string {
	return androidWords(append(append([]string{}, a.cfg.CVD...), args...)...)
}

func (a *Android) adbArgs(args ...string) string {
	return androidWords(append(append([]string{}, a.cfg.ADB...), args...)...)
}

func (a *Android) groupCommand(group, action string, args ...string) string {
	return a.cvdArgs(append([]string{"--group_name=" + group, action}, args...)...)
}

func (a *Android) cvdCreate(group, model string, num int) string {
	return "image=" + a.imagePath() + " && " +
		"exec " + a.cvdArgs("--group_name="+group, "--instance_name="+androidModelID(model)+"n"+strconv.Itoa(num),
		"create", "--nostart", "--num_instances=1", "--base_instance_num="+strconv.Itoa(num)) +
		` --host_path="$image" --product_path="$image"`
}

func (a *Android) cvdStart(group, model string) string {
	args := []string{"--daemon=true", fmt.Sprintf("--cpus=%d", a.cfg.CPUs), fmt.Sprintf("--memory_mb=%d", a.cfg.MemoryMB),
		"--serial_number=" + group, "--start_webrtc=false", "--report_anonymous_usage_stats=n"}
	if display := a.cfg.Models[model]; display != "" {
		args = append(args, "--display0="+display)
	}
	// The device's processes stay in the cgroup of whatever starts them: under Graftdeck's own service a restart of
	// the service killed the device (a Windows 11 test PC, 12 Dec 2026: crosvm gone, cvd fleet "Unreachable"). With a user
	// systemd, the start runs in a scope of its own instead, as x86sim's devices do.
	line := `scope=; `
	if a.cfg.SystemdScope == "auto" {
		line += `if command -v systemd-run >/dev/null 2>&1 && systemctl --user show-environment >/dev/null 2>&1; then ` +
			`scope="systemd-run --user --scope --quiet --collect --unit=graftdeck-android-` + group + `"; fi; `
	}
	switch a.cfg.CrosvmSandbox {
	case "off":
		args = append(args, "--enable_sandbox=false")
	case "auto":
		// crosvm's minijail cannot bind-mount /usr/lib in WSL2 ("cannot mount '/usr/lib' as '/var/empty/usr/lib' with
		// flags 0x1001: Invalid argument", then VIRTUAL_DEVICE_BOOT_FAILED; a Windows 11 test PC, 12 Dec 2026); elsewhere it stays on
		line += `case "$(uname -r)" in *[Mm]icrosoft*|*WSL*) set -- --enable_sandbox=false;; *) set --;; esac; `
		return line + `exec $scope ` + a.groupCommand(group, "start", args...) + ` "$@"`
	}
	return line + `exec $scope ` + a.groupCommand(group, "start", args...)
}

func (a *Android) fleetCommand() string         { return "exec " + a.cvdArgs("fleet") }
func (a *Android) connect(serial string) string { return "exec " + a.adbArgs("connect", serial) }
func (a *Android) transports() string           { return "exec " + a.adbArgs("devices", "-l") }
func (a *Android) meminfoCommand() string {
	return "exec " + androidWords("cat", a.cfg.Pool.MeminfoPath)
}

func (a *Android) guest(transport, verb string, args ...string) string {
	return "exec " + a.adbArgs("-t", transport, "shell", androidWords(append([]string{verb}, args...)...))
}

func (a *Android) serialProperty(transport string) string {
	return a.guest(transport, "getprop", "ro.serialno")
}

func (a *Android) bootProperty(transport string) string {
	return a.guest(transport, "getprop", "sys.boot_completed")
}

func (a *Android) installAPK(transport, apk string) string {
	return "exec " + a.adbArgs("-t", transport, "install", "-r", apk)
}

func (a *Android) resolveApp(transport, pkg string) string {
	return a.guest(transport, "cmd", "package", "resolve-activity", "--brief",
		"-a", "android.intent.action.MAIN", "-c", "android.intent.category.LAUNCHER", pkg)
}

func (a *Android) startApp(transport, activity string) string {
	return a.guest(transport, "am", "start", "-W", "-n", activity)
}

func (a *Android) stopApp(transport, pkg string) string {
	return a.guest(transport, "am", "force-stop", pkg)
}

func (a *Android) uninstallApp(transport, pkg string) string {
	return "exec " + a.adbArgs("-t", transport, "uninstall", pkg)
}

func (a *Android) packages(transport, filter string) string {
	return a.guest(transport, "pm", "list", "packages", filter)
}

func (a *Android) appPID(transport, pkg string) string {
	return a.guest(transport, "pidof", "-s", pkg)
}

func (a *Android) appLogCommand(transport, pid string, lines int, follow bool) string {
	args := []string{"-t", transport, "logcat", "-v", "threadtime", "--pid=" + pid, "-t", strconv.Itoa(lines)}
	if follow {
		args[len(args)-2] = "-T"
	}
	return "exec " + a.adbArgs(args...)
}

func (a *Android) screenCommand(transport string) string {
	return "exec " + a.adbArgs("-t", transport, "exec-out", "screencap", "-p")
}

func (a *Android) inputCommand(transport string, args []string) string {
	return a.guest(transport, "input", args...)
}

func (a *Android) uiDumpCommand(transport, file string) string {
	return a.guest(transport, "uiautomator", "dump", file)
}

func (a *Android) uiReadCommand(transport, file string) string {
	// ADB's exec-out escapes the arguments after the command before passing them to the guest shell.
	return "exec " + a.adbArgs("-t", transport, "exec-out", "cat", file)
}

func (a *Android) uiRemoveCommand(transport, file string) string {
	return a.guest(transport, "rm", "-f", "--", file)
}

func (a *Android) openURLCommand(transport, url string) string {
	return a.guest(transport, "am", "start", "-a", "android.intent.action.VIEW", "-d", url) + " 2>&1"
}

func (a *Android) imagePath() string {
	return `$(p=` + shellPath(a.cfg.ImageDir) + `; if [ -d "$p/current" ]; then p="$p/current"; fi; cd "$p" && pwd -P)`
}

func (a *Android) imageProbe() string {
	return `p=` + a.imagePath() + ` || exit
if [ ! -x "$p/bin/launch_cvd" ] && [ ! -x "$p/bin/cvd_internal_start" ]; then
	echo "missing executable bin/cvd_internal_start or bin/launch_cvd in $p" >&2; exit 1
fi
if [ ! -s "$p/boot.img" ]; then echo "missing boot.img in $p" >&2; exit 1; fi
if [ -f "$p/.graftdeck-build" ]; then
	IFS= read -r build < "$p/.graftdeck-build" || exit
	if [ "$build" != ` + shellQuote(a.cfg.Build) + ` ]; then echo "fetched build is $build" >&2; exit 1; fi
fi
printf '%s
' "$p"`
}

func (a *Android) fetchCommand() string {
	return `set -eu
umask 077
root=` + shellPath(a.cfg.ImageDir) + `
mkdir -p "$root"
work=$(mktemp -d "$root/.fetch.XXXXXXXX")
keep=
trap 'if [ -z "$keep" ] && [ "$(readlink "$root/current" || :)" != "${work##*/}" ]; then rm -rf -- "$work"; fi' EXIT
trap 'exit 1' HUP INT TERM
` + a.cvdArgs("fetch", "--default_build="+a.cfg.Build) + ` --target_directory="$work"
{ [ -x "$work/bin/launch_cvd" ] || [ -x "$work/bin/cvd_internal_start" ]; } && [ -s "$work/boot.img" ] ||
	{ echo "Cuttlefish fetch did not produce host tools and boot.img" >&2; exit 1; }
printf '%s\n' ` + shellQuote(a.cfg.Build) + ` > "$work/.graftdeck-build"
old=$(readlink "$root/current" || :)
ln -s "${work##*/}" "$work/.current"
case "$(uname -s)" in
	Darwin|FreeBSD) mv -fh -- "$work/.current" "$root/current";;
	*) mv -Tf -- "$work/.current" "$root/current";;
esac
keep=1
case "$old" in .fetch.????????) case "$old" in */*) ;; *) rm -rf -- "$root/$old";; esac;; esac
printf 'Android image ready in %s\n' "$root/current"
`
}

func (a *Android) sdkProbe() string {
	return "sdk=" + shellPath(a.cfg.SDKDir) + ` && [ -d "$sdk/platforms" ] && [ -s "$sdk/licenses/android-sdk-license" ]`
}

func (a *Android) buildCommand(dir string) string {
	return "cd " + shellQuote(dir) + " && export ANDROID_HOME=" + shellPath(a.cfg.SDKDir) +
		` ANDROID_SDK_ROOT=` + shellPath(a.cfg.SDKDir) + ` && exec ./gradlew --no-daemon assembleDebug`
}

func (a *Android) buildProducts(dir string) string {
	return "cd " + shellQuote(dir) + ` && find . -type f -path '*/build/outputs/apk/*' -name '*.apk' -print0`
}

func (a *Android) builtManifest(apk string) string {
	return androidWords("unzip", "-p", apk, "AndroidManifest.xml")
}

func (a *Android) workspacePath(group string) string {
	return shellPath(path.Join(a.cfg.Workspace, group))
}

func (a *Android) syncCommand(group string) string {
	return "umask 077; dst=" + a.workspacePath(group) + `
mkdir -p "$dst" && [ -n "$(find "$dst" -prune -type d -user "$(id -u)" ! -perm -020 ! -perm -002 -print)" ] &&
tar -C "$dst" -xf - && cd "$dst" && pwd -P`
}

func (a *Android) runCommand(ctx context.Context, op, line string, stdin io.Reader, out io.Writer, max int64) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	argv := append(append([]string{}, a.cfg.Shell...), line)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.WaitDelay = 2 * time.Second
	stderr := &logx.Tail{Limit: 4096}
	var limit androidOutput
	if out != nil {
		limit = androidOutput{out: out, left: max, cancel: cancel}
		cmd.Stdout = &limit
	}
	cmd.Stdin, cmd.Stderr = stdin, stderr
	err := cmd.Run()
	if limit.exceeded {
		return androidOutputLimitError{op: op, max: max}
	}
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return fmt.Errorf("android %s: %w: %s", op, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

type androidOutputLimitError struct {
	op  string
	max int64
}

func (e androidOutputLimitError) Error() string {
	return fmt.Sprintf("android %s: engine output exceeds %d bytes", e.op, e.max)
}

func (a *Android) capture(ctx context.Context, op, line string, max int64) ([]byte, error) {
	var out bytes.Buffer
	err := a.runCommand(ctx, op, line, nil, &out, max)
	return out.Bytes(), err
}

func (a *Android) output(ctx context.Context, op, line string) (string, error) {
	out, err := a.capture(ctx, op, line, androidCommandBytes)
	if err != nil {
		err = fmt.Errorf("%w %s", err, strings.TrimSpace(string(out[max(0, len(out)-600):])))
	}
	return strings.TrimSpace(string(out)), err
}

const androidCommandBytes = 4 << 20
const androidStreamBytes = 32 << 20

type androidOutput struct {
	out      io.Writer
	left     int64
	cancel   context.CancelFunc
	exceeded bool
}

func (w *androidOutput) Write(p []byte) (int, error) {
	if int64(len(p)) > w.left {
		w.exceeded = true
		w.cancel()
		return 0, errors.New("engine output exceeds its limit")
	}
	n, err := w.out.Write(p)
	w.left -= int64(n)
	if err != nil {
		w.cancel()
	}
	return n, err
}

func (a *Android) stream(ctx context.Context, op, line string, w io.Writer) error {
	if w == nil {
		w = io.Discard
	}
	both := "{\n" + line + "\n} 2>&1"
	return a.runCommand(ctx, op, both, nil, w, androidStreamBytes)
}
