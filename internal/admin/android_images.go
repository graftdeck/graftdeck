package admin

import (
	"context"
	"io"
	"net/http"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
)

func (s *Service) AndroidImages(r Request) Result {
	b, err := s.Manager.Backend(r.PathValue("name"))
	if err != nil {
		return problem(http.StatusNotFound, err.Error())
	}
	a, ok := b.(*backend.Android)
	if !ok || a.EmulatorDefaultImage() == "" {
		return success(map[string]any{"supported": false})
	}
	key := "android-images/" + b.Name()
	if r.Query.Get("fresh") == "1" {
		s.Cache.Forget(key)
	}
	installed, err := a.InstalledEmulatorImages(r.Context)
	result := map[string]any{"supported": true, "default": a.EmulatorDefaultImage(), "installed": installed,
		"available": s.Cache.Get(key, 10*time.Minute, func(ctx context.Context) (any, error) {
			return a.AvailableEmulatorImages(ctx)
		}),
	}
	if err != nil {
		result["installed_error"] = err.Error()
	}
	return success(result)
}

func (s *Service) AndroidImageAction(r Request) Result {
	b, err := s.Manager.Backend(r.PathValue("name"))
	if err != nil {
		return problem(http.StatusNotFound, err.Error())
	}
	a, ok := b.(*backend.Android)
	if !ok || a.EmulatorDefaultImage() == "" {
		return Failure(backend.ErrUnsupported{Backend: b.Name(), Op: "manage Android Emulator images"})
	}
	spec, action := r.PathValue("package"), r.PathValue("action")
	if !a.CanManageEmulatorImage(spec) {
		return badRequest("invalid Android Emulator image package")
	}
	var title string
	var run func(context.Context, string, io.Writer) error
	limit := 5 * time.Minute
	switch action {
	case "install":
		title, run, limit = "Install Android image "+spec, a.InstallEmulatorImage, 2*time.Hour
	case "remove":
		title, run = "Remove Android image "+spec, a.RemoveEmulatorImage
	default:
		return problem(http.StatusNotFound, "install or remove")
	}
	kind := "image." + action
	job := s.Jobs.Start(kind, "", title, limit, func(ctx context.Context, j *Job) (any, error) {
		err := run(ctx, spec, s.Jobs.Output(j))
		s.Cache.invalidate("android-images/" + b.Name())
		s.Cache.Forget("health/" + b.Name())
		s.Cache.Forget("toolchain/" + b.Name())
		return nil, err
	})
	s.audit(r, "", kind, spec, map[string]string{"engine": b.Name()})
	return withStatus(http.StatusAccepted, job)
}
