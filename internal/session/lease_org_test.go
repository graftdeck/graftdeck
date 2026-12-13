package session

import (
	"context"
	"testing"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/store"
)

// orgBackend records the organization a device is created for.
type orgBackend struct {
	fakeBackend
	org string
}

func (b *orgBackend) Create(ctx context.Context, id string, t backend.Target) (backend.Device, error) {
	b.org = backend.LeaseOrganization(ctx)
	return b.fakeBackend.Create(ctx, id, t)
}

// A physical phone belongs to one organization: the engine learns the session's organization when it creates the
// session's device.
func TestStartGivesTheBackendTheSessionsOrganization(t *testing.T) {
	b := &orgBackend{}
	m := newTestManager(t, b)
	actor := store.Actor{Kind: "agent", Name: "t", Org: "o_a1b2c3", Owner: "token:t1"}
	if _, err := m.Up(context.Background(), actor, "", backend.Target{}, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if b.org != "o_a1b2c3" {
		t.Fatalf("Create saw organization %q", b.org)
	}
}
