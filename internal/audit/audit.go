// Package audit records who changed what in a Graftdeck installation: sign-ins, members, roles, invitations, tokens,
// organizations, settings and sessions opened or closed. One JSON line per entry in <home>/audit.jsonl (0600); the
// file is renamed to audit.jsonl.1 past 10 MB. Entries never hold secrets.
package audit

import (
	"bufio"
	"encoding/json"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

type Entry struct {
	Time   time.Time         `json:"ts"`
	Org    string            `json:"org,omitempty"`
	Actor  string            `json:"actor"`      // user:<id>, token:<id>, local, or anonymous
	Name   string            `json:"actor_name"` // how the actor was shown at the time
	Action string            `json:"action"`     // e.g. login, login.failed, member.role, invite.create
	Target string            `json:"target,omitempty"`
	Detail map[string]string `json:"detail,omitempty"`
	IP     string            `json:"ip,omitempty"`
}

type Log struct {
	Path    string
	MaxSize int64 // bytes before rotation (0 = 10 MB)
	mu      sync.Mutex
}

// MaxText is the longest value an entry keeps (longer ones are cut and marked); maxLine the longest line Query reads.
const (
	MaxText = 300
	maxLine = 1 << 20
)

func capText(s string) string {
	if len(s) <= MaxText {
		return s
	}
	return strings.ToValidUTF8(s[:MaxText], "") + "…"
}

func (l *Log) Add(e Entry) error {
	if l == nil || l.Path == "" {
		return nil
	}
	if e.Time.IsZero() {
		e.Time = time.Now().UTC()
	}
	// values can come from a visitor (the e-mail of a failed sign-in): kept short, so nobody can rotate the history
	// away with a few large requests
	e.Target, e.Name = capText(e.Target), capText(e.Name)
	for k, v := range e.Detail {
		e.Detail[k] = capText(v)
	}
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	max := l.MaxSize
	if max <= 0 {
		max = 10 << 20
	}
	if fi, err := os.Stat(l.Path); err == nil && fi.Size() > max {
		_ = os.Rename(l.Path, l.Path+".1")
	}
	f, err := os.OpenFile(l.Path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(b, '\n'))
	return err
}

// Query returns the newest entries first (at most limit), of one organization ("" = every entry).
func (l *Log) Query(org string, limit int) ([]Entry, error) {
	if limit <= 0 || limit > 5000 {
		limit = 500
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []Entry
	for _, p := range []string{l.Path + ".1", l.Path} {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		rd := bufio.NewReader(f)
		for {
			line, err := rd.ReadBytes('\n') // a line of any length: one too long to use is skipped, the rest still read
			if len(line) > 0 && len(line) <= maxLine {
				var e Entry
				if json.Unmarshal(line, &e) == nil && (org == "" || e.Org == org) {
					out = append(out, e)
				}
			}
			if err != nil {
				break
			}
		}
		f.Close()
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Time.After(out[j].Time) })
	if len(out) > limit {
		out = out[:limit]
	}
	if out == nil {
		out = []Entry{}
	}
	return out, nil
}
