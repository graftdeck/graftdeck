package main

import (
	"github.com/graftdeck/graftdeck/internal/backend"
	"path/filepath"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
)

// The x86sim backend gets its pool settings when it is built: without them backend.x86sim.pool did nothing (the
// pool code was in place, but serve and the CLI never handed it the configuration).
func TestX86SimBackendGetsItsPoolSettings(t *testing.T) {
	cfg := config.Default()
	cfg.Session.DefaultDevice = "iPhone Wire Test"
	b, err := newBackend(cfg, "x86sim")
	if err != nil {
		t.Fatal(err)
	}
	d, ok := b.(interface{ DefaultDevice() string })
	if !ok || d.DefaultDevice() != "iPhone Wire Test" {
		t.Fatalf("the x86sim backend was built without its pool settings")
	}
}

// session.project_keep reaches the manager: without it the service kept reusable build workspaces for the built-in
// default whatever the configuration said.
func TestManagerGetsTheProjectWorkspaceLifetime(t *testing.T) {
	cfg := config.Default()
	cfg.Paths.Home = t.TempDir()
	cfg.Paths.Sessions = filepath.Join(cfg.Paths.Home, "sessions")
	cfg.Session.ProjectKeep = "5h"
	m, err := newManager(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if m.ProjectKeep != 5*time.Hour {
		t.Fatalf("ProjectKeep = %v, want 5h", m.ProjectKeep)
	}
}

// The CLI and the stdio MCP server know whether the installation has one organization: with an accounts file of one
// organization the x86sim pool resets with apps; without one, it erases.
func TestManagerKnowsASingleOrganizationFromTheAccountsFile(t *testing.T) {
	cfg := config.Default()
	cfg.Paths.Home = t.TempDir()
	cfg.Paths.Sessions = filepath.Join(cfg.Paths.Home, "sessions")
	cfg.Backend.Kind, cfg.Backend.Enabled = "x86sim", []string{"x86sim"}
	reset := func() string {
		t.Helper()
		m, err := newManager(cfg)
		if err != nil {
			t.Fatal(err)
		}
		x, ok := m.Backends["x86sim"].(*backend.X86Sim)
		if !ok {
			t.Fatal("no x86sim backend")
		}
		return x.PoolResetMode()
	}
	if got := reset(); got != "erase" {
		t.Fatalf("without an accounts file the reset is %q, want erase", got)
	}
	ids, err := openIdentity(cfg)
	if err != nil {
		t.Fatal(err)
	}
	owner, _, err := ids.Setup("owner@example.com", "Owner", "a long test password 1", "Only team")
	if err != nil {
		t.Fatal(err)
	}
	if got := reset(); got != "apps" {
		t.Fatalf("with one organization the reset is %q, want apps", got)
	}
	if _, err := ids.CreateOrg("Second team", owner.ID); err != nil {
		t.Fatal(err)
	}
	if got := reset(); got != "erase" {
		t.Fatalf("with two organizations the reset is %q, want erase", got)
	}
}
