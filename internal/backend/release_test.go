package backend

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Releasing a device x86sim no longer has is done, not a failure: otherwise the reaper retries it on every pass and a
// session waiting for its release never closes. Any other failure still counts.
func TestX86SimReleaseOfAGoneDeviceSucceeds(t *testing.T) {
	dir := t.TempDir()
	cli := filepath.Join(dir, "x86sim")
	// a device that failed to delete is still listed (`device list`: its name is the last column)
	script := "#!/bin/sh\nif [ \"$1 $2\" = \"device delete\" ]; then printf '%s\\n' \"$MSG\" >&2; exit 1; fi\n" +
		"if [ \"$1 $2\" = \"device list\" ]; then echo 'device-a64-s20261211143329a iPhone 17 Pro 1206x2622 iOS 27.2 s20261211143329a'; fi\nexit 0\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	x := NewX86Sim([]string{cli}, []string{"sh", "-c"}, dir, time.Minute)
	for msg, ok := range map[string]bool{
		`no device "s20261211143329a" (x86sim device list)`:  true,
		`no device "s20261211999999b" (x86sim device list)`:  false, // another device's answer is not this one's
		`darlingserver: cannot stop s20261211143329a (busy)`: false,
	} {
		t.Setenv("MSG", msg)
		if err := x.Release(t.Context(), Device{ID: "s20261211143329a"}); (err == nil) != ok {
			t.Errorf("%q: released=%v (%v)", msg, err == nil, err)
		}
	}
}
