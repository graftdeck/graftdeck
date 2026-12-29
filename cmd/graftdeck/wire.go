package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/session"
	"github.com/graftdeck/graftdeck/internal/store"
)

// newBackend builds one backend from its config section.
func newBackend(cfg config.Config, kind string) (backend.Backend, error) {
	switch kind {
	case "android":
		b := backend.NewAndroid(cfg.Backend.Android, filepath.Join(cfg.Paths.Home, "android"), cfg.Session.SyncGit, int64(cfg.Uploads.InspectBytes))
		b.SetDeviceMiB(cfg.Panel.PoolMemory.AndroidMiB)
		return b, nil
	case "xnulinux":
		x := cfg.Backend.XNULinux
		b := backend.NewXNULinux(x.Host, x.User, x.KeyFile, x.Jump, x.Workspace)
		b.SyncGit = cfg.Session.SyncGit
		b.SSHOpts = x.SSHOptions
		b.MaxFrameBytes, b.InputCleanup = int64(x.MaxFrameBytes), config.Dur(x.InputCleanup)
		b.LinuxHost, b.ConfFile, b.ToolsDir, b.Service = x.LinuxHost, x.ConfFile, x.ToolsDir, x.Service
		b.Simslim = x.Simslim
		if x.HostMode == config.XNUHostVMApple {
			b.VMApple = backend.NewVMApple(x.VMApple)
		}
		for _, p := range x.StderrIgnore {
			re, err := regexp.Compile(p)
			if err != nil {
				return nil, fmt.Errorf("backend.xnulinux.stderr_ignore %q: %w", p, err)
			}
			b.Ignore = append(b.Ignore, re)
		}
		return b, nil
	case "x86sim":
		x := cfg.Backend.X86Sim
		wait, err := time.ParseDuration(x.BootWait)
		if err != nil {
			return nil, fmt.Errorf("backend.x86sim.boot_wait: %w", err)
		}
		b := backend.NewX86Sim(x.Command, x.Shell, x.Workspace, wait)
		b.SyncGit = cfg.Session.SyncGit
		b.BootOffGrace = config.Dur(x.BootOffGrace)
		b.ShellBin = x.ShellBin
		b.Fidelity = x.Fidelity
		b.BuildTailBytes, b.MCPEventBytes = cfg.Session.BuildTailBytes, x.MCPEventBytes
		b.LogFollow = 10 * time.Minute
		b.DenyTools, b.LaunchArgs = x.DenyTools, x.LaunchArgs
		if x.Serve.URL != "" {
			b.Serve = &backend.X86SimServe{URL: x.Serve.URL, Listen: x.Serve.Listen, TokensFile: x.Serve.TokensFile, LogFile: x.Serve.LogFile}
		}
		b.ConfigurePool(cfg)       // backend.x86sim.pool: ready devices through x86sim's own pool (serve runs StartPool)
		b.ConfigureColdStarts(cfg) // cold starts share one host-memory ledger with Android
		return b, nil
	}
	return nil, fmt.Errorf("backend %q is not known (xnulinux, x86sim, android)", kind)
}

// newManager wires every enabled backend into one session manager.
func newManager(cfg config.Config) (*session.Manager, error) {
	st, err := store.New(cfg.Paths.Sessions)
	if err != nil {
		return nil, err
	}
	m := &session.Manager{Store: st, Backends: map[string]backend.Backend{}, Default: cfg.Backend.Kind,
		Versions: map[string]string{"graftdeck": version, "x86sim": cfg.Versions.X86Sim.Version}, LinkTTL: config.Dur(cfg.Backend.X86Sim.Serve.LinkTTL),
		ProjectKeep: config.Dur(cfg.Session.ProjectKeep), IdleTimeout: config.Dur(cfg.Session.IdleTimeout), MaxLifetime: config.Dur(cfg.Session.MaxLifetime),
		HoldTTL: config.Dur(cfg.Session.TakeOver), WatchTools: cfg.Backend.X86Sim.WatchTools}
	// The CLI and the stdio MCP server use the same pools as serve: they read the accounts file (reread on every
	// question) so a single-team installation gets the fast reset there too; with no accounts file they act as if there
	// were several organizations (erase). On the Windows test PC a CLI session took the pool with erase and the next
	// one, a second later, booted cold (201 s).
	defer func() {
		if _, err := os.Stat(filepath.Join(cfg.Paths.Home, "identity.json")); err == nil {
			if ids, err := openIdentity(cfg); err == nil {
				wireOrganizations(m, ids)
			}
		}
	}()
	t := cfg.Session.Timeouts
	m.Timeouts = session.Timeouts{Sync: config.Dur(t.Sync), Build: config.Dur(t.Build), Install: config.Dur(t.Install),
		Launch: config.Dur(t.Launch), Screenshot: config.Dur(t.Screenshot), AppAction: config.Dur(t.AppAction), Release: config.Dur(t.Release)}
	m.MaxConcurrent = cfg.Session.MaxConcurrent
	m.RoomWait = config.Dur(cfg.Session.RoomWait)
	m.ControlTTL = config.Dur(cfg.Panel.ControlTTL)
	m.InspectBytes = int64(cfg.Uploads.InspectBytes)
	m.LaunchCheck = config.Dur(cfg.Session.LaunchCheck)
	m.LostClose = config.Dur(cfg.Session.LostClose)
	for _, k := range cfg.Backend.Enabled {
		b, err := newBackend(cfg, k)
		if err != nil {
			return nil, err
		}
		m.Backends[k] = b
	}
	return m, nil
}

func ctxFor(d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), d)
}

// parseActor reads "kind:name"; the default comes from $GRAFTDECK_ACTOR or the user running the command.
func parseActor(s string) store.Actor {
	if s == "" {
		s = os.Getenv("GRAFTDECK_ACTOR")
	}
	if s == "" {
		s = "human:" + os.Getenv("USER")
	}
	kind, name, ok := strings.Cut(s, ":")
	if !ok {
		kind, name = "human", s
	}
	return store.Actor{Kind: kind, Name: name}
}
