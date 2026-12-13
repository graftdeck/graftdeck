package panel

import (
	"net/http"
	"strconv"
)

// testExport answers a session's recorded device actions as a test file (?format=graftdeck, the default: the replay
// script session_replay runs; ?format=maestro: a Maestro flow), with the rights that read its timeline.
func (s *Server) testExport(w http.ResponseWriter, r *http.Request) {
	format := r.URL.Query().Get("format")
	if format != "" && format != "graftdeck" && format != "maestro" {
		badRequest(w, "format: graftdeck or maestro")
		return
	}
	id := r.PathValue("id")
	if _, err := s.Manager.Store.Get(id); err != nil {
		fail(w, err)
		return
	}
	body, name, err := s.Manager.ExportTest(id, format)
	if err != nil {
		// what the session holds cannot be written in that format (a Maestro flow needs the app's id)
		badRequest(w, err.Error())
		return
	}
	typ := "application/json"
	if format == "maestro" {
		typ = "application/yaml; charset=utf-8"
	}
	w.Header().Set("Content-Type", typ)
	w.Header().Set("Content-Disposition", "attachment; filename="+strconv.Quote(name))
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(body)
}
