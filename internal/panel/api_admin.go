package panel

import (
	"encoding/json"
	"net/http"

	"github.com/graftdeck/graftdeck/internal/admin"
)

// The panel and HTTP MCP share the queues and caches owned by this server.
func (s *Server) adminService() *admin.Service {
	return &admin.Service{
		Identity: s.Identity, Audit: s.Audit, Log: s.log, Manager: s.Manager, ConfigFile: s.ConfigFile,
		ActiveConfig: s.activeConfig, CanRestart: s.Restart != nil, Host: s.Host,
		XcodesDir: s.XcodesDir, CacheDir: s.CacheDir, MaxXipBytes: s.MaxXipBytes, HTTPClient: s.HTTPClient,
		Refresh: s.Refresh, HealthEvery: s.HealthEvery, EngineTimeout: engineTimeout, X86SimListen: s.X86SimListen,
		PoolStatusTTL: s.PoolStatusTTL, PoolStatusTimeout: s.PoolStatusTimeout, PretranslationStall: s.PretranslationStall,
		Jobs: &s.jobs.Jobs, Cache: &slow.Cache, Pools: &s.pools, Pretrans: &s.pretrans,
	}
}

func (s *Server) adminHandler(route admin.Route) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		input := admin.Request{Context: r.Context(), Principal: principalOf(r), Path: r.PathValue, Query: r.URL.Query(), Base: s.base(r), IP: s.clientIP(r)}
		if route.StrictBody {
			input.Body = http.MaxBytesReader(w, r.Body, panelJSONBytes)
		} else if r.Body != nil {
			input.Body = http.MaxBytesReader(nil, r.Body, panelJSONBytes)
		}
		writeAdminResult(w, route.Run(s.adminService(), input))
	}
}

func writeAdminResult(w http.ResponseWriter, result admin.Result) {
	if result.Status == 0 {
		return // a request waiting for a job was cancelled
	}
	if result.Err != nil {
		if result.Plain {
			http.Error(w, result.Err.Error(), result.Status)
			return
		}
		result.Value = map[string]string{"error": result.Err.Error()}
	}
	if result.NoStore {
		writeJSONStatus(w, result.Status, result.Value)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(result.Status)
	_ = json.NewEncoder(w).Encode(result.Value)
}
