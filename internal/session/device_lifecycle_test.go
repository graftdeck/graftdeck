package session

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/store"
)

type recordingBackend struct {
	fakeBackend
	startErr error
	stopErr  error
	media    string
}

func (b *recordingBackend) RecordStart(context.Context, backend.Device, int) error {
	return b.startErr
}

func (b *recordingBackend) RecordStop(_ context.Context, _ backend.Device, w io.Writer) error {
	_, err := io.WriteString(w, b.media)
	return errors.Join(err, b.stopErr)
}

func TestRecordingFailureDoesNotPublishPartialMedia(t *testing.T) {
	failure := errors.New("recording stream disconnected")
	b := &recordingBackend{}
	m := newTestManager(t, b)
	s := up(t, m)
	if err := m.RecordStart(t.Context(), agent, s.ID, 10); err != nil {
		t.Fatal(err)
	}
	if got, err := m.Store.Get(s.ID); err != nil || got.Stats["recording"] == nil {
		t.Fatalf("start did not mark the session as recording: %+v, %v", got, err)
	}
	for _, tc := range []struct {
		name, media string
		err         error
		want        string
	}{
		{"partial", "partial media", failure, failure.Error()},
		{"empty", "", nil, "recording is empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b.media, b.stopErr = tc.media, tc.err
			path, err := m.RecordStop(t.Context(), agent, s.ID)
			if path != "" || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("failed stop: path=%q, error=%v", path, err)
			}
			if files, err := os.ReadDir(filepath.Join(m.Store.Dir(s.ID), "recordings")); err != nil || len(files) != 0 {
				t.Fatalf("failed stop left a recording: %v, %v", files, err)
			}
		})
	}
	b.media = "complete media"
	path, err := m.RecordStop(t.Context(), agent, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if contents, err := os.ReadFile(path); err != nil || string(contents) != "complete media" {
		t.Fatalf("recording after retry = %q, %v", contents, err)
	}
	if got, err := m.Store.Get(s.ID); err != nil || got.Stats["recording"] != nil {
		t.Fatalf("completed recording still marked active: %+v, %v", got, err)
	}
}

func TestRecordingStartErrorIsVisibleWithoutMarkingRecordingActive(t *testing.T) {
	failure := errors.New("recording service unavailable")
	b := &recordingBackend{startErr: failure}
	m := newTestManager(t, b)
	s := up(t, m)
	if err := m.RecordStart(t.Context(), agent, s.ID, 10); !errors.Is(err, failure) {
		t.Fatalf("recording start = %v, want %v", err, failure)
	}
	if got, err := m.Store.Get(s.ID); err != nil || got.Stats["recording"] != nil {
		t.Fatalf("failed recording marked active: %+v, %v", got, err)
	}
	timeline, err := m.Timeline(t.Context(), s.ID)
	if err != nil || len(timeline) == 0 {
		t.Fatalf("recording timeline: %+v, %v", timeline, err)
	}
	last := timeline[len(timeline)-1]
	if last.Event != "record.start" || last.OK == nil || *last.OK || last.Fields["err"] != failure.Error() {
		t.Fatalf("recording failure missing from timeline: %+v", last)
	}
}

type viewerLink struct {
	backend.LiveLink
	device, label string
	control       bool
}

type viewerLinksBackend struct {
	fakeBackend
	active map[string]viewerLink
}

func (*viewerLinksBackend) DeviceUI() string                     { return "http://example.invalid" }
func (*viewerLinksBackend) EnsureDeviceUI(context.Context) error { return nil }
func (b *viewerLinksBackend) LiveLink(_ context.Context, d backend.Device, label string, ttl time.Duration, control bool) (backend.LiveLink, error) {
	link := viewerLink{
		LiveLink: backend.LiveLink{Path: "/viewer/" + label, Expires: time.Unix(0, 0).Add(ttl)},
		device:   d.ID, label: label, control: control,
	}
	b.active[link.Path] = link
	return link.LiveLink, nil
}

func (b *viewerLinksBackend) RevokeLinks(_ context.Context, d backend.Device, label string) error {
	for path, link := range b.active {
		if link.device == d.ID && (link.label == label || strings.HasPrefix(link.label, label+"-")) {
			delete(b.active, path)
		}
	}
	return nil
}

func TestPanelFrameRenewalRetiresOnlyThePreviousFrame(t *testing.T) {
	b := &viewerLinksBackend{active: make(map[string]viewerLink)}
	m := newTestManager(t, b)
	m.LinkTTL, m.ControlTTL = time.Hour, time.Minute
	s := up(t, m)
	actor := store.Actor{Name: "Viewer"}
	first, err := m.PanelLink(t.Context(), actor, s.ID, "browser-one", true, false)
	if err != nil {
		t.Fatal(err)
	}
	share, err := m.PanelLink(t.Context(), actor, s.ID, "browser-one", true, true)
	if err != nil {
		t.Fatal(err)
	}
	second, err := m.PanelFrame(t.Context(), actor, s.ID, "browser-one", true, "b")
	if err != nil {
		t.Fatal(err)
	}
	if first.Path == second.Path || !b.active[first.Path].control || !b.active[second.Path].control ||
		b.active[share.Path].control || b.active[share.Path].Path == "" ||
		first.Expires.Sub(time.Unix(0, 0)) != m.ControlTTL || share.Expires.Sub(time.Unix(0, 0)) != m.LinkTTL {
		t.Fatalf("frame renewal or share has the wrong scope or lifetime: %+v", b.active)
	}
	if err := m.RetireFrame(t.Context(), s.ID, "browser-one", "a"); err != nil {
		t.Fatal(err)
	}
	if _, active := b.active[first.Path]; active || len(b.active) != 2 {
		t.Fatalf("retiring a frame affected the replacement or the share: %+v", b.active)
	}
	if err := m.Down(t.Context(), actor, s.ID, "finished"); err != nil {
		t.Fatal(err)
	}
	if len(b.active) != 0 {
		t.Fatalf("closed session has live links: %+v", b.active)
	}
	if _, err := m.PanelFrame(t.Context(), actor, s.ID, "browser-one", false, ""); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("closed session opened a frame: %v", err)
	}
}

// The same account watching one device from two browsers keeps both screens: opening or renewing in one browser
// revokes only that browser's links, and revoking the account (removed from the team) ends them all.
func TestSameAccountInTwoBrowsersKeepsBothLiveScreens(t *testing.T) {
	b := &viewerLinksBackend{active: make(map[string]viewerLink)}
	m := newTestManager(t, b)
	m.LinkTTL, m.ControlTTL = time.Hour, time.Minute
	s := up(t, m)
	actor := store.Actor{Name: "Okan"}
	windows, mac := ViewerIn("user:u1", "cookie-windows"), ViewerIn("user:u1", "cookie-mac")
	first, err := m.PanelFrame(t.Context(), actor, s.ID, windows, true, "")
	if err != nil {
		t.Fatal(err)
	}
	second, err := m.PanelFrame(t.Context(), actor, s.ID, mac, true, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := b.active[first.Path]; !ok {
		t.Fatalf("opening the screen in a second browser revoked the first: %+v", b.active)
	}
	// reopening in the first browser replaces only its own link
	again, err := m.PanelFrame(t.Context(), actor, s.ID, windows, true, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := b.active[second.Path]; !ok || len(b.active) != 2 || b.active[again.Path].Path == "" {
		t.Fatalf("a fresh screen in one browser touched the other: %+v", b.active)
	}
	// another account and a bearer caller without a browser keep their own labels too
	other, _ := m.PanelFrame(t.Context(), actor, s.ID, "user:u2", true, "")
	if err := m.RevokeViewer(t.Context(), "user:u1", func(string) bool { return true }); err != nil {
		t.Fatal(err)
	}
	if len(b.active) != 1 || b.active[other.Path].Path == "" {
		t.Fatalf("revoking the account must end both of its browsers and nobody else's: %+v", b.active)
	}
}
