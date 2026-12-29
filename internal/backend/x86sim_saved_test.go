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

	"github.com/graftdeck/graftdeck/internal/config"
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

func TestX86SimSaveRefusesAPooledDevice(t *testing.T) {
	// x86sim saves only an off device, and a stopped pool member is reset by x86sim's pool: on the Windows test PC
	// (12 Dec 2026) the member's folder disappeared mid-save and the pool was left broken. A pooled device is refused
	// before anything is stopped.
	f := fakeX86SimPool(t)
	x := fakeSavedX86Sim(t, f.dir, f.cfg)
	f.markOwned(t)
	f.write(t, "status", leasedProbePool("source-session"))
	ctx := WithLeaseSession(t.Context(), "source-session")
	source := Device{ID: "gdprobe-1"}
	before, _ := os.ReadDir(f.dir)
	if _, err := x.SaveState(ctx, source, "team-a", "Signed in", "Ada"); !errors.Is(err, ErrSaveFromPool) {
		t.Fatalf("saving a pooled device: %v, want ErrSaveFromPool", err)
	}
	after, _ := os.ReadDir(f.dir)
	if len(after) != len(before) {
		t.Fatalf("a refused save changed the engine's files: %d entries before, %d after", len(before), len(after))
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

// x86sim's flow tools run a shell command on the host (flow_shrink's check) and restore engine-wide states: they stay
// out of the offered tools, and so out of a batch, even when deny_tools replaces the defaults.
func TestFlowToolsAreNeverOffered(t *testing.T) {
	var names []string
	for _, n := range append([]string{"wait"}, x86simFlowTools...) {
		names = append(names, fmt.Sprintf(`{"name":%q,"inputSchema":{"properties":{"phone":{"type":"string"}}}}`, n))
	}
	tools, err := deviceToolsFrom([]byte(`{"tools":[`+strings.Join(names, ",")+`]}`), []string{"something_else"})
	if err != nil || len(tools) != 1 || tools[0].Name != "wait" {
		t.Fatalf("offered %+v, %v", tools, err)
	}
	x := &X86Sim{}
	if _, err := x.scopeBatch([]any{map[string]any{"tool": "flow_shrink", "check": "id"}}, map[string]bool{"wait": true}); err == nil {
		t.Fatal("a flow tool was allowed in a batch")
	}
	if _, err := x.scopeBatch([]any{map[string]any{"tool": "wait", "ms": 200}}, map[string]bool{"wait": true}); err != nil {
		t.Fatalf("wait in a batch: %v", err)
	}
}

// A failed save says why, in x86sim's own words: on the Windows test PC a save read only "exit status 1".
func TestX86SimSavedCommandCarriesTheEnginesReason(t *testing.T) {
	f := fakeX86SimPool(t)
	bin := filepath.Join(t.TempDir(), "x86sim")
	writePoolFile(t, bin, "#!/bin/sh\necho 'svtest is running: stop it first (x86sim stop svtest)' >&2\nexit 1\n", 0o700)
	f.Command = []string{bin}
	_, err := f.savedCommand(t.Context(), 5*time.Second, "saved", "save", "svtest", "gdtest")
	if err == nil || !strings.Contains(err.Error(), "is running: stop it first") {
		t.Fatalf("save error without x86sim's reason: %v", err)
	}
}
