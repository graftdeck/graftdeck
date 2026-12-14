package panel

import (
	"bytes"
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
)

// Watching and driving the system an engine hosts (xnulinux's macOS): what it can do, its screen as a JPEG, and
// pointer and keyboard events into it. For the installation's admins, like the rest of an engine's page.

// DefaultHostedTimeout bounds one frame or one batch of input events when Server.HostedTimeout is not set.
const DefaultHostedTimeout = 15 * time.Second

// maxInputBody is the largest batch of input events a page may post at once.
const maxInputBody = 256 << 10

func (s *Server) hostedRoutes(h func(pattern string, perm identity.Perm, fn http.HandlerFunc)) {
	h("GET /api/backends/{name}/hosted", identity.PermInstance, s.hostedInfo)
	h("GET /api/backends/{name}/hosted/frame", identity.PermInstance, s.hostedFrame)
	h("POST /api/backends/{name}/hosted/input", identity.PermInstance, s.hostedInput)
	h("POST /api/backends/{name}/hosted/stop", identity.PermInstance, s.hostedStop)
}

func (s *Server) hostedTimeout() time.Duration {
	if s.HostedTimeout > 0 {
		return s.HostedTimeout
	}
	return DefaultHostedTimeout
}

// hostedInfo says what the page may offer for this engine's hosted system.
func (s *Server) hostedInfo(w http.ResponseWriter, r *http.Request) {
	b, err := s.Manager.Backend(r.PathValue("name"))
	if err != nil {
		fail(w, err)
		return
	}
	_, screen := b.(backend.HostedOS)
	_, frame := b.(backend.HostedFramer)
	_, input := b.(backend.HostedInput)
	// stop: the hosted system can be stopped from the panel (xnulinux in vmapple mode), so the page offers it
	stop := false
	if g, ok := b.(interface{ CanStopGuest() bool }); ok {
		stop = g.CanStopGuest()
	}
	writeJSON(w, map[string]bool{"screen": screen, "frame": frame, "input": input, "stop": stop})
}

// hostedFrame is the hosted screen as a JPEG (quality 30 to 90, default 70).
func (s *Server) hostedFrame(w http.ResponseWriter, r *http.Request) {
	b, err := s.Manager.Backend(r.PathValue("name"))
	if err != nil {
		fail(w, err)
		return
	}
	f, ok := b.(backend.HostedFramer)
	if !ok {
		fail(w, backend.ErrUnsupported{Backend: b.Name(), Op: "show a hosted screen", Why: "it has no quick picture of one"})
		return
	}
	q := 70
	if v, err := strconv.Atoi(r.URL.Query().Get("q")); err == nil {
		q = min(90, max(30, v))
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.hostedTimeout())
	defer cancel()
	var buf bytes.Buffer
	if err := f.HostedFrame(ctx, &buf, q); err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(buf.Bytes())
}

// hostedInput passes a batch of pointer and keyboard events to the hosted system, in order.
func (s *Server) hostedInput(w http.ResponseWriter, r *http.Request) {
	b, err := s.Manager.Backend(r.PathValue("name"))
	if err != nil {
		fail(w, err)
		return
	}
	in, ok := b.(backend.HostedInput)
	if !ok {
		fail(w, backend.ErrUnsupported{Backend: b.Name(), Op: "control a hosted system", Why: "it takes no pointer or keyboard input"})
		return
	}
	var req struct {
		Events []backend.InputEvent `json:"events"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxInputBody)
	if err := decode(r, &req); err != nil {
		badRequest(w, "body: "+err.Error())
		return
	}
	if len(req.Events) == 0 {
		badRequest(w, "events: nothing to send")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.hostedTimeout())
	defer cancel()
	if err := in.HostedInput(ctx, req.Events); err != nil {
		fail(w, err)
		return
	}
	s.log.Debug("input sent to the hosted system", "event", "hosted.input", "backend", b.Name(), "events", len(req.Events), "actor", principalOf(r).Name())
	writeJSON(w, map[string]int{"sent": len(req.Events)})
}
