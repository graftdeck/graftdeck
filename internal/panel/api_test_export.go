package panel

import (
	"net/http"
	"strconv"
)

// testExport downloads a Graftdeck replay script, Maestro flow or Appium test with the session's timeline permissions.
func (s *Server) testExport(w http.ResponseWriter, r *http.Request) {
	format := r.URL.Query().Get("format")
	if format != "" && format != "graftdeck" && format != "maestro" && format != "appium" {
		badRequest(w, "format: graftdeck, maestro or appium")
		return
	}
	id := r.PathValue("id")
	if _, err := s.Manager.Store.Get(id); err != nil {
		fail(w, err)
		return
	}
	body, name, err := s.Manager.ExportTest(id, format)
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	typ := "application/json"
	switch format {
	case "maestro":
		typ = "application/yaml; charset=utf-8"
	case "appium":
		typ = "text/x-python; charset=utf-8"
	}
	w.Header().Set("Content-Type", typ)
	w.Header().Set("Content-Disposition", "attachment; filename="+strconv.Quote(name))
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(body)
}
