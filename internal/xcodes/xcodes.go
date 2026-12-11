// Package xcodes lists the user's Xcode downloads: Xcode_*.xip files dropped into the xcodes folder, with the state
// recorded in <cache>/<version>/prepared.json. Graftdeck never ships Apple files. Preparing a .xip for a backend (its
// SDK and the matching simulator runtime) is planned and not implemented: today each backend sets up its own Xcode
// (x86sim: `x86sim dev setup sdk --xip`; xnulinux: Xcode inside the hosted macOS).
package xcodes

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

type Status string

const (
	New       Status = "new"       // found, not prepared yet
	Preparing Status = "preparing" // a prepare job is running
	Ready     Status = "ready"     // SDK and runtime prepared
	Partial   Status = "partial"   // runtime ready, SDK not (apps can run; builds wait)
	Failed    Status = "failed"
)

// Prepared is written by the prepare job; it is the only source of truth for readiness.
type Prepared struct {
	Version      string            `json:"version"` // marketing version, e.g. 27.2
	Build        string            `json:"build"`   // Xcode build, e.g. 27B52
	SDK          string            `json:"sdk"`     // e.g. iPhoneOS27.2
	Runtime      string            `json:"runtime"` // simulator runtime build, e.g. 24B8117
	SDKReady     bool              `json:"sdk_ready"`
	RuntimeReady bool              `json:"runtime_ready"`
	Toolchain    map[string]string `json:"toolchain"` // versions used (x86sim, swift, xtool...)
	Started      time.Time         `json:"started"`
	Finished     *time.Time        `json:"finished,omitempty"`
	Error        string            `json:"error,omitempty"`
	Steps        []Step            `json:"steps"`
}

// Step is one timed part of preparation, kept for the panel and for speed work.
type Step struct {
	Name       string    `json:"name"`
	Started    time.Time `json:"started"`
	DurationMS int64     `json:"duration_ms"`
	OK         bool      `json:"ok"`
	Detail     string    `json:"detail,omitempty"`
}

type Xcode struct {
	File     string    `json:"file"`
	Version  string    `json:"version"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
	Status   Status    `json:"status"`
	Prepared *Prepared `json:"prepared,omitempty"`
}

var nameRe = regexp.MustCompile(`(?i)^Xcode[_-]?(\d+(?:\.\d+){0,2})(?:[_-][\w.]+)?\.xip$`)

// VersionFromName reads the version from Apple's file name (Xcode_27.2.xip). The prepare job confirms it from the
// .xip's own version.plist and records the build.
func VersionFromName(name string) (string, bool) {
	m := nameRe.FindStringSubmatch(filepath.Base(name))
	if m == nil {
		return "", false
	}
	return m[1], true
}

// Scan lists the .xip files in dir with their preparation state from cacheDir.
func Scan(dir, cacheDir string) ([]Xcode, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []Xcode
	for _, e := range ents {
		v, ok := VersionFromName(e.Name())
		if !ok || e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		x := Xcode{File: filepath.Join(dir, e.Name()), Version: v, Size: info.Size(), Modified: info.ModTime(), Status: New}
		if p, err := ReadPrepared(cacheDir, v); err == nil {
			x.Prepared = p
			x.Status = statusOf(p, cacheDir, v)
		}
		out = append(out, x)
	}
	sort.Slice(out, func(i, j int) bool { return compareVersions(out[i].Version, out[j].Version) > 0 })
	return out, nil
}

func statusOf(p *Prepared, cacheDir, v string) Status {
	switch {
	case p.SDKReady && p.RuntimeReady:
		return Ready
	case p.Error != "":
		return Failed
	case p.Finished == nil && lockHeld(cacheDir, v):
		return Preparing
	case p.RuntimeReady:
		return Partial
	}
	return New
}

func lockHeld(cacheDir, v string) bool {
	_, err := os.Stat(filepath.Join(cacheDir, v, "prepare.lock"))
	return err == nil
}

func ReadPrepared(cacheDir, v string) (*Prepared, error) {
	b, err := os.ReadFile(filepath.Join(cacheDir, v, "prepared.json"))
	if err != nil {
		return nil, err
	}
	var p Prepared
	return &p, json.Unmarshal(b, &p)
}

func WritePrepared(cacheDir string, p *Prepared) error {
	d := filepath.Join(cacheDir, p.Version)
	if err := os.MkdirAll(d, 0o755); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(p, "", "  ")
	tmp := filepath.Join(d, "prepared.json.tmp")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(d, "prepared.json"))
}

// Pick returns the Xcode for want ("" = newest ready), or an error naming what exists.
func Pick(list []Xcode, want string) (Xcode, error) {
	for _, x := range list {
		if (want == "" && x.Status == Ready) || x.Version == want {
			return x, nil
		}
	}
	var have []string
	for _, x := range list {
		have = append(have, x.Version+" ("+string(x.Status)+")")
	}
	if want == "" {
		want = "a ready Xcode"
	}
	return Xcode{}, errors.New("no " + want + " in the xcodes folder; found: " + strings.Join(have, ", "))
}

// compareVersions compares dotted numeric versions (27.10 > 27.2).
func compareVersions(a, b string) int {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(as) || i < len(bs); i++ {
		var x, y int
		if i < len(as) {
			x = atoi(as[i])
		}
		if i < len(bs) {
			y = atoi(bs[i])
		}
		if x != y {
			if x > y {
				return 1
			}
			return -1
		}
	}
	return 0
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int(c-'0')
	}
	return n
}
