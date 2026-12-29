package panel

import (
	"context"
	"net/http"
	"time"

	"github.com/graftdeck/graftdeck/internal/mcp"
)

// togetherWait is how long a joint run from the panel waits for a step's element: a person is not there to ask for more.
const togetherWait = 10 * time.Second

// together starts one replay script on several devices at the same time: the Side by side page's "Run on both", the MCP
// tool session_replay_together. The job's result is there from the start and fills as the devices work.
func (s *Server) together(w http.ResponseWriter, r *http.Request) {
	if s.MCPServer == nil { // the script's steps are its device tools
		writeError(w, http.StatusNotFound, "this Graftdeck runs without its MCP server")
		return
	}
	req := mcp.TogetherRequest{Wait: togetherWait}
	if err := decode(r, &req); err != nil {
		badRequest(w, "body: "+err.Error())
		return
	}
	c := s.automationCaller(r)
	c.Person = actor(r).Kind == "human"
	run, err := s.MCPServer.PrepareTogether(r.Context(), s.Manager, c, req, "")
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	writeJSONStatus(w, http.StatusAccepted, s.jobs.start("together", req.Sessions[0], "Same test on several devices", s.Manager.TestTimeout(), func(ctx context.Context, j *job) (any, error) {
		s.jobs.Show(j, run)
		run.Run(ctx)
		return run, nil
	}))
}
