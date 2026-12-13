package mcp

import (
	"context"
	"errors"
	"fmt"

	"github.com/graftdeck/graftdeck/internal/store"
	"github.com/graftdeck/graftdeck/internal/vault"
)

// maxTargetBytes bounds device_type_secret's target (an element ref such as @e3, or an x86sim target text).
const maxTargetBytes = 512

// registerSecrets adds the tools that use the organization's secrets vault (internal/vault): typing a secret into a
// device without the agent ever holding it, and listing the names there are. Values never come back.
func registerSecrets(s *Server, d Deps) {
	if d.Secrets == nil || d.Manager == nil {
		return
	}
	m, v := d.Manager, d.Secrets
	s.Add(Tool{Name: "secrets_list", ReadOnly: true, Description: "Names of your organization's stored secrets (passwords, API keys) that device_type_secret can type. Values are never shown.",
		Schema: Object(map[string]any{}),
		Run: func(_ context.Context, c Caller, _ map[string]any) ([]Content, error) {
			names, err := v.Names(c.sessionOrg(c.P.Org))
			if err != nil {
				return nil, err
			}
			out := []string{}
			for _, n := range names {
				out = append(out, n.Name)
			}
			return []Content{JSON(map[string]any{"secrets": out})}, nil
		}})
	s.Add(Tool{Name: "device_type_secret", Description: "Type one of your organization's stored secrets (secrets_list names them; an admin stores them in the panel) into a password field of the session's device: the focused field, or target (an element ref such as @e3 from device_snapshot, id:<identifier> or the field's label; it is tapped first). Graftdeck reads the screen first and refuses any field the engine does not report as a password field (iOS securefield, Android password), so the value never shows in a snapshot. You never see the value: the answer and the session's timeline say only \"typed secret NAME\". Android types printable ASCII only.",
		Schema: Object(map[string]any{"session": sessionArg(), "name": P("string", "the secret's name"),
			"target": P("string", "optional: the password field to type into: a ref from device_snapshot, id:<identifier> or its label")}, "session", "name"),
		Run: func(ctx context.Context, c Caller, a map[string]any) ([]Content, error) {
			id, err := Need(a, "session")
			if err != nil {
				return nil, err
			}
			name, err := Need(a, "name")
			if err != nil {
				return nil, err
			}
			if err := vault.ValidName(name); err != nil {
				return nil, err
			}
			target := Str(a, "target")
			if len(target) > maxTargetBytes {
				return nil, fmt.Errorf("target: at most %d bytes", maxTargetBytes)
			}
			x, err := m.Store.Get(id)
			if err != nil || !c.Sees(x.Org, x.Owner) {
				return nil, fmt.Errorf("no session %q", id)
			}
			if !c.Drives(x.Org, x.Owner) {
				return nil, fmt.Errorf("session %s is not yours to drive (opened by %s:%s)", id, x.Actor.Kind, x.Actor.Name)
			}
			// the session's organization's secret: a caller from another organization never drives this session
			value, err := v.Value(c.sessionOrg(x.Org), name)
			if errors.Is(err, vault.ErrNotFound) {
				return nil, fmt.Errorf("no secret %q in this organization (secrets_list names them)", name)
			}
			if err != nil {
				return nil, err
			}
			actor := store.Actor{Kind: "agent", Name: c.Name(), Org: c.sessionOrg(c.P.Org), Owner: c.P.Subject()}
			if err := m.TypeSecret(ctx, actor, id, name, value, target); err != nil {
				return nil, err
			}
			return []Content{Text("typed secret " + name)}, nil
		}})
}
