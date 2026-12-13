package config

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestPanelDeviceConfig(t *testing.T) {
	c, err := Parse(nil)
	if err != nil || c.Session.DefaultPlatform != "" || c.Session.DefaultIOSEngine != "" ||
		c.Panel.PoolMemory != (PoolMemory{IOSMiB: 3584, AndroidMiB: 3584, ReserveMiB: 6144}) ||
		c.Panel.RestartCommand == "" || c.Panel.EngineCheckBytes != 4096 {
		t.Fatalf("defaults: %+v %v", c.Panel, err)
	}
	for _, tc := range []struct{ file, field string }{
		{`{"session":{"default_platform":"macos"}}`, "session.default_platform"},
		{`{"session":{"default_platform":"android"}}`, "no enabled engine"},
		{`{"session":{"default_ios_engine":"x86sim"}}`, "must be enabled"},
		{`{"session":{"default_ios_engine":"android"}}`, "session.default_ios_engine"},
		{`{"session":{"default_device":"-flag"}}`, "session.default_device"},
		{`{"panel":{"pool_memory":{"ios_mib":0}}}`, "panel.pool_memory"},
		{`{"panel":{"pool_memory":{"reserve_mib":-1}}}`, "panel.pool_memory"},
		{`{"panel":{"restart_command":"\n"}}`, "panel.restart_command"},
		{`{"panel":{"engine_check_bytes":0}}`, "panel.engine_check_bytes"},
	} {
		if _, err := Parse([]byte(tc.file)); err == nil || !strings.Contains(err.Error(), tc.field) {
			t.Errorf("Parse(%s): %v, want %q", tc.file, err, tc.field)
		}
	}
	c, err = Parse([]byte(`{"backend":{"enabled":["xnulinux","x86sim","android"]},"session":{"default_platform":"android","default_ios_engine":"x86sim"},"panel":{"pool_memory":{"ios_mib":4000},"restart_command":"custom restart","engine_check_bytes":123}}`))
	if err != nil || c.Session.DefaultPlatform != "android" || c.Session.DefaultIOSEngine != "x86sim" ||
		c.Panel.PoolMemory.IOSMiB != 4000 || c.Panel.PoolMemory.AndroidMiB != 3584 || c.Panel.RestartCommand != "custom restart" || c.Panel.EngineCheckBytes != 123 {
		t.Fatalf("overrides: %+v %+v %v", c.Session, c.Panel, err)
	}
}

func TestSetFileFieldKeepsCommentsAndUnrelatedValues(t *testing.T) {
	original := []byte("// installation notes\n{\n  \"name\": \"Text with // and }\",\n  \"Backend\": {\n    // leave the translated template alone\n    \"x86sim\": {\"pool\": {\"model\": \"iPhone\", \"size\": 7}}\n  },\n  \"session\": null\n}\n")
	file, err := SetFileField(original, "backend.x86sim.pool.size", 2)
	if err != nil {
		t.Fatal(err)
	}
	if want := bytes.Replace(original, []byte(`"size": 7`), []byte(`"size": 2`), 1); !bytes.Equal(file, want) {
		t.Fatalf("expected a change to one value: %s", file)
	}
	file, err = SetFileField(file, "backend.android.pool.size", 1)
	if err != nil {
		t.Fatal(err)
	}
	file, err = SetFileField(file, "session.default_device", "Phone")
	if err != nil {
		t.Fatal(err)
	}
	c, err := Parse(file)
	if err != nil || c.Name != "Text with // and }" || c.Backend.X86Sim.Pool.Model != "iPhone" ||
		c.Backend.X86Sim.Pool.Size != 2 || c.Backend.Android.Pool.Size != 1 || c.Session.DefaultDevice != "Phone" {
		t.Fatalf("edit failed: %v\n%s", err, file)
	}
	if !bytes.Contains(file, []byte("// leave the translated template alone")) {
		t.Fatalf("comment removed: %s", file)
	}
	if _, err := SetFileField([]byte("{} {}"), "session.default_device", "Phone"); err == nil {
		t.Fatal("accepted an ambiguous file with two documents")
	}
}

func TestUpdateFileSerializesConcurrentPatches(t *testing.T) {
	path := filepath.Join(t.TempDir(), "graftdeck.json")
	start := make(chan struct{})
	var wg sync.WaitGroup
	for key, value := range map[string]any{"name": "Lab", "backend.x86sim.pool.size": 2} {
		wg.Go(func() {
			<-start
			if _, err := UpdateFile(path, func(file []byte) ([]byte, error) { return SetFileField(file, key, value) }); err != nil {
				t.Error(err)
			}
		})
	}
	close(start)
	wg.Wait()
	c, _, err := Load(path)
	if err != nil || c.Name != "Lab" || c.Backend.X86Sim.Pool.Size != 2 {
		t.Fatalf("one concurrent edit was lost: %v", err)
	}
	backup, err := os.ReadFile(path + ".bak")
	if err != nil || bytes.Contains(backup, []byte("Lab")) == bytes.Contains(backup, []byte(`"pool"`)) {
		t.Fatalf("backup should contain the first edit only: %s (%v)", backup, err)
	}
}
