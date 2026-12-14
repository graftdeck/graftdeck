package config

import (
	"crypto/sha512"
	"encoding/base64"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Automation pins the npm package used by one engine's on-device WebDriver server.
type Automation struct {
	Version         string `json:"version"`
	URL             string `json:"url"`
	Integrity       string `json:"integrity"`
	DownloadTimeout string `json:"download_timeout"`
	StartTimeout    string `json:"start_timeout"`
	MaxBytes        int64  `json:"max_bytes"` // bounds both the download and the expanded tar stream
}

func DefaultWDA() Automation {
	return defaultAutomation("appium-webdriveragent", "17.1.11",
		"sha512-zRAH0kWIsxLZMQ7Ilb9PaEE7Ex7cfEEDXZyu/UFqDG6bD7+xyjGLFYD8Fm4Aq2rl0/L3+DQJvPJmMJSwQcQckg==")
}

func defaultUIA2() Automation {
	return defaultAutomation("appium-uiautomator2-server", "11.6.1",
		"sha512-iNwV6eq0cb0yCTPxeJvV8tqk2cNBPnQeuw8i8EnfgLXeQ25Z1ggNYQCmCM38fn9k38DAEkd264JI8TsMC8UchA==")
}

func defaultAutomation(pkg, version, integrity string) Automation {
	return Automation{
		Version: version, URL: "https://registry.npmjs.org/" + pkg + "/-/" + pkg + "-{version}.tgz",
		Integrity: integrity, DownloadTimeout: "1m", StartTimeout: "5m", MaxBytes: 64 << 20,
	}
}

func (a Automation) DownloadURL() string {
	return strings.ReplaceAll(a.URL, "{version}", a.Version)
}

func (a Automation) SHA512() ([]byte, error) {
	b64, ok := strings.CutPrefix(a.Integrity, "sha512-")
	digest, err := base64.StdEncoding.Strict().DecodeString(b64)
	if !ok || err != nil || len(digest) != sha512.Size || base64.StdEncoding.EncodeToString(digest) != b64 {
		return nil, fmt.Errorf("must be an npm sha512- integrity value with a base64 SHA-512 digest")
	}
	return digest, nil
}

var automationVersion = regexp.MustCompile(`^[0-9]{1,5}\.[0-9]{1,5}\.[0-9]{1,5}$`)

func (a Automation) validate(add func(string, string)) {
	addErr := func(key, message string) { add("automation."+key, message) }
	if !automationVersion.MatchString(a.Version) {
		addErr("version", "must be a numeric npm release version")
	}
	resolved := a.DownloadURL()
	u, err := url.Parse(resolved)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || strings.ContainsAny(resolved, "#{}\\\x00\r\n") {
		addErr("url", "must be an HTTPS download URL, optionally with {version}")
	}
	if _, err := a.SHA512(); err != nil {
		addErr("integrity", err.Error())
	}
	if a.MaxBytes < 1 || a.MaxBytes > 256<<20 {
		addErr("max_bytes", "must be between 1 and 268435456")
	}
	for key, value := range map[string]string{"download_timeout": a.DownloadTimeout, "start_timeout": a.StartTimeout} {
		if d, err := time.ParseDuration(value); err != nil || d <= 0 || d > 10*time.Minute {
			addErr(key, "must be a positive Go duration of at most 10m")
		}
	}
}
