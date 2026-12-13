package config

import (
	"strings"
	"testing"
)

func TestVMAppleDefaultsAndOverrides(t *testing.T) {
	c, err := Parse(nil)
	if err != nil {
		t.Fatal(err)
	}
	if x := c.Backend.XNULinux; x.HostMode != XNUHostModule || x.VMApple.CLI != "~/.local/bin/vmapple-cli" || x.VMApple.CPUs != 4 ||
		x.VMApple.MemoryGiB != 8 || x.VMApple.StopTimeout != "2m" {
		t.Fatalf("defaults: %q %+v", x.HostMode, x.VMApple)
	}
	c, err = Parse([]byte(`{"backend":{"xnulinux":{"host_mode":"vmapple","linux_host":"spark","vmapple":{
		"cli":"/opt/vmapple/vmapple-cli","vm_dir":"~/vms/sonoma","qemu":"/opt/qemu/bin/qemu-system-aarch64","rom":"/opt/OpenAVB.bin",
		"cpus":6,"memory_gib":12,"boot_timeout":"15m","stop_timeout":"90s"}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if v := c.Backend.XNULinux.VMApple; v.VMDir != "~/vms/sonoma" || v.CPUs != 6 || v.MemoryGiB != 12 || v.ROM != "/opt/OpenAVB.bin" {
		t.Fatalf("overrides: %+v", v)
	}
}

func TestVMAppleRejectsInvalidValues(t *testing.T) {
	base := `"linux_host":"spark","host_mode":"vmapple","vmapple":{"vm_dir":"/srv/vms/sonoma"`
	for name, tc := range map[string]struct{ body, want string }{
		"mode":         {`"host_mode":"qemu"`, "host_mode must be xnu or vmapple"},
		"no host":      {`"host_mode":"vmapple","vmapple":{"vm_dir":"/srv/vm"}`, "linux_host must name the Linux host"},
		"no vm dir":    {`"linux_host":"spark","host_mode":"vmapple"`, "vmapple.vm_dir must be"},
		"relative dir": {`"linux_host":"spark","host_mode":"vmapple","vmapple":{"vm_dir":"vms/sonoma"}`, "vmapple.vm_dir must be"},
		"escaping dir": {`"linux_host":"spark","host_mode":"vmapple","vmapple":{"vm_dir":"~/../root/vm"}`, "vmapple.vm_dir must be"},
		"newline cli":  {base + `,"cli":"vmapple-cli\nreboot"}`, "vmapple.cli must be"},
		"cpus":         {base + `,"cpus":0}`, "vmapple.cpus must be"},
		"memory":       {base + `,"memory_gib":0}`, "vmapple.memory_gib must be"},
		"stop timeout": {base + `,"stop_timeout":"1500ms"}`, "vmapple.stop_timeout must be a whole number of seconds"},
		"boot timeout": {base + `,"boot_timeout":"soon"}`, "vmapple.boot_timeout must be"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(`{"backend":{"xnulinux":{` + tc.body + `}}}`))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}
