package config

import (
	"os"
	"path/filepath"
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
