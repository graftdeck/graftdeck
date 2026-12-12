package session

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
)

type auditErrorBackend struct{ fakeBackend }

func (*auditErrorBackend) Audit(context.Context) ([]backend.AuditEntry, error) {
	return nil, errors.New("audit unavailable")
}

func TestTimelineKeepsSessionEventsWhenBackendAuditIsUnavailable(t *testing.T) {
	m := newTestManager(t, &auditErrorBackend{})
	s := up(t, m)
	f, err := os.OpenFile(filepath.Join(m.Store.Dir(s.ID), "events.jsonl"), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := f.WriteString("truncated record\n")
	if err := errors.Join(writeErr, f.Close()); err != nil {
		t.Fatal(err)
	}
	if err := m.Down(t.Context(), agent, s.ID, "finished"); err != nil {
		t.Fatal(err)
	}
	timeline, err := m.Timeline(t.Context(), s.ID)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, entry := range timeline {
		got = append(got, entry.Event)
	}
	want := []string{"session.created", "device.created", "device.booted", "project.synced", "session.ready", "session.closed"}
	if !slices.Equal(got, want) {
		t.Fatalf("timeline events = %v, want %v", got, want)
	}
}

func TestTimelineKeepsFailedAuditCallsWithinSessionLifetime(t *testing.T) {
	b := &fakeBackend{}
	m := newTestManager(t, b)
	s := up(t, m)
	if err := m.Down(t.Context(), agent, s.ID, "finished"); err != nil {
		t.Fatal(err)
	}
	s, err := m.Store.Get(s.ID)
	if err != nil || s.Closed == nil {
		t.Fatalf("archived session: %+v, %v", s, err)
	}
	b.audit = []backend.AuditEntry{
		{Time: s.Closed.Add(time.Nanosecond), Device: s.Endpoints["device"], Tool: "tap", Who: "late"},
		{Time: s.Created, Device: s.Endpoints["device"], Tool: "snapshot", Who: "CI", OK: new(false), MS: 4, Session: "watch", Scope: "read"},
	}
	timeline, err := m.Timeline(t.Context(), s.ID)
	if err != nil {
		t.Fatal(err)
	}
	var audit []Entry
	for _, e := range timeline {
		if e.Source == "mcp" {
			audit = append(audit, e)
		}
	}
	if len(audit) != 1 {
		t.Fatalf("audit calls in closed session: %+v", audit)
	}
	e := audit[0]
	if e.Event != "mcp.snapshot" || e.Actor != "agent:CI" || e.OK == nil || *e.OK || e.Level != "ERROR" ||
		e.MS != 4 || e.Fields["mcp_session"] != "watch" || e.Fields["scope"] != "read" {
		t.Fatalf("failed audit call lost its context: %+v", e)
	}
}
