package config

import (
	"os"
	"strings"
	"testing"
)

func TestAndroidScrcpyDefaults(t *testing.T) {
	c, err := Parse([]byte(`{"backend":{"android":{"live_bit_rate":5500000}}}`))
	if err != nil {
		t.Fatal(err)
	}
	s := c.Backend.Android.Scrcpy
	if s.Enabled != "auto" || s.Version != "5.0.1" ||
		s.DownloadURL() != "https://github.com/Genymobile/scrcpy/releases/download/v5.0.1/scrcpy-server-v5.0.1" ||
		s.SHA256 != "764eb6f79811d5211fe9df341120882ba9994c7a61b897d7bf3fb662e53bc536" ||
		s.Server != "scrcpy/scrcpy-server-v{version}" || s.MaxFPS != 60 || s.MaxSize != 0 ||
		s.StartTimeout != "10s" || s.VideoBytesPerSecond != 16<<20 || s.VideoBurstBytes != 16<<20 || s.BitRate(c.Backend.Android.LiveBitRate) != 5500000 {
		t.Fatalf("scrcpy defaults = %+v", s)
	}
	s.VideoBitRate = 8000000
	if s.BitRate(c.Backend.Android.LiveBitRate) != 8000000 {
		t.Fatal("scrcpy video_bit_rate override was ignored")
	}
	example, err := os.ReadFile("../../config/graftdeck.example.json")
	if err != nil {
		t.Fatal(err)
	}
	c, err = Parse(example)
	if err != nil {
		t.Fatal(err)
	}
	if s := c.Backend.Android.Scrcpy; s != defaultAndroidScrcpy() {
		t.Fatalf("example scrcpy defaults = %+v", s)
	}
}

func TestAndroidScrcpyValidation(t *testing.T) {
	for key, value := range map[string]string{
		"enabled": `"true"`, "version": `"5.0.1;echo"`, "sha256": `"bad"`,
		"url": `"http://example.org/{version}"`, "server": `"scrcpy/../../outside"`,
		"video_bytes_per_second": `0`, "video_burst_bytes": `67108865`,
		"max_fps": `0`, "max_size": `7`, "video_bit_rate": `100`, "start_timeout": `"0s"`,
		"device_server": `"/data/local/tmp/../server.jar"`, "server_max_bytes": `0`,
		"idle_grace": `"-1s"`, "connect_retry": `"invalid"`, "retry_after": `""`,
		"control_timeout": `"2h"`, "download_timeout": `"0"`, "move_interval": `"-5ms"`, "viewer_buffer": `17`,
	} {
		t.Run(key, func(t *testing.T) {
			_, err := Parse([]byte(`{"backend":{"android":{"scrcpy":{"` + key + `":` + value + `}}}}`))
			if err == nil || !strings.Contains(err.Error(), "backend.android.scrcpy."+key) {
				t.Fatalf("expected validation error for %s = %s, got %v", key, value, err)
			}
		})
	}
}
