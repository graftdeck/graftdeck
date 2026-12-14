package panel

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/vault"
)

// An organization's secrets (internal/vault): admins store, replace and delete them; nobody reads a value back. Agents
// type them into devices with device_type_secret.

func (s *Server) secretRoutes(h func(string, identity.Perm, http.HandlerFunc)) {
	h("GET /api/org/secrets", identity.PermTokens, s.secretList)
	h("PUT /api/org/secrets/{name}", identity.PermTokens, s.secretSet)
	h("DELETE /api/org/secrets/{name}", identity.PermTokens, s.secretDelete)
}

func (s *Server) noVault(w http.ResponseWriter) bool {
	if s.Secrets == nil {
		writeError(w, http.StatusNotImplemented, "the secrets vault is not open on this Graftdeck (see its log)")
		return true
	}
	return false
}

func (s *Server) secretList(w http.ResponseWriter, r *http.Request) {
	if s.noVault(w) {
		return
	}
	names, err := s.Secrets.Names(principalOf(r).Org)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, map[string]any{"secrets": names})
}

func (s *Server) secretSet(w http.ResponseWriter, r *http.Request) {
	if s.noVault(w) {
		return
	}
	p := principalOf(r)
	name := r.PathValue("name")
	var req struct {
		Value string `json:"value"`
	}
	if err := decode(r, &req); err != nil {
		var syn *json.SyntaxError
		if errors.As(err, &syn) {
			badRequest(w, "body: not JSON")
		} else {
			badRequest(w, "body: {\"value\": text}")
		}
		return
	}
	replaced, err := s.Secrets.Set(p.Org, name, req.Value, p.Subject())
	if err != nil {
		badRequest(w, err.Error()) // never names the value
		return
	}
	s.audit(r, p, p.Org, "secret.set", name, map[string]string{"replaced": strconv.FormatBool(replaced)})
	writeJSON(w, map[string]any{"ok": true, "name": name, "replaced": replaced})
}

func (s *Server) secretDelete(w http.ResponseWriter, r *http.Request) {
	if s.noVault(w) {
		return
	}
	p := principalOf(r)
	name := r.PathValue("name")
	if err := s.Secrets.Delete(p.Org, name); err != nil {
		if errors.Is(err, vault.ErrNotFound) {
			writeError(w, http.StatusNotFound, "no secret "+strconv.Quote(name))
			return
		}
		fail(w, err)
		return
	}
	s.audit(r, p, p.Org, "secret.delete", name, nil)
	writeJSON(w, map[string]any{"ok": true})
}

// secretsOrg is the organization whose secrets a session's export masks: sessions from before organizations belong to
// the first one ("" when there is none: then every organization's secrets are masked).
func (s *Server) secretsOrg(org string) string {
	if s.Secrets == nil || org != "" {
		return org
	}
	return s.sessionOrg(org)
}

// secretLiterals are the secret values an export masks (in every form a log line can hold them, vault.Forms): one
// organization's, or every organization's for org "". Graftdeck never writes them itself; an app under test can print
// what was typed into it into its own log.
func (s *Server) secretLiterals(org string) ([]string, error) {
	if s.SecretsOpenError != nil {
		return nil, s.SecretsOpenError
	}
	if s.Secrets == nil {
		return nil, nil
	}
	values, err := s.Secrets.Values(org)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, v := range values {
		out = append(out, vault.Forms(v)...)
	}
	return out, nil
}
