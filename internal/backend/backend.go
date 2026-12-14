// Package backend is the seam between Graftdeck's sessions and the engines that run simulators:
//
//   - xnulinux: real macOS + real Xcode inside an ARM64 Linux (PAC, Linux 7.x) host; reached over SSH.
//
//   - x86sim:   Apple's iOS simulator on x86-64 Linux (Darling + dynarmic) with an Xcode-compatible build (Swift Build).
//
//   - android: AOSP Cuttlefish on Linux, driven by cvd and adb.
//
// A session never sees which one it got: it calls Build, Install, Launch, Screenshot, Exec through this interface.
package backend

import (
	"context"
	"fmt"
	"io"
	"time"
)

// Target is what a session asked for.
type Target struct {
	Xcode   string // e.g. "27.2"
	Runtime string // simulator runtime, e.g. "iOS 27.2"; empty = newest
	Device  string // device type, e.g. "iPhone 17 Pro"
	// NoPool asks for a device of the session's own, never a pooled one (a state is saved from such a device).
	NoPool bool
	// RoomWait caps the session's configured wait. Nil uses the configured duration.
	RoomWait *time.Duration
}

// RoomError is a temporary capacity refusal. No device was allocated.
type RoomError string

func (e RoomError) Error() string { return string(e) }

// Device is a simulator device leased to a session.
type Device struct {
	ID      string // UDID or backend's own name
	Name    string
	Runtime string
	State   string
}

// BuildResult is a finished build.
type BuildResult struct {
	App      string // path of the .app or .apk on the backend
	BundleID string // iOS bundle identifier or Android package name
	Duration time.Duration
	LogPath  string // full build log on the backend
}

// Backend is implemented by each machine type. Every method logs through the session logger it is given.
type Backend interface {
	Name() string
	// Health reports what the backend has (Xcode versions, runtimes, free memory) or why it cannot serve.
	Health(ctx context.Context) (map[string]string, error)
	// Create makes (or takes from a warm pool) a device for the target; it is not booted yet. The caller records
	// the device right away, so an interrupted session never leaves an unowned device behind. Return the device ID alongside an error
	// if a partial creation may require release.
	Create(ctx context.Context, sessionID string, t Target) (Device, error)
	// Boot starts a created device and waits until it is usable.
	Boot(ctx context.Context, d Device) error
	// Release shuts the device down and deletes it (or resets it back into the pool).
	Release(ctx context.Context, d Device) error
	// Sync copies a project directory from the host into the backend's workspace for the session.
	Sync(ctx context.Context, sessionID, localDir string) (remoteDir string, err error)
	// Build builds a project/scheme for the simulator, streaming the log to w.
	// Build builds for the session's device d, so a build tool can target its architecture only.
	Build(ctx context.Context, sessionID string, d Device, remoteDir, scheme string, w io.Writer) (BuildResult, error)
	Install(ctx context.Context, d Device, app string) error
	Launch(ctx context.Context, d Device, bundleID string) error
	// Screenshot writes a PNG of the device screen to w.
	Screenshot(ctx context.Context, d Device, w io.Writer) error
	// Exec runs a shell command in the backend (for agents and the panel's terminal), output to w.
	Exec(ctx context.Context, cmd string, w io.Writer) (exitCode int, err error)
}

// ErrUnsupported is returned by a backend for an operation it cannot do on this host.
type ErrUnsupported struct{ Backend, Op, Why string }

func (e ErrUnsupported) Error() string {
	return fmt.Sprintf("%s backend cannot %s: %s", e.Backend, e.Op, e.Why)
}
