package panel

import (
	"graftdeck/internal/backend"
	"graftdeck/internal/relay"
)

// SetDeviceViewer tells the panel where the relay serves the device viewer ("" = nowhere: a session's live screen
// opens the device server's own page).
func (s *Server) SetDeviceViewer(path string) { s.DeviceViewerPath = path }

// deviceViewerLink turns a device's share link (a path on the relay) into the viewer's address there; a link the
// viewer cannot show (not one device's), or no viewer, leaves the link as it is.
func (s *Server) deviceViewerLink(linkPath string) string {
	if s.DeviceViewerPath != "" {
		if v, ok := relay.ViewerLink(s.DeviceViewerPath, linkPath); ok {
			return v
		}
	}
	return linkPath
}

func (s *Server) viewerURL(path string) (string, error) {
	if _, err := backend.RelayURL(s.DevicePublicURL, path); err != nil {
		return "", err
	}
	return backend.RelayURL(s.DevicePublicURL, s.deviceViewerLink(path))
}
