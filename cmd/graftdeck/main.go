// Command Graftdeck: a disposable Apple development environment for AI agents, people without a Mac and CI.
// See docs/ARCHITECTURE.md. Every setting comes from internal/config (graftdeck.json + GRAFTDECK_* env).
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/logx"
	"github.com/graftdeck/graftdeck/internal/xcodes"
)

var version = "0.2.0-dev" // set with -ldflags "-X main.version=..."

// configFlag is -config as given (serve's settings page edits that file).
var configFlag string

type command struct {
	name, usage string
	run         func(cfg config.Config, args []string) error
}

func commands() []command {
	return []command{
		{"version", "print the version", cmdVersion},
		{"config", "print the effective configuration (defaults + file + env)", cmdConfig},
		{"doctor", "check the host, the configuration, the folders and every enabled backend", cmdDoctor},
		{"xcodes", "list the Xcode .xip files and each backend's Xcode, SDK and runtimes", cmdXcodes},
		{"backends", "list the enabled backends and their health", cmdBackends},
		{"devices", "list every backend's simulators (and which session owns each)", cmdDevices},
		{"sessions", "list sessions (live and archived): [-live] [-json]", cmdSessions},
		{"up", "open a session: [-backend B] [-device NAME] [-project DIR] [-actor kind:name]", cmdUp},
		{"run", "sync, build, install and launch: run SESSION [-scheme S]", cmdRun},
		{"screenshot", "save a screenshot of the session's device: screenshot SESSION", cmdScreenshot},
		{"apps", "list the apps on the session's device: apps SESSION [-json]", cmdApps},
		{"app", "launch, terminate or uninstall an app: app SESSION launch|terminate|uninstall BUNDLEID", cmdApp},
		{"logs", "an app's log: logs SESSION BUNDLEID [-follow] [-lines N]", cmdLogs},
		{"live", "print an expiring link to the session's live screen (touch, keys): live SESSION", cmdLive},
		{"adb", "tunnel your own adb to a session's Android device: adb SESSION [-url PANEL] [-token-file F]", cmdADB},
		{"record", "record the screen: record SESSION start [-max S] | stop", cmdRecord},
		{"timeline", "the session's steps and its agents' MCP calls: timeline SESSION [-json]", cmdTimeline},
		{"down", "close a session and archive it: down SESSION", cmdDown},
		{"android-image", "fetch or update the configured Cuttlefish image: android-image fetch", cmdAndroidImage},
		{"serve", "run the control panel, the device relay, the MCP endpoint and housekeeping", cmdServe},
		{"mcp", "MCP server for AI agents on stdin/stdout (claude mcp add graftdeck -- graftdeck mcp)", cmdMCP},
		{"init", "connect this machine's AI agents to a panel: init [--client NAME|--all] [--url URL] [--token-file F] [--skill] [--dry-run] [--force]", cmdInit},
		{"users", "accounts on this machine: users list | reset EMAIL | admin EMAIL on|off | enable|disable EMAIL", cmdUsers},
		{"update", "install the newest release (signature and checksum verified): update [--check] [--url BASE] [--force] [--rollback]", cmdUpdate},
		{"backup", "save accounts, configuration and sessions: backup [--small] [FILE.tar.gz]", cmdBackup},
		{"restore", "bring a backup back (Graftdeck stopped): restore [--force] FILE.tar.gz", cmdRestore},
	}
}

func main() {
	flag.StringVar(&configFlag, "config", "", "config file (default $GRAFTDECK_CONFIG or <home>/graftdeck.json)")
	flag.Usage = usage
	flag.Parse()
	cfg, used, err := config.Load(configFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if err := logx.InitRotation(cfg.Paths.Logs, cfg.Log.Level, cfg.Log.Format, cfg.Log.MaxBytes, cfg.Log.KeepFiles); err != nil {
		fmt.Fprintln(os.Stderr, "logs:", err)
		os.Exit(2)
	}
	if before, after, err := raiseFileLimit(); err != nil {
		slog.Warn("could not raise the open-file limit for builds", "event", "graftdeck.file_limit", "soft", before, "err", err.Error())
	} else if after != before {
		slog.Debug("open-file limit raised for builds", "event", "graftdeck.file_limit", "from", before, "to", after)
	}
	args := flag.Args()
	if len(args) == 0 {
		usage()
		os.Exit(2)
	}
	for _, c := range commands() {
		if c.name == args[0] {
			start := time.Now()
			err := c.run(cfg, args[1:])
			l := logx.For("cli")
			if err != nil {
				l.Error("command failed", "event", "cli."+c.name, "config_file", used, logx.Since(start), "err", err.Error())
				fmt.Fprintln(os.Stderr, "error:", err)
				os.Exit(1)
			}
			// read-only commands (an agent or a script may poll them) log at debug, actions at info
			lvl := slog.LevelInfo
			switch c.name {
			case "version", "config", "sessions", "devices", "backends", "xcodes", "apps", "timeline", "doctor", "logs":
				lvl = slog.LevelDebug
			}
			l.Log(context.Background(), lvl, "command done", "event", "cli."+c.name, "config_file", used, logx.Since(start))
			return
		}
	}
	fmt.Fprintf(os.Stderr, "unknown command %q\n\n", args[0])
	usage()
	os.Exit(2)
}

func usage() {
	fmt.Fprintf(os.Stderr, "usage: graftdeck [-config FILE] <command> [args]\n\ncommands:\n")
	for _, c := range commands() {
		fmt.Fprintf(os.Stderr, "  %-10s %s\n", c.name, c.usage)
	}
}

func cmdVersion(cfg config.Config, _ []string) error {
	fmt.Printf("%s %s (x86sim %s, swift %s)\n", cfg.Name, version, cfg.Versions.X86Sim.Version, cfg.Versions.Swift.Version)
	return nil
}

func cmdConfig(cfg config.Config, _ []string) error {
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(b))
	return nil
}

// cmdDoctor checks what Graftdeck needs and prints one line per check: folders, the setup code, every enabled backend
// (its health and its own setup checks), the relay and the Xcode folder. It fails when a backend fails.
func cmdDoctor(cfg config.Config, _ []string) error {
	type line struct{ mark, name, msg string }
	var out []line
	add := func(mark, name, msg string) { out = append(out, line{mark, name, msg}) }
	failed := 0
	for _, d := range []string{cfg.Paths.Home, cfg.Paths.Xcodes, cfg.Paths.Cache, cfg.Paths.Sessions, cfg.Paths.Logs, cfg.Paths.Projects} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			add("FAIL", "folders", err.Error())
			failed++
		}
	}
	add("ok", "folders", cfg.Paths.Home)
	if _, err := os.Stat(cfg.Panel.TokenFile); err == nil {
		add("ok", "setup code", cfg.Panel.TokenFile+" (creates the first account; then a local admin key)")
	} else {
		add("info", "setup code", "made on the first `graftdeck serve`")
	}
	m, err := newManager(cfg)
	if err != nil {
		return err
	}
	ctx, cancel := ctxFor(3 * time.Minute)
	defer cancel()
	for _, n := range m.Names() {
		b, _ := m.Backend(n)
		h, err := b.Health(ctx)
		if err != nil {
			add("FAIL", n, err.Error())
			failed++
			continue
		}
		var parts []string
		for k, v := range h {
			if k != "backend" {
				parts = append(parts, k+": "+v)
			}
		}
		add("ok", n, strings.Join(parts, " · "))
		if tc, ok := b.(backend.Toolchain); ok {
			if ti, err := tc.Toolchain(ctx); err == nil {
				for _, c := range ti.Checks {
					if c.Status != "ok" {
						msg := c.Detail
						if c.Fix != "" {
							msg += " → " + c.Fix
						}
						add("warn", n+": "+c.Name, msg)
					}
				}
			}
		}
		if lv, ok := b.(backend.LiveViewer); ok && lv.DeviceUI() != "" {
			if cfg.Panel.DeviceListen == "" {
				add("warn", n+": live screen", "panel.device_listen is not set: the panel cannot show live screens")
			} else if err := lv.EnsureDeviceUI(ctx); err != nil {
				add("warn", n+": device UI", err.Error())
			} else {
				add("ok", n+": device UI", lv.DeviceUI()+" (relayed at "+cfg.Panel.DevicePublicURL+")")
			}
		}
	}
	// the folder is listed only: sessions build with each backend's own Xcode (graftdeck xcodes)
	if l, err := xcodes.Scan(cfg.Paths.Xcodes, cfg.Paths.Cache); err == nil && len(l) > 0 {
		add("info", "xcodes", fmt.Sprintf("%d .xip in %s, listed only (not prepared); each backend's Xcode: graftdeck xcodes", len(l), cfg.Paths.Xcodes))
	} else {
		add("info", "xcodes", "each backend brings its own Xcode: graftdeck xcodes")
	}
	for _, l := range out {
		fmt.Printf("%-4s %-26s %s\n", l.mark, l.name, l.msg)
	}
	if failed > 0 {
		return fmt.Errorf("%d check(s) failed", failed)
	}
	return nil
}

func cmdXcodes(cfg config.Config, _ []string) error {
	// what a session builds with: each backend's own Xcode
	m, err := newManager(cfg)
	if err != nil {
		return err
	}
	ctx, cancel := ctxFor(3 * time.Minute)
	defer cancel()
	w := tabwriter.NewWriter(os.Stdout, 2, 4, 2, ' ', 0)
	fmt.Fprintln(w, "BACKEND\tXCODE IN USE\tRUNTIMES\tWHERE IT COMES FROM")
	for _, n := range m.Names() {
		b, _ := m.Backend(n)
		tc, ok := b.(backend.Toolchain)
		if !ok {
			continue
		}
		ti, err := tc.Toolchain(ctx)
		if err != nil {
			fmt.Fprintf(w, "%s\t(error: %s)\t\t\n", n, err)
			continue
		}
		var rs []string
		for _, r := range ti.Runtimes {
			rs = append(rs, strings.TrimSpace(r.Name+" "+r.Build))
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", n, ti.Xcode, strings.Join(rs, ", "), ti.XcodeSource)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	l, err := xcodes.Scan(cfg.Paths.Xcodes, cfg.Paths.Cache)
	if err != nil {
		return err
	}
	fmt.Printf("\nXcode .xip files in %s (listed only: Graftdeck does not prepare them yet)\n", cfg.Paths.Xcodes)
	w = tabwriter.NewWriter(os.Stdout, 2, 4, 2, ' ', 0)
	fmt.Fprintln(w, "VERSION\tSTATUS\tSIZE\tFILE")
	for _, x := range l {
		fmt.Fprintf(w, "%s\t%s\t%.1f GB\t%s\n", x.Version, x.Status, float64(x.Size)/1e9, x.File)
	}
	return w.Flush()
}
