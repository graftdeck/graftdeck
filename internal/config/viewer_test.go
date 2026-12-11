package config

import (
	"strings"
	"testing"
	"time"
)

// The device viewer's settings: on by default at /graftdeck, off with an empty path, and a path the relay cannot
// serve (the device server's own, or more than one segment) or a timeout that is not a duration is refused.
func TestDeviceViewerSettings(t *testing.T) {
	c, err := Parse([]byte(`{}`))
	if err != nil || c.Panel.DeviceViewerPath != "/graftdeck" || Dur(c.Panel.DeviceViewerTimeout) != 15*time.Second {
		t.Fatalf("defaults: %q %q %v", c.Panel.DeviceViewerPath, c.Panel.DeviceViewerTimeout, err)
	}
	if off, err := Parse([]byte(`{"panel":{"device_viewer_path":""}}`)); err != nil || off.Panel.DeviceViewerPath != "" {
		t.Fatalf("an empty path turns the viewer off: %q %v", off.Panel.DeviceViewerPath, err)
	}
	if other, err := Parse([]byte(`{"panel":{"device_viewer_path":"/screen","device_viewer_timeout":"4s"}}`)); err != nil || other.Panel.DeviceViewerPath != "/screen" || Dur(other.Panel.DeviceViewerTimeout) != 4*time.Second {
		t.Fatalf("another path: %+v %v", other.Panel, err)
	}
	for _, c := range []struct{ file, want string }{
		{`{"panel":{"device_viewer_path":"/api"}}`, "panel.device_viewer_path"},
		{`{"panel":{"device_viewer_path":"graftdeck"}}`, "panel.device_viewer_path"},
		{`{"panel":{"device_viewer_path":"/a/b"}}`, "panel.device_viewer_path"},
		{`{"panel":{"device_viewer_timeout":"soon"}}`, "panel.device_viewer_timeout"},
	} {
		if _, err := Parse([]byte(c.file)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err %v, want %q", c.file, err, c.want)
		}
	}
}
