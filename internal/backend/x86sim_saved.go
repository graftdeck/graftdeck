package backend

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/graftdeck/graftdeck/internal/logx"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/store"
)

var (
	_ StateSaver = (*X86Sim)(nil)

	ErrSavedStateNotFound = errors.New("no such saved state")
	ErrSavedStateLimit    = errors.New("saved state limit reached")
	ErrSavedStateBusy     = errors.New("another saved state operation is in progress")
	ErrSavedStateTitle    = errors.New("invalid saved state title")
)

var (
	savedIDPattern   = regexp.MustCompile("^[a-z2-7]{10}$")
	savedNamePattern = regexp.MustCompile("^gd-[a-z2-7]{10}-[a-z2-7]{10}$")
	savedRuntimeDir  = regexp.MustCompile(`^(?:ios|tvos|watchos|xros)-([0-9]+\.[0-9]+(?:\.[0-9]+)?)(?:-([A-Za-z0-9]+)-arm64)?$`)
	savedVersion     = regexp.MustCompile("^[0-9]+[.][0-9]+(?:[.][0-9]+)?$")
	savedBuild       = regexp.MustCompile("^[0-9]+[A-Z][A-Za-z0-9]+$")
	savedPhone       = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_-]*$")
)

type savedRecord struct {
	SavedState
	Org        string `json:"org"`
	RuntimeDir string `json:"runtime_dir,omitempty"`
	Ready      bool   `json:"ready"`
}

func savedPrefix(org string) string {
	sum := sha256.Sum256([]byte(org))
	return "gd-" + strings.ToLower(base32.StdEncoding.EncodeToString(sum[:])[:10]) + "-"
}

// x86sim 0.13.0 truncates saved names and restored device folder slugs to
// 24 characters (devlife::slug). Keep the organization prefix and full ID.
func savedName(org, id string) string { return savedPrefix(org) + id }

func (x *X86Sim) savedSettings() (config.X86SimSaved, error) {
	if x.pool == nil || x.pool.Saved.MetadataDir == "" {
		return config.X86SimSaved{}, ErrUnsupported{x.Name(), "use saved device states", "saved state storage is not configured"}
	}
	return x.pool.Saved, nil
}

func (x *X86Sim) savedCommand(ctx context.Context, limit time.Duration, args ...string) (string, error) {
	if len(x.Command) == 0 {
		return "", errors.New("missing x86sim command")
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	argv := append(slices.Clone(x.Command), args...)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	// The copy subprocess inherits the command's group on a local engine.
	configurePoolLogCancel(cmd)
	cmd.WaitDelay = min(x.pool.quick, limit)
	out := poolOutput{limit: x.pool.OutputBytes}
	cmd.Stdout = &out
	// x86sim says why a save or restore failed on stderr ("… is running: stop it first", "copying … failed"); without
	// it a failed save on the Windows test PC (12 Dec 2026) read only "exit status 1"
	diag := &logx.Tail{Limit: 600}
	cmd.Stderr = diag
	err := cmd.Run()
	op := strings.Join(args[:2], " ")
	if args[0] == "--phone" {
		op = args[2]
	}
	if ctx.Err() != nil {
		return "", fmt.Errorf("x86sim %s: %w", op, ctx.Err())
	}
	if err != nil {
		if why := strings.TrimSpace(diag.String()); why != "" {
			return "", fmt.Errorf("x86sim %s: %w: %s", op, err, why)
		}
		return "", fmt.Errorf("x86sim %s: %w", op, err)
	}
	if out.truncated {
		return "", fmt.Errorf("x86sim %s exceeded the configured output limit", op)
	}
	return out.buf.String(), nil
}

type x86simSavedEntry struct {
	Name    string `json:"name"`
	ID      string `json:"id"`
	Model   string `json:"model"`
	Runtime string `json:"runtime"`
	SizeMB  int64  `json:"size_mb"`
}

func (e x86simSavedEntry) size() (int64, error) {
	// x86sim uses GNU du -sm --apparent-size, so the unit is MiB.
	if e.SizeMB <= 0 || e.SizeMB > math.MaxInt64/(1<<20) {
		return 0, errors.New("x86sim did not report a valid saved state size")
	}
	return e.SizeMB << 20, nil
}

func parseSavedList(output string) (map[string]x86simSavedEntry, error) {
	var list struct {
		Saved []x86simSavedEntry `json:"saved"`
	}
	if json.Unmarshal([]byte(output), &list) != nil || list.Saved == nil {
		return nil, errors.New("x86sim returned an invalid saved state list")
	}
	out := make(map[string]x86simSavedEntry)
	for _, row := range list.Saved {
		if !savedNamePattern.MatchString(row.Name) {
			continue // x86sim also lists states made outside Graftdeck.
		}
		if _, exists := out[row.Name]; exists || row.Name != row.ID {
			return nil, errors.New("x86sim returned an invalid saved state identifier")
		}
		out[row.Name] = row
	}
	return out, nil
}

func (x *X86Sim) engineSavedStates(ctx context.Context, cfg config.X86SimSaved) (map[string]x86simSavedEntry, error) {
	out, err := x.savedCommand(ctx, config.Dur(cfg.CommandTimeout), "saved", "list", "--sizes", "--json")
	if err != nil {
		return nil, fmt.Errorf("%w (check x86sim support for saved list --sizes --json)", err)
	}
	return parseSavedList(out)
}

func savedQuota(states map[string]x86simSavedEntry, cfg config.X86SimSaved, org string, saving bool) error {
	remaining, count := cfg.MaxTotalGB*1_000_000_000, 0
	prefix := savedPrefix(org)
	for name, row := range states {
		size, err := row.size()
		if err != nil {
			return err
		}
		if size > remaining || saving && size == remaining {
			return fmt.Errorf("%w: x86sim saved states use the configured total of %d GB (max_total_gb); delete a saved state", ErrSavedStateLimit, cfg.MaxTotalGB)
		}
		remaining -= size
		if strings.HasPrefix(name, prefix) {
			count++
		}
	}
	if saving && count >= cfg.MaxPerOrg || count > cfg.MaxPerOrg {
		return fmt.Errorf("%w: this organization may keep %d states (max_per_org); delete a saved state", ErrSavedStateLimit, cfg.MaxPerOrg)
	}
	return nil
}

func (x *X86Sim) lockSaved(ctx context.Context, cfg config.X86SimSaved, wait bool) (func(), error) {
	if err := os.MkdirAll(cfg.MetadataDir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(cfg.MetadataDir, ".lock")
	if wait {
		ctx, cancel := context.WithTimeout(ctx, config.Dur(cfg.CopyTimeout))
		defer cancel()
		unlock, err := x.waitPoolLock(ctx, path)
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, ErrSavedStateBusy
		}
		return unlock, err
	}
	unlock, busy, err := store.TryLockFile(path)
	if busy {
		return nil, ErrSavedStateBusy
	}
	return unlock, err
}

func readSavedRecord(dir, name string) (savedRecord, error) {
	var rec savedRecord
	b, err := os.ReadFile(filepath.Join(dir, name+".json"))
	if err != nil {
		return rec, err
	}
	if json.Unmarshal(b, &rec) != nil || rec.Org == "" || !savedIDPattern.MatchString(rec.ID) || name != savedName(rec.Org, rec.ID) {
		return savedRecord{}, errors.New("invalid saved state metadata")
	}
	return rec, nil
}

func writeSavedRecord(dir, name string, rec savedRecord) error {
	f, err := os.CreateTemp(dir, ".saved-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(rec)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, name+".json"))
}

func savedRecords(dir, prefix string) (map[string]savedRecord, error) {
	out := map[string]savedRecord{}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	for _, file := range entries {
		name, ok := strings.CutSuffix(file.Name(), ".json")
		if !ok || !strings.HasPrefix(name, prefix) || !file.Type().IsRegular() || !savedNamePattern.MatchString(name) {
			continue
		}
		rec, err := readSavedRecord(dir, name)
		if errors.Is(err, os.ErrNotExist) {
			continue // A concurrent delete removed the record from the catalog.
		}
		if err != nil {
			return nil, err
		}
		out[name] = rec
	}
	return out, nil
}

func (x *X86Sim) ListSavedStates(org string) ([]SavedState, error) {
	cfg, err := x.savedSettings()
	if err != nil {
		return nil, err
	}
	out := []SavedState{}
	if org == "" {
		return out, nil
	}
	records, err := savedRecords(cfg.MetadataDir, savedPrefix(org))
	if err != nil {
		return nil, err
	}
	for _, rec := range records {
		if rec.Ready && rec.Org == org {
			out = append(out, rec.SavedState)
		}
	}
	slices.SortFunc(out, func(a, b SavedState) int { return b.SavedAt.Compare(a.SavedAt) })
	return out, nil
}

func findSavedRecord(cfg config.X86SimSaved, org, id string, target Target) (savedRecord, error) {
	if org == "" || !savedIDPattern.MatchString(id) {
		return savedRecord{}, ErrSavedStateNotFound
	}
	rec, err := readSavedRecord(cfg.MetadataDir, savedName(org, id))
	if errors.Is(err, os.ErrNotExist) || err == nil && (!rec.Ready || rec.Org != org) {
		return savedRecord{}, ErrSavedStateNotFound
	}
	if err != nil {
		return savedRecord{}, err
	}
	if target.Device != "" && target.Device != rec.Model {
		return savedRecord{}, fmt.Errorf("saved state uses device model %q, requested %q", rec.Model, target.Device)
	}
	if rt := target.Runtime; rt != "" && rt != rec.Runtime && rt != rec.RuntimeDir && rt != rec.IOSVersion {
		return savedRecord{}, fmt.Errorf("saved state uses runtime %q, requested %q", rec.Runtime, rt)
	}
	return rec, nil
}

func (x *X86Sim) FindSavedState(org, id string, target Target) (SavedState, error) {
	cfg, err := x.savedSettings()
	if err != nil {
		return SavedState{}, err
	}
	rec, err := findSavedRecord(cfg, org, id, target)
	return rec.SavedState, err
}

func (x *X86Sim) RestoreState(ctx context.Context, org, id, sessionID string, target Target) (Device, error) {
	cfg, err := x.savedSettings()
	if err != nil {
		return Device{}, err
	}
	if !store.ValidID(sessionID) {
		return Device{}, errors.New("invalid session id for restore")
	}
	unlock, err := x.lockSaved(ctx, cfg, true)
	if err != nil {
		return Device{}, err
	}
	defer unlock()
	rec, err := findSavedRecord(cfg, org, id, target)
	if err != nil {
		return Device{}, err
	}
	sum := sha256.Sum256([]byte(sessionID))
	name := fmt.Sprintf("sr%x", sum[:11])
	// The session owns this unique device name even if the copy failed partway.
	d := Device{ID: name, Name: name, Runtime: rec.Runtime, State: "off"}
	_, err = x.savedCommand(ctx, config.Dur(cfg.CopyTimeout), "saved", "restore", savedName(org, id), name)
	return d, err
}

// ClearRestoredClipboard runs after boot and before the session is usable. A
// source viewer may have pasted again between clearing its clipboard and stopping it.
func (x *X86Sim) ClearRestoredClipboard(ctx context.Context, d Device) error {
	cfg, err := x.savedSettings()
	if err != nil {
		return err
	}
	if !savedPhone.MatchString(d.ID) || x.ReusesDeviceName(d.ID) {
		return errors.New("invalid restored x86sim device name")
	}
	_, err = x.savedCommand(ctx, config.Dur(cfg.CommandTimeout), "--phone", d.ID, "pbcopy", "")
	return err
}

func (x *X86Sim) SaveState(ctx context.Context, d Device, org, title, savedBy string) (state SavedState, err error) {
	cfg, err := x.savedSettings()
	if err != nil {
		return state, err
	}
	title = strings.TrimSpace(title)
	if org == "" {
		return state, errors.New("select an organization before saving a device")
	}
	if title == "" || len(title) > cfg.MaxTitleBytes || !utf8.ValidString(title) || strings.ContainsFunc(title, unicode.IsControl) {
		return state, fmt.Errorf("%w: enter 1 to %d bytes without control characters", ErrSavedStateTitle, cfg.MaxTitleBytes)
	}
	if !savedPhone.MatchString(d.ID) {
		return state, errors.New("invalid x86sim device name for save")
	}
	// x86sim saves a device only while it is off, and stopping a leased pool member makes x86sim's pool reset it: on
	// the Windows test PC (12 Dec 2026) the member's folder was gone mid-save ("no device", exit 2 on restart) and the
	// pool was left broken. A state is prepared on a device of its own.
	if _, pooled := x.pooledPhone(d.ID); pooled {
		return state, ErrSaveFromPool
	}

	unlock, err := x.lockSaved(ctx, cfg, false)
	if err != nil {
		return state, err
	}
	restart := false
	leaseCtx := ctx
	var done func()
	defer func() {
		unlock()
		if done != nil {
			defer done()
		}
		if !restart {
			return
		}
		// A request can end during a copy. Bring its device back while we still
		// own it, even when the caller can no longer receive the result.
		reboot, cancel := context.WithTimeout(context.WithoutCancel(leaseCtx), x.BootWait)
		defer cancel()
		if deadline, pooled := leaseCtx.Value(poolDeadlineKey{}).(time.Time); pooled {
			var stop context.CancelFunc
			reboot, stop = context.WithDeadline(reboot, deadline)
			defer stop()
		}
		seconds := strconv.FormatInt(max(1, int64(x.BootWait/time.Second)), 10)
		if _, bootErr := x.savedCommand(reboot, x.BootWait, "--phone", d.ID, "start", "--wait", seconds); bootErr != nil {
			err = errors.Join(err, fmt.Errorf("source device failed to restart: %w", bootErr))
		} else if _, bootErr := x.savedCommand(reboot, x.BootWait, "--phone", d.ID, "wait", "home", seconds); bootErr != nil {
			err = errors.Join(err, fmt.Errorf("source device did not reach home: %w", bootErr))
		}
	}()

	states, err := x.engineSavedStates(ctx, cfg)
	if err != nil {
		return state, err
	}
	if err := savedQuota(states, cfg, org, true); err != nil {
		return state, err
	}
	id := strings.ToLower(rand.Text()[:10])
	name := savedName(org, id)
	if _, exists := states[name]; exists {
		return state, errors.New("saved state ID collision, retry the save")
	}
	if _, err := os.Lstat(filepath.Join(cfg.MetadataDir, name+".json")); !errors.Is(err, os.ErrNotExist) {
		return state, errors.New("could not reserve the saved state ID, retry the save")
	}

	if _, pooled := x.pooledPhone(d.ID); pooled {
		if leaseSession(ctx) == "" {
			return state, ErrDeviceLeaseLost
		}
		if err := x.RenewLease(ctx, d); err != nil {
			return state, err
		}
	}
	leaseCtx, done, err = x.poolDeviceContext(ctx, d.ID)
	if err != nil {
		return state, err
	}

	quick := config.Dur(cfg.CommandTimeout)
	// The clipboard is transient session input, even when a team shares apps and data.
	if _, err := x.savedCommand(leaseCtx, quick, "--phone", d.ID, "pbcopy", ""); err != nil {
		return state, fmt.Errorf("clearing the source clipboard: %w", err)
	}

	rec := savedRecord{
		Org: org, SavedState: SavedState{ID: id, Backend: x.Name(), Title: title, SavedBy: savedBy, SavedAt: time.Now().UTC()},
	}
	// Journal the name before invoking x86sim so housekeeping can remove an
	// incomplete copy if the process stops before it commits the catalog entry.
	if err := writeSavedRecord(cfg.MetadataDir, name, rec); err != nil {
		return state, err
	}
	defer func() {
		if state.ID != "" {
			return
		}
		err = errors.Join(err, x.removeSaved(context.WithoutCancel(ctx), cfg, name))
	}()
	// A stop may have reached the engine even if its caller lost the reply.
	restart = true
	if _, err := x.savedCommand(leaseCtx, quick, "--phone", d.ID, "stop"); err != nil {
		return state, err
	}
	if _, err := x.savedCommand(leaseCtx, config.Dur(cfg.CopyTimeout), "saved", "save", d.ID, name); err != nil {
		return state, err
	}
	states, err = x.engineSavedStates(leaseCtx, cfg)
	if err != nil {
		return state, err
	}
	if err := savedQuota(states, cfg, org, false); err != nil {
		return state, err
	}
	entry, exists := states[name]
	if !exists {
		return state, errors.New("x86sim did not list the new saved state")
	}
	rec.SizeBytes, err = entry.size()
	if err != nil {
		return state, err
	}
	rec.Model = entry.Model
	rec.RuntimeDir = entry.Runtime
	if parts := savedRuntimeDir.FindStringSubmatch(entry.Runtime); parts != nil {
		rec.IOSVersion, rec.Runtime = parts[1], parts[2]
	} else if savedVersion.MatchString(entry.Runtime) {
		rec.IOSVersion = entry.Runtime
	}
	if rec.Model == "" || rec.Runtime == "" || rec.IOSVersion == "" {
		// Some engine inventories describe the copy by runtime build only.
		probe, cancel := context.WithTimeout(leaseCtx, quick)
		details, _ := x.DeviceDetails(probe)
		cancel()
		for _, detail := range details {
			if detail.ID == d.ID {
				if rec.Model == "" {
					rec.Model = detail.Model
				}
				if rec.Runtime == "" && savedBuild.MatchString(detail.Build) {
					rec.Runtime = detail.Build
				}
				if version := strings.TrimPrefix(detail.OS, "iOS "); rec.IOSVersion == "" && savedVersion.MatchString(version) {
					rec.IOSVersion = version
				}
				break
			}
		}
	}
	if rec.Runtime == "" {
		rec.Runtime = rec.IOSVersion
	}
	if !savedRuntimeDir.MatchString(rec.RuntimeDir) && rec.RuntimeDir != rec.IOSVersion {
		rec.RuntimeDir = ""
	}
	if rec.Model == "" || strings.ContainsFunc(rec.Model, unicode.IsControl) || rec.IOSVersion == "" {
		return state, errors.New("x86sim did not report the saved device model and runtime")
	}
	rec.Ready = true
	if err := writeSavedRecord(cfg.MetadataDir, name, rec); err != nil {
		return state, err
	}
	return rec.SavedState, nil
}

func (x *X86Sim) removeSaved(ctx context.Context, cfg config.X86SimSaved, name string) error {
	if !savedNamePattern.MatchString(name) {
		return ErrSavedStateNotFound
	}
	_, err := x.savedCommand(ctx, config.Dur(cfg.CommandTimeout), "saved", "delete", name)
	if err != nil {
		// A previous delete may have completed before it cleared the record.
		rows, listErr := x.engineSavedStates(ctx, cfg)
		if _, exists := rows[name]; listErr != nil || exists {
			return errors.Join(err, listErr)
		}
	}
	if err := os.Remove(filepath.Join(cfg.MetadataDir, name+".json")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (x *X86Sim) DeleteState(ctx context.Context, org, id string) error {
	cfg, err := x.savedSettings()
	if err != nil {
		return err
	}
	if _, err := findSavedRecord(cfg, org, id, Target{}); err != nil {
		return err
	}
	unlock, err := x.lockSaved(ctx, cfg, false)
	if err != nil {
		return err
	}
	defer unlock()
	if _, err := findSavedRecord(cfg, org, id, Target{}); err != nil {
		return err
	}
	return x.removeSaved(ctx, cfg, savedName(org, id))
}

func (x *X86Sim) PruneSavedStates(ctx context.Context, orgExists func(string) (bool, error)) error {
	cfg, err := x.savedSettings()
	if err != nil {
		return err
	}
	unlock, err := x.lockSaved(ctx, cfg, false)
	if errors.Is(err, ErrSavedStateBusy) {
		return nil // Housekeeping retries without delaying a live device operation.
	}
	if err != nil {
		return err
	}
	defer unlock()
	records, err := savedRecords(cfg.MetadataDir, "")
	if err != nil {
		return err
	}
	var failures []error
	for name, rec := range records {
		if ctx.Err() != nil {
			return errors.Join(append(failures, ctx.Err())...)
		}
		exists, err := orgExists(rec.Org)
		if err != nil {
			failures = append(failures, err)
		} else if !rec.Ready || !exists {
			if err := x.removeSaved(ctx, cfg, name); err != nil {
				failures = append(failures, err)
			} else {
				x.log.Info("removed saved state during housekeeping", "event", "state.prune", "state_id", rec.ID, "org", rec.Org)
			}
		}
	}
	return errors.Join(failures...)
}

// ErrSaveFromPool: the session's device came from the ready pool, which x86sim does not let Graftdeck stop.
var ErrSaveFromPool = errors.New("this device came from the ready-device pool and cannot be stopped for a save: open a session with a device of its own (MCP session_open pool=false, or \"Prepare a state\" in New simulator) and save that")
