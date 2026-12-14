package panel

import (
	"github.com/graftdeck/graftdeck/internal/admin"
	"github.com/graftdeck/graftdeck/internal/config"
)

func (s *Server) activeConfig() config.Config {
	if s.ConfigJSON != nil {
		if c, ok := s.ConfigJSON().(config.Config); ok {
			return c
		}
	}
	return config.Default()
}

var kindForBackend = admin.KindForBackend
