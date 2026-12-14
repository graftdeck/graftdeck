package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

// Optional capabilities. A backend implements the ones its host can do; the session manager and the panel check with a
// type assertion and say "not available on this backend" for the rest, so a feature never pretends to work.

type AutomationOptions struct {
	BundleID string
	HostPort int // zero lets the backend choose a free port
}

type Automation struct {
	BaseURL string
	Stop    func(context.Context) error
}

type AutomationServer interface {
	StartAutomation(ctx context.Context, d Device, o AutomationOptions) (Automation, error)
}

// App is one installed app on a device.
type App struct {
	BundleID string `json:"bundle_id"`
	Name     string `json:"name"`
	Version  string `json:"version,omitempty"`
	Type     string `json:"type"` // User (installed) | System
}

// AppManager lists, stops and removes the apps on a device.
type AppManager interface {
	ListApps(ctx context.Context, d Device) ([]App, error)
	Terminate(ctx context.Context, d Device, bundleID string) error
	Uninstall(ctx context.Context, d Device, bundleID string) error
}

// DeviceState is what the backend reports about one device right now.
type DeviceState struct {
	ID       string  `json:"id"`
	Model    string  `json:"model,omitempty"`
	OS       string  `json:"os,omitempty"`
	State    string  `json:"state"`   // the backend's own word (running, starting, off, Booted, Shutdown, ...)
	Running  bool    `json:"running"` // ready for builds, apps and screenshots
	CPUPct   float64 `json:"cpu_pct"`
	MemoryMB float64 `json:"memory_mb"`
	UptimeMS int64   `json:"uptime_ms,omitempty"`
	GPU      string  `json:"gpu,omitempty"`
}

// DeviceLister reports every device the backend has, including ones no session owns.
type DeviceLister interface {
	Devices(ctx context.Context) ([]DeviceState, error)
}

// LiveLink is an expiring address of one device's live screen (touch, keys, buttons), relative to the device UI root.
type LiveLink struct {
	Path    string    `json:"path"` // path and query, e.g. /?t=...&phone=...
	Expires time.Time `json:"expires"`
}

// LiveViewer gives a person a device's live screen through the backend's own device UI (relayed by Graftdeck).
type LiveViewer interface {
	// DeviceUI is the base URL Graftdeck reaches the device UI at (the relay's target).
	DeviceUI() string
	// EnsureDeviceUI starts the device UI when it does not answer.
	EnsureDeviceUI(ctx context.Context) error
	// LiveLink makes a link; control=false makes a watch-only link.
	LiveLink(ctx context.Context, d Device, label string, ttl time.Duration, control bool) (LiveLink, error)
	// RevokeLinks ends the links made for a device with this label or a label starting with label+"-" (a closed
	// session's links, every viewer's, stop working).
	RevokeLinks(ctx context.Context, d Device, label string) error
}

// AuditEntry is one call an agent made through the backend's MCP server.
type AuditEntry struct {
	Time    time.Time `json:"ts"`
	Tool    string    `json:"tool,omitempty"`
	Event   string    `json:"event,omitempty"` // e.g. "session started" (no tool)
	Device  string    `json:"device,omitempty"`
	Who     string    `json:"who,omitempty"` // the caller (token label, never the token)
	Session string    `json:"mcp_session,omitempty"`
	Scope   string    `json:"scope,omitempty"`
	OK      *bool     `json:"ok,omitempty"`
	MS      int64     `json:"duration_ms,omitempty"`
}

// Auditor returns the agent calls the backend recorded.
type Auditor interface {
	Audit(ctx context.Context) ([]AuditEntry, error)
}

// AppLogger streams an app's log (and the crash report of its last run) to w until ctx ends or the backend's follow
// limit is reached.
type AppLogger interface {
	AppLog(ctx context.Context, d Device, bundleID string, lines int, follow bool, w io.Writer) error
}

// Recorder records a device's screen to an MP4.
type Recorder interface {
	RecordStart(ctx context.Context, d Device, maxSecs int) error
	// RecordStop stops the recording and writes the MP4 to w.
	RecordStop(ctx context.Context, d Device, w io.Writer) error
}

// parseListApps reads `simctl listapps` / `x86sim listapps --json` output turned into JSON: either
// {"apps": {bundle: info}} (x86sim) or {bundle: info} (plutil of simctl's plist). User apps first, then by name.
func parseListApps(b []byte) ([]App, error) {
	var wrapped struct {
		Apps map[string]map[string]any `json:"apps"`
	}
	raw := map[string]map[string]any{}
	if err := json.Unmarshal(b, &wrapped); err == nil && wrapped.Apps != nil {
		raw = wrapped.Apps
	} else {
		var flat map[string]json.RawMessage
		if err := json.Unmarshal(b, &flat); err != nil {
			return nil, fmt.Errorf("app list is not JSON: %w", err)
		}
		for k, v := range flat {
			var m map[string]any
			if json.Unmarshal(v, &m) == nil {
				raw[k] = m
			}
		}
	}
	str := func(m map[string]any, keys ...string) string {
		for _, k := range keys {
			if s, ok := m[k].(string); ok && s != "" {
				return s
			}
		}
		return ""
	}
	out := make([]App, 0, len(raw))
	for id, m := range raw {
		a := App{BundleID: str(m, "CFBundleIdentifier"), Name: str(m, "CFBundleDisplayName", "CFBundleName", "CFBundleExecutable"),
			Version: str(m, "CFBundleShortVersionString", "CFBundleVersion"), Type: str(m, "ApplicationType")}
		if a.BundleID == "" {
			a.BundleID = id
		}
		if a.Name == "" {
			a.Name = a.BundleID
		}
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool {
		if (out[i].Type == "User") != (out[j].Type == "User") {
			return out[i].Type == "User"
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

// ValidateBundleID checks the identifier before it is used in a command or filename.
func ValidateBundleID(s string) error {
	if strings.HasPrefix(s, ".") || strings.HasPrefix(s, "-") || validBundleID(s) != nil {
		return errors.New("invalid iOS bundle ID")
	}
	return nil
}

// validBundleID accepts reverse-DNS identifiers only, so a value from the panel cannot carry shell syntax.
func validBundleID(s string) error {
	if s == "" || len(s) > 255 {
		return fmt.Errorf("bundle id %q: empty or too long", s)
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_') {
			return fmt.Errorf("bundle id %q: only letters, digits, '.', '-' and '_'", s)
		}
	}
	return nil
}

// Catalog lists the device models a new session can ask for.
type Catalog interface {
	Models(ctx context.Context) ([]string, error)
}

// ModelNoter describes each device model in a few words (its screen size), shown beside the model's name.
type ModelNoter interface {
	ModelNotes() map[string]string
}

// DeviceControl starts and stops a backend's devices outside sessions (the simulators page).
type DeviceControl interface {
	StartDevice(ctx context.Context, id string) error
	StopDevice(ctx context.Context, id string) error
}

// Check is one line of a backend's own setup check (ok, missing, update, ...), with the command that fixes it.
type Check struct {
	Status string `json:"status"`
	Name   string `json:"name"`
	Detail string `json:"detail,omitempty"`
	Fix    string `json:"fix,omitempty"`
}

// Runtime is a simulator runtime a backend has installed.
type Runtime struct {
	Name    string `json:"name"`
	Build   string `json:"build,omitempty"`
	Devices int    `json:"devices,omitempty"`
	Note    string `json:"note,omitempty"`
	Label   string `json:"label,omitempty"` // how people name it ("Android 17 · security patch 2026-12-05"), when known
}

// ToolchainInfo is what a backend builds and runs with: its Xcode (or Xcode-compatible SDK), runtimes and checks.
type ToolchainInfo struct {
	Xcode    string `json:"xcode,omitempty"`
	SDKReady bool   `json:"sdk_ready"`
	// XcodeSource says where the backend's Xcode comes from and how to change it (each backend brings its own).
	XcodeSource string    `json:"xcode_source,omitempty"`
	Version     string    `json:"version,omitempty"` // the backend's own version (x86sim) or the hosted macOS's
	Runtimes    []Runtime `json:"runtimes"`
	Checks      []Check   `json:"checks,omitempty"`
	Host        Host      `json:"host"`
}

// Host is the machine a backend runs Apple's tools on (the hosted macOS for xnulinux, the container for x86sim).
type Host struct {
	OS       string  `json:"os,omitempty"`
	CPUs     int     `json:"cpus,omitempty"`
	MemoryMB float64 `json:"memory_mb,omitempty"`
	FreeMB   float64 `json:"free_mb,omitempty"`
	Note     string  `json:"note,omitempty"`
}

// Toolchain reports a backend's Xcode, runtimes and setup state.
type Toolchain interface {
	Toolchain(ctx context.Context) (ToolchainInfo, error)
}

// parseDevStatus reads `x86sim dev status`: "<status> <name (may hold spaces)> <detail>" lines, each optionally
// followed by an indented "-> <fix command>" line. Columns are separated by runs of two or more spaces.
func parseDevStatus(out string) []Check {
	var cs []Check
	for _, l := range strings.Split(out, "\n") {
		t := strings.TrimSpace(l)
		if t == "" {
			continue
		}
		if strings.HasPrefix(t, "->") && len(cs) > 0 {
			cs[len(cs)-1].Fix = strings.TrimSpace(strings.TrimPrefix(t, "->"))
			continue
		}
		if l[0] == ' ' || l[0] == '\t' {
			continue
		}
		// the status column is padded to 7 characters, so "missing" is followed by a single space: take the first
		// word as the status, then split the rest on runs of spaces
		status, rest, _ := strings.Cut(t, " ")
		switch status {
		case "ok", "missing", "update", "check", "fail", "warn":
		default:
			continue
		}
		f := splitCols(strings.TrimSpace(rest))
		if len(f) == 0 {
			continue
		}
		c := Check{Status: status, Name: f[0]}
		if len(f) > 1 {
			c.Detail = strings.Join(f[1:], "  ")
		}
		cs = append(cs, c)
	}
	return cs
}

// splitCols splits on runs of two or more spaces (single spaces stay inside a column).
func splitCols(s string) []string {
	var out []string
	for _, p := range strings.Split(s, "  ") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// parseModels reads `x86sim device models`: "<name>   <identifier>   <screen> @Nx" lines.
func parseModels(out string) []string {
	var ms []string
	for _, l := range strings.Split(out, "\n") {
		if f := splitCols(strings.TrimSpace(l)); len(f) >= 2 && strings.Contains(f[1], ",") {
			ms = append(ms, f[0])
		}
	}
	return ms
}

// Extras are a backend's own pages of state the panel shows as they come (x86sim: host check, limits, access links,
// pools; xnulinux: the hosted macOS). Each value is JSON the backend produced or a struct of this package.
type Extras interface {
	Extras(ctx context.Context) (map[string]any, error)
}

// LinkManager revokes a backend's access links (x86sim's view/control/agent links), from the panel.
type LinkManager interface {
	RevokeLink(ctx context.Context, id string) error
}

// Fingerprinter returns a digest of a built app's files, so a run whose build produced the same app as the last
// install can skip the install (a new install costs tens of seconds under translation, a relaunch a few).
type Fingerprinter interface {
	AppFingerprint(ctx context.Context, app string) (string, error)
}

// fingerprintCmd hashes every file of an app bundle (names and contents) with sha256sum or shasum.
func fingerprintCmd(app string) string {
	return fmt.Sprintf(`cd %s && if command -v python3 >/dev/null 2>&1; then python3 -I -c %s; else h=$(command -v sha256sum || echo "shasum -a 256") && find . -type f -print0 | LC_ALL=C sort -z | xargs -0 $h | $h | cut -c1-64; fi`,
		shellQuote(app), shellQuote(fingerprintPy))
}

// fingerprintPy hashes an app bundle's files in a fixed order by what they hold, not by bytes a rebuild rewrites:
// x86sim's build writes the same Info.plist with other bytes on each build (Windows 11 test PC, 12 Dec 2026:
// HelloWorld rebuilt with nothing changed, only Info.plist's SHA-256 differed), and in an app with resource bundles
// and localizations (WUW TV, the same PC) also every compiled .strings file and, as the signatures cover those bytes,
// every _CodeSignature file and the code signature inside each binary: 97 files differed, so an unchanged app looked
// new and was installed again. Property lists count by their content, signatures not at all; a binary counts by
// everything but its signature, so a code change still gives a new fingerprint.
const fingerprintPy = `import hashlib, json, os, plistlib, struct

def macho_signature(f, base):
    # the code signature's [start, end) in the thin Mach-O at base (LC_CODE_SIGNATURE), or None
    f.seek(base)
    head = f.read(32)
    if len(head) < 28 or head[:4] not in (b"\xcf\xfa\xed\xfe", b"\xce\xfa\xed\xfe"):
        return None
    ncmds, sizeofcmds = struct.unpack_from("<II", head, 16)
    if sizeofcmds > 1 << 24:
        return None
    f.seek(base + (32 if head[:4] == b"\xcf\xfa\xed\xfe" else 28))
    cmds, off = f.read(sizeofcmds), 0
    for _ in range(ncmds):
        if off + 8 > len(cmds):
            return None
        cmd, size = struct.unpack_from("<II", cmds, off)
        if cmd == 0x1d and off + 16 <= len(cmds):
            dataoff, datasize = struct.unpack_from("<II", cmds, off + 8)
            return (base + dataoff, base + dataoff + datasize)
        if size < 8:
            return None
        off += size
    return None

def signatures(f):
    f.seek(0)
    if f.read(4) == b"\xca\xfe\xba\xbe":  # a universal binary: each slice's own
        n = struct.unpack(">I", f.read(4))[0]
        if n > 30:  # a Java class file starts with the same magic
            return []
        arches = f.read(20 * n)
        found = []
        for i in range(n):
            if 20 * i + 20 > len(arches):
                return []
            sig = macho_signature(f, struct.unpack_from(">IIIII", arches, 20 * i)[2])
            if sig:
                found.append(sig)
        return sorted(found)
    sig = macho_signature(f, 0)
    return [sig] if sig else []

def file_digest(p, name):
    f = hashlib.sha256()
    if name.endswith((".plist", ".strings", ".stringsdict")):
        data = open(p, "rb").read()
        try:
            data = b"plist:" + json.dumps(plistlib.loads(data), sort_keys=True, default=str).encode()
        except Exception:
            pass
        f.update(data)
        return f.digest()
    with open(p, "rb") as r:
        pos = 0
        for a, b in signatures(r) + [(None, None)]:
            r.seek(pos)
            left = None if a is None else max(0, a - pos)
            while left is None or left > 0:
                chunk = r.read(1 << 20 if left is None else min(1 << 20, left))
                if not chunk:
                    break
                f.update(chunk)
                if left is not None:
                    left -= len(chunk)
            if b is not None:
                pos = b
    return f.digest()

h = hashlib.sha256()
for root, dirs, files in os.walk("."):
    dirs[:] = sorted(d for d in dirs if d != "_CodeSignature")
    for name in sorted(files):
        p = os.path.join(root, name)
        if os.path.islink(p):
            digest = hashlib.sha256(("link:" + os.readlink(p)).encode()).digest()
        else:
            digest = file_digest(p, name)
        h.update(p.encode() + b"\0" + digest)
print(h.hexdigest())`

// RuntimeEntry is a simulator runtime an engine offers or has.
type RuntimeEntry struct {
	Build     string `json:"build"`
	Name      string `json:"name"`
	Size      string `json:"size,omitempty"`
	Installed bool   `json:"installed"`
	Beta      bool   `json:"beta"`
}

// RuntimeManager lists, downloads and removes an engine's simulator runtimes.
type RuntimeManager interface {
	RuntimeCatalog(ctx context.Context) ([]RuntimeEntry, error)
	// FetchRuntime downloads a runtime (gigabytes: minutes to hours); progress goes to w.
	FetchRuntime(ctx context.Context, build string, w io.Writer) error
	// DeleteRuntime removes one; dryRun only says what would go (sizes, devices on it).
	DeleteRuntime(ctx context.Context, build string, dryRun bool, w io.Writer) error
}

// XcodeInstaller makes an engine build with the Xcode in an .xip on the Graftdeck machine.
type XcodeInstaller interface {
	InstallXcode(ctx context.Context, xip string, w io.Writer) error
}

// AppleAccount is an engine's own Apple Account sign-in (Xcode downloads). Graftdeck never handles Apple credentials:
// signing in happens on the engine's machine.
type AppleAccount interface {
	AccountStatus(ctx context.Context) (string, error)
	DownloadXcode(ctx context.Context, version string, w io.Writer) error
	// SignInHint says how a person signs in on the engine's machine.
	SignInHint() string
}

// LoadReporter tells how busy the engine's machine is (load averages and CPUs), recorded when a boot fails so a slow
// boot can be told apart from a broken one.
type LoadReporter interface {
	EngineLoad(ctx context.Context) (string, error)
}

// InputEvent is one thing done to a hosted system's screen: the pointer moved or pressed at a pixel of that screen
// (HostedStatus.ScreenSize), the wheel turned, keys pressed together, or text typed.
type InputEvent struct {
	Type string `json:"type"` // move | down | up | click | scroll | key | text
	// X, Y: the pointer's place in screen pixels. move needs it; down, up, click and scroll go there first when it
	// is given and act where the pointer is when it is not.
	X      *float64 `json:"x,omitempty"`
	Y      *float64 `json:"y,omitempty"`
	Button string   `json:"button,omitempty"` // down, up, click: left (default), right, middle
	Count  int      `json:"count,omitempty"`  // click: 2 for a double click
	// DX, DY: scroll, in wheel notches. Positive DY shows what is further down, positive DX what is further right.
	// The hosted system scales notches by how fast they come, so the distance is not linear in them.
	DX int `json:"dx,omitempty"`
	DY int `json:"dy,omitempty"`
	// Keys: key, pressed together and let go in reverse, modifiers first: names ("cmd", "space", "return", "a") or
	// a browser's KeyboardEvent.code values ("MetaLeft", "KeyA").
	Keys []string `json:"keys,omitempty"`
	// Press: key only. Empty presses and lets go; "down" and "up" do one half, for a page that passes a person's
	// key-down and key-up on as they happen.
	Press string `json:"press,omitempty"`
	Text  string `json:"text,omitempty"` // text: typed key by key on a US layout
}

// HostedInput is a hosted system that takes pointer and keyboard input from outside.
type HostedInput interface {
	// HostedInput sends the events in order. Nothing is sent when one of them is wrong (a key nobody has, a point
	// outside the screen). It returns when the events are handed over, not when the screen shows their effect.
	HostedInput(ctx context.Context, events []InputEvent) error
}

// HostedFramer gives the hosted screen as a JPEG: smaller and quicker to make than HostedOS.HostedScreen's PNG, for
// a screen that is refreshed while someone drives it.
type HostedFramer interface {
	HostedFrame(ctx context.Context, w io.Writer, quality int) error
}

// SessionLiveRelay serves session-scoped device pages directly through the panel.
type SessionLiveRelay interface {
	LiveViewer
	LiveRelayPath() string
	LiveRelayBase() string
	LiveRelay(frameAncestors []string) http.Handler
}
