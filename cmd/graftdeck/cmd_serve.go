package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"graftdeck/internal/backend"
	"graftdeck/internal/config"
	"graftdeck/internal/hoststat"
	"graftdeck/internal/logx"
	"graftdeck/internal/mcp"
	"graftdeck/internal/panel"
	"graftdeck/internal/relay"
	"graftdeck/internal/tokens"
)

// cmdServe runs the control panel, the relay to the device UI, the MCP endpoint and housekeeping until stopped.
func cmdServe(cfg config.Config, _ []string) error {
	m, err := newManager(cfg)
	if err != nil {
		return err
	}
	tok, err := panel.LoadToken(cfg.Panel.TokenFile)
	if err != nil {
		return err
	}
	l := logx.For("serve")
	cfgFile := config.Path(configFlag)
	host := &hoststat.Reader{Dir: cfg.Paths.Home, TTL: 3 * time.Second}

	restart := func() error {
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		l.Info("restarting", "event", "serve.restart", "exe", exe)
		return syscall.Exec(exe, os.Args, os.Environ())
	}

	ms := mcp.New(cfg.Name, version, mcp.Instructions)
	ms.AllowAdmin = true // the panel token is the installation owner's
	mcp.Register(ms, mcp.Deps{Manager: m, ConfigFile: cfgFile, LogsDir: cfg.Paths.Logs, XcodesDir: cfg.Paths.Xcodes, CacheDir: cfg.Paths.Cache,
		ProjectsDir: cfg.Paths.Projects, DefaultDevice: cfg.Session.DefaultDevice, DevicePublicURL: cfg.Panel.DevicePublicURL,
		PanelURL: cfg.Panel.PublicURL, Host: host, Restart: restart, AllowExec: cfg.Panel.AllowExec})

	srv := &panel.Server{Name: cfg.Name, Version: version, Manager: m, Token: tok, LogsDir: cfg.Paths.Logs,
		XcodesDir: cfg.Paths.Xcodes, CacheDir: cfg.Paths.Cache, ProjectsDir: cfg.Paths.Projects, DefaultDev: cfg.Session.DefaultDevice,
		PublicURL: cfg.Panel.PublicURL, DevicePublicURL: cfg.Panel.DevicePublicURL, AllowExec: cfg.Panel.AllowExec,
		Refresh: config.Dur(cfg.Panel.Refresh), ConfigFile: cfgFile, ConfigJSON: func() any { return cfg }, Restart: restart,
		Host: host, CheckEvery: config.Dur(cfg.Session.DeviceCheck), MCP: ms.HTTP(panel.MCPIdentity),
		Tokens: &tokens.Store{Path: filepath.Join(cfg.Paths.Home, "agent-tokens.json"), MaxTTL: time.Duration(cfg.Agents.MaxTTLDays) * 24 * time.Hour},
		Extra: map[string]string{"home": cfg.Paths.Home, "config": cfgFile, "projects": cfg.Paths.Projects, "xcodes": cfg.Paths.Xcodes,
			"sessions": cfg.Paths.Sessions, "logs": cfg.Paths.Logs, "mcp": cfg.Panel.PublicURL + "/mcp"}}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go srv.Housekeeping(ctx, config.Dur(cfg.Session.IdleTimeout), time.Duration(cfg.Retention.ArchiveDays)*24*time.Hour)

	errc := make(chan error, 2)
	servers := []*http.Server{{Addr: cfg.Panel.Listen, Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}}
	// The relay to the device UI (x86sim serve: live screens with touch, its hub). Its own token checks protect it.
	if cfg.Panel.DeviceListen != "" {
		target := ""
		for _, n := range m.Names() {
			b, _ := m.Backend(n)
			if lv, ok := b.(backend.LiveViewer); ok && lv.DeviceUI() != "" {
				target = lv.DeviceUI()
				ectx, cancel := context.WithTimeout(ctx, time.Minute)
				if err := lv.EnsureDeviceUI(ectx); err != nil {
					l.Warn("device UI not reachable yet", "event", "relay.target", "backend", n, "err", err.Error())
				}
				cancel()
				break
			}
		}
		if target == "" {
			l.Warn("panel.device_listen is set but no enabled backend has a device UI", "event", "relay.target")
		} else {
			u, err := url.Parse(target)
			if err != nil {
				return fmt.Errorf("device UI address %q: %w", target, err)
			}
			servers = append(servers, &http.Server{Addr: cfg.Panel.DeviceListen, Handler: relay.New(u, []string{cfg.Panel.PublicURL, "http://" + cfg.Panel.Listen}),
				ReadHeaderTimeout: 10 * time.Second})
			l.Info("relay", "event", "relay.start", "listen", cfg.Panel.DeviceListen, "target", target)
		}
	}
	for _, hs := range servers {
		ln, err := net.Listen("tcp", hs.Addr)
		if err != nil {
			return fmt.Errorf("listen %s: %w", hs.Addr, err)
		}
		go func(hs *http.Server, ln net.Listener) { errc <- hs.Serve(ln) }(hs, ln)
	}
	fmt.Printf("%s panel: %s/?t=<token in %s>\n", cfg.Name, cfg.Panel.PublicURL, cfg.Panel.TokenFile)
	fmt.Printf("MCP for agents: %s/mcp (Authorization: Bearer <the same token>) or `graftdeck mcp` on stdio\n", cfg.Panel.PublicURL)
	l.Info("serving", "event", "panel.start", "listen", cfg.Panel.Listen, "public", cfg.Panel.PublicURL, "backends", m.Names())
	select {
	case <-ctx.Done():
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	}
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, hs := range servers {
		_ = hs.Shutdown(sctx)
	}
	l.Info("stopped", "event", "panel.stop")
	return nil
}

// cmdMCP serves Graftdeck's MCP on stdin/stdout for a local agent (claude mcp add Graftdeck -- Graftdeck mcp).
func cmdMCP(cfg config.Config, args []string) error {
	m, err := newManager(cfg)
	if err != nil {
		return err
	}
	ms := mcp.New(cfg.Name, version, mcp.Instructions)
	ms.AllowAdmin = os.Getenv("GRAFTDECK_MCP_ADMIN") == "1"
	mcp.Register(ms, mcp.Deps{Manager: m, ConfigFile: config.Path(configFlag), LogsDir: cfg.Paths.Logs, XcodesDir: cfg.Paths.Xcodes,
		CacheDir: cfg.Paths.Cache, ProjectsDir: cfg.Paths.Projects, DefaultDevice: cfg.Session.DefaultDevice,
		DevicePublicURL: cfg.Panel.DevicePublicURL, PanelURL: cfg.Panel.PublicURL, Host: &hoststat.Reader{Dir: cfg.Paths.Home, TTL: 3 * time.Second},
		AllowExec: cfg.Panel.AllowExec})
	scope := "team" // the local user's own agent: every session, no installation tools
	if ms.AllowAdmin {
		scope = "admin"
	}
	return ms.ServeStdio(context.Background(), os.Stdin, os.Stdout, scope)
}
