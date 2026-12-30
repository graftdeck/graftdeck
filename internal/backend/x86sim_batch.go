package backend

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	x86simBatchMax  = 100 // x86sim's limit of steps in one batch
	x86simCancelMax = 5 * time.Second
)

// cancelCall tells x86sim that nobody waits for a call any more (its caller left, or a person took the device over):
// x86sim ends the call's waits, which otherwise keep the device busy for the next call.
func (x *X86Sim) cancelCall(ctx context.Context, id int) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), x86simCancelMax)
	defer cancel()
	if _, err := x.rpc(ctx, "notifications/cancelled", map[string]any{"requestId": id, "reason": "the caller stopped waiting"}, -1); err != nil {
		x.log.Warn("could not cancel an x86sim call", "event", "x86sim.cancel", "request", id, "err", err.Error())
	}
}

// batchStep is one step of a batch as sent to x86sim: the caller's n-th step, or a wait of ours (n 0).
type batchStep struct {
	tool string
	n    int
}

// runBatch runs a batch that ends soon after ctx does. x86sim looks at a cancelled call only where it waits, so a batch
// of taps goes on to its last step: on the Windows test PC (x86sim 0.23.0, 29 Dec 2026) all ten taps of a batch reached
// the iPhone though a person had taken it over after the fourth second. So a wait of no time goes between two steps: in
// a cancelled call it fails, and the batch stops there. A batch that goes on after a failure (stop_on_error false), or
// an x86sim without `wait`, gets one step per call instead. A call also ends at an app launch, so that the next one's
// touches wait for it (awaitLaunch). The answer is x86sim's, with our waits taken out.
func (x *X86Sim) runBatch(ctx context.Context, phone string, a map[string]any, steps []any, canWait bool) (json.RawMessage, error) {
	call := func(a map[string]any, steps []any) (json.RawMessage, error) {
		if slices.ContainsFunc(steps, func(st any) bool { return x86simTouchTools[stepTool(st)] }) {
			x.awaitLaunch(ctx, phone, canWait)
		}
		r, err := x.mcpCall(ctx, "tools/call", map[string]any{"name": "batch", "arguments": a})
		if err == nil && len(steps) > 0 && stepTool(steps[len(steps)-1]) == x86simLaunchTool {
			x.appLaunched(phone)
		}
		return r, err
	}
	if len(steps) < 2 || len(steps) > x86simBatchMax {
		return call(a, steps)
	}
	size := x86simBatchMax / 2
	if a["stop_on_error"] == false || !canWait {
		size = 1
	}
	start := time.Now()
	var lines []string
	var images []any
	ran, failed := 0, 0
	for from, to := 0, 0; ; from = to {
		to = min(from+size, len(steps))
		if i := slices.IndexFunc(steps[from:to], func(st any) bool { return stepTool(st) == x86simLaunchTool }); i >= 0 {
			to = from + i + 1
		}
		last := to == len(steps)
		part := maps.Clone(a)
		switch {
		case !last:
			part["after"] = "none"
		case from > 0 && a["after"] == "diff":
			part["after"] = "full" // x86sim's diff would cover this part only
		}
		var sent []batchStep
		var list []any
		for i, st := range steps[from:to] {
			if i > 0 {
				list, sent = append(list, map[string]any{"tool": "wait", "seconds": 0}), append(sent, batchStep{tool: "wait"})
			}
			list, sent = append(list, st), append(sent, batchStep{stepTool(st), from + i + 1})
		}
		part["steps"] = list
		r, err := call(part, steps[from:to])
		if err != nil {
			return nil, err
		}
		var res struct {
			Content []map[string]any `json:"content"`
			IsError bool             `json:"isError"`
		}
		if err := json.Unmarshal(r, &res); err != nil {
			return nil, fmt.Errorf("x86sim batch: %w", err)
		}
		text := ""
		for i, c := range res.Content {
			if t, ok := c["text"].(string); ok && i == 0 {
				text = t
			} else {
				images = append(images, c)
			}
		}
		body, done, bad, ok := ownSteps(text, sent)
		ran, failed = ran+done, failed+bad
		if !ok { // no batch answer: a step x86sim refused before the first ran, or a device that is off
			if ran > 0 {
				body = fmt.Sprintf("%s\nbefore this, %d of %d step(s) ran:\n%s", strings.TrimSuffix(body, "; nothing ran (every step is checked before the first one runs)"),
					ran, len(steps), strings.Join(lines, "\n"))
			}
			return batchAnswer(body, images, true)
		}
		lines = append(lines, body)
		if res.IsError || last {
			stopped := ""
			if ran < len(steps) {
				stopped = ", stopped at the failure"
			}
			return batchAnswer(fmt.Sprintf("batch: %d of %d step(s) ran, %d failed%s (%.1f s)\n%s", ran, len(steps), failed, stopped,
				time.Since(start).Seconds(), strings.Join(lines, "\n")), images, res.IsError)
		}
	}
}

// stepTool is the tool a batch step names (scopeBatch has checked that each step is an object).
func stepTool(step any) string {
	m, _ := step.(map[string]any)
	tool, _ := m["tool"].(string)
	return tool
}

func batchAnswer(text string, more []any, isErr bool) (json.RawMessage, error) {
	return json.Marshal(map[string]any{"content": append([]any{map[string]any{"type": "text", "text": text}}, more...), "isError": isErr})
}

var (
	batchHead   = regexp.MustCompile(`^batch: \d+ of \d+ step\(s\) ran, (\d+) failed[^\n]*\n?`)
	batchStepNo = regexp.MustCompile(`batch step (\d+)`)
)

// ownSteps turns x86sim's answer about the steps sent into one about the caller's: without its first line and our
// waits, and with the caller's step numbers. ok is false when the text is no batch answer.
func ownSteps(text string, sent []batchStep) (body string, ran, failed int, ok bool) {
	head := batchHead.FindStringSubmatch(text)
	if head == nil {
		return batchStepNo.ReplaceAllStringFunc(text, func(s string) string {
			if i, _ := strconv.Atoi(strings.TrimPrefix(s, "batch step ")); i >= 1 && i <= len(sent) && sent[i-1].n > 0 {
				return fmt.Sprintf("batch step %d", sent[i-1].n)
			}
			return s
		}), 0, 0, false
	}
	failed, _ = strconv.Atoi(head[1])
	var out []string
	next := 0
	for _, line := range strings.Split(text[len(head[0]):], "\n") {
		// A step's text may hold several lines (a snapshot): only the line of the step expected next is one.
		if next < len(sent) && strings.HasPrefix(line, fmt.Sprintf("%d. %s (", next+1, sent[next].tool)) {
			st := sent[next]
			next++
			if st.n == 0 {
				continue
			}
			ran++
			line = strconv.Itoa(st.n) + line[strings.Index(line, ". "):]
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n"), ran, failed, true
}
