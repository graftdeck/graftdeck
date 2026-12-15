package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLoadFileEnvAndValidation(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("GRAFTDECK_HOME", "")
	f := filepath.Join(dir, "graftdeck.json")
	os.WriteFile(f, []byte("// comment line\n{\"paths\":{\"home\":\"~/lab\"},\"session\":{\"cpus\":\"6\"}}\n"), 0o644)
	t.Setenv("GRAFTDECK_PANEL_LISTEN", "0.0.0.0:9999")
	t.Setenv("GRAFTDECK_SESSION_MAX_CONCURRENT", "3")
	c, used, err := Load(f)
	if err != nil || used != f {
		t.Fatalf("load: %v used=%q", err, used)
	}
	if c.Paths.Home != filepath.Join(dir, "lab") || c.Paths.Sessions != filepath.Join(dir, "lab", "sessions") {
		t.Fatalf("paths not expanded/derived: %+v", c.Paths)
	}
	if c.Session.CPUs != "6" || c.Panel.Listen != "0.0.0.0:9999" || c.Session.MaxConcurrent != 3 {
		t.Fatalf("file/env overrides lost: cpus=%s listen=%s max=%d", c.Session.CPUs, c.Panel.Listen, c.Session.MaxConcurrent)
	}
	if c.Versions.X86Sim.Expand() == c.Versions.X86Sim.URL {
		t.Fatal("{version} not expanded in component URL")
	}
	t.Setenv("GRAFTDECK_ENGINE_RUNTIME", "bogus")
	if _, _, err := Load(f); err == nil {
		t.Fatal("invalid runtime must fail validation")
	}
	t.Setenv("GRAFTDECK_ENGINE_RUNTIME", "docker")
	t.Setenv("GRAFTDECK_SESSION_MAX_CONCURRENT", "x")
	if _, _, err := Load(f); err == nil {
		t.Fatal("non-numeric int env must fail")
	}
}

func TestWebDriverCORSOriginsConfig(t *testing.T) {
	if got := Default().Panel.WebDriverCORSOrigins; len(got) != 0 {
		t.Fatalf("default WebDriver CORS origins = %v", got)
	}
	want := []string{"https://inspector.appiumpro.com", "http://localhost:4020", "http://127.0.0.1", "http://[::1]:4020"}
	cfg, err := Parse([]byte(`{"panel":{"webdriver_cors_origins":["https://inspector.appiumpro.com","http://localhost:4020","http://127.0.0.1","http://[::1]:4020"]}}`))
	if err != nil || !slices.Equal(cfg.Panel.WebDriverCORSOrigins, want) {
		t.Fatalf("valid WebDriver CORS origins = %v, err = %v", cfg.Panel.WebDriverCORSOrigins, err)
	}
	for _, origin := range []string{
		"", "null", "*", "https://*.appiumpro.com", "inspector.appiumpro.com", "ftp://inspector.appiumpro.com",
		"https://", "https://:443", "https://example.test/", "https://example.test/path", "https://example.test?",
		"https://example.test?query", "https://example.test#", "https://example.test#fragment", "https://user@example.test",
		"https://example.test:", "https://example.test:not-a-port", "https://example.test:65536", "http://[invalid]:4020",
		"http://::1:4020", "http://[fe80::1%25en0]:4020", "https://a.test,b.test", " https://example.test",
	} {
		t.Run(origin, func(t *testing.T) {
			_, err := Parse(fmt.Appendf(nil, `{"panel":{"webdriver_cors_origins":[%q]}}`, origin))
			if err == nil || !strings.Contains(err.Error(), "panel.webdriver_cors_origins") {
				t.Fatalf("invalid origin %q: %v", origin, err)
			}
		})
	}
}

func TestParseRejectsUnknownKeysBadDurationsAndDisabledDefault(t *testing.T) {
	for _, c := range []struct{ file, want string }{
		{`{"panel":{"lisen":"x"}}`, "lisen"},
		{`{"session":{"timeouts":{"build":"long"}}}`, "session.timeouts.build"},
		{`{"backend":{"kind":"x86sim","enabled":["xnulinux"]}}`, "must be one of backend.enabled"},
		{`{"backend":{"enabled":["x86sim","vmware"]}}`, "vmware"},
		{`{"session":{"launch_check":"soon"}}`, "session.launch_check"},
		{`{"panel":{"pretranslation_stall":"5"}}`, "panel.pretranslation_stall"},
	} {
		if _, err := Parse([]byte(c.file)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err %v, want %q", c.file, err, c.want)
		}
	}
	c, err := Parse([]byte("// comment\n{\"backend\":{\"kind\":\"x86sim\"}}"))
	if err != nil || len(c.Backend.Enabled) != 1 || c.Backend.Enabled[0] != "x86sim" {
		t.Fatalf("enabled defaults to [kind]: %v %v", c.Backend.Enabled, err)
	}
	// the after-launch check is on by default; "0" turns it off
	if Dur(c.Session.LaunchCheck) != 5*time.Second || Dur(c.Panel.PretranslationStall) != 5*time.Minute {
		t.Fatalf("defaults: launch_check %q pretranslation_stall %q", c.Session.LaunchCheck, c.Panel.PretranslationStall)
	}
	if off, err := Parse([]byte(`{"session":{"launch_check":"0"}}`)); err != nil || Dur(off.Session.LaunchCheck) != 0 {
		t.Fatalf("launch_check 0: %v", err)
	}
	if c.Panel.PublicURL != "http://127.0.0.1:7390" || c.Panel.DevicePublicURL != "" {
		t.Fatalf("public urls %q %q", c.Panel.PublicURL, c.Panel.DevicePublicURL)
	}
}

func TestBoolFromEnv(t *testing.T) {
	t.Setenv("GRAFTDECK_PANEL_ALLOW_EXEC", "true")
	c, err := Parse(nil)
	if err != nil || !c.Panel.AllowExec {
		t.Fatalf("allow_exec %v %v", c.Panel.AllowExec, err)
	}
	t.Setenv("GRAFTDECK_PANEL_ALLOW_EXEC", "maybe")
	if _, err := Parse(nil); err == nil {
		t.Fatal("a non-boolean was accepted")
	}
}

func TestLostCloseDuration(t *testing.T) {
	for _, tc := range []struct {
		name, file string
		want       time.Duration
		invalid    bool
	}{
		{name: "default", want: 10 * time.Minute},
		{name: "custom", file: `{"session":{"lost_close":"90s"}}`, want: 90 * time.Second},
		{name: "zero", file: `{"session":{"lost_close":"0"}}`},
		{name: "empty", file: `{"session":{"lost_close":""}}`},
		{name: "negative", file: `{"session":{"lost_close":"-10m"}}`, invalid: true},
		{name: "malformed", file: `{"session":{"lost_close":"soon"}}`, invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Parse([]byte(tc.file))
			if tc.invalid {
				if err == nil || !strings.Contains(err.Error(), "session.lost_close") {
					t.Fatalf("invalid lost_close: %v", err)
				}
			} else if err != nil || Dur(cfg.Session.LostClose) != tc.want {
				t.Fatalf("lost_close = %q, want %s: %v", cfg.Session.LostClose, tc.want, err)
			}
		})
	}
	t.Setenv("GRAFTDECK_SESSION_LOST_CLOSE", "")
	cfg, err := Parse(nil)
	if err != nil || cfg.Session.LostClose != "" {
		t.Fatalf("empty environment override: lost_close = %q, err = %v", cfg.Session.LostClose, err)
	}
}

func TestSaveKeepsABackupAndRefusesBadFiles(t *testing.T) {
	p := filepath.Join(t.TempDir(), "graftdeck.json")
	os.WriteFile(p, []byte("{}"), 0o600)
	if _, err := Save(p, []byte(`{"nope":1}`)); err == nil {
		t.Fatal("saved an invalid file")
	}
	if b, _ := os.ReadFile(p); string(b) != "{}" {
		t.Fatalf("an invalid save changed the file: %q", b)
	}
	if _, err := Save(p, []byte(`{"name":"lab"}`)); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p + ".bak"); string(b) != "{}" {
		t.Fatalf("backup %q", b)
	}
}

func TestX86SimPoolConfig(t *testing.T) {
	c, err := Parse(nil)
	if err != nil {
		t.Fatal(err)
	}
	p, legacy := c.ResolvedX86SimPool()
	if legacy || p.Size != 0 || !strings.HasPrefix(p.Name, "gd") || !X86SimPoolName(p.Name) || p.Model != c.Session.DefaultDevice || p.OS != "" ||
		p.Reset != "apps" || p.Lease != "15m" || p.RefillEvery != "2m" || p.CommandTimeout != "5s" ||
		p.LockRetry != "25ms" || p.UpTimeout != "10m" || p.OutputBytes != 1<<20 {
		t.Fatalf("resolved defaults %+v (legacy %v)", p, legacy)
	}
	t.Setenv("GRAFTDECK_SESSION_DEFAULT_DEVICE", "iPhone from environment")
	c, err = Parse([]byte(`{"session":{"default_device":"iPhone from file","warm_pool":2}}`))
	if err != nil {
		t.Fatal(err)
	}
	p, legacy = c.ResolvedX86SimPool()
	if !legacy || p.Size != 2 || p.Model != "iPhone from environment" {
		t.Fatalf("legacy pool %+v (legacy %v)", p, legacy)
	}
	t.Setenv("GRAFTDECK_BACKEND_X86SIM_POOL_SIZE", "1")
	c, err = Parse([]byte(`{"session":{"warm_pool":2},"backend":{"x86sim":{"pool":{"model":"iPhone 17","os":"27.2","reset":"restart"}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	p, legacy = c.ResolvedX86SimPool()
	if legacy || p.Size != 1 || p.Model != "iPhone 17" || p.OS != "27.2" || p.Reset != "restart" {
		t.Fatalf("overridden pool %+v (legacy %v)", p, legacy)
	}
}

func TestX86SimPoolValidation(t *testing.T) {
	for key, value := range map[string]string{
		"size": "-1", "name": `"--force"`, "model": `"iPhone\n17"`,
		"os": `"27.2 --force"`, "reset": `"none"`, "lease": `"20s"`,
		"refill_every": `"0s"`, "command_timeout": `"soon"`, "lock_retry": `"0s"`, "up_timeout": `"-1s"`, "output_bytes": "0",
	} {
		file := `{"backend":{"x86sim":{"pool":{"size":1,"` + key + `":` + value + `}}}}`
		if _, err := Parse([]byte(file)); err == nil || !strings.Contains(err.Error(), "backend.x86sim.pool."+key) {
			t.Errorf("%s: %v", key, err)
		}
	}
	if _, err := Parse([]byte(`{"session":{"warm_pool":-1}}`)); err == nil || !strings.Contains(err.Error(), "session.warm_pool") {
		t.Fatalf("invalid legacy size: %v", err)
	}
	for _, reset := range []string{"apps", "restart", "erase"} {
		if _, err := Parse([]byte(`{"backend":{"x86sim":{"pool":{"reset":"` + reset + `"}}}}`)); err != nil {
			t.Errorf("reset %s: %v", reset, err)
		}
	}
}

// backend.x86sim.fidelity is high by default (fast measured the same frame rate on one device) and only takes auto,
// fast or high.
func TestX86SimFidelitySetting(t *testing.T) {
	c := Default()
	if c.Backend.X86Sim.Fidelity != "high" {
		t.Fatalf("default fidelity %q", c.Backend.X86Sim.Fidelity)
	}
	for v, ok := range map[string]bool{"auto": true, "fast": true, "high": true, "": false, "low": false} {
		c.Backend.X86Sim.Fidelity = v
		err := c.Validate()
		if bad := err != nil && strings.Contains(err.Error(), "backend.x86sim.fidelity"); bad == ok {
			t.Errorf("fidelity %q: %v", v, err)
		}
	}
}

func TestX86SimRuntimeFetchMemoryConfig(t *testing.T) {
	for _, tc := range []struct {
		file string
		want int
	}{
		{`{}`, 12},
		{`{"backend":{"x86sim":{"runtime_fetch_min_free_gb":0}}}`, 0},
		{`{"backend":{"x86sim":{"runtime_fetch_min_free_gb":16}}}`, 16},
	} {
		c, err := Parse([]byte(tc.file))
		if got := c.Backend.X86Sim.RuntimeFetchMinFreeGB; err != nil || got != tc.want {
			t.Errorf("%s: threshold %d GB, want %d GB (error: %v)", tc.file, got, tc.want, err)
		}
	}
	if _, err := Parse([]byte(`{"backend":{"x86sim":{"runtime_fetch_min_free_gb":-1}}}`)); err == nil || !strings.Contains(err.Error(), "backend.x86sim.runtime_fetch_min_free_gb") {
		t.Fatalf("negative threshold: %v", err)
	}
}

func TestX86SimHomeReadinessConfig(t *testing.T) {
	c, err := Parse(nil)
	if err != nil || Dur(c.Backend.X86Sim.HomeReadyTimeout) != 20*time.Second || Dur(c.Backend.X86Sim.HomeReadyPoll) != 500*time.Millisecond {
		t.Fatalf("home readiness defaults: %+v, %v", c.Backend.X86Sim, err)
	}
	for key, value := range map[string]string{"home_ready_timeout": "0", "home_ready_poll": "-1ms"} {
		file := fmt.Sprintf(`{"backend":{"x86sim":{%q:%q}}}`, key, value)
		if _, err := Parse([]byte(file)); err == nil || !strings.Contains(err.Error(), "backend.x86sim."+key) {
			t.Errorf("%s %q: %v", key, value, err)
		}
	}
	t.Setenv("GRAFTDECK_BACKEND_X86SIM_HOME_READY_POLL", "250ms")
	c, err = Parse([]byte(`{"backend":{"x86sim":{"home_ready_timeout":"8s"}}}`))
	if err != nil || c.Backend.X86Sim.HomeReadyTimeout != "8s" || c.Backend.X86Sim.HomeReadyPoll != "250ms" {
		t.Fatalf("home readiness overrides: %+v, %v", c.Backend.X86Sim, err)
	}
}

func TestX86SimPoolDefaultNameFollowsHome(t *testing.T) {
	name := func(home, override string) string {
		t.Helper()
		c, err := Parse([]byte(fmt.Sprintf(`{"paths":{"home":%q},"backend":{"x86sim":{"pool":{"name":%q}}}}`, home, override)))
		if err != nil {
			t.Fatal(err)
		}
		p, _ := c.ResolvedX86SimPool()
		return p.Name
	}
	first := name("/tmp/gd-first", "")
	if first != name("/tmp/gd-first", "") || first == name("/tmp/gd-second", "") || !X86SimPoolName(first) {
		t.Fatalf("invalid or shared default pool name %q", first)
	}
	if got := name("/tmp/gd-first", "testing"); got != "testing" {
		t.Fatalf("explicit pool name = %q", got)
	}
}

// The pool name x86sim gets fits its own rule (0.13.0: "1-16 of a-z 0-9 -"): the first default,
// "graftdeck-" + 12 hex digits, was refused on the Windows 11 test PC and the pool never came up.
func TestX86SimPoolNameFitsX86Sim(t *testing.T) {
	c := Default()
	c.Paths.Home = "/home/agent/.graftdeck"
	p, _ := c.ResolvedX86SimPool()
	if len(p.Name) > 16 || !X86SimPoolName(p.Name) {
		t.Fatalf("default pool name %q does not fit x86sim's rule", p.Name)
	}
	for name, ok := range map[string]bool{"graftdeck": true, "gd1a2b3c4d5e6f": true, "a": true, "0123456789abcdef": true,
		"graftdeck-556298531105": false, "Graftdeck": false, "gd_pool": false, "-gd": false, "": false} {
		if X86SimPoolName(name) != ok {
			t.Errorf("X86SimPoolName(%q) = %v, want %v", name, !ok, ok)
		}
	}
}

func TestPoolNameDiagnostic(t *testing.T) {
	for _, name := range []string{"BAD", "bad_name", "-bad", strings.Repeat("a", 17)} {
		c := Default()
		c.Backend.Enabled = []string{c.Backend.Kind}
		c.Backend.X86Sim.Pool.Name = name
		err := c.Validate()
		if err == nil || !strings.Contains(err.Error(), "1–16") || !strings.Contains(err.Error(), "a-z") || !strings.Contains(err.Error(), "0-9") || !strings.Contains(err.Error(), "hyphen") || !strings.Contains(err.Error(), "start") || strings.Contains(err.Error(), "underscore") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestAndroidSourceBuildModes(t *testing.T) {
	for _, mode := range []string{"single-team", "on", "off", "", "auto"} {
		_, err := Parse(fmt.Appendf(nil, `{"backend":{"android":{"source_builds":%q}}}`, mode))
		if (mode == "" || mode == "auto") != (err != nil) {
			t.Errorf("%q: %v", mode, err)
		}
	}
}

func TestAndroidPolicyLimits(t *testing.T) {
	t.Setenv("GRAFTDECK_BACKEND_ANDROID_MAX_INSTANCES", "3")
	cfg, err := Parse(nil)
	a := cfg.Backend.Android
	if err != nil || a.MaxInstances != 3 || a.SourceBuilds != "single-team" || a.LiveGrantRecheck != "250ms" || a.MaxPasteSteps != 64 || a.MaxCodecConfigBytes != 65536 {
		t.Fatalf("Android defaults: %v, %v", a, err)
	}
	for _, bad := range []string{`"live_grant_recheck":"0s"`, `"max_paste_steps":0`, `"max_paste_steps":1025`, `"max_codec_config_bytes":0`, `"max_codec_config_bytes":67108865`} {
		if _, err := Parse([]byte(`{"backend":{"android":{` + bad + `}}}`)); err == nil {
			t.Error("accepted " + bad)
		}
	}
}

func TestProjectWorkspaceRetention(t *testing.T) {
	example, err := os.ReadFile("../../config/graftdeck.example.json")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := Parse(example)
	if err != nil || cfg.Session.ProjectKeep != Default().Session.ProjectKeep {
		t.Fatalf("example project_keep %q: %v", cfg.Session.ProjectKeep, err)
	}
	for _, value := range []string{"0", "-1h", "tomorrow", "48h"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("GRAFTDECK_SESSION_PROJECT_KEEP", value)
			cfg, err := Parse(nil)
			if value == "48h" {
				if err != nil || cfg.Session.ProjectKeep != value {
					t.Fatalf("project_keep = %q: %v", cfg.Session.ProjectKeep, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "session.project_keep") {
				t.Fatalf("invalid project_keep = %q: %v", value, err)
			}
		})
	}
}

func TestX86SimSavedConfiguration(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	defaults, err := Parse(nil)
	if err != nil {
		t.Fatal(err)
	}
	pool, _ := defaults.ResolvedX86SimPool()
	s := pool.Saved
	if s.MaxPerOrg != 10 || s.MaxTotalGB != 60 || s.MaxTitleBytes != 200 || s.CommandTimeout != "30s" || s.CopyTimeout != "10m" ||
		s.MetadataDir != filepath.Join(defaults.Paths.Home, "saved-x86sim") {
		t.Fatalf("saved defaults: %+v", s)
	}
	t.Setenv("GRAFTDECK_BACKEND_X86SIM_SAVED_MAX_TOTAL_GB", "8")
	c, err := Parse([]byte(`{"backend":{"x86sim":{"deny_tools":["other"],"saved":{"max_per_org":3,"metadata_dir":"~/catalog"}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	pool, _ = c.ResolvedX86SimPool()
	if pool.Saved.MaxPerOrg != 3 || pool.Saved.MaxTotalGB != 8 || pool.Saved.MetadataDir != filepath.Join(os.Getenv("HOME"), "catalog") {
		t.Fatalf("saved overrides: %+v", pool.Saved)
	}
	if got := strings.Join(c.Backend.X86Sim.DenyTools, ","); got != "other,sim_saved" {
		t.Fatalf("custom list bypassed saved state isolation: %q", got)
	}
	t.Setenv("GRAFTDECK_BACKEND_X86SIM_SAVED_MAX_TOTAL_GB", "0")
	if _, err := Parse(nil); err == nil || !strings.Contains(err.Error(), "saved.max_total_gb") {
		t.Fatalf("zero disk limit accepted: %v", err)
	}
	t.Setenv("GRAFTDECK_BACKEND_X86SIM_SAVED_MAX_TOTAL_GB", "8")
	for _, setting := range []string{`"max_per_org":0`, `"max_title_bytes":0`, `"metadata_dir":"relative"`, `"copy_timeout":"0"`, `"command_timeout":"eventually"`} {
		key, _, _ := strings.Cut(setting, ":")
		file := `{"backend":{"x86sim":{"saved":{` + setting + `}}}}`
		if _, err := Parse([]byte(file)); err == nil || !strings.Contains(err.Error(), "saved."+strings.Trim(key, `"`)) {
			t.Fatalf("accepted %s: %v", setting, err)
		}
	}
}

// session.max_lifetime now closes sessions, so a value that is not a duration is refused instead of read as "never".
func TestSessionMaxLifetimeIsADuration(t *testing.T) {
	for value, ok := range map[string]bool{"12h": true, "0": true, "soon": false, "-1h": false, "": false} {
		_, err := Parse([]byte(`{"session":{"max_lifetime":"` + value + `"}}`))
		if (err == nil) != ok || err != nil && !strings.Contains(err.Error(), "session.max_lifetime") {
			t.Errorf("max_lifetime %q: %v", value, err)
		}
	}
}

func TestPanelMetricsConfig(t *testing.T) {
	if got := Default().Panel.Metrics; got != "off" {
		t.Fatalf("default panel.metrics = %q, want off", got)
	}
	example, err := os.ReadFile("../../config/graftdeck.example.json")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := Parse(example)
	if err != nil || cfg.Panel.Metrics != "off" {
		t.Fatalf("example panel.metrics = %q: %v", cfg.Panel.Metrics, err)
	}
	for value, ok := range map[string]bool{
		"off":    true,
		"local":  true,
		"token":  true,
		"":       false,
		"on":     false,
		"public": false,
		"LOCAL":  false,
	} {
		c, err := Parse(fmt.Appendf(nil, `{"panel":{"metrics":%q}}`, value))
		if (err == nil) != ok {
			t.Errorf("panel.metrics %q: err = %v, want ok=%v", value, err, ok)
		}
		if ok && c.Panel.Metrics != value {
			t.Errorf("panel.metrics %q: got %q", value, c.Panel.Metrics)
		}
		if !ok && (err == nil || !strings.Contains(err.Error(), "panel.metrics")) {
			t.Errorf("panel.metrics %q: err = %v, want mention of panel.metrics", value, err)
		}
	}
	t.Setenv("GRAFTDECK_PANEL_METRICS", "local")
	if cfg, err := Parse(nil); err != nil || cfg.Panel.Metrics != "local" {
		t.Fatalf("env override panel.metrics = %q, err = %v", cfg.Panel.Metrics, err)
	}
	t.Setenv("GRAFTDECK_PANEL_METRICS", "everyone")
	if _, err := Parse(nil); err == nil || !strings.Contains(err.Error(), "panel.metrics") {
		t.Fatalf("invalid env panel.metrics: %v", err)
	}
}

func TestGitAllowedHostsConfig(t *testing.T) {
	cfg, err := Parse([]byte(`{"uploads":{"git_allowed_hosts":["Git.Example.test.","100.64.0.0/10","fd00::/8","::ffff:10.0.0.0/104"]}}`))
	if err != nil || len(cfg.Uploads.GitAllowedHosts) != 4 {
		t.Fatalf("valid git destinations: %v, %v", cfg.Uploads.GitAllowedHosts, err)
	}
	for _, entry := range []string{"", "*.example.test", "https://git.example.test", "git.example.test:443", "127.1", "10.0.0.0/33", "fd00::1/129"} {
		raw := fmt.Sprintf(`{"uploads":{"git_allowed_hosts":[%q]}}`, entry)
		if _, err := Parse([]byte(raw)); err == nil || !strings.Contains(err.Error(), GitAllowedHostsKey) {
			t.Errorf("invalid git destination %q: %v", entry, err)
		}
	}
}
