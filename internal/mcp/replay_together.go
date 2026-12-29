package mcp

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/graftdeck/graftdeck/internal/replay"
	"github.com/graftdeck/graftdeck/internal/session"
	"github.com/graftdeck/graftdeck/internal/store"
)

// One replay script on several devices at the same time, an iPhone and an Android device say, compared step by step.
// The idea comes from mobile-runner's run_matrix (nassim-arifette/mobile-runner).

// maxTogether bounds the devices of one joint run.
const maxTogether = 8

// TogetherRequest is a joint run as a caller asks for it. The script is From's recorded actions when Script is nil.
type TogetherRequest struct {
	Sessions []string          `json:"sessions"`
	From     string            `json:"from"`
	Script   any               `json:"script"`
	Vars     map[string]string `json:"vars"`
	Wait     time.Duration     `json:"-"`
}

// Together is a joint run, under way or finished. It is read (as JSON) while its devices still work.
type Together struct {
	mu      sync.Mutex
	steps   []togetherStep
	devices []*togetherDevice

	scripts []replay.Script // each device's own, in the order of devices
	runs    []*replayRun
	panel   string
}

type togetherStep struct {
	Step   int    `json:"step"`
	Action string `json:"action"`
	What   string `json:"what"`
}

type togetherDevice struct {
	Session  string           `json:"session"`
	Device   string           `json:"device"`
	Platform string           `json:"platform,omitempty"`
	State    string           `json:"state"` // running, passed or failed
	MS       int64            `json:"ms"`
	Results  []map[string]any `json:"results"`
	Failed   map[string]any   `json:"failed,omitempty"`
}

// MarshalJSON adds what the devices' results say together: whether all passed, the steps they did not agree on, and the
// sessions to run again.
func (t *Together) MarshalJSON() ([]byte, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	running, passed := false, true
	rerun, differs := []string{}, []int{}
	for _, d := range t.devices {
		running = running || d.State == "running"
		passed = passed && d.State == "passed"
		if d.State == "failed" {
			rerun = append(rerun, d.Session)
		}
	}
	for i, st := range t.steps {
		ok, failed := false, false
		for _, d := range t.devices {
			if i < len(d.Results) {
				did := d.Results[i]["ok"] == true
				ok, failed = ok || did, failed || !did
			}
		}
		if ok && failed {
			differs = append(differs, st.Step)
		}
	}
	return json.Marshal(map[string]any{"running": running, "passed": passed, "steps": t.steps, "devices": t.devices,
		"differs": differs, "rerun": rerun})
}

// PrepareTogether checks a joint run without touching a device: the caller may drive every session, each is ready, and
// every step of the script can run on every one of them.
func (s *Server) PrepareTogether(ctx context.Context, m *session.Manager, c Caller, req TogetherRequest, panelURL string) (*Together, error) {
	if n := len(req.Sessions); n == 0 || n > maxTogether {
		return nil, fmt.Errorf("sessions: 1 to %d session ids", maxTogether)
	}
	var sessions []*store.Session
	for i, id := range req.Sessions {
		if slices.Contains(req.Sessions[:i], id) {
			return nil, fmt.Errorf("sessions: %s is there twice", id)
		}
		x, err := replaySession(m, c, map[string]any{"session": id}, true)
		if err != nil {
			return nil, err
		}
		if x.State != store.Ready {
			return nil, fmt.Errorf("session %s is %s, not ready", id, x.State)
		}
		if err := m.StillFree(id, c.actor(), "joint replay"); err != nil {
			return nil, fmt.Errorf("session %s: %w", id, err)
		}
		if len(sessions) > 0 && c.sessionOrg(x.Org) != c.sessionOrg(sessions[0].Org) { // whoever may see one device's results sees them all
			return nil, errors.New("sessions: all of one organization")
		}
		sessions = append(sessions, x)
	}
	script, err := togetherScript(m, c, req)
	if err != nil {
		return nil, err
	}
	for _, v := range script.Vars {
		if _, ok := req.Vars[v]; !ok {
			return nil, fmt.Errorf("the script needs a value for its variable %s (vars)", v)
		}
	}
	t := &Together{panel: panelURL}
	for i, st := range script.Steps {
		t.steps = append(t.steps, togetherStep{i + 1, st.Action, st.Describe()})
	}
	var problems []error
	for _, x := range sessions {
		app, _ := x.Stats["app"].(string)
		built, _ := x.Stats[session.StatPrebuiltBundle].(string)
		own, err := script.For(x.Backend, cmp.Or(app, built))
		if err != nil {
			problems = append(problems, fmt.Errorf("this script cannot run on %s (%s), and nothing was run:\n%w", x.Device, x.ID, err))
			continue
		}
		t.scripts = append(t.scripts, own)
		run := newReplayRun(ctx, s, m, c, x, req.Vars, req.Wait)
		// x86sim's launch starts an app from the beginning; Android's and simctl's bring one that runs forward as it was,
		// and the devices would then differ from the first step on
		run.fresh = x.Backend != "x86sim"
		t.runs = append(t.runs, run)
		t.devices = append(t.devices, &togetherDevice{Session: x.ID, Device: x.Device, Platform: replay.Platform(x.Backend),
			State: "running", Results: []map[string]any{}})
	}
	return t, errors.Join(problems...)
}

func togetherScript(m *session.Manager, c Caller, req TogetherRequest) (replay.Script, error) {
	if req.Script != nil {
		if req.From != "" {
			return replay.Script{}, errors.New("give script or from, not both")
		}
		return replay.Parse(req.Script)
	}
	if req.From == "" {
		return replay.Script{}, errors.New("give a script, or from: the session whose recorded actions are the script")
	}
	x, err := replaySession(m, c, map[string]any{"session": req.From}, false)
	if err != nil {
		return replay.Script{}, err
	}
	script, err := m.TestScript(x.ID)
	if err != nil {
		return replay.Script{}, err
	}
	if len(script.Steps) == 0 {
		return replay.Script{}, fmt.Errorf("session %s has no recorded actions yet: tap and type on it through an agent or its Inspect tab first", x.ID)
	}
	return script, script.Validate()
}

// Run runs every device's script at the same time and returns when all have finished. One that fails does not stop the
// others: what they do is what the failure is compared with.
func (t *Together) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for i, d := range t.devices {
		wg.Go(func() {
			start := time.Now()
			failed := t.runs[i].run(ctx, t.scripts[i], t.panel, func(res map[string]any) {
				t.mu.Lock()
				defer t.mu.Unlock()
				d.Results, d.MS = append(d.Results, res), time.Since(start).Milliseconds()
			})
			t.mu.Lock()
			defer t.mu.Unlock()
			d.MS, d.State, d.Failed = time.Since(start).Milliseconds(), "passed", failed
			if failed != nil {
				d.State = "failed"
			}
		})
	}
	wg.Wait()
}

func registerReplayTogether(s *Server, d Deps) {
	s.Add(Tool{Name: "session_replay_together",
		Description: "Run one replay script on several sessions at the same time, for example an iPhone and an Android device, and compare them step by step. from takes the script from a session's recorded actions (session_export_test); script passes one. A script recorded on one platform is adapted to the other: the script's own app becomes each session's app, and elements are found by the name of their id or by their label. A launch starts the app from the beginning on every device. If a step cannot run on a session (it taps a point of the other platform's screen, say), nothing runs and the answer names the step. A session that fails does not stop the others. The answer has every step's result and time per session, the steps they did not agree on (differs), and rerun: pass those as sessions to run only the failed ones again.",
		Schema: Object(map[string]any{
			"sessions": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "minItems": 1, "maxItems": maxTogether,
				"description": "the session ids to run it on (you may drive each)"},
			"from":   P("string", "the session whose recorded actions are the script"),
			"script": map[string]any{"type": "object", "description": "instead of from: the replay script (schema " + replay.Schema + ")"},
			"vars":   map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}, "description": "values of the script's variables, by name"},
			"wait_s": P("number", fmt.Sprintf("how long to wait for a step's element (default %d, at most %d)", replayWaitDefault, replayWaitMax))},
			"sessions"),
		Run: func(ctx context.Context, c Caller, a map[string]any) ([]Content, error) {
			req := TogetherRequest{From: Str(a, "from"), Script: a["script"]}
			list, _ := a["sessions"].([]any)
			for _, v := range list {
				id, ok := v.(string)
				if !ok || id == "" {
					return nil, errors.New("sessions: a list of session ids")
				}
				req.Sessions = append(req.Sessions, id)
			}
			var err error
			if req.Vars, err = replayVars(a["vars"]); err != nil {
				return nil, err
			}
			if req.Wait, err = replayWaitArg(a); err != nil {
				return nil, err
			}
			t, err := s.PrepareTogether(ctx, d.Manager, c, req, cmp.Or(c.PanelURL, d.PanelURL))
			if err != nil {
				return nil, err
			}
			t.Run(ctx)
			return []Content{JSON(t)}, nil
		}})
}
