package backend

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Sync copies a project with tar through the backend's shell; when the local tar fails, the error must carry tar's
// own message (it used to say only "exit status 2").
func TestX86SimSyncMissingProjectNamesTarsError(t *testing.T) {
	ws := t.TempDir()
	x := NewX86Sim([]string{"true"}, []string{"bash", "-c"}, ws, time.Minute)
	_, err := x.Sync(context.Background(), "s1", filepath.Join(t.TempDir(), "missing", "HelloWorld"))
	if err == nil {
		t.Fatal("Sync of a missing project succeeded")
	}
	// GNU tar and bsdtar word it differently; both prefix their own message with "tar: ".
	if !strings.Contains(err.Error(), "tar: ") || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("Sync error %q does not name tar's failure", err)
	}
}

func TestX86SimSyncCopiesTheProject(t *testing.T) {
	src := filepath.Join(t.TempDir(), "HelloWorld")
	if err := os.MkdirAll(filepath.Join(src, "HelloWorld.xcodeproj", "xcuserdata"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "project.yml"), []byte("name: HelloWorld\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "HelloWorld.xcodeproj", "xcuserdata", "u.plist"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	ws := t.TempDir()
	x := NewX86Sim([]string{"true"}, []string{"bash", "-c"}, ws, time.Minute)
	dir, err := x.Sync(context.Background(), "s1", src)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(ws, "s1", "HelloWorld"); dir != want {
		t.Fatalf("Sync dir = %s, want %s", dir, want)
	}
	if _, err := os.Stat(filepath.Join(dir, "project.yml")); err != nil {
		t.Fatalf("project.yml not copied: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "HelloWorld.xcodeproj", "xcuserdata")); !os.IsNotExist(err) {
		t.Fatalf("xcuserdata was copied (err %v), want it excluded", err)
	}
}

func TestAppPathFromBuildOutput(t *testing.T) {
	cases := []struct{ name, out, want string }{
		{"last line", "Compiling HelloWorld\nLinking\n/home/lab/w/HelloWorld/build/HelloWorld.app\n", "/home/lab/w/HelloWorld/build/HelloWorld.app"},
		{"product line wins", "product: /a/X.app\nsomething else\n", "/a/X.app"},
		{"trailing slash and blank lines", "done\n/b/Y.app/\n\n", "/b/Y.app"},
		{"progress with carriage returns", "[1/3] a\r[2/3] b\r/c/Z.app\n", "/c/Z.app"},
		{"last line is not an app", "/c/Z.app\nerror: signing failed\n", ""},
		{"empty", "", ""},
	}
	for _, c := range cases {
		scan := buildProduct{limit: 6000}
		for i := range len(c.out) {
			scan.Write([]byte{c.out[i]})
		}
		if got := scan.path(); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// A process left running with the caller's stdout (under FEX a FEXServer did this, issue #21) must not keep Boot from
// returning: through `nerdctl exec` it used to wait the whole boot_wait.
func TestX86SimBootReturnsWhileThePhoneKeepsRunning(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "x86sim")
	script := "#!/bin/bash\n# start ID --wait N: leave a background process holding stdout, as the FEXServer did\n" +
		"[ \"$1 $3 $4\" = \"--phone wait home\" ] && { echo home; exit 0; }\n" +
		"[ \"$1\" = start ] || exit 2\n( sleep 20 ) &\necho \"booting (pid $!)\"\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	x := NewX86Sim([]string{fake}, []string{"bash", "-c"}, filepath.Join(dir, "ws"), time.Minute)
	x.ShellBin = fake
	start := time.Now()
	if err := x.Boot(context.Background(), Device{ID: "s1"}); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("Boot took %s: it waited for the background process", d)
	}
}

func TestX86SimBootFailureCarriesStartsOutput(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "x86sim")
	if err := os.WriteFile(fake, []byte("#!/bin/bash\necho 'no such device: s9' >&2\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	x := NewX86Sim([]string{fake}, []string{"bash", "-c"}, filepath.Join(dir, "ws"), time.Minute)
	x.ShellBin = fake
	err := x.Boot(context.Background(), Device{ID: "s9"})
	if err == nil || !strings.Contains(err.Error(), "exited 3") || !strings.Contains(err.Error(), "no such device: s9") {
		t.Fatalf("Boot error = %v", err)
	}
}

// Boot returns only after the home screen: `start --wait` alone returns while the phone is still starting, and an
// install then finds no device answering.
func TestX86SimBootWaitsForTheHomeScreen(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "engine's x86sim")
	calls := filepath.Join(dir, "calls")
	script := "#!/bin/bash\necho \"$*\" >> " + calls + "\ncase \"$1 $3 $4\" in\n" +
		"  \"start --wait \"*) echo starting ;;\n" +
		"  \"--phone wait home\") echo home ;;\n" +
		"  *) echo \"unexpected: $*\" >&2; exit 2 ;;\nesac\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	x := NewX86Sim([]string{fake}, []string{"bash", "-c"}, filepath.Join(dir, "engine's workspace"), 90*time.Second)
	x.ShellBin = fake
	if err := x.Boot(context.Background(), Device{ID: "John's phone"}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(calls)
	if got, want := strings.TrimSpace(string(b)), "start John's phone --wait 90\n--phone John's phone wait home 90"; got != want {
		t.Fatalf("x86sim calls:\n%s\nwant:\n%s", got, want)
	}
}

// Build returns when `x86sim dev build` returns even if it leaves a helper holding its output, and reads the .app path
// and the bundle id from what the build printed.
func TestX86SimBuildReturnsAndFindsTheApp(t *testing.T) {
	dir := t.TempDir()
	ws := filepath.Join(dir, "engine's ws")
	app := filepath.Join(ws, "s1", "out", "HelloWorld.app")
	if err := os.MkdirAll(app, 0o755); err != nil {
		t.Fatal(err)
	}
	plist := `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>CFBundleIdentifier</key><string>lab.x</string></dict></plist>`
	if err := os.WriteFile(filepath.Join(app, "Info.plist"), []byte(plist), 0o644); err != nil {
		t.Fatal(err)
	}
	fake := filepath.Join(dir, "x86sim")
	script := "#!/bin/bash\n[ \"$1 $2\" = \"dev build\" ] || exit 2\n( sleep 20 ) &\necho Compiling\necho product: " + shellQuote(app) + "\nhead -c 100000 /dev/zero\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ws, "s1"), 0o755); err != nil {
		t.Fatal(err)
	}
	x := NewX86Sim([]string{fake}, []string{"bash", "-c"}, ws, time.Minute)
	x.ShellBin = fake
	start := time.Now()
	var log strings.Builder
	res, err := x.Build(context.Background(), "s1", Device{ID: "d"}, filepath.Join(ws, "s1", "John's app"), "HelloWorld", &log)
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("Build took %s: it waited for the helper", d)
	}
	if res.App != app || res.BundleID != "lab.x" || !strings.Contains(log.String(), "Compiling") {
		t.Fatalf("Build = %+v, log %q", res, log.String())
	}
}

// Release ends the device's boot waiters left inside the container (they outlive Graftdeck's side of the exec) and then
// deletes the device; it never kills its own shell, and leaves other devices' waiters alone.
func TestX86SimReleaseStopsLeftoverWaiters(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "x86sim")
	calls := filepath.Join(dir, "calls")
	os.WriteFile(fake, []byte("#!/bin/bash\necho \"$*\" >> "+calls+"\n"), 0o755)
	x := NewX86Sim([]string{fake}, []string{"bash", "-c"}, dir, time.Minute)
	x.ShellBin = fake
	// "; true" keeps bash itself (with these arguments) as the process; a lone command would exec into sleep
	mine := exec.Command("bash", "-c", "sleep 30; true", "--phone", "sREL1", "wait", "home")
	other := exec.Command("bash", "-c", "sleep 30; true", "--phone", "sOTHER", "wait", "home")
	for _, c := range []*exec.Cmd{mine, other} {
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
	}
	defer other.Process.Kill()
	done := make(chan error, 1)
	go func() { done <- mine.Wait() }()
	if err := x.Release(context.Background(), Device{ID: "sREL1"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		mine.Process.Kill()
		t.Fatal("the device's waiter is still running after Release")
	}
	if other.ProcessState != nil {
		t.Fatal("another device's waiter was stopped")
	}
	b, _ := os.ReadFile(calls)
	if !strings.Contains(string(b), "device delete sREL1 --stop") {
		t.Fatalf("x86sim calls: %q", b)
	}
	if err := x.Release(context.Background(), Device{ID: "s; rm -rf /"}); err == nil {
		t.Fatal("a device id with shell syntax was used")
	}
}
