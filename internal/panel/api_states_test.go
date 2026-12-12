package panel

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/store"
)

type panelSavedBackend struct {
	*fake
	backend.StateSaver
}

func (panelSavedBackend) Name() string { return "x86sim" }

func TestSavedStateAPIOrgPermissionsAndHousekeeping(t *testing.T) {
	f := fixture(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "x86sim")
	if err := os.WriteFile(bin, []byte(`#!/bin/bash
cd "${0%/*}" || exit 88
case "$1 $2" in
  'saved list')
    if [ ! -f entry ]; then printf '{"saved":[]}'; exit; fi
    name=$(cat entry)
    printf '{"saved":[{"id":"%s","name":"%s","model":"iPhone 17 Pro","runtime":"ios-27.2-24B8117-arm64","size_mb":3100}]}' "$name" "$name" ;;
  'saved save') printf '%s' "$4" > entry ;;
  'saved delete') [ "$(cat entry)" = "$3" ] && rm entry ;;
  'saved restore') [ "$(cat entry)" = "$3" ] && printf '%s' "$4" > restored ;;
  '--phone '*)
    if [ "$3" = pbcopy ] && [ -f restored ] && [ "$(cat restored)" = "$2" ]; then
      [ -z "$4" ] && printf '%s' "$2" > clipboard-cleared
    fi ;;
  *) [ "$1" = --phone ] ;;
esac
`), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Backend.X86Sim.Saved.MetadataDir = filepath.Join(dir, "catalog")
	x := backend.NewX86Sim([]string{bin}, nil, dir, time.Minute)
	x.ConfigurePool(cfg)
	f.Manager.Backends["x86sim"] = panelSavedBackend{fake: &fake{}, StateSaver: x}
	f.Manager.Backends["android"] = &backend.Android{}
	viewer, viewerCookie := f.member(t, identity.Viewer)
	dev, devCookie := f.member(t, identity.Developer)
	_, otherCookie := f.addSavedOrg(t)
	ownerSession := func(org, user string) *store.Session {
		s, err := f.Manager.Up(t.Context(), store.Actor{Kind: "human", Org: org, Owner: "user:" + user}, "x86sim", backend.Target{}, "")
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	source := ownerSession(f.org, dev.ID)
	base := "/api/sessions/" + source.ID + "/state"
	check := func(method, path, cookie, body string, status int) string {
		t.Helper()
		w := f.call(method, path, cookie, body)
		if w.Code != status {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, w.Code, status, w.Body)
		}
		return w.Body.String()
	}
	const body = `{"title":"Ready for onboarding tests"}`
	check("POST", base, viewerCookie, body, http.StatusForbidden)
	check("POST", base, otherCookie, body, http.StatusNotFound)
	check("POST", "/api/sessions/"+ownerSession(f.org, viewer.ID).ID+"/state", devCookie, body, http.StatusForbidden)
	var state backend.SavedState
	if err := json.Unmarshal([]byte(check("POST", base, devCookie, body, http.StatusCreated)), &state); err != nil || state.ID == "" || state.SizeBytes != 3100<<20 {
		t.Fatalf("saved %+v, %v", state, err)
	}
	if list := check("GET", "/api/states", viewerCookie, "", http.StatusOK); !strings.Contains(list, state.Title) || !strings.Contains(list, state.ID) {
		t.Fatalf("viewer did not see saved state: %s", list)
	}
	if list := check("GET", "/api/states", otherCookie, "", http.StatusOK); list != "{\"states\":[]}\n" {
		t.Fatalf("other organization got %s", list)
	}
	statePath := "/api/states/" + state.ID
	open := fmt.Sprintf(`{"state":%q}`, state.ID)
	check("DELETE", statePath, viewerCookie, "", http.StatusForbidden)
	check("DELETE", statePath, otherCookie, "", http.StatusNotFound)
	check("POST", "/api/sessions", viewerCookie, open, http.StatusForbidden)
	check("POST", "/api/sessions", otherCookie, open, http.StatusNotFound)
	check("POST", "/api/sessions", devCookie, fmt.Sprintf(`{"state":%q,"device":"Wrong Phone"}`, state.ID), http.StatusBadRequest)
	check("POST", "/api/sessions", devCookie, fmt.Sprintf(`{"state":%q,"backend":"android"}`, state.ID), http.StatusBadRequest)
	var j job
	if err := json.Unmarshal([]byte(check("POST", "/api/sessions", devCookie, open, http.StatusAccepted)), &j); err != nil {
		t.Fatal(err)
	}
	pending, ok := f.jobs.get(j.ID)
	if !ok {
		t.Fatal("restore job missing")
	}
	select {
	case <-pending.completed:
	case <-time.After(3 * time.Second):
		t.Fatal("restore job timed out")
	}
	got, err := f.Manager.Store.Get(j.Session)
	if err != nil || got.State != store.Ready || got.Device != state.Model || got.Runtime != state.Runtime {
		t.Fatalf("restored session %+v, %v", got, err)
	}
	if restored, err := os.ReadFile(filepath.Join(dir, "restored")); err != nil || string(restored) != got.Endpoints["device"] {
		t.Fatalf("engine restored %q, %v", restored, err)
	}
	if cleared, err := os.ReadFile(filepath.Join(dir, "clipboard-cleared")); err != nil || string(cleared) != got.Endpoints["device"] {
		t.Fatalf("restored device became ready without clearing its clipboard: %q, %v", cleared, err)
	}
	check("DELETE", statePath, devCookie, "", http.StatusOK)
	entries, err := f.Audit.Query(f.org, 10)
	if err != nil || len(entries) != 2 || entries[0].Action != "state.delete" || entries[1].Action != "state.save" || entries[0].Target != state.ID || entries[1].Target != state.ID {
		t.Fatalf("audit %+v, %v", entries, err)
	}

	deleted, err := f.Identity.CreateOrg("Retired", f.owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := x.SaveState(t.Context(), backend.Device{ID: "retired"}, deleted.ID, "Old state", "Owner"); err != nil {
		t.Fatal(err)
	}
	if err := f.Identity.DeleteOrg(deleted.ID); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := f.pruneSavedStates(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "entry")); !os.IsNotExist(err) {
		t.Fatalf("deleted org's engine copy remains: %v", err)
	}
}

func (f *panelFixture) addSavedOrg(t *testing.T) (string, string) {
	t.Helper()
	u, err := f.Identity.CreateUser("another@example.org", "Another", "example password")
	if err != nil {
		t.Fatal(err)
	}
	o, err := f.Identity.CreateOrg("Another", u.ID)
	if err != nil {
		t.Fatal(err)
	}
	cookie, err := f.Identity.StartSession(u.ID, o.ID, "", "")
	if err != nil {
		t.Fatal(err)
	}
	return o.ID, cookie
}
