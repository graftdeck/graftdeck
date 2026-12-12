package logx

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"
)

// The fixtures in testdata are excerpts of the build and test logs of the Windows stranger test (12 Dec 2026,
// graftdeck-stranger-test/REPORT.md); gradle-kotlin.log is Gradle's and the Kotlin compiler's standard output.
func TestErrorLinesFromRealLogs(t *testing.T) {
	type want struct{ prefix, suffix string }
	for _, tc := range []struct {
		file string
		want []want
	}{
		{"xcode-unknown-configuration.log", []want{ // P6
			{`error: Unknown configuration "Debug" (configurations: Development, Production)`, ""},
		}},
		{"actool-svg.log", []want{ // P8: the reason is on the line after "Compile asset catalogs failed:"
			{"error: Compile asset catalogs failed: error: Failed to rasterise SVG asset 'android' file 'android.svg': rsvg-convert exited 127", "‘rsvg-convert’: No such file or directory"},
			{"error: Building the project: swbuild exited with a non-zero status", "MyApp-a1f4d874273af82c-build.log"},
		}},
		{"actool-heic.log", []want{ // P9
			{"error: Compile asset catalogs failed: error: Failed to decode HEIC asset 'default-paywall'", "Unsupported feature: Unsupported codec"},
			{"error: Building the project: swbuild exited with a non-zero status", ""},
		}},
		{"too-many-open-files.log", []want{ // P10: the two warnings that mention an error are not errors
			{"error: unable to open dependencies file (", "ptrcheck-2P7XJXJZDIGOURDE87WIEBDX1.d)"},
			{"error: Failed to query serialized dependencies at '", "with timestamp 1797101715; Too many open files (24)"},
			{"error: Unexpected service error: The Xcode build system has crashed. Build again to continue.", ""},
		}},
		{"script-phase-ditto.log", []want{ // P12: the reason is the script's own line; a Swift source excerpt is not one
			{"error: Run custom shell script 'Copy Firebase Configuration' failed: /home/agent/Library/Developer/Xcode/DerivedData/", "Script-CAFE30042F50000100AAA001.sh: line 14: /usr/bin/ditto: No such file or directory"},
			{"error: Building the project: swbuild exited with a non-zero status", ""},
		}},
		{"test-swift-not-found.log", []want{ // P13
			{"error: 'swift' not found on PATH (run 'sweetpad setup' to install the pinned Swift)", ""},
		}},
		{"test-plan-storekit.log", []want{ // P15: x86sim's xcodebuild names the reason without "error:"
			{"xcodebuild: unsupported test-plan option 'storeKitConfigurationFileReference'; supply an .xctestrun with the required testing policy", ""},
			{"xcodebuild: error: no .xctestrun to run (build-for-testing made none)", ""},
		}},
		{"test-no-xctest.log", []want{ // P16; "the .xctestrun of test plan MyAppRelease: Swift Build wrote none" is not an error
			{"x86sim test: no XCTest frameworks for iPhoneSimulator: set up the Darwin SDK", "Contents/Developer/Platforms"},
		}},
		{"test-rcodesign.log", []want{ // P17: the same line twice is one error
			{"x86sim test: MyAppTests: install /home/agent/", "rcodesign sign: Error: __LINKEDIT isn't final Mach-O segment"},
		}},
		{"gradle-kotlin.log", []want{
			{"e: file:///home/agent/project/app/src/main/java/com/example/app/MainActivity.kt:12:5 Unresolved reference 'missingCall'.", ""},
			{"e: file:///home/agent/project/app/src/main/java/com/example/app/MainActivity.kt:20:9 Unresolved reference 'other'.", ""},
			{"FAILURE: Build failed with an exception.", ""},
			{"* What went wrong: Execution failed for task ':app:compileDebugKotlin'.", ""},
		}},
	} {
		t.Run(tc.file, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("testdata", tc.file))
			if err != nil {
				t.Fatal(err)
			}
			// once as one write, once in small pieces that split lines (and UTF-8 runes) across writes
			for _, chunk := range []int{len(data), 7} {
				var e ErrorLines
				for rest := data; len(rest) > 0; {
					n := min(chunk, len(rest))
					if k, err := e.Write(rest[:n]); k != n || err != nil {
						t.Fatalf("Write = %d, %v", k, err)
					}
					rest = rest[n:]
				}
				got := e.Lines()
				if len(got) != len(tc.want) {
					t.Fatalf("chunk %d: %d lines, want %d:\n%s", chunk, len(got), len(tc.want), strings.Join(got, "\n"))
				}
				for i, w := range tc.want {
					if !strings.HasPrefix(got[i], w.prefix) || !strings.HasSuffix(got[i], w.suffix) || len(got[i]) > 400 {
						t.Fatalf("chunk %d: line %d = %q\nwant prefix %q and suffix %q", chunk, i, got[i], w.prefix, w.suffix)
					}
				}
				if e.First() != got[0] {
					t.Fatalf("First = %q, want %q", e.First(), got[0])
				}
			}
		})
	}
}

func TestErrorLinesLeavesOutWhatIsNotAnError(t *testing.T) {
	var e ErrorLines
	io.WriteString(&e, strings.Join([]string{
		`220 |                 logger.log(.error, "\(traceID): fetch error: [see error codes]", error: error)`,
		"    |          `- error: an excerpt repeats the diagnostic above it",
		`warning: Could not read serialized diagnostics file: error("Failed to open diagnostics file")`,
		"/src/App.swift:3:1: warning: unused value; error: is only the text of the warning",
		"xcodebuild: the .xctestrun of test plan MyAppRelease: Swift Build wrote none",
		"2026-12-12 22:36:11 app[1:2] network error: the request timed out",
		"    /usr/bin/clang -Werror=non-modular-include-in-framework-module -c error.c",
		"** BUILD FAILED **",
		"The following build commands failed:",
		"\tPhaseScriptExecution Lint /tmp/Script-1.sh: error: a failed command, not its reason",
		"\tBuilding project App with scheme App",
		"(2 failures)",
		"BUILD FAILED in 4s",
		"",
	}, "\n"))
	if got := e.Lines(); len(got) != 0 || e.First() != "" {
		t.Fatalf("not errors were kept: %q", got)
	}
	// the list of failed commands ends; what follows is read again
	io.WriteString(&e, "/src/App.swift:3:1: error: cannot find 'x' in scope\n")
	if got := e.Lines(); len(got) != 1 || got[0] != "/src/App.swift:3:1: error: cannot find 'x' in scope" {
		t.Fatalf("lines = %q", got)
	}
}

func TestErrorLinesForms(t *testing.T) {
	var e ErrorLines
	io.WriteString(&e, strings.Join([]string{
		"\x1b[1;31merror:\x1b[0m coloured output",
		"/src/Bridge.m:9:9: fatal error: 'Missing.h' file not found\r",
		"fatal error: file '/dd/ModuleCache.noindex/ObjectiveC-DCHWTO39L4Q.pcm' is not a valid module file: file too small to contain precompiled file magic",
		"clang: error: linker command failed with exit code 1 (use -v to see invocation)",
		"ld: error: undefined symbol: _main",
		"/app/src/Main.java:12: error: cannot find symbol",
		"ERROR: /app/res/layout/main.xml:4: AAPT: error: attribute android:foo not found.",
		"* What went wrong:",
		"Could not resolve all files for configuration ':app:debugCompileClasspath'.",
		"error: no newline at the end",
	}, "\n"))
	want := []string{
		"error: coloured output",
		"/src/Bridge.m:9:9: fatal error: 'Missing.h' file not found",
		"fatal error: file '/dd/ModuleCache.noindex/ObjectiveC-DCHWTO39L4Q.pcm' is not a valid module file: file too small to contain precompiled file magic",
		"clang: error: linker command failed with exit code 1 (use -v to see invocation)",
		"ld: error: undefined symbol: _main",
		"/app/src/Main.java:12: error: cannot find symbol",
		"ERROR: /app/res/layout/main.xml:4: AAPT: error: attribute android:foo not found.",
		"* What went wrong: Could not resolve all files for configuration ':app:debugCompileClasspath'.",
		"error: no newline at the end",
	}
	got := e.Lines()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("lines:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestErrorLinesKeepsTheFirstDistinctLinesCut(t *testing.T) {
	var e ErrorLines
	for i := range 30 {
		io.WriteString(&e, "error: repeated\n")
		io.WriteString(&e, "error: number "+strings.Repeat("ü", i)+"\n")
	}
	got := e.Lines()
	if len(got) != 20 || got[0] != "error: repeated" || got[1] != "error: number" || got[19] != "error: number "+strings.Repeat("ü", 18) {
		t.Fatalf("first distinct lines: %q", got)
	}

	e = ErrorLines{}
	long := "error: " + strings.Repeat("é", 600) + " END"
	far := strings.Repeat("/very/long/path", 40) + "/File.swift:12:5: error: cannot find 'x' in scope"
	io.WriteString(&e, long+"\n"+far+"\n")
	got = e.Lines()
	if len(got) != 2 || len(got[0]) > 400 || !strings.HasPrefix(got[0], "error: éé") || !strings.HasSuffix(got[0], "…") ||
		!utf8.ValidString(got[0]) || len(got[1]) > 400 || !strings.HasPrefix(got[1], "…") ||
		!strings.HasSuffix(got[1], "/File.swift:12:5: error: cannot find 'x' in scope") || !utf8.ValidString(got[1]) {
		t.Fatalf("cut lines: %q", got)
	}
}

// A log of many MB streams through in constant memory: lines longer than the matching window and a long run
// without any newline are not held.
func TestErrorLinesStreamsLargeLogs(t *testing.T) {
	var e ErrorLines
	command := []byte("    /usr/bin/clang " + strings.Repeat("-I/home/agent/Library/Developer/Xcode/DerivedData/include ", 200) + "\n")
	noNewline := []byte(strings.Repeat("x", 32<<10))
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	for range 3000 { // about 33 MB of compile commands
		e.Write(command)
	}
	e.Write([]byte("error: in the middle\n"))
	for range 256 { // 8 MB on one line
		e.Write(noNewline)
	}
	e.Write([]byte("\nerror: at the end\n"))
	runtime.ReadMemStats(&after)
	if got := e.Lines(); len(got) != 2 || got[0] != "error: in the middle" || got[1] != "error: at the end" {
		t.Fatalf("lines = %q", got)
	}
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 1<<20 {
		t.Fatalf("41 MB of log allocated %d bytes", alloc)
	}
}
