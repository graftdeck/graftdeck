package backend

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"graftdeck/internal/config"
)

func fakeSavedX86Sim(t *testing.T, dir string, cfg config.Config) *X86Sim {
	t.Helper()
	name := filepath.Join(dir, "saved-cli")
	writePoolFile(t, name, `#!/bin/bash
cd "${0%/*}" || exit 88
{ printf '%s' "$1"; for arg in "${@:2}"; do printf '|%s' "$arg"; done; printf '\n'; } >> saved-calls
case "$1 $2" in
  'saved list')
    [ "$#" = 4 ] && [ "$3" = --sizes ] && [ "$4" = --json ] || exit 89
    printf '{"schema":1,"future":true,"saved":['
    sep=''
    for file in entry-*; do
      [ -f "$file" ] || continue
      nm="${file#entry-}"
      printf '%s{"id":"%s","name":"%s","model":"iPhone 17 Pro","runtime":"ios-27.2-24B8117-arm64","size_mb":%s,"future":[]}' "$sep" "$nm" "$nm" "$(cat "$file")"
      sep=','
    done
    printf ']}\n' ;;
  'saved save')
    [ "$#" = 4 ] && [ -f "off-$3" ] && [ ! -f "entry-$4" ] && [ "${#4}" = 24 ] || exit 89
    if [ -f slow ]; then exec sleep 5; fi
    cat size > "entry-$4"
    cp "data-$3" "state-$4" ;;
  'saved restore')
    [ "$#" = 4 ] && [ -f "entry-$3" ] && [ ! -f "data-$4" ] && [ "${#4}" = 24 ] || exit 89
    cp "state-$3" "data-$4" ;;
  'saved delete')
    [ "$#" = 3 ] && [ -f "entry-$3" ] || exit 2
    rm -f "entry-$3" "state-$3" ;;
  'pool release')
    rm -f "data-$3" "off-$3"
    exec ./x86sim "$@" ;;
  *)
    if [ "$1" != --phone ]; then exec ./x86sim "$@"; fi
    case "$3" in
      pbcopy) [ "$#" = 4 ] && [ -z "$4" ] && [ ! -e "off-$2" ] ;;
      stop) touch "off-$2" ;;
      start) [ "$4" = --wait ] && rm -f "off-$2" ;;
      wait) [ ! -e "off-$2" ] && [ "$4" = home ] ;;
      *) exit 89 ;;
    esac ;;
esac
`, 0o700)
	writePoolFile(t, filepath.Join(dir, "size"), "1200", 0o600)
	for _, phone := range []string{"lab", "gdprobe-1"} {
		writePoolFile(t, filepath.Join(dir, "data-"+phone), "onboarding-done", 0o600)
	}
	cfg.Backend.X86Sim.Saved.MetadataDir = filepath.Join(dir, "catalog")
	x := NewX86Sim([]string{name}, []string{"bash", "-c"}, dir, time.Minute)
	x.ConfigurePool(cfg)
	return x
}

func savedCalls(t *testing.T, dir string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "saved-calls"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func TestX86SimSavedCopyIsIndependentOfPoolRelease(t *testing.T) {
	f := fakeX86SimPool(t)
	x := fakeSavedX86Sim(t, f.dir, f.cfg)
	f.markOwned(t)
	f.write(t, "status", leasedProbePool("source-session"))
	ctx := WithLeaseSession(t.Context(), "source-session")
	source := Device{ID: "gdprobe-1"}
	const title = "Signed in $(touch oops)"
	state, err := x.SaveState(ctx, source, "team-a", title, "Ada")
	if err != nil || state.Model != "iPhone 17 Pro" || state.Runtime != "24B8117" || state.IOSVersion != "27.2" || state.SizeBytes != 1200<<20 || state.Title != title || state.SavedBy != "Ada" || state.SavedAt.IsZero() {
		t.Fatalf("save got %+v, %v", state, err)
	}
	name := savedName("team-a", state.ID)
	if len(name) != 24 || !savedNamePattern.MatchString(name) {
		t.Fatalf("engine name %q", name)
	}
	if err := x.Release(ctx, source); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(f.dir, "data-"+source.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pool source still has its old data: %v", err)
	}
	if _, err := x.RestoreState(t.Context(), "team-b", state.ID, "other-session", Target{}); !errors.Is(err, ErrSavedStateNotFound) {
		t.Fatalf("cross-org restore: %v", err)
	}
	if err := x.DeleteState(t.Context(), "team-b", state.ID); !errors.Is(err, ErrSavedStateNotFound) {
		t.Fatalf("cross-org delete: %v", err)
	}
	if got, err := x.ListSavedStates("team-b"); err != nil || len(got) != 0 {
		t.Fatalf("cross-org list: %+v, %v", got, err)
	}
	for _, target := range []Target{{Device: "iPhone 17"}, {Runtime: "24B91016s"}} {
		if _, err := x.RestoreState(t.Context(), "team-a", state.ID, "mismatch-session", target); err == nil {
			t.Fatalf("accepted mismatched target %+v", target)
		}
	}
	if _, err := x.FindSavedState("team-a", "../"+state.ID, Target{}); !errors.Is(err, ErrSavedStateNotFound) {
		t.Fatalf("accepted a path as an id: %v", err)
	}
	reloaded := fakeSavedX86Sim(t, f.dir, f.cfg)
	got, err := reloaded.ListSavedStates("team-a")
	if err != nil || len(got) != 1 || got[0].ID != state.ID {
		t.Fatalf("reloaded catalog: %+v, %v", got, err)
	}
	device, err := reloaded.RestoreState(t.Context(), "team-a", state.ID, "restored-session", Target{Device: state.Model, Runtime: "27.2"})
	if err != nil || device.ID == source.ID || reloaded.ReusesDeviceName(device.ID) {
		t.Fatalf("restored %+v, %v", device, err)
	}
	if err := x.DeleteState(t.Context(), "team-a", state.ID); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(f.dir, "data-"+device.ID)); string(data) != "onboarding-done" || err != nil {
		t.Fatalf("restored data: %q, %v", data, err)
	}
	calls := savedCalls(t, f.dir)
	var relevant []string
	for _, call := range calls {
		if strings.HasPrefix(call, "saved|") || strings.HasPrefix(call, "--phone|") || strings.HasPrefix(call, "pool|release") {
			relevant = append(relevant, call)
		}
	}
	want := []string{
		"saved|list|--sizes|--json", "--phone|gdprobe-1|pbcopy|", "--phone|gdprobe-1|stop",
		"saved|save|gdprobe-1|" + name, "saved|list|--sizes|--json", "--phone|gdprobe-1|start|--wait|60",
		"--phone|gdprobe-1|wait|home|60", "pool|release|gdprobe-1|--pool|gdprobe|--reset|erase",
		"saved|restore|" + name + "|" + device.ID, "saved|delete|" + name,
	}
	if !slices.Equal(relevant, want) {
		t.Fatalf("engine calls:\n%q\nwant:\n%q", relevant, want)
	}
}

func TestX86SimSavedQuotasAndPrune(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Backend.X86Sim.Saved.MaxPerOrg = 1
	cfg.Backend.X86Sim.Saved.MaxTotalGB = 2
	x := fakeSavedX86Sim(t, dir, cfg)
	keep, err := x.SaveState(t.Context(), Device{ID: "lab"}, "keep", "First", "Ada")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := x.SaveState(t.Context(), Device{ID: "lab"}, "keep", "Second", "Ada"); !errors.Is(err, ErrSavedStateLimit) || !strings.Contains(err.Error(), "max_per_org") {
		t.Fatalf("org quota: %v", err)
	}
	if _, err := x.SaveState(t.Context(), Device{ID: "lab"}, "remove", "Too big", "Bea"); !errors.Is(err, ErrSavedStateLimit) || !strings.Contains(err.Error(), "max_total_gb") {
		t.Fatalf("byte quota: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "off-lab")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a rejected copy left the device stopped: %v", err)
	}
	entries, err := x.engineSavedStates(t.Context(), x.pool.Saved)
	if err != nil || len(entries) != 1 {
		t.Fatalf("oversized copy was left on disk: %+v, %v", entries, err)
	}
	writePoolFile(t, filepath.Join(dir, "size"), "200", 0o600)
	remove, err := x.SaveState(t.Context(), Device{ID: "lab"}, "remove", "Fits", "Bea")
	if err != nil {
		t.Fatal(err)
	}
	if err := x.PruneSavedStates(t.Context(), func(org string) (bool, error) { return org == "keep", nil }); err != nil {
		t.Fatal(err)
	}
	entries, err = x.engineSavedStates(t.Context(), x.pool.Saved)
	if err != nil || len(entries) != 1 || entries[savedName("keep", keep.ID)].Name == "" {
		t.Fatalf("prune left wrong engine states: %+v, %v", entries, err)
	}
	if _, err := x.FindSavedState("remove", remove.ID, Target{}); !errors.Is(err, ErrSavedStateNotFound) {
		t.Fatalf("deleted organization's record still exists: %v", err)
	}
}

func TestX86SimSavedDeadlineRestartsSource(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Backend.X86Sim.Saved.CopyTimeout = "100ms"
	x := fakeSavedX86Sim(t, dir, cfg)
	writePoolFile(t, filepath.Join(dir, "slow"), "", 0o600)
	if _, err := x.SaveState(t.Context(), Device{ID: "lab"}, "team", "Slow", "Ada"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("copy deadline: %v", err)
	}
	calls := savedCalls(t, dir)
	if !slices.Equal(calls[len(calls)-2:], []string{"--phone|lab|start|--wait|60", "--phone|lab|wait|home|60"}) {
		t.Fatalf("restart missing: %q", calls)
	}
	if rows, err := x.ListSavedStates("team"); err != nil || len(rows) != 0 {
		t.Fatalf("incomplete save exposed: %+v, %v", rows, err)
	}
}

func TestParseSavedListIgnoresUnknownFieldsAndUnmanagedStates(t *testing.T) {
	name := "gd-abcdefghij-klmnopqrst"
	row := fmt.Sprintf(`{"name":%q,"id":%q,"model":"iPhone 17 Pro","runtime":"ios-27.2-24B8117-arm64","size_mb":4097,"extra":{"nested":true}}`, name, name)
	rows, err := parseSavedList(`{"schema":1,"new_field":"ok","saved":[{"name":"manual","id":"manual"},` + row + `]}`)
	if err != nil || len(rows) != 1 || rows[name].Model != "iPhone 17 Pro" {
		t.Fatalf("parsed %+v, %v", rows, err)
	}
	if size, err := rows[name].size(); err != nil || size != 4097<<20 {
		t.Fatalf("size %d, %v", size, err)
	}
	for _, invalid := range []string{`{"saved":null}`, `{"unexpected":[]}`, `{"saved":[` + row + "," + row + `]}`} {
		if _, err := parseSavedList(invalid); err == nil {
			t.Fatalf("accepted invalid inventory %s", invalid)
		}
	}
}

func TestNativeSavedToolCannotBypassOrganizationCatalog(t *testing.T) {
	cfg, err := config.Parse([]byte(`{"backend":{"x86sim":{"deny_tools":["manual"]}}}`))
	if err != nil {
		t.Fatal(err)
	}
	tools, err := deviceToolsFrom([]byte(`{"tools":[
		{"name":"tap","inputSchema":{"properties":{"phone":{"type":"string"}}}},
		{"name":"sim_saved","inputSchema":{"properties":{"phone":{"type":"string"}}}}
	]}`), cfg.Backend.X86Sim.DenyTools)
	if err != nil || len(tools) != 1 || tools[0].Name != "tap" {
		t.Fatalf("engine-wide saved tool was advertised: %+v, %v", tools, err)
	}
	x := &X86Sim{DenyTools: cfg.Backend.X86Sim.DenyTools}
	if _, err := x.scopeBatch([]any{map[string]any{"tool": "sim_saved"}}, map[string]bool{"sim_saved": true}); err == nil {
		t.Fatal("engine-wide saved tool was allowed in a batch")
	}
}
