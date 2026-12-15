package panel

import (
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/mcp"
	"github.com/graftdeck/graftdeck/internal/session"
	"github.com/graftdeck/graftdeck/internal/webdriver"
)

type automationPlatform struct {
	Enabled bool   `json:"enabled"`
	Engine  string `json:"engine"`
}

type automationExample struct {
	Name string `json:"name"`
	Path string `json:"path"`
	What string `json:"what"`
}

func (s *Server) automationInfo(w http.ResponseWriter, r *http.Request) {
	cfg := s.activeConfig()
	answer := webdriver.Info(s.base(r), s.webdriver != nil, map[string]string{
		"ios": cfg.Backend.X86Sim.Automation.Version, "android": cfg.Backend.Android.Automation.Version,
	})
	platforms := map[string]automationPlatform{"ios": {}, "android": {}}
	if _, err := s.Manager.Backend("x86sim"); err == nil {
		platforms["ios"] = automationPlatform{Enabled: true, Engine: "x86sim"}
	}
	if _, err := s.Manager.Backend("android"); err == nil {
		platforms["android"] = automationPlatform{Enabled: true, Engine: cfg.Backend.Android.Engine}
	}
	answer["platforms"] = platforms
	answer["examples"] = []automationExample{
		{"HelloAgent Python", "examples/HelloAgent/appium/test_hello.py", "Drive the tap counter on iOS or Android with the Appium Python client."},
		{"HelloAgent WebdriverIO", "examples/HelloAgent/appium/wdio", "Run the tap counter spec through the gateway with WebdriverIO 9."},
		{"HelloAgent Java", "docs/guide/automation.md#java-ioappiumjava-client", "Open a session and test the tap counter with the Appium Java client."},
		{"HelloAgent Robot Framework", "docs/guide/automation.md#robot-framework-appiumlibrary", "Test the tap counter with AppiumLibrary keywords."},
		{"HelloNFC", "examples/HelloNFC", "Exercise Android NFC reader and card emulation flows."},
	}
	writeJSON(w, answer)
}

func (s *Server) automationCaller(r *http.Request) mcp.Caller {
	return mcp.Caller{P: principalOf(r), DefaultOrg: s.Identity.LegacyOrg()}
}

type automationSession struct {
	Session     string    `json:"session"`
	Platform    string    `json:"platform"`
	Attached    bool      `json:"attached"`
	Commands    int       `json:"commands"`
	LastCommand string    `json:"last_command"`
	IdleEnds    time.Time `json:"idle_ends"`
	Device      string    `json:"device"`
	Owner       string    `json:"owner"`
	CanEnd      bool      `json:"can_end"`
}

func (s *Server) automationSessions(w http.ResponseWriter, r *http.Request) {
	rows := []automationSession{}
	if s.webdriver != nil {
		c := s.automationCaller(r)
		visible := webdriver.VisibleSessions(s.webdriver.Sessions(), s.Manager.Store, c.Sees)
		for _, item := range slices.Backward(visible) {
			x := item.Record
			rows = append(rows, automationSession{
				Session: item.Session, Platform: item.Platform, Attached: item.Attached,
				Commands: item.Commands, LastCommand: item.LastCommand, IdleEnds: item.IdleUntil,
				Device: x.Device, Owner: x.Actor.Name, CanEnd: c.Drives(x.Org, x.Owner),
			})
		}
	}
	writeJSON(w, map[string]any{"available": s.webdriver != nil, "sessions": rows})
}

func (s *Server) automationEnd(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if s.webdriver == nil || !s.webdriver.End(r.Context(), id) {
		writeError(w, http.StatusNotFound, "no WebDriver session drives session "+id)
		return
	}
	writeJSON(w, map[string]bool{"ended": true})
}

type automationRun struct {
	Session    string    `json:"session"`
	Device     string    `json:"device"`
	Platform   string    `json:"platform"`
	Kind       string    `json:"kind"`
	Status     string    `json:"status"`
	Passed     int       `json:"passed"`
	Failed     int       `json:"failed"`
	Skipped    int       `json:"skipped"`
	Started    time.Time `json:"started"`
	DurationMS int64     `json:"duration_ms"`
	Summary    string    `json:"summary"`
}

// Check a fixed window of session IDs plus sessions from recent test jobs. Listing
// directory names does not open any archived session records outside those windows.
const automationRunCandidates = 200

func (s *Server) automationRuns(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	limit := 30
	if values, present := query["limit"]; err == nil && present {
		if len(values) == 1 {
			limit, err = strconv.Atoi(values[0])
		} else {
			limit = 0
		}
	}
	if err != nil || limit < 1 || limit > 100 {
		badRequest(w, "limit must be an integer from 1 to 100")
		return
	}

	recent, err := s.Manager.Store.RecentIDs(automationRunCandidates)
	if err != nil {
		fail(w, err)
		return
	}
	latestJobs := make(map[string]job)
	for j := range s.testJobs("") {
		if _, seen := latestJobs[j.Session]; seen {
			continue
		}
		latestJobs[j.Session] = j
		if len(latestJobs) == automationRunCandidates {
			break
		}
	}

	candidates := make(map[string]struct{}, len(recent)+len(latestJobs))
	for _, id := range recent {
		candidates[id] = struct{}{}
	}
	for id := range latestJobs {
		candidates[id] = struct{}{}
	}
	c := s.automationCaller(r)
	runs := []automationRun{}
	now := time.Now()
	for id := range candidates {
		x, err := s.Manager.Store.Get(id)
		if err != nil || !c.Sees(x.Org, x.Owner) {
			continue
		}
		result, err := s.Manager.LatestTest(id)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			fail(w, err)
			return
		}
		j, hasJob := latestJobs[id]
		row := automationRun{Session: id, Device: x.Device, Platform: "ios"}
		if x.Backend == "android" {
			row.Platform = "android"
		}
		row.Kind = session.TestKind(x.Backend, false)
		switch {
		case hasJob && (j.State == "running" || j.Err != "") && (result == nil || result.Started.Before(j.Started)):
			row.Kind = session.TestKind(x.Backend, j.Title == maestroTestJob)
			row.Started = j.Started
			row.Status, row.Summary = "running", "Test running"
			row.DurationMS = now.Sub(j.Started).Milliseconds()
			if j.Ended != nil {
				row.Status, row.Summary = "error", j.Err
				row.DurationMS = j.Ended.Sub(j.Started).Milliseconds()
			}
		case result != nil:
			if result.Kind != "" {
				row.Kind = result.Kind
			}
			row.Started, row.DurationMS = result.Started, result.DurationMS
			row.Passed, row.Failed, row.Skipped = result.Passed, result.Failed, result.Skipped
			row.Status = "passed"
			row.Summary = fmt.Sprintf("%d passed, %d failed, %d skipped", row.Passed, row.Failed, row.Skipped)
			if result.Error != "" {
				row.Status, row.Summary = "error", result.Error
			} else if result.Failed > 0 {
				row.Status = "failed"
			}
		default:
			continue
		}
		// Keep an error summary to one line, including when its source was a test log.
		row.Summary, _, _ = strings.Cut(strings.TrimSpace(row.Summary), "\n")
		row.Summary, _, _ = strings.Cut(row.Summary, "\r")
		runs = append(runs, row)
	}
	slices.SortFunc(runs, func(a, b automationRun) int {
		if byStart := b.Started.Compare(a.Started); byStart != 0 {
			return byStart
		}
		return strings.Compare(b.Session, a.Session)
	})
	writeJSON(w, map[string]any{"runs": runs[:min(limit, len(runs))]})
}
