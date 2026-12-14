package config

import (
	"encoding/hex"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"
)

// AndroidScrcpy configures the device server. A relative Server path is below
// the Android state directory, which follows paths.home.
type AndroidScrcpy struct {
	Enabled         string `json:"enabled"`
	Version         string `json:"version"`
	URL             string `json:"url"`
	SHA256          string `json:"sha256"`
	Server          string `json:"server"`
	MaxFPS          int    `json:"max_fps"`
	MaxSize         int    `json:"max_size"`
	StartTimeout    string `json:"start_timeout"`
	VideoBitRate    int    `json:"video_bit_rate"`
	DeviceServer    string `json:"device_server"`
	ServerMaxBytes  int64  `json:"server_max_bytes"`
	DownloadTimeout string `json:"download_timeout"`
	IdleGrace       string `json:"idle_grace"`
	ConnectRetry    string `json:"connect_retry"`
	RetryAfter      string `json:"retry_after"`
	ControlTimeout  string `json:"control_timeout"`
	MoveInterval    string `json:"move_interval"`
	ViewerBuffer    int    `json:"viewer_buffer"`

	VideoBytesPerSecond int `json:"video_bytes_per_second"`
	VideoBurstBytes     int `json:"video_burst_bytes"`
	// Audio: "on" asks the device server for the device's sound (Opus; Android 11 and later can capture it), which the
	// live view plays when a viewer turns Sound on; "off" leaves it out.
	Audio string `json:"audio"`
}

func defaultAndroidScrcpy() AndroidScrcpy {
	return AndroidScrcpy{
		Enabled: "auto", Version: "5.1",
		URL:    "https://github.com/Genymobile/scrcpy/releases/download/v{version}/scrcpy-server-v{version}",
		SHA256: "7adb82c9634e015df3b34d7eef44a2a0fde4cd2a5d302a886e438e47f15c1739",
		Server: "scrcpy/scrcpy-server-v{version}", MaxFPS: 60, StartTimeout: "10s",
		DeviceServer: "/data/local/tmp/graftdeck-scrcpy.jar", ServerMaxBytes: 4 << 20, DownloadTimeout: "15s",
		IdleGrace: "3s", ConnectRetry: "100ms", RetryAfter: "15s", ControlTimeout: "2s",
		MoveInterval: "16ms", ViewerBuffer: 4, VideoBytesPerSecond: 16 << 20, VideoBurstBytes: 16 << 20,
		Audio: "on",
	}
}

func (s AndroidScrcpy) DownloadURL() string {
	return strings.ReplaceAll(s.URL, "{version}", s.Version)
}

func (s AndroidScrcpy) BitRate(liveBitRate int) int {
	if s.VideoBitRate == 0 {
		return liveBitRate
	}
	return s.VideoBitRate
}

var androidScrcpyVersion = regexp.MustCompile(`^[0-9]{1,5}\.[0-9]{1,5}(\.[0-9]{1,5})?$`)

func (s AndroidScrcpy) validate(add func(string, string)) {
	addErr := func(key, message string) { add("scrcpy."+key, message) }
	switch s.Enabled {
	case "auto", "on", "off":
	default:
		addErr("enabled", "must be auto, on or off")
	}
	switch s.Audio {
	case "on", "off":
	default:
		addErr("audio", "must be on or off")
	}
	if !androidScrcpyVersion.MatchString(s.Version) {
		addErr("version", "must be a numeric scrcpy release version")
	}
	resolved := s.DownloadURL()
	u, err := url.Parse(resolved)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || strings.ContainsAny(resolved, "#{}\\\x00\r\n") {
		addErr("url", "must be an HTTPS download URL, optionally with {version}")
	}
	if h, err := hex.DecodeString(s.SHA256); err != nil || len(h) != 32 {
		addErr("sha256", "must be a 64-digit SHA-256 hex digest")
	}
	clean := path.Clean(s.Server)
	if clean == "." || clean == "/" || clean == "~" || strings.ContainsAny(s.Server, "\\\x00\r\n") ||
		strings.Contains("/"+s.Server+"/", "/../") || (strings.HasPrefix(s.Server, "~") && !strings.HasPrefix(s.Server, "~/")) ||
		strings.ContainsAny(strings.ReplaceAll(s.Server, "{version}", ""), "{}") {
		addErr("server", "must be an absolute path, a path below ~/, or a path below the Android state directory")
	}
	if path.Clean(s.DeviceServer) != s.DeviceServer || !strings.HasPrefix(s.DeviceServer, "/data/local/tmp/") ||
		strings.ContainsAny(s.DeviceServer, "\x00\r\n") {
		addErr("device_server", "must name a file below /data/local/tmp on the device")
	}
	if s.MaxFPS < 1 || s.MaxFPS > 240 {
		addErr("max_fps", "must be between 1 and 240")
	}
	if s.MaxSize != 0 && (s.MaxSize < 8 || s.MaxSize > 65535) {
		addErr("max_size", "must be 0 (device size) or between 8 and 65535")
	}
	if s.VideoBitRate != 0 && (s.VideoBitRate < 100000 || s.VideoBitRate > 100000000) {
		addErr("video_bit_rate", "must be 0 (inherit live_bit_rate) or between 100000 and 100000000")
	}
	if s.VideoBytesPerSecond < 1 || s.VideoBytesPerSecond > 64<<20 {
		addErr("video_bytes_per_second", "must be between 1 and 67108864")
	}
	if s.VideoBurstBytes < 16 || s.VideoBurstBytes > 64<<20 {
		addErr("video_burst_bytes", "must be between 16 and 67108864")
	}
	if s.ServerMaxBytes < 1 || s.ServerMaxBytes > 64<<20 {
		addErr("server_max_bytes", "must be between 1 and 67108864")
	}
	if s.ViewerBuffer < 1 || s.ViewerBuffer > 16 {
		addErr("viewer_buffer", "must be between 1 and 16 frames")
	}
	for key, value := range map[string]string{
		"start_timeout": s.StartTimeout, "download_timeout": s.DownloadTimeout, "idle_grace": s.IdleGrace,
		"connect_retry": s.ConnectRetry, "retry_after": s.RetryAfter, "control_timeout": s.ControlTimeout,
		"move_interval": s.MoveInterval,
	} {
		if d, err := time.ParseDuration(value); err != nil || d <= 0 || d > 10*time.Minute {
			addErr(key, "must be a positive Go duration of at most 10m")
		}
	}
}
