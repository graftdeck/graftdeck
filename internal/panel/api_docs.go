package panel

import (
	"fmt"
	"net/http"
	"os"

	"github.com/graftdeck/graftdeck/docs/guide"
)

// docs lists the user guides (docs/guide, built into the binary) for the panel's Docs page, in the index's order.
func (s *Server) docs(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, map[string]any{"guides": guide.List()})
}

// doc answers one guide's Markdown; the page renders it.
func (s *Server) doc(w http.ResponseWriter, r *http.Request) {
	g, ok := guide.Get(r.PathValue("name"))
	if !ok {
		fail(w, fmt.Errorf("no guide %q: %w", r.PathValue("name"), os.ErrNotExist))
		return
	}
	writeJSON(w, g)
}
