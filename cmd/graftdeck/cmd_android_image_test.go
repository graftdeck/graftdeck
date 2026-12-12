package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/graftdeck/graftdeck/internal/config"
)

func TestAndroidImageCLI(t *testing.T) {
	cfg := config.Default()
	if err := cmdAndroidImage(cfg, nil); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Fatalf("missing CLI subcommand: %v", err)
	}
	if err := cmdAndroidImage(cfg, []string{"fetch"}); err == nil || !strings.Contains(err.Error(), "backend.enabled") {
		t.Fatalf("fetched an image for a disabled engine: %v", err)
	}
	root := t.TempDir()
	cfg.Paths.Home = root
	cfg.Backend.Enabled = []string{"android"}
	cfg.Backend.Android.ImageDir = filepath.Join(root, "image")
	cvd, _ := filepath.Abs("../../internal/backend/testdata/android/cvd.sh")
	cfg.Backend.Android.CVD = []string{"sh", cvd, root}
	if err := cmdAndroidImage(cfg, []string{"fetch"}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(cfg.Backend.Android.ImageDir, "current", "boot.img"))
	if err != nil || string(got) != cfg.Backend.Android.Build {
		t.Fatalf("CLI fetch image = %q %v", got, err)
	}
}
