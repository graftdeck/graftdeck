package backend

import (
	"context"
	"io"
	"time"
)

// Capabilities the redesigned panel reads (docs/UI.md): whether a launched app still runs, a device's thumbnail, the
// engine's pre-translation, richer device rows and how much room the engine has. A backend implements what it has;
// the panel shows only that.

// AppState is whether an app runs on a device and how its last run ended.
type AppState struct {
	Installed bool     `json:"installed"`
	Running   bool     `json:"running"`
	LastExit  *AppExit `json:"last_exit,omitempty"`
}

// AppExit is how an app's last run ended, in the engine's words.
type AppExit struct {
	When   string `json:"when,omitempty"`   // the engine's own clock and time zone
	How    string `json:"how,omitempty"`    // e.g. SIGABRT
	Reason string `json:"reason,omitempty"` // e.g. "dyld: Library not loaded: …"
}

// AppStater tells whether an app still runs: a launch that worked may have crashed a moment later.
type AppStater interface {
	AppState(ctx context.Context, d Device, bundleID string) (AppState, error)
}

// ForegroundApp is the app in front on a device. An empty ID means no app is: the home screen (or nothing) is.
type ForegroundApp struct {
	ID   string `json:"id,omitempty"`   // bundle id (iOS) or package (Android)
	PID  int    `json:"pid,omitempty"`  // its process on the device; a new PID is a new run of the app
	Name string `json:"name,omitempty"` // its name when the engine says
}

// ForegroundApper names the app in front on a device, however it got there: Graftdeck's launch, an agent, or a
// person who tapped its icon.
type ForegroundApper interface {
	ForegroundApp(ctx context.Context, d Device) (ForegroundApp, error)
}

// Thumbnailer gives a small JPEG of a device's screen for lists. ok is false when the device has none now (it is off).
type Thumbnailer interface {
	Thumbnail(ctx context.Context, d Device) (jpeg []byte, ok bool, err error)
}

// Pretranslation is the state of an engine's ahead-of-time translation (x86sim: its AOT cache). While it runs it
// holds the cache, and an install waits for it.
type Pretranslation struct {
	State       string    `json:"state"` // idle | running | paused
	Auto        bool      `json:"auto"`  // the engine starts it by itself (after a device stops, and on a timer)
	ChunksDone  int       `json:"chunks_done"`
	ChunksTotal int       `json:"chunks_total"`
	Stale       int       `json:"stale"`      // parts that need translating again
	Missing     int       `json:"missing"`    // parts never translated
	UpToDate    int       `json:"up_to_date"` // parts that are current
	Total       int       `json:"total"`      // all parts
	EtaMS       int64     `json:"eta_ms"`
	ElapsedMS   int64     `json:"elapsed_ms"`
	Workers     int       `json:"workers"`
	Cores       int       `json:"cores,omitempty"`
	MaxCores    int       `json:"max_cores,omitempty"`
	Updated     time.Time `json:"updated"` // when the engine last wrote its progress
	Message     string    `json:"message,omitempty"`
	Device      string    `json:"device,omitempty"` // a device on the runtime Graftdeck updates
	// Actions the engine takes now: "start" (translate what changed) while idle, "stop" while running.
	Actions []string `json:"actions"`
	// Mark changes whenever the run makes progress; a run whose mark stands still is stuck.
	Mark string `json:"-"`
}

// Pretranslator reads and steers an engine's pre-translation.
type Pretranslator interface {
	Pretranslation(ctx context.Context) (Pretranslation, error)
	// PretranslationAction does one of the Actions the last Pretranslation listed.
	PretranslationAction(ctx context.Context, action string) error
}

// DeviceDetail is a device row with what the engine knows beyond DeviceState.
type DeviceDetail struct {
	DeviceState
	Home         bool   `json:"home"`                    // the home screen was reached: apps can be installed
	Build        string `json:"build,omitempty"`         // the OS build it runs
	Waiting      string `json:"waiting,omitempty"`       // why its start is held back (no room, a download), in the engine's words
	NeedsRestart bool   `json:"needs_restart,omitempty"` // a setting changed since it started
}

// DeviceDetailer lists an engine's devices with their details.
type DeviceDetailer interface {
	DeviceDetails(ctx context.Context) ([]DeviceDetail, error)
}

// Capacity is how much room an engine has for more devices.
type Capacity struct {
	CanStart       bool     `json:"can_start"`          // one more device may start now
	Reasons        []string `json:"reasons,omitempty"`  // why not, in the engine's words
	MaxDevices     int      `json:"max_devices"`        // the configured limit; 0: none
	Running        int      `json:"running"`            // devices on
	Starting       int      `json:"starting"`           // devices starting
	Waiting        int      `json:"waiting"`            // starts held back until there is room
	RoomFor        *int     `json:"room_for,omitempty"` // more devices that fit in memory now, when the engine can tell
	DeviceCostMB   float64  `json:"device_cost_mb"`     // memory one more device takes, as the engine estimates it
	MemAvailableMB float64  `json:"mem_available_mb"`   // memory free on the engine's host
	MinFreeMB      float64  `json:"min_free_mb"`        // memory the engine keeps free
	Load           float64  `json:"load"`               // the host's 1-minute load
	MaxLoad        float64  `json:"max_load"`           // the load above which it starts no device
	CPUs           int      `json:"cpus,omitempty"`     // the host's processors
	Note           string   `json:"note,omitempty"`     // what does not apply on this host (e.g. no per-device caps)
}

// CapacityReporter tells how much room an engine has.
type CapacityReporter interface {
	Capacity(ctx context.Context) (Capacity, error)
}

// DeviceBuildRunner is an engine that installs an app built for a real iPhone (iphoneos) by converting it for its
// simulator, as x86sim does. An engine without it installs simulator builds only: Apple's own simulator refuses a
// device build ("Needs to Be Updated", seen on xnulinux 11 Dec 2026), so a session refuses one before it boots.
type DeviceBuildRunner interface {
	RunsDeviceBuilds() bool
}

// ImageFetcher updates the engine's configured VM image.
type ImageFetcher interface {
	ImageBuild() string
	ImageFetchTimeout() time.Duration
	FetchImage(ctx context.Context, w io.Writer) error
}

// Pooler is an engine that keeps devices booted and ready, so a session takes one in seconds instead of booting it.
// Create takes a ready device when one matches the target (and creates one as before when none does); Boot returns
// at once for a device that is already up; Release gives a pooled device back, reset so that nothing of one session
// (apps, data, accounts, settings, links) reaches the next, and the engine refills the pool in the background.
type Pooler interface {
	// StartPool keeps the configured number of devices ready until ctx ends. Serve runs it once, in the background.
	StartPool(ctx context.Context)
	// PoolStatus reports the pool for the panel and for agents.
	PoolStatus(ctx context.Context) (PoolStatus, error)
}

// LeaseRenewer extends an open session's device lease. An engine can ignore
// devices that have no expiring lease.
type LeaseRenewer interface {
	RenewLease(ctx context.Context, d Device) error
}

// PoolStatus is one engine's pool of ready devices.
type PoolStatus struct {
	Size    int    `json:"size"`              // devices the pool keeps (0: no pool)
	Ready   int    `json:"ready"`             // booted, free, can be taken now
	Leased  int    `json:"leased"`            // in a session
	Filling int    `json:"filling"`           // being made, booted or reset
	Model   string `json:"model,omitempty"`   // the device model the pool keeps
	Runtime string `json:"runtime,omitempty"` // the OS version or image build
	Note    string `json:"note,omitempty"`    // why it is short of Size (memory, a failed boot), in one sentence
}

// SavedState describes a reusable device in one organization's catalog.
type SavedState struct {
	ID         string    `json:"id"`
	Title      string    `json:"title"`
	Backend    string    `json:"backend"`
	Model      string    `json:"model"`
	Runtime    string    `json:"runtime"`
	IOSVersion string    `json:"ios_version"`
	SizeBytes  int64     `json:"size_bytes"`
	SavedBy    string    `json:"saved_by"`
	SavedAt    time.Time `json:"saved_at"`
}

type StateSaver interface {
	// SaveState restarts the source device even when copying fails. A returned
	// ID means the copy was committed, including if the restart then failed.
	SaveState(ctx context.Context, device Device, org, title, savedBy string) (SavedState, error)
	ListSavedStates(org string) ([]SavedState, error)
	FindSavedState(org, id string, target Target) (SavedState, error)
	RestoreState(ctx context.Context, org, id, sessionID string, target Target) (Device, error)
	ClearRestoredClipboard(ctx context.Context, device Device) error
	DeleteState(ctx context.Context, org, id string) error
	PruneSavedStates(ctx context.Context, orgExists func(string) (bool, error)) error
}
