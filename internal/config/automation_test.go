package config

import (
	"os"
	"strings"
	"testing"
)

func TestConfigAutomationDefaults(t *testing.T) {
	c, err := Parse(nil)
	if err != nil {
		t.Fatal(err)
	}
	wda, uia2 := c.Backend.X86Sim.Automation, c.Backend.Android.Automation
	if wda.Version != "17.1.11" || wda.DownloadURL() != "https://registry.npmjs.org/appium-webdriveragent/-/appium-webdriveragent-17.1.11.tgz" ||
		uia2.Version != "11.6.1" || uia2.DownloadURL() != "https://registry.npmjs.org/appium-uiautomator2-server/-/appium-uiautomator2-server-11.6.1.tgz" {
		t.Fatalf("default npm releases: WDA %+v, UIA2 %+v", wda, uia2)
	}
	if wda.StartTimeout != "5m" || uia2.StartTimeout != "5m" {
		t.Fatalf("default start timeouts: WDA %s, UIA2 %s", wda.StartTimeout, uia2.StartTimeout)
	}
	data, err := os.ReadFile("../../config/graftdeck.example.json")
	if err != nil {
		t.Fatal(err)
	}
	example, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	if example.Backend.X86Sim.Automation != wda || example.Backend.Android.Automation != uia2 {
		t.Fatal("example automation config differs from defaults")
	}
}

func TestConfigAutomationOverrides(t *testing.T) {
	t.Setenv("GRAFTDECK_BACKEND_X86SIM_AUTOMATION_VERSION", "17.2.0")
	t.Setenv("GRAFTDECK_BACKEND_ANDROID_AUTOMATION_START_TIMEOUT", "2m")
	c, err := Parse([]byte(`{"backend":{"x86sim":{"automation":{"url":"https://mirror.example/wda-{version}.tgz"}},"android":{"automation":{"max_bytes":50000}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.Backend.X86Sim.Automation.DownloadURL() != "https://mirror.example/wda-17.2.0.tgz" ||
		c.Backend.Android.Automation.StartTimeout != "2m" || c.Backend.Android.Automation.MaxBytes != 50000 {
		t.Fatalf("automation overrides were lost: %+v, %+v", c.Backend.X86Sim.Automation, c.Backend.Android.Automation)
	}
}

func TestConfigAutomationValidation(t *testing.T) {
	for field, invalid := range map[string]string{
		"version": `"../17.1.11"`, "url": `"http://npm.example/a.tgz"`, "integrity": `"sha512-Zm9v"`,
		"start_timeout": `"0s"`, "download_timeout": `"11m"`, "max_bytes": `268435457`,
	} {
		for _, engine := range []string{"x86sim", "android"} {
			t.Run(engine+"/"+field, func(t *testing.T) {
				_, err := Parse([]byte(`{"backend":{"` + engine + `":{"automation":{"` + field + `":` + invalid + `}}}}`))
				if err == nil || !strings.Contains(err.Error(), "backend."+engine+".automation."+field) {
					t.Fatalf("accepted invalid %s automation %s: %v", engine, field, err)
				}
			})
		}
	}
}
