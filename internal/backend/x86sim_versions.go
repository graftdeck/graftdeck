package backend

import (
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// Runtimes, Xcode and the Apple Account through x86sim's own commands (x86sim help, 0.12.6):
//   runtime list [ios|tvos|watchos|all] | runtime fetch B | runtime delete B [--all] [--stop] [--yes] [--dry-run]
//   dev setup sdk --xip X       builds the dev SDK from an Xcode .xip on Linux
//   account login|logout|status, account download-xcode [VERSION]

var runtimeLineRe = regexp.MustCompile(`^(\S+)\s+(.+?)\s{2,}(\d+(?:\.\d+)?\s*[KMGT]B)(\s+\(downloaded\))?\s*$`)

// parseRuntimeList reads `x86sim runtime list` lines: "24B8117      iOS 27.2 Simulator Runtime   8.3 GB  (downloaded)".
func parseRuntimeList(out string) []RuntimeEntry {
	var rs []RuntimeEntry
	for _, l := range strings.Split(out, "\n") {
		m := runtimeLineRe.FindStringSubmatch(strings.TrimRight(l, " \r"))
		if m == nil || !ValidRuntimeBuild(m[1]) {
			continue
		}
		name := strings.TrimSuffix(strings.TrimSpace(m[2]), " Simulator Runtime")
		name = strings.ReplaceAll(name, " Simulator Runtime", "")
		lower := strings.ToLower(name)
		rs = append(rs, RuntimeEntry{Build: m[1], Name: name, Size: strings.TrimSpace(m[3]), Installed: m[4] != "",
			Beta: strings.Contains(lower, "beta") || strings.Contains(lower, "release candidate")})
	}
	return rs
}

var buildRe = regexp.MustCompile(`^[0-9]{2}[A-Z][0-9A-Za-z]{2,10}$`)

func ValidRuntimeBuild(build string) bool { return buildRe.MatchString(build) }

func (x *X86Sim) RuntimeCatalog(ctx context.Context) ([]RuntimeEntry, error) {
	out, err := x.sim(ctx, nil, "runtime", "list", "all")
	if err != nil {
		return nil, err
	}
	rs := parseRuntimeList(out)
	if len(rs) == 0 {
		return nil, fmt.Errorf("x86sim runtime list gave no runtimes: %s", truncate(tailStr(out, 300), 300))
	}
	return rs, nil
}

func (x *X86Sim) FetchRuntime(ctx context.Context, build string, w io.Writer) error {
	if !ValidRuntimeBuild(build) {
		return fmt.Errorf("%q is not a runtime build", build)
	}
	_, err := x.sim(ctx, w, "runtime", "fetch", build)
	return err
}

func (x *X86Sim) DeleteRuntime(ctx context.Context, build string, dryRun bool, w io.Writer) error {
	if !ValidRuntimeBuild(build) {
		return fmt.Errorf("%q is not a runtime build", build)
	}
	args := []string{"runtime", "delete", build, "--yes"}
	if dryRun {
		args = []string{"runtime", "delete", build, "--dry-run"}
	}
	_, err := x.sim(ctx, w, args...)
	return err
}

// InstallXcode copies the .xip into the engine's machine (through x86sim's shell, so it also works when x86sim runs in
// a container or a VM) and builds the dev SDK from it. The copy is removed afterwards.
func (x *X86Sim) InstallXcode(ctx context.Context, xip string, w io.Writer) error {
	f, err := os.Open(xip)
	if err != nil {
		return err
	}
	defer f.Close()
	name := filepath.Base(xip)
	if !regexp.MustCompile(`^[A-Za-z0-9._-]+\.xip$`).MatchString(name) {
		return fmt.Errorf("%s: an Xcode file is named like Xcode_27.2.xip", name)
	}
	// next to the sessions' workspace, never /tmp: x86sim's own rule (on many hosts /tmp is a small tmpfs)
	ws, err := x.workspaceDir(ctx)
	if err != nil {
		return err
	}
	dir := path.Join(path.Dir(ws), "graftdeck-xcode")
	dst := dir + "/" + name
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	// the .xip and the SDK built from it both need room: ask for twice its size
	out, code, err := x.sh(ctx, "mkdir -p "+shellQuote(dir)+" && df -Pk "+shellQuote(dir)+" | awk 'NR==2{print $4}'", nil, nil)
	if err != nil || code != 0 {
		return fmt.Errorf("checking free space in the engine failed (exit %d): %v", code, err)
	}
	var freeKB int64
	if _, err := fmt.Sscan(strings.TrimSpace(out), &freeKB); err == nil && freeKB*1024 < 2*fi.Size() {
		return fmt.Errorf("the engine has %d MB free in %s; installing %s (%d MB) needs about %d MB", freeKB>>10, dir, name, fi.Size()>>20, 2*fi.Size()>>20)
	}
	fmt.Fprintf(w, "copying %s into the engine (%s)…\n", name, dir)
	if _, code, err := x.sh(ctx, "cat > "+shellQuote(dst), f, w); err != nil || code != 0 {
		_, _, _ = x.sh(context.WithoutCancel(ctx), "rm -f "+shellQuote(dst), nil, io.Discard)
		return fmt.Errorf("copying the .xip into the engine failed (exit %d): %v", code, err)
	}
	fmt.Fprintln(w, "building the SDK from it (x86sim dev setup sdk --xip)…")
	_, err = x.sim(ctx, w, "dev", "setup", "sdk", "--xip", dst)
	_, _, _ = x.sh(context.WithoutCancel(ctx), "rm -f "+shellQuote(dst), nil, io.Discard)
	if err != nil {
		return err
	}
	// Xcode projects build with Swift Build and project.yml projects need XcodeGen first; without them a source build
	// stops with "Swift Build is not installed" / "XcodeGen is not installed" (a Windows 11 test PC, 12 Dec 2026)
	for _, tool := range xcodeBuildTools {
		fmt.Fprintf(w, "setting up %s for source builds (x86sim dev setup %s)…\n", tool, tool)
		if _, err := x.sim(ctx, w, "dev", "setup", tool); err != nil {
			return fmt.Errorf("the SDK is ready but %s is not: %w", tool, err)
		}
	}
	return nil
}

// xcodeBuildTools are the x86sim build tools set up with Xcode, in order.
var xcodeBuildTools = []string{"swiftbuild", "xcodegen"}

// AccountStatus is `x86sim account status`; it exits 1 when nobody is signed in, which is a state, not a failure.
func (x *X86Sim) AccountStatus(ctx context.Context) (string, error) {
	out, err := x.sim(ctx, nil, "account", "status")
	var lines []string
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "level=fatal") || strings.TrimSpace(l) == "" {
			continue // nerdctl's note about the exit code
		}
		lines = append(lines, l)
	}
	st := strings.Join(lines, "\n")
	if strings.Contains(st, "Apple Account:") {
		return st, nil
	}
	return st, err
}

func (x *X86Sim) DownloadXcode(ctx context.Context, version string, w io.Writer) error {
	args := []string{"account", "download-xcode"}
	if version != "" {
		if !regexp.MustCompile(`^[0-9]+(\.[0-9]+){0,2}( beta [0-9]+)?$`).MatchString(version) {
			return fmt.Errorf("%q is not an Xcode version", version)
		}
		args = append(args, version)
	}
	_, err := x.sim(ctx, w, args...)
	return err
}

func (x *X86Sim) SignInHint() string {
	return "Sign in once on the engine's machine: x86sim account login (password and two-factor code), or the Apple Account page of x86sim's own panel opened in a browser on that machine. Graftdeck never sees Apple credentials."
}

// EngineLoad reads /proc/loadavg and the CPU count where x86sim runs.
func (x *X86Sim) EngineLoad(ctx context.Context) (string, error) {
	out, code, err := x.sh(ctx, "cat /proc/loadavg; nproc", nil, nil)
	if err != nil || code != 0 {
		return "", fmt.Errorf("load: exit %d %v", code, err)
	}
	f := strings.Fields(out)
	if len(f) < 6 {
		return strings.TrimSpace(out), nil
	}
	return fmt.Sprintf("load %s %s %s on %s CPUs", f[0], f[1], f[2], f[len(f)-1]), nil
}
