package main

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/graftdeck/graftdeck/internal/config"
)

func TestDoctorReportsSetupAndEngineWarnings(t *testing.T) {
	cfg := cliTestConfig(t)
	useCLIEngine(t, &cfg)
	cfg.Panel.DeviceListen = ""
	fakeCLIEngineHTTP(t, &cfg, func(*http.Request) (string, error) { return `{}`, nil })
	writeCLIFixture(t, cfg.Panel.TokenFile, "fixture setup key", 0600)
	writeCLIFixture(t, filepath.Join(cfg.Paths.Xcodes, "Xcode_27.2.xip"), "fixture archive", 0600)
	out := commandOutput(t, cfg, cmdDoctor)
	normalized := strings.Join(strings.Fields(out), " ")
	for _, want := range []string{
		"ok folders " + cfg.Paths.Home,
		"ok setup code " + cfg.Panel.TokenFile,
		"ok x86sim runtimes: fixture iOS",
		"warn x86sim: Swift fixture compiler missing → install Swift",
		"warn x86sim: live screen panel.device_listen is not set",
		"info xcodes 1 .xip",
	} {
		if !strings.Contains(normalized, want) {
			t.Errorf("doctor missing %q in %q", want, out)
		}
	}
}

func TestDoctorFailsWithTheEngineDiagnostic(t *testing.T) {
	cfg := cliTestConfig(t)
	root := useCLIEngine(t, &cfg)
	writeCLIFixture(t, filepath.Join(root, "unhealthy"), "", 0600)
	out := commandOutput(t, cfg, func(cfg config.Config, args []string) error {
		requireCLIError(t, cmdDoctor(cfg, args), "1 check(s) failed")
		return nil
	})
	normalized := strings.Join(strings.Fields(out), " ")
	if !strings.Contains(normalized, "FAIL x86sim x86sim check failed: Runtimes: fixture runtime missing") ||
		!strings.Contains(normalized, "info setup code made on the first") {
		t.Fatalf("doctor failure report = %q", out)
	}
}

func TestBackendsReportsDefaultAndHealth(t *testing.T) {
	cfg := cliTestConfig(t)
	root := useCLIEngine(t, &cfg)
	ok := commandOutput(t, cfg, cmdBackends)
	if !strings.Contains(ok, "x86sim (default)") || !strings.Contains(ok, "fixture iOS") || strings.Contains(ok, "FAIL") {
		t.Fatalf("healthy backend report = %q", ok)
	}
	writeCLIFixture(t, filepath.Join(root, "unhealthy"), "", 0600)
	out := commandOutput(t, cfg, func(cfg config.Config, args []string) error {
		requireCLIError(t, cmdBackends(cfg, args), "1 backend(s) failed their check")
		return nil
	})
	if !strings.Contains(out, "FAIL") || !strings.Contains(out, "fixture runtime missing") {
		t.Fatalf("unhealthy backend report = %q", out)
	}
}

func TestXcodesListsEngineToolchainAndLocalDownloads(t *testing.T) {
	cfg := cliTestConfig(t)
	useCLIEngine(t, &cfg)
	xip := filepath.Join(cfg.Paths.Xcodes, "Xcode_26.4.xip")
	writeCLIFixture(t, xip, "fixture archive", 0600)
	out := commandOutput(t, cfg, cmdXcodes)
	normalized := strings.Join(strings.Fields(out), " ")
	if !strings.Contains(normalized, "x86sim Xcode 27.2 (27B52) iOS 27.2 24B8117") ||
		!strings.Contains(normalized, "26.4 new 0.0 GB "+xip) {
		t.Fatalf("xcodes = %q", out)
	}
}
