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
	"strings"
	"syscall"
	"time"

	"github.com/graftdeck/graftdeck/internal/audit"
	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/hoststat"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/logx"
	"github.com/graftdeck/graftdeck/internal/mcp"
	"github.com/graftdeck/graftdeck/internal/panel"
	"github.com/graftdeck/graftdeck/internal/projects"
	"github.com/graftdeck/graftdeck/internal/relay"
	"github.com/graftdeck/graftdeck/internal/session"
	"github.com/graftdeck/graftdeck/internal/store"
	"github.com/graftdeck/graftdeck/internal/vault"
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
	ids, err := openIdentity(cfg)
	if err != nil {
		return err
	}
	wireOrganizations(m, ids)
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

	uploads := newUploads(cfg)
	secrets, secretsErr := openVault(cfg)
	ms := newMCPServer(cfg)
	ms.AllowAdmin = true  // installation tools need an instance admin's token
	var srv *panel.Server // the MCP tools reach its WebDriver gateway once it exists
	mcp.Register(ms, mcp.Deps{Manager: m, ConfigFile: cfgFile, LogsDir: cfg.Paths.Logs, XcodesDir: cfg.Paths.Xcodes, CacheDir: cfg.Paths.Cache,
		ProjectsDir: cfg.Paths.Projects, DefaultDevice: cfg.Session.DefaultDevice, DevicePublicURL: cfg.Panel.DevicePublicURL, DeviceViewerPath: cfg.Panel.DeviceViewerPath,
		PanelURL: cfg.Panel.PublicURL, Host: host, Restart: restart, AllowExec: cfg.Panel.AllowExec, Uploads: uploads, CheckoutsDir: cfg.Paths.Checkouts,
		Secrets: secrets, WebDriver: func() mcp.WebDriverGateway { return srv.WebDriver() },
		AutomationVersions: map[string]string{"ios": cfg.Backend.X86Sim.Automation.Version, "android": cfg.Backend.Android.Automation.Version}})

	srv = &panel.Server{Name: cfg.Name, Version: version, Manager: m, LogsDir: cfg.Paths.Logs,
		Identity: ids, Audit: &audit.Log{Path: filepath.Join(cfg.Paths.Home, "audit.jsonl")}, SetupKey: tok, SetupKeyFile: cfg.Panel.TokenFile,
		LegacyTokensFile: filepath.Join(cfg.Paths.Home, "agent-tokens.json"), Uploads: uploads, CheckoutsDir: cfg.Paths.Checkouts,
		ChunkIdle: config.Dur(cfg.Uploads.ChunkIdle), StreamRecheck: config.Dur(cfg.Panel.StreamRecheck),
		KeepUploads: time.Duration(cfg.Uploads.KeepDays) * 24 * time.Hour, MaxXipBytes: int64(cfg.Uploads.MaxXipMB) << 20,
		MaxTokenDays: cfg.Agents.MaxTTLDays, OAuthAccessTTL: config.Dur(cfg.Agents.OAuthAccess), TrustedProxies: proxyNets(cfg.Panel.TrustedProxies),
		XcodesDir: cfg.Paths.Xcodes, CacheDir: cfg.Paths.Cache, ProjectsDir: cfg.Paths.Projects, DefaultDev: cfg.Session.DefaultDevice,
		Listen: cfg.Panel.Listen, PublicURLDefault: cfg.Panel.PublicURLDefault, DeviceURLDefault: cfg.Panel.DeviceURLDefault,
		PublicURL: cfg.Panel.PublicURL, DevicePublicURL: cfg.Panel.DevicePublicURL, AllowExec: cfg.Panel.AllowExec, Metrics: cfg.Panel.Metrics,
		Refresh: config.Dur(cfg.Panel.Refresh), HealthEvery: config.Dur(cfg.Panel.HealthEvery), EngineTimeout: config.Dur(cfg.Panel.EngineTimeout), PretranslationStall: config.Dur(cfg.Panel.PretranslationStall), HostedTimeout: config.Dur(cfg.Panel.HostedTimeout), ConfigFile: cfgFile, ConfigJSON: func() any { return cfg }, Restart: restart,
		X86SimListen: cfg.Backend.X86Sim.Serve.Listen,
		Host:         host, CheckEvery: config.Dur(cfg.Session.DeviceCheck), MCP: ms.HTTP(panel.MCPIdentity), MCPServer: ms,
		Extra: map[string]string{"home": cfg.Paths.Home, "config": cfgFile, "projects": cfg.Paths.Projects, "xcodes": cfg.Paths.Xcodes,
			"sessions": cfg.Paths.Sessions, "logs": cfg.Paths.Logs},
		WebDriverCORSOrigins: cfg.Panel.WebDriverCORSOrigins}

	srv.CIAudience = cfg.Agents.CIAudience // GitHub Actions OIDC sign-in ("" = panel.public_url)
	srv.Secrets, srv.SecretsOpenError = secrets, secretsErr
	m.Admit = func(a store.Actor) error { return srv.AdmitSession(a.Org) }
	if !ids.NeedsSetup() {
		srv.MigrateLegacyTokens(ids.LegacyOrg())
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go srv.Housekeeping(ctx, config.Dur(cfg.Session.IdleTimeout), time.Duration(cfg.Retention.ArchiveDays)*24*time.Hour)
	// engines that keep devices ready fill their pools in the background (backend.Pooler)
	for _, n := range m.Names() {
		if b, _ := m.Backend(n); b != nil {
			if p, ok := b.(backend.Pooler); ok {
				go p.StartPool(ctx)
			}
		}
	}

	errc := make(chan error, 2)
	servers := []*http.Server{{Addr: cfg.Panel.Listen, Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}}
	// The relay to the device UI (x86sim serve: live screens with touch, its hub). Its own token checks protect it.
	if cfg.Panel.DeviceListen != "" {
		target := ""
		for _, n := range m.Names() {
			b, _ := m.Backend(n)
			if _, local := b.(backend.SessionLiveRelay); local {
				continue // session-scoped screens are mounted on the panel
			}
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
			l.Warn("panel.device_listen is set but no enabled backend has an external device UI", "event", "relay.target")
		} else {
			u, err := url.Parse(target)
			if err != nil {
				return fmt.Errorf("device UI address %q: %w", target, err)
			}
			// the relay also serves Graftdeck's own device viewer, and the panel's live screens open it
			viewer := relay.Viewer{Path: cfg.Panel.DeviceViewerPath, Timeout: config.Dur(cfg.Panel.DeviceViewerTimeout)}
			servers = append(servers, &http.Server{Addr: cfg.Panel.DeviceListen, Handler: relay.New(u, srv.FrameAncestors(), relay.WithViewer(viewer), relay.WithErrorLog(cfg.Panel.RelayLogPathBytes, cfg.Panel.RelayErrorKeys, config.Dur(cfg.Panel.RelayErrorInterval))),
				ReadHeaderTimeout: 10 * time.Second})
			srv.SetDeviceViewer(viewer.Path)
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
	if ids.NeedsSetup() {
		fmt.Printf("%s panel: %s (first visit: create the owner account with the setup code in %s)\n", cfg.Name, cfg.Panel.PublicURL, cfg.Panel.TokenFile)
	} else {
		fmt.Printf("%s panel: %s\n", cfg.Name, cfg.Panel.PublicURL)
	}
	fmt.Printf("MCP for agents: %s/mcp (Authorization: Bearer <a token from the Agents page>) or `graftdeck mcp` on stdio\n", cfg.Panel.PublicURL)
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
	// the WebDriver gateway's sessions get their own deadline: stopping an automation server takes seconds
	wctx, wcancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer wcancel()
	if err := srv.Shutdown(wctx); err != nil {
		l.Warn("WebDriver sessions did not all close", "event", "webdriver.shutdown", "err", err.Error())
	}
	l.Info("stopped", "event", "panel.stop")
	return nil
}

func newMCPServer(cfg config.Config) *mcp.Server {
	ms := mcp.New(cfg.Name, version, mcp.Instructions)
	ms.BuildTailBytes = cfg.Session.BuildTailBytes
	ms.ClientInfoBytes = cfg.Agents.ClientInfoBytes
	ms.WatchTools = cfg.Backend.X86Sim.WatchTools
	return ms
}

// cmdMCP serves Graftdeck's MCP on stdin/stdout for a local agent (claude mcp add Graftdeck -- Graftdeck mcp).
func cmdMCP(cfg config.Config, args []string) error {
	m, err := newManager(cfg)
	if err != nil {
		return err
	}
	ms := newMCPServer(cfg)
	ms.AllowAdmin = os.Getenv("GRAFTDECK_MCP_ADMIN") == "1"
	ids, err := openIdentity(cfg)
	if err != nil {
		return err
	}
	if a, ok := m.Backends["android"].(*backend.Android); ok {
		a.SetSingleOrganization(singleOrganization(ids))
	}
	org := ids.FirstOrg()
	if o := os.Getenv("GRAFTDECK_ORG"); o != "" {
		org = o
	}
	if org == "" && !ms.AllowAdmin {
		// A fresh installation has no organization until its owner account exists; without one every tool was refused
		// as "unknown tool status" (a clean install on the Windows test PC, 13 Dec 2026).
		return errors.New("Graftdeck has no organization yet: create the owner account in the panel with the setup code the installer printed, then start graftdeck mcp again")
	}
	secrets, _ := openVault(cfg)
	mcp.Register(ms, mcp.Deps{Manager: m, ConfigFile: config.Path(configFlag), LogsDir: cfg.Paths.Logs, XcodesDir: cfg.Paths.Xcodes,
		CacheDir: cfg.Paths.Cache, ProjectsDir: cfg.Paths.Projects, DefaultDevice: cfg.Session.DefaultDevice,
		DevicePublicURL: cfg.Panel.DevicePublicURL, PanelURL: cfg.Panel.PublicURL, Host: &hoststat.Reader{Dir: cfg.Paths.Home, TTL: 3 * time.Second},
		AllowExec: cfg.Panel.AllowExec, Uploads: newUploads(cfg), CheckoutsDir: cfg.Paths.Checkouts, Secrets: secrets})
	// this machine's own agent: an admin of the first organization (GRAFTDECK_ORG picks another); installation tools
	// only with GRAFTDECK_MCP_ADMIN=1
	p := identity.Principal{Kind: "local", Org: org, Role: identity.Admin, Via: "stdio"}
	if ms.AllowAdmin {
		p = identity.Local(org, "stdio")
	}
	admission := &panel.Server{Identity: ids, Manager: m}
	m.Admit = func(a store.Actor) error { return admission.AdmitSession(a.Org) }
	return ms.ServeStdio(context.Background(), os.Stdin, os.Stdout, p, ids.LegacyOrg(), ids.LegacyOrg)
}

func singleOrganization(ids *identity.Store) func() string {
	return func() string {
		orgs := ids.Orgs()
		if len(orgs) == 1 {
			return orgs[0].ID
		}
		return ""
	}
}

// wireOrganizations tells the engines whether the installation has a single organization (fast pool resets, Android
// source builds); without it they act as if there were several.
func wireOrganizations(m *session.Manager, ids *identity.Store) {
	single := singleOrganization(ids)
	if x, ok := m.Backends["x86sim"].(*backend.X86Sim); ok {
		x.SetPoolSingleOrganization(single)
	}
	if a, ok := m.Backends["android"].(*backend.Android); ok {
		a.SetSingleOrganization(single)
	}
}

// openVault opens the organizations' secrets in the Graftdeck home. A vault that does not open (a damaged or too
// widely readable key file) turns the secret tools off and says why; it never stops Graftdeck.
func openVault(cfg config.Config) (*vault.Vault, error) {
	v, err := vault.Open(cfg.Paths.Home)
	if err != nil {
		logx.For("serve").Warn("secrets vault not open: device_type_secret and the organization's secrets are off", "event", "vault.open", "err", err.Error())
	}
	return v, err
}

// openIdentity opens the accounts file in the Graftdeck home.
func openIdentity(cfg config.Config) (*identity.Store, error) {
	return identity.OpenWithLimits(filepath.Join(cfg.Paths.Home, "identity.json"), config.Dur(cfg.Agents.LegacyTTL), cfg.Panel.PasswordChecks)
}

func newUploads(cfg config.Config) *projects.Store {
	return &projects.Store{Root: cfg.Paths.Uploads, GitAllowedHosts: cfg.Uploads.GitAllowedHosts, Limits: projects.Limits{MaxUpload: int64(cfg.Uploads.MaxMB) << 20,
		MaxUnpacked: int64(cfg.Uploads.MaxUnpackedMB) << 20, MaxFiles: cfg.Uploads.MaxFiles, InspectBytes: int64(cfg.Uploads.InspectBytes),
		MaxClones: cfg.Uploads.MaxClones, CheckoutBytes: cfg.Uploads.CheckoutBytes, CloneSizeCheck: config.Dur(cfg.Uploads.CloneSizeCheck)}}
}

// proxyNets reads panel.trusted_proxies (IPs or CIDRs); a bad entry is skipped with a warning.
func proxyNets(list []string) []*net.IPNet {
	var out []*net.IPNet
	for _, x := range list {
		if !strings.Contains(x, "/") {
			if strings.Contains(x, ":") {
				x += "/128"
			} else {
				x += "/32"
			}
		}
		if _, n, err := net.ParseCIDR(x); err == nil {
			out = append(out, n)
		} else {
			logx.For("serve").Warn("panel.trusted_proxies entry ignored", "event", "config.proxy", "entry", x, "err", err.Error())
		}
	}
	return out
}
