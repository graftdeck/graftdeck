package backend

import (
	"context"
	"crypto/md5"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/store"
)

func TestX86SimRoomUsesNativeQueueAndKeepsHomeWaitSeparate(t *testing.T) {
	for _, mode := range []string{"admitted", "timeout", "fail fast", "cancelled", "unknown position"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("TEST_ROOM_DIR", dir)
			fake := filepath.Join(dir, "x86sim")
			script := `#!/bin/sh
echo "$*" >> "$TEST_ROOM_DIR/calls"
case "$1 $2" in
'start s1')
    if [ "$4" = 0 ]; then echo 'host limit reached: RAM reserved' >&2; exit 1; fi
    until [ -f "$TEST_ROOM_DIR/grant" ]; do sleep 0.05; done ;;
'limits --json') cat "$TEST_ROOM_DIR/status" ;;
'limits cancel') printf '%s' "$3" > "$TEST_ROOM_DIR/cancelled" ;;
'--phone s1')
    case "$3" in
        wait) [ "$5" = 9 ] || exit 2; sleep 0.7 ;;
        snapshot) echo ` + shellQuote(usableHomeSnapshot) + ` ;;
    esac ;;
*) exit 2 ;;
esac
`
			if err := os.WriteFile(fake, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			status := `{"can_boot":false,"reasons":["RAM reserved"],"waiting":[{"id":"native-ticket","phones":["s1"],"place":3,"waited_ms":400}]}`
			if mode == "unknown position" {
				status = `{"can_boot":false,"reasons":["RAM reserved"]}`
			}
			if err := os.WriteFile(filepath.Join(dir, "status"), []byte(status), 0o600); err != nil {
				t.Fatal(err)
			}
			x := NewX86Sim([]string{fake}, []string{"sh", "-c"}, dir, 9*time.Second)
			x.ShellBin = fake
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			report := make(chan *store.RoomWaiting, 8)
			result := make(chan error, 1)
			budget := 1100 * time.Millisecond
			if mode == "fail fast" {
				budget = 0
			}
			go func() {
				result <- x.BootWithRoom(ctx, Device{ID: "s1"}, time.Now().Add(budget), func(w *store.RoomWaiting) { report <- w })
			}()
			if mode != "fail fast" {
				select {
				case w := <-report:
					if w == nil || w.For != "iphone" || !strings.Contains(w.Reason, "RAM reserved") || w.Since.IsZero() {
						t.Fatalf("queue report: %+v", w)
					}
					if mode == "unknown position" && w.Ahead != nil || mode != "unknown position" && (w.Ahead == nil || *w.Ahead != 2) {
						t.Fatalf("wrong x86sim position: %+v", w)
					}
				case <-time.After(3 * time.Second):
					t.Fatal("native queue was never visible")
				}
			}
			if mode == "admitted" {
				if err := os.WriteFile(filepath.Join(dir, "grant"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "cancelled" {
				cancel()
			}
			select {
			case err := <-result:
				switch mode {
				case "admitted":
					if err != nil {
						t.Fatal(err)
					}
				case "cancelled":
					if !errors.Is(err, context.Canceled) {
						t.Fatalf("open returned %v", err)
					}
				case "fail fast":
					if err == nil || !strings.Contains(err.Error(), "host limit reached: RAM reserved") {
						t.Fatalf("open returned %v", err)
					}
				default:
					if err == nil || !strings.Contains(err.Error(), "timed out waiting") || !strings.Contains(err.Error(), "RAM reserved") {
						t.Fatalf("open returned %v", err)
					}
				}
			case <-time.After(4 * time.Second):
				t.Fatal("boot did not return")
			}
			if mode == "timeout" || mode == "cancelled" {
				data, err := os.ReadFile(filepath.Join(dir, "cancelled"))
				if err != nil || string(data) != "native-ticket" {
					t.Fatalf("cancelled ticket = %q, %v", data, err)
				}
			}
		})
	}
}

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
		"[ \"$1 $3 $4\" = \"--phone snapshot --json\" ] && { echo " + shellQuote(usableHomeSnapshot) + "; exit 0; }\n" +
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

const usableHomeSnapshot = `{"schema":1,"phone":"s1","front":["com.apple.springboard"],"elements":[{"app":"com.apple.springboard","layer":"home","role":"icon","label":"Safari"}]}`

// Boot returns only after the home screen: `start --wait` alone returns while the phone is still starting, and an
// install then finds no device answering.
func TestX86SimBootWaitsForTheHomeScreen(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "engine's x86sim")
	calls := filepath.Join(dir, "calls")
	script := "#!/bin/bash\necho \"$*\" >> " + calls + "\ncase \"$1 $3 $4\" in\n" +
		"  \"start --wait \"*) echo starting ;;\n" +
		"  \"--phone wait home\") echo home ;;\n" +
		"  \"--phone snapshot --json\") echo " + shellQuote(strings.Replace(usableHomeSnapshot, `"s1"`, `"John's phone"`, 1)) + " ;;\n" +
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
	if got, want := strings.TrimSpace(string(b)), "start John's phone --wait 90\n--phone John's phone wait home 90\n--phone John's phone snapshot --json"; got != want {
		t.Fatalf("x86sim calls:\n%s\nwant:\n%s", got, want)
	}
}

func TestX86SimColdBootWaitsForLabelledHomeIcons(t *testing.T) {
	dir := t.TempDir()
	bin, calls := filepath.Join(dir, "x86sim"), filepath.Join(dir, "calls")
	script := `#!/bin/sh
case "$1 $3 $4" in
  'start --wait 60'|'--phone wait home') exit 0 ;;
  '--phone snapshot --json')
    test "$2" = s1 || exit 2
    echo snapshot >> ` + shellQuote(calls) + `
    case $(wc -l < ` + shellQuote(calls) + ` | tr -d ' ') in
      1) echo '{"schema":1,"phone":"s1","front":["com.apple.springboard"],"elements":[{"app":"com.apple.springboard","layer":"home","role":"pageindicator","label":"Page 1 of 2"},{"app":"com.apple.springboard","layer":"home","role":"icon"}]}' ;;
      2) echo '{"schema":1,"phone":"s1","front":["com.apple.Preferences"],"elements":[{"app":"com.apple.Preferences","layer":"app","role":"icon","label":"Settings"}]}' ;;
      *) echo ` + shellQuote(usableHomeSnapshot) + ` ;;
    esac ;;
  *) exit 2 ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	x := NewX86Sim([]string{bin}, []string{"sh", "-c"}, filepath.Join(dir, "ws"), time.Minute)
	x.ShellBin = bin
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := x.Boot(ctx, Device{ID: "s1"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(calls); string(got) != "snapshot\nsnapshot\nsnapshot\n" {
		t.Fatalf("boot returned before labelled home icons, snapshot calls: %q", got)
	}
}

// An Apple TV's home screen (tvOS's HeadBoard) lists its apps as elements, not icons; SpringBoard's elements other
// than icons, such as its page indicator, still do not count.
func TestX86SimHomeIconsOnAppleTV(t *testing.T) {
	for _, tc := range []struct {
		name, snapshot string
		ready          bool
	}{
		{"tvOS home", `{"schema":1,"phone":"tv1","front":["com.apple.HeadBoard"],"elements":[{"app":"com.apple.TVSystemUIService","layer":"status","role":"button","label":"Network"},{"app":"com.apple.HeadBoard","layer":"home","role":"element","label":"Settings"}]}`, true},
		{"tvOS home without a label", `{"schema":1,"phone":"tv1","front":["com.apple.HeadBoard"],"elements":[{"app":"com.apple.HeadBoard","layer":"home","role":"element","label":" "}]}`, false},
		{"tvOS status bar only", `{"schema":1,"phone":"tv1","front":["com.apple.HeadBoard"],"elements":[{"app":"com.apple.TVSystemUIService","layer":"status","role":"button","label":"Network"}]}`, false},
		{"SpringBoard element", `{"schema":1,"phone":"tv1","front":["com.apple.springboard"],"elements":[{"app":"com.apple.springboard","layer":"home","role":"element","label":"Page 1 of 2"}]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "x86sim")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\necho "+shellQuote(tc.snapshot)+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			x := NewX86Sim([]string{bin}, []string{"sh", "-c"}, filepath.Join(dir, "ws"), time.Minute)
			ready, err := x.homeIcons(t.Context(), "tv1")
			if err != nil || ready != tc.ready {
				t.Fatalf("homeIcons = %v, %v; want %v", ready, err, tc.ready)
			}
		})
	}
}

func TestX86SimColdBootReadinessTimeout(t *testing.T) {
	for _, tc := range []struct{ name, probe, diagnostic string }{
		{"page-control-only", `echo '{"schema":1,"phone":"s1","front":["com.apple.springboard"],"elements":[{"layer":"home","role":"pageindicator","label":"Page 1 of 2"}]}'`, "home-screen app icons"},
		{"output-limit", "echo " + shellQuote(usableHomeSnapshot+strings.Repeat(" ", 1024)), "output limit"},
		{"blocked-stdout", "( sleep 3 ) &", "home-screen app icons"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "x86sim")
			script := "#!/bin/sh\ncase \"$3\" in\n--wait|wait) exit 0 ;;\nsnapshot) " + tc.probe + " ;;\n*) exit 2 ;;\nesac\n"
			if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			cfg, err := config.Parse([]byte(`{"backend":{"x86sim":{"home_ready_timeout":"400ms","home_ready_poll":"10ms"}}}`))
			if err != nil {
				t.Fatal(err)
			}
			cfg.Paths.Home, cfg.Paths.Sessions = dir, filepath.Join(dir, "sessions")
			x := NewX86Sim([]string{bin}, []string{"sh", "-c"}, dir, time.Minute)
			x.ShellBin, x.MCPEventBytes = bin, 1024
			x.ConfigurePool(cfg)
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			start := time.Now()
			err = x.Boot(ctx, Device{ID: "s1"})
			if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), tc.diagnostic) || time.Since(start) >= 2*time.Second {
				t.Fatalf("boot returned %v after %s", err, time.Since(start))
			}
		})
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
	const scheme = "John's Tests"
	script := "#!/bin/bash\n[ \"$1 $2\" = \"dev build\" ] || exit 2\n[ \"$XCODE_SCHEME\" = " + shellQuote(scheme) +
		" ] || { echo wrong scheme; exit 3; }\n( sleep 20 ) &\necho \"== build $XCODE_SCHEME (generic/platform=iOS Simulator, Debug)\"\necho Compiling\necho product: " + shellQuote(app) + "\nhead -c 100000 /dev/zero\n"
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
	res, err := x.Build(context.Background(), "s1", Device{ID: "d"}, filepath.Join(ws, "s1", "John's app"), scheme, &log)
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

func TestX86SimBuildStreamsTheLogWhileBuilding(t *testing.T) {
	dir := t.TempDir()
	app := filepath.Join(dir, "s1", "HelloWorld.app")
	logPath := filepath.Join(dir, "s1", "build.log")
	finished := filepath.Join(dir, "finished")
	bin := filepath.Join(dir, "x86sim")
	writeAndroidFile(t, filepath.Join(app, "Info.plist"), []byte("<plist><dict><key>CFBundleIdentifier</key><string>lab.x</string></dict></plist>"), 0o600)
	writeAndroidFile(t, logPath, []byte("previous build\n"), 0o600)
	script := "#!/bin/sh\necho Compiling\nsleep 3\necho Linking >&2\nprintf 'product: %s' " + shellQuote(app) + "\ntouch " + shellQuote(finished) + "\n"
	writeAndroidFile(t, bin, []byte(script), 0o700)
	x := NewX86Sim(nil, []string{"sh", "-c"}, dir, time.Minute)
	x.ShellBin = bin
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var log timedBuildLog
	res, err := x.Build(ctx, "s1", Device{}, dir, "", &log)
	if err != nil || res.App != app || res.BundleID != "lab.x" || res.LogPath != logPath {
		t.Fatalf("Build = %+v, %v", res, err)
	}
	file, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if want := "Compiling\nLinking\nproduct: " + app; log.buf.String() != want || string(file) != want {
		t.Fatalf("writer got %q, file contains %q, want %q", log.buf.String(), file, want)
	}
	end, err := os.Stat(finished)
	if err != nil {
		t.Fatal(err)
	}
	if log.firstLine.IsZero() || !log.firstLine.Before(end.ModTime()) {
		t.Fatalf("first log line arrived at %s, build finished at %s", log.firstLine, end.ModTime())
	}
}

func TestX86SimBuildMetro(t *testing.T) {
	ws, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(ws, "x86sim")
	calls := filepath.Join(ws, "calls")
	active := filepath.Join(ws, "active-metro")
	marker := filepath.Join(ws, ".metro-project")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$CALLS"
case "$1 $2" in
"dev build")
  [ ! -f "$5/build-fails" ] || { echo 'native build failed' >&2; exit 2; }
  # as x86sim's dev build does: the app's path alone, as the last line on stdout
  printf '%s/App.app\n' "${5%/*}";;
"dev metro")
  if [ "$4" = --stop ]; then
    [ "$(cat "$ACTIVE")" = "$3" ] || exit 3
    rm "$ACTIVE"
  elif [ -f "$ACTIVE" ]; then
    echo 'Metro already answers on localhost:8081'
  else
    [ ! -f "$3/metro-fails" ] || { echo 'packager failed to start' >&2; exit 4; }
    printf '%s' "$3" > "$ACTIVE"
    echo 'Metro: http://localhost:8081'
  fi;;
*) exit 5;;
esac
`
	writeAndroidFile(t, bin, []byte(script), 0o700)
	x := NewX86Sim(nil, []string{"env", "CALLS=" + calls, "ACTIVE=" + active, "sh", "-c"}, ws, time.Minute)
	x.ShellBin = bin
	newProject := func(session, manifest string) string {
		t.Helper()
		dir := filepath.Join(ws, session, "John's app")
		writeAndroidFile(t, filepath.Join(dir, "package.json"), []byte(manifest), 0o600)
		writeAndroidFile(t, filepath.Join(ws, session, "App.app", "Info.plist"),
			[]byte("<plist><dict><key>CFBundleIdentifier</key><string>dev.app</string></dict></plist>"), 0o600)
		return dir
	}
	const rn = `{"dependencies":{"react-native":"0.89.0"}}`
	first, second := newProject("s1", rn), newProject("s2", rn)
	expo := newProject("s3", `{"devDependencies":{"expo":"*"}}`)
	android := newProject("s4", `{"dependencies":{"react":"*"}}`)
	writeAndroidFile(t, filepath.Join(android, "build.gradle"), nil, 0o600)
	broken := newProject("s5", rn)
	writeAndroidFile(t, filepath.Join(broken, "build-fails"), nil, 0o600)
	failingMetro := newProject("s6", rn)
	writeAndroidFile(t, filepath.Join(failingMetro, "metro-fails"), nil, 0o600)
	for _, tc := range []struct {
		name, project, metroCalls, owner, wantErr string
		logLines                                  []string
		untrackedMetro                            bool
	}{
		{name: "React Native", project: first, metroCalls: "dev metro " + first + "\n", owner: first,
			logLines: []string{"Metro: http://localhost:8081"}},
		{name: "reuse the same project", project: first, metroCalls: "dev metro " + first + "\n", owner: first,
			logLines: []string{"Metro already answers on localhost:8081"}},
		{name: "switch React Native projects", project: second, metroCalls: "dev metro " + first + " --stop\ndev metro " + second + "\n", owner: second,
			logLines: []string{"Switching Metro from " + first + " to " + second, "other sessions on this engine", "Metro: http://localhost:8081"}},
		{name: "Expo dev dependency", project: expo, metroCalls: "dev metro " + second + " --stop\ndev metro " + expo + "\n", owner: expo},
		{name: "Android only", project: android, owner: expo},
		{name: "native build failure", project: broken, wantErr: "native build failed", owner: expo},
		{name: "Metro start failure", project: failingMetro, metroCalls: "dev metro " + expo + " --stop\ndev metro " + failingMetro + "\n",
			wantErr: "Metro start failed for " + failingMetro, logLines: []string{"packager failed to start"}},
		{name: "untracked Metro", project: first, metroCalls: "dev metro " + first + "\n",
			wantErr: "port 8081 is already serving an unverified project", untrackedMetro: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeAndroidFile(t, calls, nil, 0o600)
			if tc.untrackedMetro {
				writeAndroidFile(t, active, []byte("another project"), 0o600)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			sessionDir := filepath.Dir(tc.project)
			var log strings.Builder
			res, err := x.Build(ctx, filepath.Base(sessionDir), Device{}, tc.project, "", &log)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || res.App != "" {
					t.Fatalf("Build = %+v, %v, want failure containing %q\n%s", res, err, tc.wantErr, log.String())
				}
			} else if err != nil || res.App != filepath.Join(sessionDir, "App.app") || res.BundleID != "dev.app" {
				t.Fatalf("Build = %+v, %v\n%s", res, err, log.String())
			}
			for _, line := range tc.logLines {
				if !strings.Contains(log.String(), line) {
					t.Errorf("build log missing %q\n%s", line, log.String())
				}
			}
			if got, err := os.ReadFile(calls); err != nil || string(got) != "dev build --platform ios "+tc.project+"\n"+tc.metroCalls {
				t.Errorf("x86sim calls = %q, %v, want dev build followed by %q", got, err, tc.metroCalls)
			}
			if got, err := os.ReadFile(marker); tc.owner == "" {
				if !errors.Is(err, os.ErrNotExist) {
					t.Errorf("Metro record = %q, %v, want no record", got, err)
				}
			} else if err != nil || string(got) != tc.owner {
				t.Errorf("Metro record = %q, %v, want %q", got, err, tc.owner)
			}
		})
	}
}

type timedBuildLog struct {
	buf       strings.Builder
	firstLine time.Time
}

func (l *timedBuildLog) Write(p []byte) (int, error) {
	n, err := l.buf.Write(p)
	if l.firstLine.IsZero() && strings.Contains(l.buf.String(), "\n") {
		l.firstLine = time.Now()
	}
	return n, err
}

func TestX86SimRefusesAProductIfTheBuilderIgnoredTheScheme(t *testing.T) {
	ws := t.TempDir()
	if err := os.Mkdir(filepath.Join(ws, "s1"), 0700); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "x86sim")
	script := "#!/bin/sh\nprintf '== build Default (iphonesimulator, Debug)\\nproduct: %s\\n' " + shellQuote(filepath.Join(ws, "s1", "Default.app")) + "\n"
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	x := NewX86Sim([]string{bin}, []string{"sh", "-c"}, ws, time.Minute)
	x.ShellBin = bin
	res, err := x.Build(t.Context(), "s1", Device{}, ws, "UITests", &strings.Builder{})
	if err == nil || !strings.Contains(err.Error(), `did not confirm building scheme "UITests"`) || res.App != "" {
		t.Fatalf("the default product must not be installed when a different scheme was requested: %+v, %v", res, err)
	}
}

// A plain Xcode project is built as Xcode's Run builds it: with the scheme's own build configuration (no forced
// -configuration Debug, which apps with configurations such as Development do not have), under `x86sim dev env`, in
// x86sim's DerivedData folder, and the .app is the product even when other products are named after it. Projects that
// x86sim's other builders prepare first (here XcodeGen) and hosts where `dev env` fails keep `x86sim dev build`.
func TestX86SimBuildsAnXcodeProjectWithTheSchemesConfiguration(t *testing.T) {
	home, ws := t.TempDir(), t.TempDir()
	calls := filepath.Join(t.TempDir(), "calls")
	fake := filepath.Join(t.TempDir(), "x86sim")
	script := `#!/bin/bash
echo "$*" >> ` + shellQuote(calls) + `
case "$1 $2" in
"dev env") [ -e "$HOME/no-dev-env" ] && { echo "swift is not set up" >&2; exit 1; }; echo "export GD_DEV_ENV='from dev env'";;
"dev build") echo "== build via dev build"; echo "product: $APP";;
"tool xcodebuild")
  [ "$GD_DEV_ENV" = "from dev env" ] || { echo "xcodebuild ran without dev env"; exit 5; }
  for a in "$@"; do [ "$a" = -configuration ] && { echo "a configuration was forced"; exit 4; }; done
  if [ "$5" = -list ]; then echo '{"project":{"schemes":["Widget","App"]}}'; exit 0; fi
  [ "$6" = App ] && [ "${10}" = "$WANT_DD" ] && [ "${11}" = build ] || { echo "unexpected build: $*"; exit 6; }
  echo "Compiling App"; echo "product: $APP"; echo "product: $WANT_DD/Build/Products/Development-iphonesimulator/Lib.framework";;
*) exit 2;;
esac
`
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(ws, "s1", "src")
	if err := os.MkdirAll(filepath.Join(project, "App.xcodeproj"), 0o755); err != nil {
		t.Fatal(err)
	}
	// DerivedData is named after the project's real path, as the test run and the product check see it (macOS's
	// temporary folder is behind a symlink)
	project, err := filepath.EvalSymlinks(project)
	if err != nil {
		t.Fatal(err)
	}
	dd := x86DerivedData(home, filepath.Join(project, "App.xcodeproj"))
	app := filepath.Join(dd, "Build/Products/Development-iphonesimulator/App.app")
	writeAndroidFile(t, filepath.Join(app, "Info.plist"), []byte("<plist><dict><key>CFBundleIdentifier</key><string>dev.app</string></dict></plist>"), 0o600)
	x := NewX86Sim(nil, []string{"env", "HOME=" + home, "APP=" + app, "WANT_DD=" + dd, "bash", "-c"}, ws, time.Minute)
	x.ShellBin = fake
	build := func(scheme string) (BuildResult, string, error) {
		os.Remove(calls)
		var log strings.Builder
		res, err := x.Build(t.Context(), "s1", Device{}, project, scheme, &log)
		got, _ := os.ReadFile(calls)
		return res, log.String() + "\n-- calls --\n" + string(got), err
	}

	res, log, err := build("")
	if err != nil || res.App != app || res.BundleID != "dev.app" || !strings.Contains(log, "the scheme's build configuration") ||
		strings.Contains(log, "dev build") || strings.Contains(log, "dev metro") {
		t.Fatalf("plain Xcode project: %+v, %v\n%s", res, err, log)
	}
	// a named scheme is confirmed without listing the project's schemes
	if res, log, err := build("App"); err != nil || res.App != app || strings.Contains(log, "-list") {
		t.Fatalf("named scheme: %+v, %v\n%s", res, err, log)
	}
	// without x86sim's Swift Build environment the build goes to dev build, and says why
	writeAndroidFile(t, filepath.Join(home, "no-dev-env"), nil, 0o600)
	if res, log, err := build(""); err != nil || res.App != app || !strings.Contains(log, "swift is not set up") ||
		!strings.Contains(log, "== build via dev build") || strings.Contains(log, "tool xcodebuild") {
		t.Fatalf("dev env failure: %+v, %v\n%s", res, err, log)
	}
	os.Remove(filepath.Join(home, "no-dev-env"))
	// XcodeGen (project.yml) is prepared by x86sim's own builder
	writeAndroidFile(t, filepath.Join(project, "project.yml"), []byte("targets:\n"), 0o600)
	if res, log, err := build(""); err != nil || res.App != app || strings.Contains(log, "tool xcodebuild") || strings.Contains(log, "dev env") {
		t.Fatalf("XcodeGen project: %+v, %v\n%s", res, err, log)
	}
}

// A build whose build system crashed and left a broken module cache (12 Dec 2026: "Build again" failed on a
// half-written module) is cleaned like Xcode's Clean Build Folder, keeping the fetched packages, and built once more.
func TestX86SimBuildRecoversFromABrokenModuleCache(t *testing.T) {
	home, ws := t.TempDir(), t.TempDir()
	project := filepath.Join(ws, "s1", "src")
	if err := os.MkdirAll(filepath.Join(project, "App.xcodeproj"), 0o755); err != nil {
		t.Fatal(err)
	}
	project, err := filepath.EvalSymlinks(project)
	if err != nil {
		t.Fatal(err)
	}
	dd := x86DerivedData(home, filepath.Join(project, "App.xcodeproj"))
	app := filepath.Join(dd, "Build/Products/Development-iphonesimulator/App.app")
	fake := filepath.Join(t.TempDir(), "x86sim")
	script := `#!/bin/bash
case "$1 $2" in
"dev env") echo "export GD_DEV_ENV=1";;
"tool xcodebuild")
  if [ ! -e "$HOME/crashed" ]; then
    touch "$HOME/crashed"; mkdir -p "$DD/Build/Intermediates.noindex" "$DD/ModuleCache.noindex/X" "$DD/SourcePackages/checkouts"
    echo "fatal error: file '$DD/ModuleCache.noindex/X/ObjectiveC.pcm' is not a valid module file: file too small to contain precompiled file magic"
    exit 65
  fi
  [ -e "$DD/Build" ] || [ -e "$DD/ModuleCache.noindex" ] && { echo "not cleaned"; exit 7; }
  [ -d "$DD/SourcePackages/checkouts" ] || { echo "the fetched packages went too"; exit 8; }
  mkdir -p "$APP" && printf '<plist><dict><key>CFBundleIdentifier</key><string>dev.app</string></dict></plist>' > "$APP/Info.plist"
  echo "product: $APP";;
*) exit 2;;
esac
`
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	x := NewX86Sim(nil, []string{"env", "HOME=" + home, "APP=" + app, "DD=" + dd, "bash", "-c"}, ws, time.Minute)
	x.ShellBin = fake
	var log strings.Builder
	res, err := x.Build(t.Context(), "s1", Device{}, project, "App", &log)
	if err != nil || res.App != app || res.BundleID != "dev.app" ||
		!strings.Contains(log.String(), "graftdeck: the build system crashed or left a broken module cache; cleared Build, ModuleCache.noindex") {
		t.Fatalf("recovery: %+v, %v\n%s", res, err, log.String())
	}
}

// x86DerivedData is Xcode's (and x86sim's) DerivedData folder of a project or workspace: <Name>-<MD5 of its path,
// each half as 14 letters>.
func x86DerivedData(home, container string) string {
	sum := md5.Sum([]byte(container))
	base26 := func(v uint64) string {
		var out [14]byte
		for i := len(out) - 1; i >= 0; i-- {
			out[i] = byte('a' + v%26)
			v /= 26
		}
		return string(out[:])
	}
	name := strings.TrimSuffix(filepath.Base(container), filepath.Ext(container))
	return filepath.Join(home, "Library/Developer/Xcode/DerivedData", name+"-"+base26(binary.BigEndian.Uint64(sum[:8]))+base26(binary.BigEndian.Uint64(sum[8:])))
}

func TestX86SimDeviceCreateUsesTheRequestedRuntime(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	script := "printf '%s\\n' \"$@\" > " + shellQuote(calls) +
		"; if [ \"$6\" = invalid ]; then echo 'runtime unavailable' >&2; exit 1; fi"
	x := NewX86Sim([]string{"sh", "-c", script, "x86sim"}, nil, dir, time.Minute)
	for runtime, argv := range map[string]string{
		"":        "device\ncreate\n--model\niPhone 17 Pro\nss1\n",
		"24B8117": "device\ncreate\n--model\niPhone 17 Pro\n--ios\n24B8117\nss1\n",
	} {
		d, err := x.Create(t.Context(), "s1", Target{Device: "iPhone 17 Pro", Runtime: runtime})
		if err != nil || d.ID == "" || d.Runtime != runtime {
			t.Fatalf("create runtime %q: %+v, %v", runtime, d, err)
		}
		if b, err := os.ReadFile(calls); err != nil || string(b) != argv {
			t.Fatalf("device create args: %q, %v", b, err)
		}
	}
	if d, err := x.Create(t.Context(), "s1", Target{Device: "iPhone 17 Pro", Runtime: "invalid"}); d.ID != "" || err == nil ||
		!strings.Contains(err.Error(), `with runtime "invalid"`) || !strings.Contains(err.Error(), "runtime unavailable") {
		t.Fatalf("unavailable runtime must fail without a fallback: %+v, %v", d, err)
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

// x86sim 0.13.0 exits 3 from `device delete` when it deleted the device but left a root-owned work folder behind:
// the session's close must not fail then; it must still fail when the device is still listed.
func TestX86SimReleaseAcceptsADeleteThatOnlyLeftFilesBehind(t *testing.T) {
	for _, tc := range []struct {
		listed string
		ok     bool
	}{{"", true}, {"device-a64-sLEFT  iPhone 17 Pro  1206x2622  iOS  27.2  sLEFT", false}} {
		dir := t.TempDir()
		fake := filepath.Join(dir, "x86sim")
		script := "#!/bin/bash\ncase \"$1 $2\" in\n" +
			"'device delete') echo 'left: /home/a/.cache/x86sim/a64prefix-sLEFT.workdir holds a root-owned folder' >&2; exit 3 ;;\n" +
			"'device list') echo '" + tc.listed + "' ;;\nesac\n"
		os.WriteFile(fake, []byte(script), 0o755)
		x := NewX86Sim([]string{fake}, []string{"bash", "-c"}, dir, time.Minute)
		x.ShellBin = fake
		err := x.Release(t.Context(), Device{ID: "sLEFT"})
		if (err == nil) != tc.ok {
			t.Fatalf("listed %q: Release err = %v, want ok %v", tc.listed, err, tc.ok)
		}
	}
}

// The AOT line on the Engines page: with no pre-translation since `x86sim serve` started the hub's state is empty, and
// `x86sim aot status` (0.13.0's wording, a Windows 11 test PC, 12 Dec 2026) decides whether the image is complete.
func TestX86SimAOTCheckFallsBackToAOTStatus(t *testing.T) {
	for _, tc := range []struct {
		state, status, want string
	}{
		{"done", "", "ok"},
		{"building", "", "check"},
		{"", "scope hot budget 1616 MB; 1427 chunks: 1427 up to date, 0 stale, 0 missing (0 libraries over budget stay lazy)", "ok"},
		{"", "scope hot budget 1616 MB; 1427 chunks: 1400 up to date, 20 stale, 7 missing", "check"},
		{"", "x86sim: no runtime", "check"},
	} {
		dir := t.TempDir()
		fake := filepath.Join(dir, "x86sim")
		os.WriteFile(fake, []byte("#!/bin/sh\n[ \"$1 $2\" = \"aot status\" ] && echo '"+tc.status+"'\nexit 0\n"), 0o755)
		x := NewX86Sim([]string{fake}, []string{"sh", "-c"}, dir, time.Minute)
		c := x.aotCheck(t.Context(), tc.state)
		if c.Status != tc.want || c.Name != "AOT image" {
			t.Errorf("state %q, status %q: %+v, want %s", tc.state, tc.status, c, tc.want)
		}
		if tc.want == "check" && tc.state == "" && strings.Contains(tc.status, "stale") && c.Fix == "" {
			t.Errorf("an incomplete image needs a fix: %+v", c)
		}
	}
}

// New devices get the fidelity that suits the engine: with auto, fast only when x86sim renders on the CPU alone (the
// Windows 11 test PC's `x86sim gpu list`, 12 Dec 2026); a failed GPU check never lowers the picture.
func TestX86SimNewDevicesGetTheirFidelity(t *testing.T) {
	cpuOnly := "   #  type        name\n   0  cpu         llvmpipe  [auto]\n      cpu  (llvmpipe Mesa 25.2.8)\n"
	withGPU := "   #  type        name\n   0  discrete    NVIDIA GeForce RTX 4070  [auto]\n   1  cpu         llvmpipe\n"
	for _, tc := range []struct {
		setting, gpus string
		gpuFails      bool
		want          string // the fidelity call, "" for none
	}{
		{"auto", cpuOnly, false, "--phone sF1 fidelity fast"},
		{"auto", withGPU, false, ""},
		{"auto", "", true, ""},
		{"high", cpuOnly, false, "--phone sF1 fidelity high"},
		{"fast", withGPU, false, "--phone sF1 fidelity fast"},
	} {
		dir := t.TempDir()
		fake, calls := filepath.Join(dir, "x86sim"), filepath.Join(dir, "calls")
		gpu := "printf '%s' \"$GPUS\""
		if tc.gpuFails {
			gpu = "exit 1"
		}
		os.WriteFile(fake, []byte("#!/bin/bash\necho \"$*\" >> "+calls+"\n[ \"$1 $2\" = \"gpu list\" ] && { "+gpu+"; }\nexit 0\n"), 0o755)
		t.Setenv("GPUS", tc.gpus)
		x := NewX86Sim([]string{fake}, []string{"bash", "-c"}, dir, time.Minute)
		x.Fidelity = tc.setting
		if _, err := x.Create(t.Context(), "F1", Target{Device: "iPhone 17 Pro"}); err != nil {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(calls)
		got := ""
		for _, l := range strings.Split(string(b), "\n") {
			if strings.Contains(l, " fidelity ") {
				got = l
			}
		}
		if got != tc.want {
			t.Errorf("%s with gpus %q (fails %v): fidelity call %q, want %q", tc.setting, tc.gpus, tc.gpuFails, got, tc.want)
		}
	}
}

func TestProjectSyncUpdatesOnlyChangedSource(t *testing.T) {
	for _, name := range []string{"x86sim", "android"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			workspace := filepath.Join(root, "workspace with ' quotes")
			var b interface {
				SyncProject(context.Context, string, string, string) (string, bool, error)
				RemoveProjectWorkspace(context.Context, string) error
			}
			if name == "x86sim" {
				b = NewX86Sim(nil, []string{"sh", "-c"}, workspace, time.Minute)
			} else {
				a, _ := androidFixture(t)
				a.cfg.Workspace = workspace
				b = a
			}
			src := filepath.Join(root, "-project with ' quotes")
			write := func(dir, file, body string) {
				t.Helper()
				writeAndroidFile(t, filepath.Join(dir, file), []byte(body), 0600)
			}
			stat := func(dir, file string) os.FileInfo {
				t.Helper()
				info, err := os.Stat(filepath.Join(dir, file))
				if err != nil {
					t.Fatal(err)
				}
				return info
			}
			write(src, "same", "keep")
			write(src, "changed", "old data")
			write(src, "removed/file", "delete")
			write(src, "dir-to-file/file", "delete")
			write(src, ".git/config", "excluded")
			if err := os.Symlink("same", filepath.Join(src, "link")); err != nil {
				t.Fatal(err)
			}
			key := strings.Repeat("a", 64)
			start := time.Now()
			dir, existing, err := b.SyncProject(t.Context(), "first", key, src)
			cold := time.Since(start)
			if err != nil || existing {
				t.Fatalf("cold sync = %s, %t, %v", dir, existing, err)
			}
			before := stat(dir, "same")
			now := time.Now().Add(time.Hour)
			if err := os.Chtimes(filepath.Join(src, "same"), now, now); err != nil {
				t.Fatal(err)
			}
			write(dir, ".gradle/cache", "generated")
			write(src, "changed", "new data")
			if err := os.RemoveAll(filepath.Join(src, "removed")); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(filepath.Join(src, "dir-to-file")); err != nil {
				t.Fatal(err)
			}
			write(src, "dir-to-file", "replacement")
			write(src, "added", "added")
			if err := os.Remove(filepath.Join(src, "link")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("changed", filepath.Join(src, "link")); err != nil {
				t.Fatal(err)
			}

			start = time.Now()
			warm, existing, err := b.SyncProject(t.Context(), "second", key, src)
			t.Logf("fake engine shell sync cold %s, warm edited %s", cold, time.Since(start))
			if err != nil || !existing || warm != dir {
				t.Fatalf("warm sync = %s, %t, %v (first %s)", warm, existing, err, dir)
			}
			after := stat(warm, "same")
			if !before.ModTime().Equal(after.ModTime()) || !os.SameFile(before, after) {
				t.Fatal("unchanged file was rewritten")
			}
			for file, want := range map[string]string{"changed": "new data", "added": "added", "dir-to-file": "replacement", "link": "new data", ".gradle/cache": "generated"} {
				got, err := os.ReadFile(filepath.Join(warm, file))
				if err != nil || string(got) != want {
					t.Fatalf("read %s = %q, %v, want %q", file, got, err, want)
				}
			}
			for _, absent := range []string{"removed", ".git"} {
				if _, err := os.Lstat(filepath.Join(warm, absent)); !os.IsNotExist(err) {
					t.Fatalf("%s was not removed or excluded: %v", absent, err)
				}
			}
			fallback, existing, err := b.SyncProject(t.Context(), "second", "", src)
			if err != nil || existing || fallback == dir {
				t.Fatalf("isolated session sync = %s, %t, %v", fallback, existing, err)
			}
			if err := b.RemoveProjectWorkspace(t.Context(), key); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(warm); !os.IsNotExist(err) {
				t.Fatalf("pruned workspace still exists: %v", err)
			}
			stat(fallback, "same")
		})
	}
}

func TestX86SimUsesAndPrunesOnlyItsProjectsDerivedData(t *testing.T) {
	home, workspace := t.TempDir(), t.TempDir()
	x := NewX86Sim(nil, []string{"env", "HOME=" + home, "sh", "-c"}, workspace, time.Minute)
	x.ShellBin = filepath.Join(workspace, "engine")
	writeAndroidFile(t, x.ShellBin, []byte("#!/bin/sh\nprintf 'product: %s\\n' \"$PRODUCT\"\n"), 0700)
	src := t.TempDir()
	writeAndroidFile(t, filepath.Join(src, "Hello.xcodeproj/project.pbxproj"), nil, 0600)
	key := strings.Repeat("b", 64)
	dir, _, err := x.SyncProject(t.Context(), "first", key, src)
	if err != nil {
		t.Fatal(err)
	}
	// The fake engine writes products in the layout used by the released x86sim.
	project := filepath.Join(dir, "Hello.xcodeproj")
	sum := md5.Sum([]byte(project))
	base26 := func(v uint64) string {
		const alphabet = "abcdefghijklmnopqrstuvwxyz"
		var out [14]byte
		for i := len(out) - 1; i >= 0; i-- {
			out[i] = alphabet[v%26]
			v /= 26
		}
		return string(out[:])
	}
	hash := base26(binary.BigEndian.Uint64(sum[:8])) + base26(binary.BigEndian.Uint64(sum[8:]))
	dd := filepath.Join(home, "Library/Developer/Xcode/DerivedData")
	mine := filepath.Join(dd, "Hello-"+hash)
	other := filepath.Join(dd, "Hello-"+strings.Repeat("y", 28))
	plist := []byte("<plist><dict><key>CFBundleIdentifier</key><string>dev.Hello</string></dict></plist>")
	for _, cache := range []string{mine, other} {
		app := filepath.Join(cache, "Build/Products/Debug-iphonesimulator/Hello.app")
		writeAndroidFile(t, filepath.Join(app, "Info.plist"), plist, 0600)
		if cache == mine {
			old := time.Now().Add(-time.Hour)
			if err := os.Chtimes(app, old, old); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("PRODUCT", app)
		res, err := x.Build(t.Context(), "second", Device{}, dir, "", io.Discard)
		if cache == mine && (err != nil || res.App != app) {
			t.Fatalf("own cached artifact = %+v, %v", res, err)
		}
		if cache == other && (err == nil || res.App != "" || !strings.Contains(err.Error(), "another project")) {
			t.Fatalf("other project's fresh artifact = %+v, %v", res, err)
		}
	}
	if err := x.RemoveProjectWorkspace(t.Context(), key); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{dir, mine} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("pruned project directory %s remains: %v", path, err)
		}
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatal(fmt.Errorf("prune removed someone else's cache: %w", err))
	}
}

// Engines should show build prerequisites before a build fails and keep app-specific tools optional.
func TestX86SimToolchainChecksBuildTools(t *testing.T) {
	const reactNative = "React Native and Expo apps"
	const flutter = "Flutter apps"
	tools, home, lib := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("FLUTTER", "")
	check := func() map[string]Check {
		t.Helper()
		// Only fake tools on PATH keep the probe independent of the host's tools.
		x := NewX86Sim(nil, []string{"env", "PATH=" + tools, "HOME=" + home, "XDG_DATA_HOME=", "GRAFTDECK_CHECK_LIBDIR=" + lib, "X86SIM_XCTEST_PLATFORMS=", "/bin/sh", "-c"}, home, time.Minute)
		got := map[string]Check{}
		for _, c := range x.buildToolChecks(t.Context()) {
			got[c.Name] = c
			if (c.Status == "missing" || c.Status == "optional") && (c.Fix == "" || strings.ContainsAny(c.Fix, "\r\n")) {
				t.Errorf("%s (%s) needs a one-line fix, got %q", c.Name, c.Status, c.Fix)
			}
		}
		return got
	}
	if got := check(); got["SVG assets"].Status != "missing" || got["HEIC assets"].Status != "missing" || got["XCTest"].Status != "missing" ||
		got[reactNative].Status != "optional" || got[flutter].Status != "optional" {
		t.Fatalf("nothing installed: %v", got)
	}
	addTool := func(name, body string) {
		t.Helper()
		writeAndroidFile(t, filepath.Join(tools, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755)
	}
	addTool("rsvg-convert", "")
	addTool("heif-convert", "")
	// libheif with plugins but without the HEVC decoder (Ubuntu 24.04's default) cannot decode HEIC
	if err := os.MkdirAll(filepath.Join(lib, "x86_64-linux-gnu/libheif/plugins"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := check(); got["SVG assets"].Status != "ok" || got["HEIC assets"].Status != "missing" {
		t.Fatalf("libheif without libde265: %v", got)
	}
	writeAndroidFile(t, filepath.Join(lib, "x86_64-linux-gnu/libheif/plugins/libheif-libde265.so"), nil, 0o644)
	// the Darwin SDK x86sim dev setup registered holds XCTest
	if err := os.MkdirAll(filepath.Join(home, ".swiftpm/swift-sdks/darwin.artifactbundle/Developer/Platforms/iPhoneSimulator.platform/Developer/Library/Frameworks/XCTest.framework"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := check(); got["SVG assets"].Status != "ok" || got["HEIC assets"].Status != "ok" || got["XCTest"].Status != "ok" {
		t.Fatalf("asset and XCTest tools installed: %v", got)
	}

	addTool("node", "echo v22.0.0")
	addTool("npm", "")
	if got := check()[reactNative]; got.Status != "optional" || !strings.Contains(got.Fix, "ninja-build") {
		t.Fatalf("ninja missing: %+v", got)
	}
	addTool("ninja", "")
	for _, tc := range []struct{ version, want string }{
		{"v21.9.0", "optional"}, {"v22.0.0", "ok"}, {"v24.1.0", "ok"},
	} {
		addTool("node", "echo "+tc.version)
		if got := check()[reactNative]; got.Status != tc.want {
			t.Errorf("Node.js %s with npm and ninja: got %+v, want %s", tc.version, got, tc.want)
		}
	}
	if err := os.Remove(filepath.Join(tools, "npm")); err != nil {
		t.Fatal(err)
	}
	if got := check()[reactNative]; got.Status != "optional" {
		t.Errorf("npm missing: %+v", got)
	}

	addTool("llvm-strip", "")
	addTool("llvm-ar", "")
	addTool("llvm-otool-18", "")
	addTool("llvm-install-name-tool-18", "")
	addTool("rsync", "")
	if got := check()[flutter]; got.Status != "optional" || !strings.Contains(got.Fix, "FLUTTER") {
		t.Fatalf("Flutter SDK missing: %+v", got)
	}
	flutterPath := filepath.Join(home, "flutter sdk/bin/flutter")
	writeAndroidFile(t, flutterPath, []byte("#!/bin/sh\n"), 0o755)
	t.Setenv("FLUTTER", flutterPath)
	// Flutter on Linux has no iOS engine files until flutter precache --ios
	if got := check()[flutter]; got.Status != "optional" || got.Fix != "flutter precache --ios" {
		t.Fatalf("FLUTTER without iOS engine files: %+v", got)
	}
	for _, sdk := range []string{filepath.Join(home, "flutter sdk"), filepath.Dir(tools)} {
		if err := os.MkdirAll(filepath.Join(sdk, "bin/cache/artifacts/engine/ios/Flutter.xcframework"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// x86sim calls the unversioned LLVM names: -18 alone is not enough yet
	if got := check()[flutter]; got.Status != "optional" || !strings.Contains(got.Fix, "unversioned names") {
		t.Fatalf("FLUTTER with Ubuntu's LLVM tools: %+v", got)
	}
	t.Setenv("FLUTTER", "")
	addTool("flutter", "")
	addTool("llvm-otool", "")
	addTool("llvm-install-name-tool", "")
	if got := check()[flutter]; got.Status != "ok" || got.Fix != "" {
		t.Errorf("Flutter on PATH with unversioned tools: %+v", got)
	}
	if err := os.Remove(filepath.Join(tools, "llvm-strip")); err != nil {
		t.Fatal(err)
	}
	if got := check()[flutter]; got.Status != "optional" {
		t.Errorf("llvm-strip missing: %+v", got)
	}
	addTool("llvm-strip-18", "")
	if err := os.Remove(filepath.Join(tools, "rsync")); err != nil {
		t.Fatal(err)
	}
	if got := check()[flutter]; got.Status != "optional" {
		t.Errorf("rsync missing: %+v", got)
	}
}

// Engines says whether pool devices share memory through KSM, how much, and the command for the other choice (on or
// off is the operator's); with more than one organization (or none confirmed) a KSM that is on is a warning, since
// their devices then share pages.
func TestX86SimToolchainChecksKSM(t *testing.T) {
	ksm, home := t.TempDir(), t.TempDir()
	check := func(single func() string) (Check, bool) {
		t.Helper()
		x := NewX86Sim(nil, []string{"env", "PATH=" + t.TempDir(), "HOME=" + home, "XDG_DATA_HOME=", "GRAFTDECK_CHECK_KSM=" + ksm, "/bin/sh", "-c"}, home, time.Minute)
		if single != nil {
			x.ConfigurePool(config.Default())
			x.SetPoolSingleOrganization(single)
		}
		for _, c := range x.buildToolChecks(t.Context()) {
			if c.Name == ksmCheck {
				return c, true
			}
		}
		return Check{}, false
	}
	if c, ok := check(nil); ok {
		t.Fatalf("a kernel without KSM got a check: %+v", c)
	}
	writeAndroidFile(t, filepath.Join(ksm, "run"), []byte("0\n"), 0o644)
	if c, _ := check(nil); c.Status != "optional" || !strings.Contains(c.Fix, "/etc/tmpfiles.d/graftdeck-ksm.conf") ||
		!strings.Contains(c.Fix, "run - - - - 1") || strings.ContainsAny(c.Fix, "\r\n") {
		t.Fatalf("KSM off: %+v", c)
	}
	writeAndroidFile(t, filepath.Join(ksm, "run"), []byte("1\n"), 0o644)
	writeAndroidFile(t, filepath.Join(ksm, "pages_sharing"), []byte("196218\n"), 0o644)
	one := func() string { return "org-1" }
	for _, single := range []func() string{nil, one} {
		if c, _ := check(single); c.Status != "ok" || !strings.Contains(c.Detail, "766 MB") || c.Fix != ksmOffFix ||
			!strings.Contains(c.Detail, "-Ksm off") {
			t.Fatalf("KSM on, one organization: %+v", c)
		}
	}
	if c, _ := check(func() string { return "" }); c.Status != "warn" || !strings.Contains(c.Detail, "more than one organization") ||
		c.Fix != ksmOffFix {
		t.Fatalf("KSM on with several organizations: %+v", c)
	}
}

// The Windows installer turns KSM on with the file Engines names as the fix.
func TestWindowsInstallerWritesEnginesKSMFile(t *testing.T) {
	ps, err := os.ReadFile("../../scripts/install.ps1")
	if err != nil {
		t.Fatal(err)
	}
	conf, _, _ := strings.Cut(strings.TrimPrefix(ksmOnFix, "printf '"), "'")
	if !strings.Contains(string(ps), "printf ''"+conf+"'' > /etc/tmpfiles.d/graftdeck-ksm.conf") {
		t.Fatalf("install.ps1 does not write %q to /etc/tmpfiles.d/graftdeck-ksm.conf", conf)
	}
	if !strings.Contains(ksmOffFix, "run - - - - 0") {
		t.Fatal("Engines' way to turn KSM off does not write run 0 into the file")
	}
}

// install.ps1 -Ksm auto (the default) turns KSM on unless the file says an earlier choice (-Ksm off, Engines' command)
// turned it off, and says which; -Ksm on turns it on in any case. The line runs here as WSL runs it, with the kernel's
// and systemd's folders moved to temporary ones.
func TestWindowsInstallerKsmChoice(t *testing.T) {
	ps, err := os.ReadFile("../../scripts/install.ps1")
	if err != nil {
		t.Fatal(err)
	}
	keep := regexp.MustCompile(`(?m)^    \$ksmKeep = if \(\$Ksm -eq 'on'\) \{ '' \} else \{ '(.+)' \}\r?$`).FindSubmatch(ps)
	on := regexp.MustCompile(`(?m)^    \$ksmOn = '(.+)' \+ \$ksmKeep \+ '(.+)'\r?$`).FindSubmatch(ps)
	if keep == nil || on == nil {
		t.Fatal("install.ps1 has no -Ksm lines")
	}
	for _, tc := range []struct{ name, choice, conf, wantConf, wantSaid string }{
		{"first run", "auto", "", "run - - - - 1", "on"},
		{"an earlier choice turned it off", "auto", "w /sys/kernel/mm/ksm/run - - - - 0\n", "run - - - - 0", "kept-off"},
		{"-Ksm on after it was turned off", "on", "w /sys/kernel/mm/ksm/run - - - - 0\n", "run - - - - 1", "on"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sys, etc := t.TempDir(), t.TempDir()
			line := string(on[1])
			if tc.choice != "on" {
				line += string(keep[1])
			}
			line += string(on[2])
			line = strings.NewReplacer("''", "'", "/sys/kernel/mm/ksm", sys, "/etc/tmpfiles.d", etc, "systemd-tmpfiles", "true").Replace(line)
			writeAndroidFile(t, filepath.Join(sys, "run"), []byte("0\n"), 0o644)
			if tc.conf != "" {
				writeAndroidFile(t, filepath.Join(etc, "graftdeck-ksm.conf"), []byte(tc.conf), 0o644)
			}
			out, err := exec.CommandContext(t.Context(), "sh", "-c", line).CombinedOutput()
			got, _ := os.ReadFile(filepath.Join(etc, "graftdeck-ksm.conf"))
			if err != nil || strings.TrimSpace(string(out)) != tc.wantSaid || !strings.Contains(string(got), tc.wantConf) {
				t.Fatalf("%v: said %q, file %q; want %q and %q", err, out, got, tc.wantSaid, tc.wantConf)
			}
		})
	}
	// a kernel without KSM: nothing to turn on, and the installer says so
	line := strings.NewReplacer("''", "'", "/sys/kernel/mm/ksm", filepath.Join(t.TempDir(), "none")).Replace(string(on[1]) + string(on[2]))
	if out, _ := exec.CommandContext(t.Context(), "sh", "-c", line).CombinedOutput(); strings.TrimSpace(string(out)) != "unavailable" {
		t.Fatalf("no KSM: %q", out)
	}
}

// install.ps1 -Ksm off (or -NoKsm) on a later run turns off the KSM an earlier run turned on (run 0 in its file, and 2 to unmerge
// what is shared now) and leaves alone a KSM its file did not turn on. The line runs here as WSL runs it, with the
// kernel's and systemd's folders moved to temporary ones.
func TestWindowsInstallerNoKsmTurnsOffAnEarlierKSM(t *testing.T) {
	ps, err := os.ReadFile("../../scripts/install.ps1")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^    \$ksmOff = '(.+)'\r?$`).FindSubmatch(ps)
	if m == nil || !strings.Contains(string(ps), "if ($Ksm -eq 'off') {") || !strings.Contains(string(ps), "if ($NoKsm) {\r\n  if ($Ksm -eq 'on')") && !strings.Contains(string(ps), "if ($NoKsm) {\n  if ($Ksm -eq 'on')") {
		t.Fatal("install.ps1 has no -NoKsm line that turns KSM off")
	}
	for _, tc := range []struct{ name, conf, run, wantConf, wantRun string }{
		{"turned on by an earlier run", "w /sys/kernel/mm/ksm/run - - - - 1\n", "1\n", "w /sys/kernel/mm/ksm/run - - - - 0\n", "2\n"},
		{"already off", "w /sys/kernel/mm/ksm/run - - - - 0\n", "0\n", "w /sys/kernel/mm/ksm/run - - - - 0\n", "0\n"},
		{"not Graftdeck's", "", "1\n", "", "1\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sys, etc := t.TempDir(), t.TempDir()
			line := strings.NewReplacer("''", "'", "/sys/kernel/mm/ksm", sys, "/etc/tmpfiles.d", etc).Replace(string(m[1]))
			conf := filepath.Join(etc, "graftdeck-ksm.conf")
			if tc.conf != "" {
				writeAndroidFile(t, conf, []byte(tc.conf), 0o644)
			}
			writeAndroidFile(t, filepath.Join(sys, "run"), []byte(tc.run), 0o644)
			if out, err := exec.CommandContext(t.Context(), "sh", "-c", line).CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			got, _ := os.ReadFile(conf)
			run, _ := os.ReadFile(filepath.Join(sys, "run"))
			if strings.ReplaceAll(string(got), sys, "/sys/kernel/mm/ksm") != tc.wantConf || string(run) != tc.wantRun {
				t.Fatalf("file %q, run %q; want %q, %q", got, run, tc.wantConf, tc.wantRun)
			}
		})
	}
}

// Engines lists XcodeGen once: x86sim's own row, which turns into a warning with the command that fetches XcodeGen's
// default build settings when they are not next to its binary (an app from a project.yml without PRODUCT_NAME then
// builds with no name and fails).
func TestX86SimToolchainChecksXcodeGenSettings(t *testing.T) {
	data, home := t.TempDir(), t.TempDir()
	const report = "ok      Swift Build  installed\nok      XcodeGen  xcodegen 2.49.0\n"
	xcodegen := func() []Check {
		t.Helper()
		x := NewX86Sim([]string{"sh", "-c", "printf '%s' " + shellQuote(report)}, []string{"env", "PATH=" + t.TempDir(), "HOME=" + home,
			"XDG_DATA_HOME=" + data, "GRAFTDECK_CHECK_KSM=" + t.TempDir(), "X86SIM_XCTEST_PLATFORMS=", "/bin/sh", "-c"}, home, time.Minute)
		tc, err := x.Toolchain(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var got []Check
		for _, c := range tc.Checks {
			if c.Name == "XcodeGen" {
				got = append(got, c)
			}
		}
		return got
	}
	ok := func(when string) {
		t.Helper()
		if got := xcodegen(); len(got) != 1 || got[0].Status != "ok" || got[0].Detail != "xcodegen 2.49.0" || got[0].Fix != "" {
			t.Fatalf("%s: %+v", when, got)
		}
	}
	ok("XcodeGen not installed")
	dir := filepath.Join(data, "omarchy-apple-dev", "xcodegen")
	writeAndroidFile(t, filepath.Join(dir, "xcodegen-2.49.0", "xcodegen"), []byte("#!/bin/sh\n"), 0o755)
	if err := os.Symlink("xcodegen-2.49.0", filepath.Join(dir, "current")); err != nil {
		t.Fatal(err)
	}
	// x86sim's Linux build: the binary alone, and a SettingPresets folder that lacks base.yml is no better
	for _, partial := range []bool{false, true} {
		if partial {
			writeAndroidFile(t, filepath.Join(dir, "xcodegen-2.49.0", "SettingPresets", "Configs", "debug.yml"), nil, 0o644)
		}
		got := xcodegen()
		if len(got) != 1 || got[0].Status != "warn" || !strings.HasPrefix(got[0].Detail, "xcodegen 2.49.0. ") ||
			!strings.Contains(got[0].Detail, "PRODUCT_NAME") || got[0].Fix != xcodegenPresetsFix {
			t.Fatalf("settings missing (partial folder %v): %+v", partial, got)
		}
	}
	writeAndroidFile(t, filepath.Join(dir, "xcodegen-2.49.0", "SettingPresets", "base.yml"), nil, 0o644)
	ok("settings next to the binary")
	if err := os.RemoveAll(filepath.Join(dir, "xcodegen-2.49.0", "SettingPresets")); err != nil {
		t.Fatal(err)
	}
	// XcodeGen also reads them from its resource bundle, which a macOS-style build copies
	writeAndroidFile(t, filepath.Join(dir, "xcodegen-2.49.0", "XcodeGen_XcodeGenKit.bundle", "SettingPresets", "base.yml"), nil, 0o644)
	ok("settings in XcodeGen's resource bundle")
}

// install.sh and install.ps1 run the line Engines names as the fix, as it is: one line that wsl.exe can take (no double
// quotes), that sits in single quotes in both scripts and that an interactive bash or zsh takes as pasted (no "!" that
// starts a history expansion: zsh read [!0-9.] as event 0).
func TestInstallersRunEnginesXcodeGenSettingsFix(t *testing.T) {
	if strings.ContainsAny(xcodegenPresetsFix, "\"'`\r\n") || regexp.MustCompile(`![^ \t=(]`).MatchString(xcodegenPresetsFix) {
		t.Fatalf("the fix has quotes, line breaks or a history expansion: %s", xcodegenPresetsFix)
	}
	for script, run := range map[string]string{
		"install.sh":  "XCODEGEN_PRESETS='" + xcodegenPresetsFix + "'\nif [ \"$OS/$ARCH\" = linux/amd64 ] && [ \"$X86SIM\" != no ]; then\n  run sh -c \"$XCODEGEN_PRESETS\" ||",
		"install.ps1": "$presets = '" + xcodegenPresetsFix + "'\n    $r = UserWsl @('sh', '-c', $presets) -Live\n",
	} {
		b, err := os.ReadFile("../../scripts/" + script)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(strings.ReplaceAll(string(b), "\r\n", "\n"), run) {
			t.Errorf("%s does not run Engines' XcodeGen settings fix", script)
		}
	}
}

// An Apple TV, Watch or Vision Pro session builds for its own simulator platform; every other model is iOS.
func TestX86SimBuildsForTheDevicesPlatform(t *testing.T) {
	for name, want := range map[string]string{"Apple TV 4K (3rd generation)": "tvos", "Apple Watch Series 12 (46mm)": "watchos",
		"Apple Vision Pro": "xros", "iPad Pro 11-inch (M5)": "ios", "iPhone 17 Pro": "ios", "": "ios"} {
		if got := devicePlatform(Device{Name: name}); got != want {
			t.Errorf("devicePlatform(%q) = %q, want %q", name, got, want)
		}
	}
	home, ws := t.TempDir(), t.TempDir()
	calls := filepath.Join(t.TempDir(), "calls")
	fake := filepath.Join(t.TempDir(), "x86sim")
	script := `#!/bin/bash
echo "$*" >> ` + shellQuote(calls) + `
case "$1 $2" in
"dev env") echo "export GD_DEV_ENV=1";;
"dev build") [ "$3 $4" = "--platform tvos" ] || exit 9; echo "== build $XCODE_SCHEME (generic/platform=tvOS Simulator, Debug)"; echo "product: $APP";;
"tool xcodebuild") [ "$8" = "generic/platform=tvOS Simulator" ] || { echo "destination $8"; exit 6; }; echo "product: $APP";;
esac
`
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(ws, "s1", "src")
	if err := os.MkdirAll(filepath.Join(project, "TV.xcodeproj"), 0o755); err != nil {
		t.Fatal(err)
	}
	project, _ = filepath.EvalSymlinks(project)
	app := filepath.Join(ws, "s1", "TV.app")
	writeAndroidFile(t, filepath.Join(app, "Info.plist"), []byte("<plist><dict><key>CFBundleIdentifier</key><string>dev.tv</string></dict></plist>"), 0o600)
	x := NewX86Sim(nil, []string{"env", "HOME=" + home, "APP=" + app, "bash", "-c"}, ws, time.Minute)
	x.ShellBin = fake
	tv := Device{ID: "d", Name: "Apple TV 4K (3rd generation)"}
	for _, kind := range []string{"Xcode project", "XcodeGen project"} {
		if kind == "XcodeGen project" {
			writeAndroidFile(t, filepath.Join(project, "project.yml"), []byte("targets:\n"), 0o600)
		}
		var log strings.Builder
		if res, err := x.Build(t.Context(), "s1", tv, project, "TV", &log); err != nil || res.BundleID != "dev.tv" {
			got, _ := os.ReadFile(calls)
			t.Fatalf("%s for an Apple TV: %+v, %v\n%s\n%s", kind, res, err, log.String(), got)
		}
	}
}
