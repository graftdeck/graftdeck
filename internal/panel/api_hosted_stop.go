package panel

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/graftdeck/graftdeck/internal/backend"
)

// hostedStop shuts the system an engine hosts down cleanly (xnulinux's vmapple guest: vmapple-cli stop). Its
// simulators go with it, so it waits until the engine has no open session; the next session starts it again.
func (s *Server) hostedStop(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	b, err := s.Manager.Backend(name)
	if err != nil {
		fail(w, err)
		return
	}
	h, ok := b.(backend.HostedStopper)
	if !ok {
		fail(w, backend.ErrUnsupported{Backend: b.Name(), Op: "stop a hosted system", Why: "it hosts none"})
		return
	}
	live, err := s.Manager.Store.List(true)
	if err != nil {
		fail(w, err)
		return
	}
	open := 0
	for _, x := range live {
		if x.Backend == name {
			open++
		}
	}
	if open > 0 {
		badRequest(w, fmt.Sprintf("close the %d open %s session(s) first: their simulators run in the hosted system", open, name))
		return
	}
	if err := h.StopGuest(r.Context()); err != nil {
		var un backend.ErrUnsupported
		if !errors.As(err, &un) {
			s.log.Warn("hosted system did not stop", "event", "hosted.stop", "backend", name, "err", err.Error())
		}
		fail(w, err)
		return
	}
	s.audit(r, principalOf(r), "", "hosted.stop", name, nil)
	writeJSON(w, map[string]bool{"stopped": true})
}
