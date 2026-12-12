package panel

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
)

func (s *Server) savedStates(w http.ResponseWriter, r *http.Request) {
	states, err := s.Manager.ListSavedStates(principalOf(r).Org)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, map[string]any{"states": states})
}

func (s *Server) saveState(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Title string `json:"title"`
	}
	if err := decode(r, &req); err != nil {
		badRequest(w, "body: "+err.Error())
		return
	}
	if strings.TrimSpace(req.Title) == "" {
		badRequest(w, "enter a saved state title")
		return
	}
	who := actor(r)
	result, err := s.Manager.SaveState(r.Context(), who, r.PathValue("id"), req.Title, s.Identity.LegacyOrg())
	if result.ID != "" {
		s.audit(r, principalOf(r), who.Org, "state.save", result.ID, nil)
	}
	if err != nil {
		if result.ID != "" {
			err = fmt.Errorf("saved state %s: %w", result.ID, err)
		}
		fail(w, err)
		return
	}
	writeJSONStatus(w, http.StatusCreated, result)
}

func (s *Server) deleteState(w http.ResponseWriter, r *http.Request) {
	p, id := principalOf(r), r.PathValue("state")
	if err := s.Manager.DeleteState(r.Context(), p.Org, id); err != nil {
		fail(w, err)
		return
	}
	s.audit(r, p, p.Org, "state.delete", id, nil)
	writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) pruneSavedStates(ctx context.Context) error {
	var failures []error
	for _, b := range s.Manager.Backends {
		if saver, ok := b.(backend.StateSaver); ok {
			err := saver.PruneSavedStates(ctx, func(org string) (bool, error) {
				_, err := s.Identity.Org(org)
				if errors.Is(err, identity.ErrNotFound) {
					return false, nil
				}
				return err == nil, err
			})
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}
