package main

import (
	"path/filepath"
	"testing"
	"time"

	"graftdeck/internal/config"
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
