package panel

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/graftdeck/graftdeck/internal/backend"
)

func (s *Server) nfcTag(w http.ResponseWriter, r *http.Request) {
	args := map[string]any{}
	switch r.Method {
	case http.MethodGet:
		args["action"] = "status"
	case http.MethodDelete:
		args["action"] = "remove"
	case http.MethodPost:
		var body struct {
			Tag     any    `json:"tag"`
			Seconds *int   `json:"seconds"`
			Package string `json:"package"`
		}
		if err := decode(r, &body); err != nil {
			badRequest(w, "expected tag JSON with optional seconds and package")
			return
		}
		args["action"], args["tag"], args["package"] = "present", body.Tag, body.Package
		if body.Seconds != nil {
			args["seconds"] = *body.Seconds
		}
	}
	res, err := s.callTool(r.Context(), r, backend.NFCPanelTagTool, args)
	if err != nil {
		nfcFailure(w, err)
		return
	}
	if len(res.Structured) == 0 {
		fail(w, errors.New("missing NFC tag status"))
		return
	}
	writeJSON(w, res.Structured)
}

func (s *Server) nfcAPDU(w http.ResponseWriter, r *http.Request) {
	var body struct {
		APDUs []string `json:"apdus"`
	}
	if err := decode(r, &body); err != nil {
		badRequest(w, "expected an array of hex APDUs")
		return
	}
	res, err := s.callTool(r.Context(), r, "nfc_apdu", map[string]any{"apdus": body.APDUs})
	if err != nil {
		nfcFailure(w, err)
		return
	}
	var reply struct {
		Responses   []string `json:"responses"`
		StatusWords []string `json:"status_words"`
	}
	if json.Unmarshal(res.Structured, &reply) != nil || len(reply.Responses) != len(body.APDUs) || len(reply.Responses) == 0 {
		fail(w, errors.New("invalid NFC APDU result"))
		return
	}
	reply.StatusWords = make([]string, len(reply.Responses))
	for i, response := range reply.Responses {
		if len(response) < 4 {
			fail(w, errors.New("missing status word from NFC APDU"))
			return
		}
		reply.StatusWords[i] = response[len(response)-4:]
	}
	writeJSON(w, reply)
}

func nfcFailure(w http.ResponseWriter, err error) {
	if _, ok := errors.AsType[backend.NFCArgumentError](err); ok {
		badRequest(w, err.Error())
		return
	}
	fail(w, err)
}
