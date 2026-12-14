package panel

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/store"
)

// hostedStop shuts the system an engine hosts down cleanly (xnulinux's vmapple guest: vmapple-cli stop). Its
// simulators go with it, so it runs only while the engine has no open session, and no session of the engine is
// admitted from that count until the stop has ended (Store.BeginHostedStop): one admitted in between would create its
// simulator in a guest about to shut down. The next session starts the system again.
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
	open := 0
	release, err := s.Manager.Store.BeginHostedStop(b.Name(), func(live []*store.Session) error {
		if open = len(live); open > 0 {
			return errHostedOpen
		}
		return nil
	})
	var stopping store.HostedStoppingError
	switch {
	case errors.Is(err, errHostedOpen):
		badRequest(w, fmt.Sprintf("close the %d open %s session(s) first: their simulators run in the hosted system", open, name))
		return
	case errors.As(err, &stopping):
		writeError(w, http.StatusConflict, err.Error())
		return
	case err != nil:
		fail(w, err)
		return
	}
	defer release()
	// The guest can still be shutting down after the client leaves. Keep admission closed through the stop and
	// its confirmation, with a deadline independent of the request.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), h.HostedStopTimeout())
	defer cancel()
	if err := h.StopGuest(ctx); err != nil {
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

var errHostedOpen = errors.New("the engine has open sessions")
