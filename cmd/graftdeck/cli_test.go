package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
)

func cliTestConfig(t *testing.T) config.Config {
	t.Helper()
	cfg := config.Default()
	cfg.Paths.Home = t.TempDir()
	cfg.Paths.Cache = filepath.Join(cfg.Paths.Home, "cache")
	cfg.Paths.Checkouts = filepath.Join(cfg.Paths.Home, "checkouts")
	cfg.Paths.Logs = filepath.Join(cfg.Paths.Home, "logs")
	cfg.Paths.Projects = filepath.Join(cfg.Paths.Home, "projects")
	cfg.Paths.Sessions = filepath.Join(cfg.Paths.Home, "sessions")
	cfg.Paths.Uploads = filepath.Join(cfg.Paths.Home, "uploads")
	cfg.Paths.Xcodes = filepath.Join(cfg.Paths.Home, "xcodes")
	cfg.Panel.TokenFile = filepath.Join(cfg.Paths.Home, "panel.token")
	cfg.Panel.PublicURL = "https://graftdeck.example.test"
	return cfg
}

func writeCLIFixture(t *testing.T, path, contents string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), mode); err != nil {
		t.Fatal(err)
	}
}

func requireCLIError(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("error = %v, want %q", err, want)
	}
}

// TestCLIProcess runs main in a child so the test observes real exit codes and flag dispatch.
func TestCLIProcess(t *testing.T) {
	path := os.Getenv("TEST_GRAFTDECK_CLI_OUTPUT")
	if path == "" {
		t.Skip("CLI subprocess entry point")
	}
	output, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	old := os.Stdout
	os.Stdout = output
	defer func() { os.Stdout = old }()
	os.Args = append([]string{os.Args[0]}, flag.Args()...)
	flag.CommandLine = flag.NewFlagSet(os.Args[0], flag.ExitOnError)
	flag.CommandLine.Usage = func() { flag.Usage() }
	main()
}

func runCLI(t *testing.T, exe, home, stdin string, env []string, args ...string) (stdout, stderr string, status int) {
	t.Helper()
	if exe == "" {
		var err error
		exe, err = os.Executable()
		if err != nil {
			t.Fatal(err)
		}
	}
	output := filepath.Join(t.TempDir(), "stdout")
	testArgs := []string{"-test.run=^TestCLIProcess$"}
	if dir := os.Getenv("GOCOVERDIR"); dir != "" && testing.CoverMode() != "" {
		testArgs = append(testArgs, "-test.gocoverdir="+dir)
	}
	testArgs = append(append(testArgs, "--"), args...)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, testArgs...)
	for _, v := range os.Environ() {
		if !strings.HasPrefix(v, "GRAFTDECK_") {
			cmd.Env = append(cmd.Env, v)
		}
	}
	cmd.Env = append(cmd.Env, "GRAFTDECK_HOME="+home, "TEST_GRAFTDECK_CLI_OUTPUT="+output)
	cmd.Env = append(cmd.Env, env...)
	cmd.Stdin = strings.NewReader(stdin)
	b, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if ctx.Err() != nil {
		t.Fatalf("graftdeck %v: %v\n%s", args, ctx.Err(), b)
	}
	if err != nil {
		if !errors.As(err, &exit) {
			t.Fatalf("graftdeck %v: %v\n%s", args, err, b)
		}
		status = exit.ExitCode()
	}
	out, err := os.ReadFile(output)
	if err != nil {
		t.Fatalf("graftdeck %v did not create stdout: %v\n%s", args, err, b)
	}
	return string(out), string(b), status
}

func TestCLIConfigCombinesDefaultsFileAndEnvironment(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "selected.json")
	writeCLIFixture(t, path, `{"name":"Config from file","session":{"default_device":"Fixture Phone","max_concurrent":3}}`, 0600)
	out, diagnostics, status := runCLI(t, "", home, "", []string{"GRAFTDECK_SESSION_MAX_CONCURRENT=7"}, "-config", path, "config")
	if status != 0 {
		t.Fatalf("config exited %d: %s", status, diagnostics)
	}
	var cfg config.Config
	if err := json.Unmarshal([]byte(out), &cfg); err != nil {
		t.Fatalf("config is not JSON: %v\n%s", err, out)
	}
	if cfg.Name != "Config from file" || cfg.Session.DefaultDevice != "Fixture Phone" || cfg.Session.MaxConcurrent != 7 ||
		cfg.Paths.Sessions != filepath.Join(home, "sessions") || cfg.Engine.Runtime != "docker" {
		t.Fatalf("wrong effective config: name=%q device=%q limit=%d sessions=%q runtime=%q",
			cfg.Name, cfg.Session.DefaultDevice, cfg.Session.MaxConcurrent, cfg.Paths.Sessions, cfg.Engine.Runtime)
	}
}

func TestCLIVersionIncludesConfiguredComponentVersions(t *testing.T) {
	home := t.TempDir()
	writeCLIFixture(t, filepath.Join(home, "graftdeck.json"),
		`{"name":"Test Lab","versions":{"x86sim":{"version":"0.99.1"},"swift":{"version":"7.2.1"}}}`, 0600)
	out, diagnostics, status := runCLI(t, "", home, "", nil, "version")
	want := fmt.Sprintf("Test Lab %s (x86sim 0.99.1, swift 7.2.1)\n", version)
	if status != 0 || out != want {
		t.Fatalf("version: status=%d stdout=%q diagnostics=%q; want %q", status, out, diagnostics, want)
	}
}

func TestCLIReportsUsageErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"missing command", nil, "usage: graftdeck"},
		{"unknown command", []string{"unknown-command"}, `unknown command "unknown-command"`},
		{"unknown global flag", []string{"--unknown-flag", "version"}, "flag provided but not defined: -unknown-flag"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, diagnostics, status := runCLI(t, "", t.TempDir(), "", nil, tc.args...)
			if status != 2 || out != "" || !strings.Contains(diagnostics, tc.want) ||
				!strings.Contains(diagnostics, "usage: graftdeck") || !strings.Contains(diagnostics, "print the version") {
				t.Fatalf("expected usage failure containing %q, got status=%d stdout=%q diagnostics=%q", tc.want, status, out, diagnostics)
			}
		})
	}
}

func TestCLIConfigRejectsUnknownKeysBeforeDispatch(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "graftdeck.json")
	writeCLIFixture(t, path, `{"session":{"max_concurent":3}}`, 0600)
	out, diagnostics, status := runCLI(t, "", home, "", nil, "version")
	if status != 2 || out != "" || !strings.Contains(diagnostics, `unknown field "max_concurent"`) || !strings.Contains(diagnostics, path) {
		t.Fatalf("expected invalid configuration error for %s, got status=%d stdout=%q diagnostics=%q", path, status, out, diagnostics)
	}
}

// graftdeck mcp on a fresh installation (no owner yet) says what to do instead of refusing every tool as unknown.
func TestMCPWithoutAnOrganizationSaysToCreateTheOwner(t *testing.T) {
	_, stderr, status := runCLI(t, "", t.TempDir(), `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`+"\n", nil, "mcp")
	if status == 0 || !strings.Contains(stderr, "no organization yet: create the owner account") {
		t.Fatalf("status %d, stderr %q", status, stderr)
	}
}
