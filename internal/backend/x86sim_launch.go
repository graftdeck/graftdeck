package backend

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"
)

// x86simLaunchSettle is how long after an app's launch its first touch may still wait for the launch to end, and
// x86simLaunchPoll is how often it looks (one structured snapshot each). x86simLaunchStill bounds the wait for a still
// screen after that, in seconds.
var x86simLaunchSettle, x86simLaunchPoll = 5 * time.Second, 100 * time.Millisecond

const x86simLaunchStill = 3

const x86simLaunchTool = "app_launch"

// x86simTouchTools are the device tools that put a finger on the screen (type and fill tap their field first).
var x86simTouchTools = map[string]bool{"tap": true, "long_press": true, "swipe": true, "scroll": true, "scroll_to": true,
	"drag": true, "pinch": true, "fill": true, "type": true, "set_value": true}

// appLaunched notes that an app was just launched on the phone, for awaitLaunch.
func (x *X86Sim) appLaunched(phone string) {
	x.launchMu.Lock()
	defer x.launchMu.Unlock()
	for id, at := range x.launches {
		if time.Since(at) > x86simLaunchSettle {
			delete(x.launches, id)
		}
	}
	if x.launches == nil {
		x.launches = map[string]time.Time{}
	}
	x.launches[phone] = time.Now()
}

// awaitLaunch holds the first touch after a launch until the app can receive it. While iOS still runs the launch
// transition, SpringBoard takes the touches, though the app's elements are on the screen already: x86sim finds the
// button, touches it and answers "tapped", and the app never hears of it. The Windows test PC (x86sim 0.23.0, iOS 27.2,
// 30 Dec 2026), with three iPhones and an Android device at work at once: in the four taps followed in backboardd's log
// the two that were lost had gone to SpringBoard's process, the two that were heard to the app's. Of the taps right
// after a launch 48 of 70 did nothing; a second later 8 of 19; once the screen stood still 6 of 16 (the launch screen
// stands still too); once a snapshot had the app's elements and said that nothing was animating 3 of 37; and with a
// still screen after that 0 of 50. An app that never stands still (a game, a video) or has no elements gets its touch
// when x86simLaunchSettle has passed. canWait: x86sim offers `wait`.
func (x *X86Sim) awaitLaunch(ctx context.Context, phone string, canWait bool) {
	x.launchMu.Lock()
	at, ok := x.launches[phone]
	x.launchMu.Unlock()
	left := x86simLaunchSettle - time.Since(at)
	if !ok || left <= 0 {
		return
	}
	start := time.Now()
	settle, cancel := context.WithTimeout(ctx, left)
	defer cancel()
	tick := time.NewTicker(x86simLaunchPoll)
	defer tick.Stop()
	shown, snapshots := false, 0
	var lastErr error
	for !shown && settle.Err() == nil {
		snapshots++
		var s x86simScreen
		if s, lastErr = x.screen(settle, phone); lastErr == nil {
			shown = !s.Animating && slices.ContainsFunc(s.Elements, func(e x86simElement) bool { return e.Layer == "app" })
		}
		if !shown {
			select {
			case <-settle.Done():
			case <-tick.C:
			}
		}
	}
	if shown && canWait {
		_, lastErr = x.mcpCall(settle, "tools/call", map[string]any{"name": "wait",
			"arguments": map[string]any{"phone": phone, "still": true, "seconds": x86simLaunchStill}})
	}
	if ctx.Err() != nil {
		return // the touch does not happen either: the next one waits
	}
	x.launchMu.Lock()
	if x.launches[phone].Equal(at) {
		delete(x.launches, phone)
	}
	x.launchMu.Unlock()
	x.log.Info("x86sim launch settled", "event", "x86sim.launch_settled", "device", phone, "shown", shown,
		"since_launch_ms", time.Since(at).Milliseconds(), "waited_ms", time.Since(start).Milliseconds(), "snapshots", snapshots,
		"err", truncate(errString(lastErr), 300))
}

// x86simScreen is what Graftdeck reads of a structured snapshot.
type x86simScreen struct {
	Animating bool            `json:"animating"`
	Elements  []x86simElement `json:"elements"`
}

type x86simElement struct{ Label, Layer string }

func (x *X86Sim) screen(ctx context.Context, phone string) (x86simScreen, error) {
	var s x86simScreen
	r, err := x.mcpCall(ctx, "tools/call", map[string]any{"name": "snapshot", "arguments": map[string]any{"phone": phone, "json": true}})
	if err != nil {
		return s, err
	}
	var res struct {
		Structured json.RawMessage `json:"structuredContent"`
		IsError    bool            `json:"isError"`
	}
	if err := json.Unmarshal(r, &res); err != nil {
		return s, err
	}
	if res.IsError {
		return s, errors.New("the snapshot answered an error")
	}
	err = json.Unmarshal(res.Structured, &s)
	return s, err
}
