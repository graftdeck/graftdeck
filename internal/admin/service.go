// Package admin implements Graftdeck operations shared by the panel and MCP.
package admin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/audit"
	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/hoststat"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/logx"
	"github.com/graftdeck/graftdeck/internal/session"
	"github.com/graftdeck/graftdeck/internal/store"
)

type Service struct {
	Manager             *session.Manager
	Identity            *identity.Store
	Audit               *audit.Log
	Log                 *slog.Logger
	ConfigFile          string
	ActiveConfig        func() config.Config
	CanRestart          bool
	Host                *hoststat.Reader
	XcodesDir           string
	CacheDir            string
	MaxXipBytes         int64
	HTTPClient          *http.Client
	Refresh             time.Duration
	HealthEvery         time.Duration
	EngineTimeout       time.Duration
	X86SimListen        string
	PoolStatusTTL       time.Duration
	PoolStatusTimeout   time.Duration
	PretranslationStall time.Duration

	Jobs     *Jobs
	Cache    *Cache
	Pools    *PoolCache
	Pretrans *PretranslationTracker
}

// MaxJSONBytes is the panel's limit for a JSON request body.
const MaxJSONBytes = 1 << 20

// OpenIdentity opens the installation store used by an MCP server running on stdio.
func OpenIdentity(cfg config.Config) (*identity.Store, error) {
	return identity.OpenWithLimits(filepath.Join(cfg.Paths.Home, "identity.json"), config.Dur(cfg.Agents.LegacyTTL), cfg.Panel.PasswordChecks)
}

const DefaultEngineTimeout = 3 * time.Minute
const defaultHealthEvery = 2 * time.Minute

func (s *Service) engineTimeout() time.Duration {
	if s.EngineTimeout > 0 {
		return s.EngineTimeout
	}
	return DefaultEngineTimeout
}

func (s *Service) activeConfig() config.Config {
	if s.ActiveConfig != nil {
		return s.ActiveConfig()
	}
	return config.Default()
}

func (s *Service) logger() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return logx.For("panel")
}

func (s *Service) sessionOrg(org string) string {
	if org == "" && s.Identity != nil {
		return s.Identity.LegacyOrg()
	}
	return org
}

func RecordAudit(log *audit.Log, logger *slog.Logger, r Request, org, action, target string, detail map[string]string) {
	who, name := r.Principal.Subject(), r.Principal.Name()
	if r.Principal.Kind == "" {
		who, name = "anonymous", "anonymous"
	}
	if err := log.Add(audit.Entry{Org: org, Actor: who, Name: name, Action: action, Target: target, Detail: detail, IP: r.IP}); err != nil {
		if logger == nil {
			logger = logx.For("panel")
		}
		logger.Warn("audit entry not written", "event", "audit.write", "action", action, "err", err.Error())
	}
}

func (s *Service) audit(r Request, org, action, target string, detail map[string]string) {
	RecordAudit(s.Audit, s.logger(), r, org, action, target, detail)
}

// Request supplies the authenticated caller and the inputs the operation uses.
type Request struct {
	Context   context.Context
	Principal identity.Principal
	Path      func(string) string
	Query     url.Values
	Body      io.Reader
	Base      string
	IP        string
}

func (r Request) PathValue(name string) string {
	if r.Path == nil {
		return ""
	}
	return r.Path(name)
}

func (r Request) decode(v any) error {
	if r.Body == nil {
		return nil
	}
	if err := json.NewDecoder(r.Body).Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

func (r Request) decodeSettings(v any) error {
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return errors.New("body: " + err.Error())
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return errors.New("body must contain one JSON object")
	}
	return nil
}

// Result carries the shared value or error and the panel's HTTP response metadata.
type Result struct {
	Status  int
	Value   any
	Err     error
	NoStore bool
	Plain   bool
}

func success(v any) Result {
	return withStatus(http.StatusOK, v)
}

func withStatus(status int, v any) Result {
	return Result{Status: status, Value: v, NoStore: true}
}

func problem(status int, message string) Result {
	return Result{Status: status, Err: errors.New(message), NoStore: true}
}

func badRequest(message string) Result {
	return Result{Status: http.StatusBadRequest, Err: errors.New(message)}
}

func plainProblem(message string, status int) Result {
	return Result{Status: status, Err: errors.New(message), Plain: true}
}

// Failure classifies the errors shared with the panel's other routes.
func Failure(err error) Result {
	code := http.StatusInternalServerError
	var busy store.ErrBusy
	var ns session.ErrNotSupported
	var un backend.ErrUnsupported
	var held session.ErrHeld
	switch {
	case errors.Is(err, session.ErrPersonOnly):
		code = http.StatusForbidden
	case errors.As(err, &busy), errors.As(err, &held), errors.Is(err, backend.ErrSavedStateLimit), errors.Is(err, backend.ErrSavedStateBusy):
		code = http.StatusConflict
	case errors.As(err, &ns), errors.As(err, &un):
		code = http.StatusNotImplemented
	case errors.Is(err, os.ErrNotExist), errors.Is(err, backend.ErrSavedStateNotFound), strings.HasPrefix(err.Error(), "no session "):
		code = http.StatusNotFound
	case errors.Is(err, backend.ErrSavedStateTitle), strings.Contains(err.Error(), " is not enabled"), strings.Contains(err.Error(), "not ready"), strings.Contains(err.Error(), "lost its device"),
		strings.Contains(err.Error(), "bundle id"), strings.Contains(err.Error(), "unknown app action"), strings.Contains(err.Error(), "already "):
		code = http.StatusBadRequest
	}
	return Result{Status: code, Err: err}
}
