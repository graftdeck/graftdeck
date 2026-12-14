package webdriver

import (
	"encoding/json"
	"net/http"
	"strings"
)

func (s *Server) biometric(w http.ResponseWriter, r *http.Request, caller Caller, d *session, body []byte) (int, bool) {
	var command map[string]json.RawMessage
	if json.Unmarshal(body, &command) != nil {
		return 0, false
	}
	var script string
	_ = json.Unmarshal(command["script"], &script)
	name, mobile := strings.CutPrefix(strings.TrimSpace(script), "mobile:")
	if !mobile {
		return 0, false
	}
	name = strings.TrimSpace(name)
	if (d.driven.Platform != "ios" || (name != "enrollBiometric" && name != "sendBiometricMatch")) &&
		(d.driven.Platform != "android" || name != "fingerprint") {
		return 0, false
	}

	var args []struct {
		Enabled       *bool  `json:"isEnabled"`
		Type          string `json:"type"`
		Match         *bool  `json:"match"`
		FingerprintID *int   `json:"fingerprintId"`
	}
	if json.Unmarshal(command["args"], &args) != nil || len(args) != 1 {
		return writeError(w, "invalid argument", "expected one biometric argument object"), true
	}
	arg := args[0]
	var action, kind string
	switch name {
	case "enrollBiometric":
		if arg.Enabled == nil {
			return writeError(w, "invalid argument", "isEnabled must be a boolean"), true
		}
		action = "unenroll"
		if *arg.Enabled {
			action = "enroll"
		}
	case "sendBiometricMatch":
		if arg.Match == nil || (arg.Type != "faceId" && arg.Type != "touchId") {
			return writeError(w, "invalid argument", "type must be faceId or touchId and match must be a boolean"), true
		}
		kind, action = arg.Type, matchAction(*arg.Match)
	case "fingerprint":
		if arg.FingerprintID == nil {
			return writeError(w, "invalid argument", "fingerprintId must be an integer"), true
		}
		kind, action = "fingerprint", matchAction(*arg.FingerprintID == 1)
	}
	if err := s.broker.Biometric(r.Context(), caller, d.driven.Session, action, kind); err != nil {
		return writeError(w, "unknown error", "device biometric command failed"), true
	}
	return writeValue(w, http.StatusOK, nil), true
}

func matchAction(match bool) string {
	if match {
		return "match"
	}
	return "nomatch"
}
