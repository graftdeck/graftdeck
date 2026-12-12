package main

import (
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/panel"
	"github.com/graftdeck/graftdeck/internal/relay"
	"github.com/graftdeck/graftdeck/internal/store"
)

// sessionArgs splits "SESSION [flags]" (the id first, as agents write it) and parses the flags.
func sessionArgs(name string, args []string, setup func(fs *flag.FlagSet)) (string, *flag.FlagSet, error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	actor := fs.String("actor", "", "who acts: agent:NAME | human:NAME | ci:NAME (default $GRAFTDECK_ACTOR or human:$USER)")
	_ = actor
	if setup != nil {
		setup(fs)
	}
	if len(args) < 1 || strings.HasPrefix(args[0], "-") {
		return "", fs, fmt.Errorf("usage: %s SESSION [flags]", name)
	}
	return args[0], fs, fs.Parse(args[1:])
}

func actorFlag(fs *flag.FlagSet) string { return fs.Lookup("actor").Value.String() }

func terminalField(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return '?'
		}
		return r
	}, s)
}

// JSON already escapes C0 characters. Escape DEL and C1 without changing the decoded fields.
var jsonControls = regexp.MustCompile(`[\x7f-\x{9f}]`)

func printJSON(v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	b = jsonControls.ReplaceAllFunc(b, func(p []byte) []byte {
		r, _ := utf8.DecodeRune(p)
		return fmt.Appendf(nil, `\u%04x`, r)
	})
	_, err = os.Stdout.Write(append(b, '\n'))
	return err
}

func cmdSessions(cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("sessions", flag.ContinueOnError)
	live := fs.Bool("live", false, "only live sessions")
	asJSON := fs.Bool("json", false, "JSON output")
	if err := fs.Parse(args); err != nil {
		return err
	}
	m, err := newManager(cfg)
	if err != nil {
		return err
	}
	l, err := m.Store.List(*live)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(l)
	}
	w := tabwriter.NewWriter(os.Stdout, 2, 4, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tSTATE\tBACKEND\tACTOR\tDEVICE\tCREATED")
	for _, s := range l {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s:%s\t%s\t%s\n", terminalField(s.ID), terminalField(string(s.State)), terminalField(s.Backend), terminalField(s.Actor.Kind), terminalField(s.Actor.Name), terminalField(s.Device), s.Created.Local().Format("2006-01-02 15:04"))
	}
	return w.Flush()
}

func cmdBackends(cfg config.Config, _ []string) error {
	m, err := newManager(cfg)
	if err != nil {
		return err
	}
	ctx, cancel := ctxFor(3 * time.Minute)
	defer cancel()
	failed := 0
	for _, n := range m.Names() {
		b, _ := m.Backend(n)
		def := ""
		if n == m.Default {
			def = " (default)"
		}
		h, err := b.Health(ctx)
		fmt.Printf("%s%s\n", n, def)
		for k, v := range h {
			fmt.Printf("  %-10s %s\n", k, v)
		}
		if err != nil {
			fmt.Printf("  FAIL       %s\n", err)
			failed++
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d backend(s) failed their check", failed)
	}
	return nil
}

func cmdDevices(cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("devices", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "JSON output")
	if err := fs.Parse(args); err != nil {
		return err
	}
	m, err := newManager(cfg)
	if err != nil {
		return err
	}
	ctx, cancel := ctxFor(2 * time.Minute)
	defer cancel()
	owner := map[string]string{}
	if live, err := m.Store.List(true); err == nil {
		for _, s := range live {
			owner[s.Backend+"/"+s.Endpoints["device"]] = s.ID
		}
	}
	all := map[string][]backend.DeviceState{}
	w := tabwriter.NewWriter(os.Stdout, 2, 4, 2, ' ', 0)
	if !*asJSON {
		fmt.Fprintln(w, "BACKEND\tDEVICE\tMODEL\tOS\tSTATE\tCPU\tMEMORY\tSESSION")
	}
	for _, n := range m.Names() {
		b, _ := m.Backend(n)
		dl, ok := b.(backend.DeviceLister)
		if !ok {
			continue
		}
		ds, err := dl.Devices(ctx)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: %s\n", terminalField(n), terminalField(err.Error()))
			continue
		}
		all[n] = ds
		for _, d := range ds {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%.0f%%\t%.0f MB\t%s\n", terminalField(n), terminalField(d.ID), terminalField(d.Model), terminalField(d.OS), terminalField(d.State), d.CPUPct, d.MemoryMB, terminalField(owner[n+"/"+d.ID]))
		}
	}
	if *asJSON {
		return printJSON(all)
	}
	return w.Flush()
}

func cmdUp(cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("up", flag.ContinueOnError)
	be := fs.String("backend", "", "backend (default backend.kind): "+strings.Join(cfg.Backend.Enabled, ", "))
	device := fs.String("device", "", "simulator device model")
	runtime := fs.String("runtime", "", "simulator runtime identifier (x86sim: installed build or version; omit for the engine's default)")
	project := fs.String("project", "", "project directory to sync into the session")
	actor := fs.String("actor", "", "who opens it: agent:NAME | human:NAME | ci:NAME")
	if err := fs.Parse(args); err != nil {
		return err
	}
	m, err := newManager(cfg)
	if err != nil {
		return err
	}
	ctx, cancel := ctxFor(time.Hour)
	defer cancel()
	ids, err := openIdentity(cfg)
	if err != nil {
		return err
	}
	who := parseActor(*actor)
	who.Org = ids.FirstOrg()
	admission := &panel.Server{Identity: ids, Manager: m}
	m.Admit = func(a store.Actor) error { return admission.AdmitSession(a.Org) }
	s, err := m.Up(ctx, who, *be, backend.Target{Xcode: cfg.Session.DefaultXcode, Runtime: *runtime, Device: cmp.Or(*device, m.DeviceDefault(*be, cfg.Session.DefaultDevice))}, *project)
	if s != nil {
		fmt.Println(s.ID)
	}
	return err
}

func cmdRun(cfg config.Config, args []string) error {
	var scheme *string
	id, fs, err := sessionArgs("run", args, func(fs *flag.FlagSet) {
		scheme = fs.String("scheme", "", "build scheme (x86sim: Xcode projects and workspaces only); omit to use the default")
	})
	if err != nil {
		return err
	}
	m, err := newManager(cfg)
	if err != nil {
		return err
	}
	ctx, cancel := ctxFor(2 * time.Hour)
	defer cancel()
	res, err := m.Run(ctx, parseActor(actorFlag(fs)), id, *scheme, os.Stdout)
	if err == nil {
		fmt.Printf("\nrunning %s (%s) — build %s\n", res.BundleID, res.App, res.Duration.Round(time.Millisecond))
	}
	return err
}

func cmdScreenshot(cfg config.Config, args []string) error {
	id, fs, err := sessionArgs("screenshot", args, nil)
	if err != nil {
		return err
	}
	m, err := newManager(cfg)
	if err != nil {
		return err
	}
	ctx, cancel := ctxFor(5 * time.Minute)
	defer cancel()
	p, err := m.Screenshot(ctx, parseActor(actorFlag(fs)), id)
	if err == nil {
		fmt.Println(p)
	}
	return err
}

func cmdApps(cfg config.Config, args []string) error {
	var asJSON *bool
	id, _, err := sessionArgs("apps", args, func(fs *flag.FlagSet) { asJSON = fs.Bool("json", false, "JSON output") })
	if err != nil {
		return err
	}
	m, err := newManager(cfg)
	if err != nil {
		return err
	}
	ctx, cancel := ctxFor(5 * time.Minute)
	defer cancel()
	apps, err := m.Apps(ctx, id)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(apps)
	}
	w := tabwriter.NewWriter(os.Stdout, 2, 4, 2, ' ', 0)
	fmt.Fprintln(w, "BUNDLE ID\tNAME\tVERSION\tTYPE")
	for _, a := range apps {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", a.BundleID, a.Name, a.Version, a.Type)
	}
	return w.Flush()
}

func cmdApp(cfg config.Config, args []string) error {
	if len(args) < 3 {
		return fmt.Errorf("usage: app SESSION launch|terminate|uninstall BUNDLEID [-actor kind:name]")
	}
	id, action, bundle := args[0], args[1], args[2]
	fs := flag.NewFlagSet("app", flag.ContinueOnError)
	actor := fs.String("actor", "", "who acts")
	if err := fs.Parse(args[3:]); err != nil {
		return err
	}
	m, err := newManager(cfg)
	if err != nil {
		return err
	}
	ctx, cancel := ctxFor(5 * time.Minute)
	defer cancel()
	return m.AppAction(ctx, parseActor(*actor), id, action, bundle)
}

func cmdLogs(cfg config.Config, args []string) error {
	if len(args) < 2 {
		return fmt.Errorf("usage: logs SESSION BUNDLEID [-follow] [-lines N]")
	}
	fs := flag.NewFlagSet("logs", flag.ContinueOnError)
	follow := fs.Bool("follow", false, "keep following (Ctrl-C to stop)")
	lines := fs.Int("lines", 200, "lines of history")
	if err := fs.Parse(args[2:]); err != nil {
		return err
	}
	m, err := newManager(cfg)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return m.AppLog(ctx, args[0], args[1], *lines, *follow, os.Stdout)
}

func cmdLive(cfg config.Config, args []string) error {
	id, fs, err := sessionArgs("live", args, nil)
	if err != nil {
		return err
	}
	m, err := newManager(cfg)
	if err != nil {
		return err
	}
	ctx, cancel := ctxFor(2 * time.Minute)
	defer cancel()
	a := parseActor(actorFlag(fs))
	s, err := m.Store.Get(id)
	if err != nil {
		return err
	}
	b, err := m.Backend(s.Backend)
	if err != nil {
		return err
	}
	base, viewer := cfg.Panel.DevicePublicURL, cfg.Panel.DeviceViewerPath
	if lv, local := b.(backend.SessionLiveRelay); local {
		base, viewer = cmp.Or(lv.LiveRelayBase(), cfg.Panel.PublicURL), ""
	}
	if base == "" {
		return fmt.Errorf("no public URL configured for this device's relay")
	}
	l, err := m.LiveLink(ctx, a, id, "cli:"+a.Kind+":"+a.Name, true)
	if err != nil {
		return err
	}
	if _, err := backend.RelayURL(base, l.Path); err != nil {
		return err
	}
	path := l.Path
	if v, ok := relay.ViewerLink(viewer, l.Path); ok { // Graftdeck's own viewer: the screen alone
		path = v
	}
	u, err := backend.RelayURL(base, path)
	if err != nil {
		return err
	}
	fmt.Printf("%s\n(expires %s; graftdeck serve must be running for the relay)\n", u, l.Expires.Local().Format("15:04"))
	return nil
}

func cmdRecord(cfg config.Config, args []string) error {
	if len(args) < 2 {
		return fmt.Errorf("usage: record SESSION start [-max S] | stop")
	}
	fs := flag.NewFlagSet("record", flag.ContinueOnError)
	max := fs.Int("max", 300, "longest recording in seconds (x86sim allows 300)")
	actor := fs.String("actor", "", "who acts")
	if err := fs.Parse(args[2:]); err != nil {
		return err
	}
	m, err := newManager(cfg)
	if err != nil {
		return err
	}
	ctx, cancel := ctxFor(5 * time.Minute)
	defer cancel()
	switch args[1] {
	case "start":
		return m.RecordStart(ctx, parseActor(*actor), args[0], *max)
	case "stop":
		p, err := m.RecordStop(ctx, parseActor(*actor), args[0])
		if err == nil {
			fmt.Println(p)
		}
		return err
	}
	return fmt.Errorf("record: start or stop")
}

func cmdTimeline(cfg config.Config, args []string) error {
	var asJSON *bool
	id, _, err := sessionArgs("timeline", args, func(fs *flag.FlagSet) { asJSON = fs.Bool("json", false, "JSON output") })
	if err != nil {
		return err
	}
	m, err := newManager(cfg)
	if err != nil {
		return err
	}
	ctx, cancel := ctxFor(time.Minute)
	defer cancel()
	tl, err := m.Timeline(ctx, id)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(tl)
	}
	for _, e := range tl {
		ms := ""
		if e.MS > 0 {
			ms = fmt.Sprintf(" (%.1f s)", float64(e.MS)/1000)
		}
		fmt.Printf("%s  %-5s %-22s %-22s %s%s\n", e.Time.Local().Format("15:04:05"), e.Level, e.Event, e.Actor, e.Msg, ms)
	}
	return nil
}

func cmdDown(cfg config.Config, args []string) error {
	var confirmed string
	id, fs, err := sessionArgs("down", args, func(fs *flag.FlagSet) {
		fs.StringVar(&confirmed, "confirm-released", "", "exact device ID after manual cleanup of a pending release")
	})
	if err != nil {
		return err
	}
	m, err := newManager(cfg)
	if err != nil {
		return err
	}
	ctx, cancel := ctxFor(15 * time.Minute)
	defer cancel()
	if confirmed != "" {
		return m.ConfirmReleased(id, confirmed)
	}
	return m.Down(ctx, parseActor(actorFlag(fs)), id, "down")
}
