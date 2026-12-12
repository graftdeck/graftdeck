package main

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"slices"
	"syscall"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/config"
)

func cmdAndroidImage(cfg config.Config, args []string) error {
	if len(args) != 1 || args[0] != "fetch" {
		return errors.New("usage: graftdeck android-image fetch")
	}
	if !slices.Contains(cfg.Backend.Enabled, "android") {
		return errors.New("enable android in backend.enabled before fetching its Cuttlefish image")
	}
	b, err := newBackend(cfg, "android")
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return b.(backend.ImageFetcher).FetchImage(ctx, os.Stdout)
}
