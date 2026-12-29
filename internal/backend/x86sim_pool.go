package backend

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/logx"
	"github.com/graftdeck/graftdeck/internal/store"
)

type x86simPool struct {
	config.X86SimPool
	legacySize    bool
	stateDir      string
	defaultModel  string
	quick         time.Duration
	up            time.Duration
	leaseTTL      string
	lockRetry     time.Duration
	generatedName bool
	refillFailure atomic.Pointer[string]
	templatePath  atomic.Pointer[string] // see templateDir

	singleOrganization func() string
}

var (
	_ Pooler       = (*X86Sim)(nil)
	_ LeaseRenewer = (*X86Sim)(nil)

	// ErrDeviceLeaseLost means the session no longer owns the phone. A running
	// phone with the same name may already belong to a different session.
	ErrDeviceLeaseLost = errors.New("the session no longer holds its x86sim pool lease")
	errX86SimPoolBusy  = errors.New("another operation holds the x86sim pool device")
)

// ConfigurePool configures the lifecycle of both warm and cold devices.
func (x *X86Sim) ConfigurePool(cfg config.Config) {
	x.homeReadyTimeout = config.Dur(cfg.Backend.X86Sim.HomeReadyTimeout)
	x.homeReadyPoll = config.Dur(cfg.Backend.X86Sim.HomeReadyPoll)
	p, legacy := cfg.ResolvedX86SimPool()
	cfg.Backend.X86Sim.Pool.Name = ""
	defaults, _ := cfg.ResolvedX86SimPool()
	x.pool = &x86simPool{
		X86SimPool: p, legacySize: legacy, stateDir: cfg.Paths.Sessions, defaultModel: cfg.Session.DefaultDevice,
		generatedName: p.Name == defaults.Name,
		quick:         config.Dur(p.CommandTimeout), up: config.Dur(p.UpTimeout),
		leaseTTL:  strconv.FormatInt(int64(config.Dur(p.Lease)/time.Second), 10),
		lockRetry: config.Dur(p.LockRetry),
	}
}

// SetPoolSingleOrganization supplies the sole organization ID, or an empty
// string when the identity store cannot confirm exactly one organization.
func (x *X86Sim) SetPoolSingleOrganization(singleOrganization func() string) {
	x.pool.singleOrganization = singleOrganization
}

func (x *X86Sim) poolReset() (mode, org string) {
	if x.pool.Reset != "erase" && x.pool.singleOrganization != nil {
		if org := x.pool.singleOrganization(); org != "" {
			return x.pool.Reset, org
		}
	}
	return "erase", ""
}

func (x *X86Sim) DefaultDevice() string {
	if x.pool == nil {
		return ""
	}
	return x.pool.defaultModel
}

type leaseSessionKey struct{}
type poolDeadlineKey struct{}

const poolHolderPrefix = "graftdeck "

// WithLeaseSession identifies the session in calls that otherwise only carry a device name.
func WithLeaseSession(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, leaseSessionKey{}, id)
}

// LeaseSession names the session whose lease scopes ctx's device steps ("": none).
func LeaseSession(ctx context.Context) string { return leaseSession(ctx) }

func leaseSession(ctx context.Context) string {
	id, _ := ctx.Value(leaseSessionKey{}).(string)
	return id
}

func poolNamespace(id string) (pool, phone string, template bool) {
	phone = strings.TrimPrefix(id, "device-a64-")
	i := strings.LastIndexByte(phone, '-')
	if i < 0 || !config.X86SimPoolName(phone[:i]) {
		return "", "", false
	}
	pool, suffix := phone[:i], phone[i+1:]
	if suffix == "template" {
		return pool, phone, true
	}
	// x86sim assigns positive decimal indices, without leading zeros.
	n, err := strconv.Atoi(suffix)
	if err != nil || n < 1 || strconv.Itoa(n) != suffix {
		return "", "", false
	}
	return pool, phone, false
}

func (x *X86Sim) pooledPhone(id string) (string, bool) {
	pool, phone, template := poolNamespace(id)
	return phone, x.pool != nil && pool == x.pool.Name && !template
}

// ReusesDeviceName tells session readers whether they need session-level
// ownership instead of joining engine records on the device name.
func (x *X86Sim) ReusesDeviceName(id string) bool {
	pool, _, _ := poolNamespace(id)
	return pool != ""
}

// A changing or remote engine may print arbitrarily much output. A truncated
// status cannot prove ownership, even if its first bytes look like JSON.
type poolOutput struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (o *poolOutput) Write(p []byte) (int, error) {
	n := min(len(p), o.limit-o.buf.Len())
	o.buf.Write(p[:n])
	o.truncated = o.truncated || n < len(p)
	return len(p), nil
}

func (x *X86Sim) poolCommand(ctx context.Context, limit time.Duration, args ...string) (string, int, error) {
	return x.poolRun(ctx, limit, x.Command, args...)
}

func (x *X86Sim) poolRun(ctx context.Context, limit time.Duration, prefix []string, args ...string) (string, int, error) {
	if len(prefix) == 0 {
		return "", -1, errors.New("missing x86sim command")
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	argv := append(append([]string{}, prefix...), args...)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.WaitDelay = min(x.pool.quick, limit)
	out := poolOutput{limit: x.pool.OutputBytes}
	diagnostic := logx.Tail{Limit: min(x.BuildTailBytes, x.pool.OutputBytes)}
	cmd.Stdout, cmd.Stderr = &out, &diagnostic
	err := cmd.Run()
	output := out.buf.String() + diagnostic.String()
	if ctx.Err() != nil {
		return output, -1, ctx.Err()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return output, exit.ExitCode(), nil
	}
	if out.truncated {
		return output, -1, errors.New("x86sim pool output exceeded its limit")
	}
	if err != nil {
		return output, -1, err
	}
	return out.buf.String(), 0, nil
}

type x86simPoolMember struct {
	Phone       string `json:"phone"`
	ID          string `json:"id"`
	State       string `json:"state"`
	Ready       bool   `json:"ready"`
	Hung        bool   `json:"hung"`
	Phase       string `json:"phase"`
	Holder      string `json:"holder"`
	ExpiresInMS int64  `json:"expires_in_ms"`
	Reset       string `json:"reset"`
}

func (m x86simPoolMember) free() bool { return m.State == "free" && m.Ready && !m.Hung }

type x86simPoolStatus struct {
	Schema     int                `json:"schema"`
	Pool       string             `json:"pool"`
	Model      string             `json:"model"`
	Template   string             `json:"template"`
	WatchModel string             `json:"watch_model"`
	Members    []x86simPoolMember `json:"members"`
	Limits     struct {
		Waiting []json.RawMessage `json:"waiting"`
	} `json:"limits"`
}

func (x *X86Sim) readPool(ctx context.Context) (x86simPoolStatus, error) {
	var s x86simPoolStatus
	out, code, err := x.poolCommand(ctx, x.pool.quick, "pool", "status", "--pool", x.pool.Name, "--json")
	if err != nil {
		return s, fmt.Errorf("x86sim pool status: %w", err)
	}
	if code != 0 {
		if code < 0 {
			// seen 12 Dec: a service restart stopped the whole unit while a lease renewal read the pool
			return s, errors.New("x86sim pool status was stopped by a signal (Graftdeck's service stopping?)")
		}
		return s, fmt.Errorf("x86sim pool status exited %d", code)
	}
	if err := json.Unmarshal([]byte(out), &s); err != nil || s.Schema != 1 || s.Pool != x.pool.Name || s.Members == nil {
		return s, errors.New("x86sim returned an invalid pool status")
	}
	if s.Template != "" && s.Template != x.pool.Name+"-template" {
		return s, errors.New("x86sim returned an invalid pool template")
	}
	seen := make(map[string]bool, len(s.Members))
	for i, m := range s.Members {
		// A member whose device folder is gone (its name file too) is listed by its folder id ("device-a64-<pool>-1",
		// phase "missing"): seen on the Windows test PC after a failed save, and it made the whole pool unreadable.
		// Name it from its id; it is never free, so it is never handed out, and `pool up` can repair it.
		if strings.HasPrefix(m.Phone, "device-a64-") && m.Phone == m.ID && m.Phase == "missing" {
			s.Members[i].Phone = strings.TrimPrefix(m.Phone, "device-a64-")
			s.Members[i].Ready = false
			m = s.Members[i]
		}
		if phone, ok := x.pooledPhone(m.Phone); !ok || phone != m.Phone || m.ID != "device-a64-"+phone || seen[phone] {
			return s, errors.New("x86sim returned an invalid pool member")
		}
		switch m.State {
		case "broken": // its re-clone failed after a reset: never free, and `pool up` makes it again
			s.Members[i].Ready = false
		case "free", "leased", "resetting":
		default:
			return s, errors.New("x86sim returned an invalid pool member state")
		}
		seen[m.Phone] = true
	}
	return s, nil
}

func (x *X86Sim) summarizePool(s x86simPoolStatus) PoolStatus {
	p := PoolStatus{Size: x.pool.Size, Model: s.Model, Runtime: x.pool.OS}
	if p.Model == "" {
		p.Model = x.pool.Model
	}
	for _, m := range s.Members {
		switch {
		case m.State == "leased":
			p.Leased++
		case m.free():
			p.Ready++
		case m.State == "resetting" || m.Phase == "starting":
			p.Filling++
		}
	}
	switch {
	case p.Size == 0 && p.Leased > 0:
		p.Note = "Waiting for leases before removing the pool"
	case s.Model != "" && s.Model != x.pool.Model && p.Size > 0:
		p.Note = "Existing pool has a different device model"
	case len(s.Limits.Waiting) > 0 && p.Ready < p.Size:
		p.Note = "Waiting for other x86sim device starts"
	}
	return p
}

func (x *X86Sim) PoolStatus(ctx context.Context) (PoolStatus, error) {
	if x.pool == nil {
		return PoolStatus{}, nil
	}
	s, err := x.readPool(ctx)
	if err != nil {
		return PoolStatus{}, err
	}
	p := x.summarizePool(s)
	if owner, ok := x.poolOwner(); ok && x.matchesTemplate(ctx, owner, s) {
		p.Runtime = owner.OS
		if p.Runtime == "" {
			p.Runtime = owner.AutoBuild
		}
		if owner.PendingFidelity != "" {
			p.Ready = 0
			p.Note = "Waiting to set fidelity on the new pool template"
		}
	} else if !x.emptyPoolCanBeRecovered(s) && (ok || s.Template != "" || len(s.Members) != 0 || s.Model != "" || s.WatchModel != "") {
		p.Ready = 0
		p.Note = poolAdoption
	}
	if p.Note != poolAdoption {
		if build := x.poolBuild(ctx, s); build != "" {
			p.Runtime = build
		}
	}
	if s.Template != "" {
		if note := x.poolTemplateFidelityNote(ctx, s.Template); note != "" {
			if p.Note != "" {
				p.Note += " "
			}
			p.Note += note
		}
	}
	if p.Ready < p.Size && p.Note == "" {
		if failure := x.pool.refillFailure.Load(); failure != nil {
			p.Note = *failure
		}
	}
	return p, nil
}

func (x *X86Sim) poolTemplateFidelityNote(ctx context.Context, template string) string {
	out, code, err := x.poolCommand(ctx, x.pool.quick, "--phone", template, "fidelity")
	// x86sim prints the configured mode first, followed by the screen size and scale.
	fields := strings.Fields(out)
	if err != nil || code != 0 || len(fields) == 0 || (fields[0] != x86simDefaultFidelity && fields[0] != "fast") {
		return ""
	}
	want := x.wantFidelity(ctx)
	if want == "" {
		want = x86simDefaultFidelity
	}
	if fields[0] == want {
		return ""
	}
	return fmt.Sprintf("Existing pool template has fidelity %s (configured %s).", fields[0], want)
}

// poolBuild reads each eligible member's build from x86sim serve. Pool status and
// the probe's device list expose the version (or less), which cannot distinguish two builds of 27.2.
func (x *X86Sim) poolBuild(ctx context.Context, s x86simPoolStatus) string {
	if x.DeviceUI() == "" || len(s.Members) == 0 {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, x.pool.quick)
	defer cancel()
	devices, err := x.DeviceDetails(ctx)
	if err != nil {
		return ""
	}
	builds := make(map[string]string, len(devices))
	for _, d := range devices {
		builds[d.ID] = d.Build
	}
	var build string
	for _, m := range s.Members {
		b := builds[m.Phone]
		if !ValidRuntimeBuild(b) || (build != "" && b != build) {
			return ""
		}
		build = b
	}
	return build
}

func (x *X86Sim) tryPool(ctx context.Context, sessionID string, t Target, room *x86simRoom) (Device, bool) {
	if x.pool == nil || x.pool.Size == 0 || t.Device != x.pool.Model {
		return Device{}, false
	}
	start := time.Now()
	var missReason string
	miss := func(reason string) (Device, bool) {
		missReason = reason
		x.log.Info("x86sim pool missed", "event", "pool.miss", "pool", x.pool.Name, "session_id", sessionID, "reason", reason, logx.Since(start))
		return Device{}, false
	}
	owner, ok := x.poolOwner()
	if !ok {
		return miss("pool has not been created by this installation")
	}
	if owner.PendingFidelity != "" {
		return miss("pool template fidelity is pending")
	}
	s, err := x.readPool(ctx)
	if err != nil {
		return miss(err.Error())
	}
	if !x.matchesTemplate(ctx, owner, s) {
		return miss(poolAdoption)
	}
	if s.WatchModel != "" || s.Model != "" && s.Model != t.Device {
		return miss("different pool model")
	}
	if t.Runtime != "" {
		// pool up reuses an existing template, including after a config
		// change. Only match a version if it is the one used at creation.
		versionMatches := t.Runtime == x.pool.OS && t.Runtime == owner.OS
		buildMatches := !versionMatches && ValidRuntimeBuild(t.Runtime) && t.Runtime == x.poolBuild(ctx, s)
		if !versionMatches && !buildMatches {
			return miss("different or unverified pool runtime")
		}
	}
	if !store.ValidID(sessionID) {
		return miss("invalid session ID")
	}
	reset, org := x.poolReset()
	holder := poolHolderPrefix + sessionID
	take := []string{"pool", "take", "--pool", x.pool.Name, "--ttl", x.pool.leaseTTL, "--reset", reset, "--holder", holder}
	limit := x.pool.quick
	wait := takeWait(s, config.Dur(x.pool.TakeWait))
	if room != nil {
		wait = min(wait, room.remaining).Truncate(time.Second)
	}
	if wait > 0 {
		// a member is being reset and none is free: waiting seconds for it beats booting a cold device
		take = append(take, "--wait", strconv.Itoa(int(wait/time.Second)))
		limit += wait
	}
	takeCtx := ctx
	var cancelTake context.CancelFunc
	var stop func() (*store.RoomWaiting, string)
	started := time.Now()
	if room != nil && wait > 0 {
		takeCtx, cancelTake = context.WithTimeout(ctx, room.remaining)
		defer cancelTake()
		stop = x.monitorRoom(takeCtx, "", holder, room.report)
	}
	recoverLease := true
	queueMayRemain := wait > 0
	defer func() {
		if recoverLease && missReason != "" {
			x.recoverPoolTake(ctx, sessionID, missReason, queueMayRemain)
		}
	}()
	out, code, err := x.poolCommand(takeCtx, limit, take...)
	if err == nil {
		err = takeCtx.Err()
	}
	if err == nil && code == 0 {
		queueMayRemain = false // A successful take consumed its queue ticket.
	}
	if stop != nil {
		room.remaining = max(0, room.remaining-time.Since(started))
		cancelTake()
		stop()
	}
	switch {
	case err != nil:
		return miss("take: " + err.Error())
	case code == 1 && strings.HasPrefix(strings.TrimSpace(out), "x86sim pool: no free device in pool "+x.pool.Name+" ("):
		return miss("no free device")
	case code != 0:
		return miss(fmt.Sprintf("take exited %d: %s", code, truncate(strings.TrimSpace(out), 300)))
	}
	phone := strings.TrimSpace(out)
	if member, ok := x.pooledPhone(phone); !ok || member != phone {
		return miss("take returned an invalid member name")
	}
	d := Device{ID: phone, Name: phone, Runtime: t.Runtime, State: "running"}
	unlock, err := x.lockPoolDevice(phone, true)
	if err != nil {
		return miss("taken device still has an operation in progress")
	}
	defer unlock()
	ctx = WithLeaseSession(ctx, sessionID)
	member, expires, err := x.ownedPoolLease(ctx, phone)
	if err != nil {
		return miss("take could not confirm the new lease")
	}
	leaseCtx, cancel := context.WithDeadline(ctx, expires.Add(-x.pool.quick))
	defer cancel()
	if member.Reset != reset {
		// An empty organization can never authorize a weak reset. Keep the
		// marker across expiry and process restarts until an erase succeeds.
		markErr := x.markPoolWeak(phone, "")
		cleanup, done := x.poolTakeCleanupContext(ctx, expires)
		defer done()
		revokeErr := x.revokePoolLinks(cleanup, phone)
		eraseErr := x.returnPoolLease(cleanup, phone, "erase")
		x.log.Warn("x86sim reported a different reset policy", "event", "pool.reset_mismatch", "device", phone, "marked", markErr == nil, "revoked", revokeErr == nil, "erase_requested", eraseErr == nil)
		if eraseErr == nil {
			recoverLease = false
			x.logPoolTakeRecovered(sessionID, phone, "effective lease reset differs from request")
		}
		return miss("effective lease reset differs from request")
	}
	if err := x.revokePoolLinks(leaseCtx, phone); err != nil {
		// Quarantine a phone if revocation fails while the open is still active.
		// A cancelled open gets a fresh chance to revoke before returning it.
		recoverLease = leaseCtx.Err() != nil
		return miss("could not clear existing live links")
	}
	weakOrg, marked, err := x.poolWeakOrganization(phone)
	if err != nil {
		return miss("could not verify the previous reset")
	}
	if marked && (reset == "erase" || weakOrg != org) {
		// The take mode governs lease expiry. A previous weak reset can
		// already have left this phone dirty, so erase it before reusing it.
		cleanup, done := x.poolTakeCleanupContext(ctx, expires)
		defer done()
		if err := x.returnPoolLease(cleanup, phone, "erase"); err != nil {
			x.log.Warn("could not erase x86sim pool member", "event", "pool.reset", "device", phone, "err", err.Error())
		} else {
			recoverLease = false
			x.logPoolTakeRecovered(sessionID, phone, "previous single-organization lease requires an erase")
		}
		return miss("previous single-organization lease requires an erase")
	}
	if marked {
		// The previous lease ended with x86sim's weak reset, which uninstalls only the apps installed during the lease
		// it ends (x86sim pool.rs uninstall_new: the apps then minus apps_at_take). An app left behind once is in
		// every later apps_at_take and is never removed: on a Windows 11 test PC (15 Dec 2026) members handed out as
		// "released; reset apps" still had HelloAgent installed and running from sessions hours earlier.
		left, err := x.removeUserApps(leaseCtx, d)
		if len(left) > 0 {
			x.log.Warn("x86sim pool member still had apps of an earlier lease", "event", "pool.leftover_apps", "session_id", sessionID,
				"device", phone, "apps", strings.Join(left, ","), "ok", err == nil)
		}
		if err != nil {
			cleanup, done := x.poolTakeCleanupContext(ctx, expires)
			defer done()
			if eraseErr := x.returnPoolLease(cleanup, phone, "erase"); eraseErr != nil {
				x.log.Warn("could not erase x86sim pool member", "event", "pool.reset", "device", phone, "err", eraseErr.Error())
			} else {
				recoverLease = false
				x.logPoolTakeRecovered(sessionID, phone, "apps of an earlier lease could not be removed")
			}
			return miss("apps of an earlier lease could not be removed: " + err.Error())
		}
	}
	if reset != "erase" {
		if err := x.markPoolWeak(phone, org); err != nil {
			return miss("could not record single-organization reset")
		}
	}
	if err := leaseCtx.Err(); err != nil {
		return miss("take: " + err.Error())
	}
	x.log.Info("x86sim pool device taken", "event", "pool.take", "pool", x.pool.Name, "session_id", sessionID, "device", phone, logx.Since(start))
	return d, true
}

// removeUserApps preserves the current template's user apps. The caller holds
// the member lock, so the x86sim commands run directly rather than via deviceSim.
func (x *X86Sim) removeUserApps(ctx context.Context, d Device) ([]string, error) {
	owner, ok := x.poolOwner()
	if !ok {
		return nil, errors.New(poolAdoption)
	}
	baseline, err := x.templateUserApps(ctx, owner.Template)
	if err != nil {
		return nil, fmt.Errorf("reading template app inventory: %w", err)
	}
	apps, err := x.poolUserApps(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	var found []string
	for id := range apps {
		if !baseline[id] {
			found = append(found, id)
		}
	}
	slices.Sort(found)
	var errs []error
	for _, id := range found {
		err := validBundleID(id)
		if err == nil {
			_, err = x.sim(ctx, nil, "--phone", d.ID, "uninstall", id)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("uninstall %q: %w", id, err))
		}
	}
	return found, errors.Join(errs...)
}

// templateUserApps reads the user apps installed on the pool's template from its bundle folder. The template is off
// between refills, and x86sim's listapps needs a running device: on the Windows test PC it gave up after 60 s ("is the
// device booted?"), so every release erased its member and the next session booted a new phone (15 Dec 2026).
func (x *X86Sim) templateUserApps(ctx context.Context, template string) (map[string]bool, error) {
	dir, _, err := x.templateDir(ctx, template)
	if err != nil {
		return nil, err
	}
	const read = `import glob, os, plistlib, sys
for p in sorted(glob.glob(os.path.join(sys.argv[1], "data/Containers/Bundle/Application/*/*.app/Info.plist"))):
    with open(p, "rb") as f:
        print(plistlib.load(f).get("CFBundleIdentifier", ""))`
	out, code, err := x.poolRun(ctx, x.pool.quick, x.Shell, "test -d "+shellQuote(dir)+" && test ! -L "+shellQuote(dir)+" && python3 -c "+shellQuote(read)+" "+shellQuote(dir))
	if err != nil || code != 0 {
		return nil, fmt.Errorf("listing the template's app bundles: exit %d %v", code, err)
	}
	ids := make(map[string]bool)
	for _, id := range strings.Split(out, "\n") {
		if id = strings.TrimSpace(id); id != "" {
			ids[id] = true
		}
	}
	return ids, nil
}

func (x *X86Sim) poolUserApps(ctx context.Context, phone string) (map[string]bool, error) {
	out, err := x.sim(ctx, nil, "--phone", phone, "listapps", "--json")
	if err != nil {
		return nil, fmt.Errorf("listing apps: %w", err)
	}
	apps, err := parseListApps([]byte(out))
	if err != nil {
		return nil, fmt.Errorf("listing apps: %w", err)
	}
	ids := make(map[string]bool)
	for _, app := range apps {
		if strings.EqualFold(app.Type, "User") && app.BundleID != "" {
			ids[app.BundleID] = true
		}
	}
	return ids, nil
}

func (x *X86Sim) poolTakeCleanupContext(ctx context.Context, expires time.Time) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), min(x.pool.quick, time.Until(expires.Add(-x.pool.quick))))
}

func (x *X86Sim) recoverPoolTake(ctx context.Context, sessionID, reason string, queueMayRemain bool) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), x.pool.quick)
	defer cancel()
	holder := poolHolderPrefix + sessionID
	warn := func(phone string, err error) {
		x.log.Warn("could not recover an x86sim pool take", "event", "pool.take_recovery_failed", "pool", x.pool.Name, "session_id", sessionID, "device", phone, "reason", reason, "err", err.Error())
	}
	// Stop the take's queue entry first. A grant that wins the race with
	// cancellation is visible to the status read below. A ticket left in the
	// queue could be granted after the read, so leave that case to maintenance.
	if queueMayRemain {
		if err := x.cancelPoolTakeTicket(ctx, holder); err != nil {
			warn("", err)
			return
		}
	}
	s, err := x.readPool(ctx)
	if err != nil {
		warn("", err)
		return
	}
	ctx = WithLeaseSession(ctx, sessionID)
	for _, m := range s.Members {
		if m.State == "leased" && m.Holder == holder {
			if err := x.releaseOwnedPoolDevice(ctx, m.Phone); err != nil {
				warn(m.Phone, err)
			} else {
				x.logPoolTakeRecovered(sessionID, m.Phone, reason)
			}
		}
	}
}

func (x *X86Sim) logPoolTakeRecovered(sessionID, phone, reason string) {
	x.log.Info("recovered an x86sim pool take", "event", "pool.take_recovered", "pool", x.pool.Name, "session_id", sessionID, "device", phone, "reason", reason)
}

func (x *X86Sim) cancelPoolTakeTicket(ctx context.Context, holder string) error {
	// Read the current ticket by exact holder, even if the room monitor had
	// no time to see it. Use the pool runner to bound command output.
	findTicket := func() (string, error) {
		out, code, err := x.poolCommand(ctx, x.pool.quick, "limits", "--json")
		if err != nil {
			return "", fmt.Errorf("reading x86sim queue: %w", err)
		}
		if code != 0 {
			return "", fmt.Errorf("x86sim limits exited %d", code)
		}
		var limits struct {
			Waiting []struct{ ID, Holder string }
		}
		if err := json.Unmarshal([]byte(out), &limits); err != nil {
			return "", errors.New("x86sim returned an invalid queue status")
		}
		for _, ticket := range limits.Waiting {
			if ticket.Holder == holder {
				if ticket.ID == "" || strings.HasPrefix(ticket.ID, "-") {
					return "", errors.New("x86sim returned an invalid pool queue ticket")
				}
				return ticket.ID, nil
			}
		}
		return "", nil
	}
	ticket, err := findTicket()
	if err != nil || ticket == "" {
		return err
	}
	_, code, err := x.poolCommand(ctx, x.pool.quick, "limits", "cancel", ticket)
	if err == nil && code == 0 {
		return nil
	}
	if err == nil {
		err = fmt.Errorf("x86sim limits cancel exited %d", code)
	}
	// A grant may have consumed the ticket before the cancel command ran.
	remaining, checkErr := findTicket()
	if checkErr == nil && remaining == "" {
		return nil
	}
	return fmt.Errorf("cancelling x86sim pool queue ticket: %w", errors.Join(err, checkErr))
}

func (x *X86Sim) lockPoolDevice(phone string, exclusive bool) (func(), error) {
	return lockX86SimPoolDevice(x.poolLockPath(phone), exclusive)
}

func (x *X86Sim) poolLockPath(phone string) string {
	return filepath.Join(x.pool.stateDir, ".x86sim-member-"+phone+".lock")
}

func (x *X86Sim) poolReleaseLockPath(phone string) string {
	return filepath.Join(x.pool.stateDir, ".x86sim-member-"+phone+".releasing")
}

func (x *X86Sim) poolOwnershipPath() string {
	return filepath.Join(x.pool.stateDir, ".x86sim-pool-"+x.pool.Name+".owner")
}

type x86simPoolOwner struct {
	Marker          string `json:"marker"`
	Inode           uint64 `json:"inode"`
	Template        string `json:"template"`
	OS              string `json:"os"`
	AutoBuild       string `json:"auto_build,omitempty"`
	PendingFidelity string `json:"pending_fidelity,omitempty"`
}

const poolAdoption = "Cannot verify x86sim template ownership. Drain the pool and explicitly re-adopt it as described in docs/INSTALL.md."

var poolMarkerName = regexp.MustCompile("^[A-Z2-7]+$")

// In x86sim 0.12.9 and 0.13.0 mksimdevice::udid hashes the path, so
// recreating the same folder reproduces the UDID. Pair its inode with a
// fresh marker so neither inode reuse nor copying an old tree is enough.
func (x *X86Sim) templateInode(ctx context.Context, owner x86simPoolOwner, create bool) (uint64, error) {
	if !poolMarkerName.MatchString(owner.Marker) {
		return 0, errors.New(poolAdoption)
	}
	ctx, cancel := context.WithTimeout(ctx, x.pool.quick)
	defer cancel()
	dir, known, err := x.templateDir(ctx, owner.Template)
	if err != nil {
		return 0, errors.New(poolAdoption)
	}
	inode, err := x.markedInode(ctx, owner, dir, create)
	if err != nil && known && ctx.Err() == nil {
		// The remembered folder no longer carries the marker: ask x86sim where the template is now.
		x.pool.templatePath.Store(nil)
		if dir, _, err = x.templateDir(ctx, owner.Template); err == nil {
			inode, err = x.markedInode(ctx, owner, dir, create)
		}
	}
	if err != nil {
		return 0, errors.New(poolAdoption)
	}
	return inode, nil
}

// templateDir is the folder of the pool's template, and whether it was known already. x86sim is asked for it once:
// starting x86sim takes about 60 ms (Windows test PC, 29 Dec 2026) and opening one pool iPhone asked four times. Only
// the path is remembered; whether the folder is there and is ours is looked at on every use.
func (x *X86Sim) templateDir(ctx context.Context, template string) (dir string, known bool, err error) {
	if p := x.pool.templatePath.Load(); p != nil && filepath.Base(*p) == "device-a64-"+template {
		return *p, true, nil
	}
	out, code, err := x.poolCommand(ctx, x.pool.quick, "device", "path", template)
	dir = strings.TrimSuffix(out, "\n")
	if err != nil || code != 0 || !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || strings.ContainsAny(dir, "\r\n\x00") || filepath.Base(dir) != "device-a64-"+template {
		return "", false, fmt.Errorf("x86sim device path %s: exit %d %v", template, code, err)
	}
	x.pool.templatePath.Store(&dir)
	return dir, false, nil
}

// markedInode is the inode of the template's folder, which must carry this installation's marker.
func (x *X86Sim) markedInode(ctx context.Context, owner x86simPoolOwner, dir string, create bool) (uint64, error) {
	marker := shellQuote(".graftdeck-" + owner.Marker)
	line := "test ! -L " + shellQuote(dir) + " && cd " + shellQuote(dir) + " && "
	if create {
		line += "umask 077 && mkdir " + marker + " && "
	}
	line += "test -d " + marker + " && test ! -L " + marker + " && ls -di ."
	out, code, err := x.poolRun(ctx, x.pool.quick, x.Shell, line)
	fields := strings.Fields(out)
	if err != nil || code != 0 || len(fields) != 2 || fields[1] != "." {
		return 0, errors.New(poolAdoption)
	}
	inode, err := strconv.ParseUint(fields[0], 10, 64)
	if err != nil || inode == 0 {
		return 0, errors.New(poolAdoption)
	}
	return inode, nil
}

func (x *X86Sim) matchesTemplate(ctx context.Context, owner x86simPoolOwner, s x86simPoolStatus) bool {
	if owner.Template == "" || owner.Template != s.Template || owner.Inode == 0 {
		return false
	}
	inode, err := x.templateInode(ctx, owner, false)
	return err == nil && inode == owner.Inode
}

func (x *X86Sim) recordTemplate(ctx context.Context, template, runtime, pendingFidelity string) (x86simPoolOwner, error) {
	owner := x86simPoolOwner{Template: template, OS: x.pool.OS, Marker: rand.Text(), PendingFidelity: pendingFidelity}
	if owner.OS == "" {
		owner.AutoBuild = runtime
	}
	inode, err := x.templateInode(ctx, owner, true)
	if err != nil {
		return x86simPoolOwner{}, err
	}
	owner.Inode = inode
	return owner, x.writePoolOwner(owner)
}

func (x *X86Sim) poolOwner() (x86simPoolOwner, bool) {
	var owner x86simPoolOwner
	path := x.poolOwnershipPath()
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > int64(x.pool.OutputBytes) {
		return owner, false
	}
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &owner) != nil || owner.Template == "" || (owner.PendingFidelity != "" && owner.PendingFidelity != "fast") {
		return x86simPoolOwner{}, false
	}
	return owner, true
}

func (x *X86Sim) writePoolOwner(owner x86simPoolOwner) error {
	f, err := os.CreateTemp(x.pool.stateDir, ".x86sim-pool-owner-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := errors.Join(json.NewEncoder(f).Encode(owner), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), x.poolOwnershipPath())
}

func (x *X86Sim) poolWeakPath(phone string) string {
	return filepath.Join(x.pool.stateDir, ".x86sim-member-"+phone+".weak-reset")
}

func (x *X86Sim) poolWeakOrganization(phone string) (string, bool, error) {
	b, err := os.ReadFile(x.poolWeakPath(phone))
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	return string(b), err == nil, err
}

func (x *X86Sim) markPoolWeak(phone, org string) error {
	f, err := os.OpenFile(x.poolWeakPath(phone), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	// A weak lease can outlive Graftdeck, so persist its organization before use.
	_, err = f.WriteString(org)
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	dir, err := os.Open(x.pool.stateDir)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

// Use the start of the status call as the reference for the remaining TTL.
// Taking the time after the call would overstate how long the lease is valid.
func (x *X86Sim) ownedPoolLease(ctx context.Context, phone string) (x86simPoolMember, time.Time, error) {
	owner, ok := x.poolOwner()
	if !ok || owner.PendingFidelity != "" {
		return x86simPoolMember{}, time.Time{}, ErrDeviceLeaseLost
	}
	start := time.Now()
	s, err := x.readPool(ctx)
	if err != nil {
		return x86simPoolMember{}, time.Time{}, err
	}
	if !x.matchesTemplate(ctx, owner, s) {
		return x86simPoolMember{}, time.Time{}, ErrDeviceLeaseLost
	}
	for _, m := range s.Members {
		if m.Phone != phone || m.State != "leased" {
			continue
		}
		id, held := strings.CutPrefix(m.Holder, poolHolderPrefix)
		want := leaseSession(ctx)
		if !held || !store.ValidID(id) || want != "" && want != id {
			break
		}
		if m.ExpiresInMS <= 0 || m.ExpiresInMS > math.MaxInt64/int64(time.Millisecond) {
			break
		}
		return m, start.Add(time.Duration(m.ExpiresInMS) * time.Millisecond), nil
	}
	return x86simPoolMember{}, time.Time{}, ErrDeviceLeaseLost
}

// Guard a device operation against both a concurrent local release and expiry.
// x86sim addresses the phone by its reused name, so a session ID alone cannot
// scope the CLI or MCP command.
func (x *X86Sim) poolDeviceContext(ctx context.Context, id string) (context.Context, func(), error) {
	phone, ok := x.pooledPhone(id)
	if !ok {
		if pool, _, _ := poolNamespace(id); pool != "" && leaseSession(ctx) != "" {
			return ctx, func() {}, ErrDeviceLeaseLost
		}
		return ctx, func() {}, nil
	}
	unlock, err := x.lockPoolDevice(phone, false)
	if err != nil {
		return ctx, func() {}, err
	}
	member, expires, err := x.ownedPoolLease(ctx, phone)
	deadline := expires.Add(-x.pool.quick)
	if err == nil && !time.Now().Before(deadline) {
		err = errors.New("x86sim pool lease is too close to expiry")
	}
	if err != nil {
		unlock()
		return ctx, func() {}, err
	}
	ctx = WithLeaseSession(ctx, strings.TrimPrefix(member.Holder, poolHolderPrefix))
	ctx, cancel := context.WithDeadline(ctx, deadline)
	return context.WithValue(ctx, poolDeadlineKey{}, deadline), func() { cancel(); unlock() }, nil
}

func (x *X86Sim) deviceSim(ctx context.Context, d Device, args ...string) (string, error) {
	ctx, done, err := x.poolDeviceContext(ctx, d.ID)
	if err != nil {
		return "", err
	}
	defer done()
	return x.sim(ctx, nil, append([]string{"--phone", d.ID}, args...)...)
}

func (x *X86Sim) RenewLease(ctx context.Context, d Device) error {
	phone, ok := x.pooledPhone(d.ID)
	if !ok {
		if pool, _, _ := poolNamespace(d.ID); pool != "" && leaseSession(ctx) != "" {
			return ErrDeviceLeaseLost
		}
		return nil
	}
	ctx, done, err := x.poolDeviceContext(ctx, phone)
	if err != nil {
		return err
	}
	defer done()
	_, code, err := x.poolCommand(ctx, x.pool.quick, "pool", "renew", phone, "--pool", x.pool.Name, "--ttl", x.pool.leaseTTL)
	if err == nil && code != 0 {
		err = fmt.Errorf("x86sim pool renew exited %d", code)
	}
	return err
}

func (x *X86Sim) revokePoolLinks(ctx context.Context, phone string) error {
	if x.DeviceUI() == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, x.pool.quick)
	defer cancel()
	return x.RevokeLinks(ctx, Device{ID: phone}, "graftdeck")
}

func (x *X86Sim) releasePoolDevice(ctx context.Context, phone string) error {
	err := x.releaseOwnedPoolDevice(ctx, phone)
	if errors.Is(err, ErrDeviceLeaseLost) {
		return nil // An earlier attempt, or the lease's TTL, already returned it.
	}
	return err
}

func (x *X86Sim) releaseOwnedPoolDevice(ctx context.Context, phone string) error {
	member, expires, err := x.ownedPoolLease(ctx, phone)
	if err != nil {
		return err
	}
	if _, bounded := ctx.Deadline(); !bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, x.pool.quick)
		defer cancel()
	}
	ctx = WithLeaseSession(ctx, strings.TrimPrefix(member.Holder, poolHolderPrefix))
	ctx, cancel := context.WithDeadline(ctx, expires.Add(-x.pool.quick))
	defer cancel()
	// Signal followers in serve even when the CLI is doing the release.
	releaseGate, err := x.waitPoolLock(ctx, x.poolReleaseLockPath(phone))
	if err != nil {
		return err
	}
	unlock, err := x.waitPoolLock(ctx, x.poolLockPath(phone))
	if err != nil {
		releaseGate()
		return err
	}
	defer func() {
		releaseGate()
		unlock()
	}()
	member, _, err = x.ownedPoolLease(ctx, phone)
	if err != nil {
		return err
	}
	if err := x.revokePoolLinks(ctx, phone); err != nil {
		return fmt.Errorf("revoking x86sim pool links: %w", err)
	}
	reset, org := x.poolReset()
	if reset != "erase" {
		weakOrg, _, err := x.poolWeakOrganization(phone)
		if err != nil || member.Reset != reset || weakOrg != org {
			reset = "erase"
		}
	}
	if reset != "erase" {
		// x86sim's weak reset leaves the apps that were already there when the lease began (see the take), and the
		// take recorded them before Graftdeck removed them. Leave time to verify the holder and issue the reset.
		deadline, _ := ctx.Deadline()
		cleanup, done := context.WithTimeout(ctx, min(x.pool.quick, time.Until(deadline)/2))
		apps, err := x.removeUserApps(cleanup, Device{ID: phone})
		done()
		if err != nil {
			x.log.Warn("could not remove the lease's apps: erasing the member", "event", "pool.reset", "device", phone,
				"apps", strings.Join(apps, ","), "err", err.Error())
			reset = "erase"
		}
	}
	if _, _, err := x.ownedPoolLease(ctx, phone); err != nil {
		return err
	}
	return x.returnPoolLease(ctx, phone, reset)
}

func (x *X86Sim) waitPoolLock(ctx context.Context, path string) (func(), error) {
	tick := time.NewTicker(x.pool.lockRetry)
	defer tick.Stop()
	for ctx.Err() == nil {
		unlock, err := lockX86SimPoolDevice(path, true)
		if !errors.Is(err, errX86SimPoolBusy) {
			return unlock, err
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
	return nil, ctx.Err()
}

func (x *X86Sim) returnPoolLease(ctx context.Context, phone, reset string) error {
	out, code, err := x.poolCommand(ctx, x.pool.quick, "pool", "release", phone, "--pool", x.pool.Name, "--reset", reset)
	if err != nil {
		return err
	}
	if code == 0 && reset == "erase" {
		if err := os.Remove(x.poolWeakPath(phone)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if code != 0 && !(code == 1 && strings.HasPrefix(strings.TrimSpace(out), "x86sim pool: "+phone+" is not taken")) {
		return fmt.Errorf("x86sim pool release exited %d", code)
	}
	return nil
}

func (x *X86Sim) StartPool(ctx context.Context) {
	if x.pool == nil {
		return
	}
	x.poolStart.Do(func() { x.maintainPool(ctx) })
}

func (x *X86Sim) maintainPool(ctx context.Context) {
	if x.pool.legacySize {
		x.log.Info("using session.warm_pool as backend.x86sim.pool.size", "event", "pool.legacy_size", "pool", x.pool.Name, "size", x.pool.Size)
	}
	ticker := time.NewTicker(config.Dur(x.pool.RefillEvery))
	defer ticker.Stop()
	last := ""
	for ctx.Err() == nil {
		state, output, done := x.refillPool(ctx)
		if state != last {
			if output != "" {
				x.log.Warn("x86sim pool maintenance", "event", "pool.state", "pool", x.pool.Name, "state", state, "output", output)
			} else {
				x.log.Info("x86sim pool maintenance", "event", "pool.state", "pool", x.pool.Name, "state", state)
			}
			last = state
		}
		if done {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (x *X86Sim) recoverOrphanedPoolLeases(ctx context.Context, members []x86simPoolMember) {
	sessions := store.Store{Root: x.pool.stateDir}
	for _, m := range members {
		id, graftdeck := strings.CutPrefix(m.Holder, poolHolderPrefix)
		if ctx.Err() != nil || m.State != "leased" || !graftdeck || !store.ValidID(id) {
			continue
		}
		warn := func(err error) {
			x.log.Warn("could not recover an orphaned x86sim pool lease", "event", "pool.orphan_recovery_failed", "pool", x.pool.Name, "device", m.Phone, "session_id", id, "err", err.Error())
		}
		s, err := sessions.Get(id)
		if err != nil {
			// An unreadable record could still belong to a live session.
			if _, statErr := os.Lstat(sessions.Dir(id)); !errors.Is(statErr, os.ErrNotExist) {
				warn(errors.Join(err, statErr))
				continue
			}
		} else if s.State.Live() {
			continue
		}
		release, cancel := context.WithTimeout(WithLeaseSession(ctx, id), x.pool.quick)
		err = x.releaseOwnedPoolDevice(release, m.Phone)
		cancel()
		if err != nil {
			warn(err)
			continue
		}
		x.log.Info("recovered an orphaned x86sim pool lease", "event", "pool.orphan_recovered", "pool", x.pool.Name, "device", m.Phone, "session_id", id)
	}
}

func (x *X86Sim) refillPool(ctx context.Context) (state, output string, done bool) {
	unlock, busy, err := store.TryLockFile(filepath.Join(x.pool.stateDir, ".x86sim-pool-"+x.pool.Name+".lock"))
	if err != nil {
		return "maintenance lock failed", err.Error(), false
	}
	if busy {
		return "another process is maintaining the pool", "", false
	}
	defer unlock()
	defer func() {
		if output == "" {
			x.pool.refillFailure.Store(nil)
		} else {
			reason := state + ": " + strings.TrimSpace(output)
			x.pool.refillFailure.Store(&reason)
		}
	}()

	owner, recorded := x.poolOwner()
	if x.pool.Size == 0 && !recorded {
		return "disabled", "", true
	}
	s, err := x.readPool(ctx)
	if err != nil {
		return "status failed", err.Error(), false
	}
	owned := recorded && x.matchesTemplate(ctx, owner, s)
	recoverEmpty := x.emptyPoolCanBeRecovered(s)
	if recorded && !owned && (recoverEmpty || s.Template == "" && len(s.Members) == 0 && s.Model == "" && s.WatchModel == "") {
		// The engine has no pool of this name at all (no template, no member): nothing of anyone's can be taken, so the
		// stale record is dropped and the pool is made again. On the Windows test PC (12 Dec 2026) a pool deleted after
		// a failed save stayed "ownership lost" for good and every session booted cold.
		x.log.Warn("x86sim pool is gone: making it again", "event", "pool.state", "pool", x.pool.Name)
		if state, output, done := x.disownPool(); !done {
			return state, output, false
		}
		owner, recorded = x86simPoolOwner{}, false
	}
	if recorded && !owned {
		return "template ownership lost", poolAdoption, false
	}
	if !owned && !recoverEmpty && (s.Template != "" || len(s.Members) != 0 || s.Model != "" || s.WatchModel != "") {
		return "configured pool name is in use", poolAdoption, false
	}
	if owned {
		x.recoverOrphanedPoolLeases(ctx, s.Members)
	}
	p := x.summarizePool(s)
	args := []string{"pool", "up", strconv.Itoa(x.pool.Size), "--pool", x.pool.Name, "--model", x.pool.Model}
	var runtimes []string
	limit := x.pool.up
	if p.Size == 0 {
		switch {
		case s.Template == "" && len(s.Members) == 0:
			return x.disownPool()
		case p.Leased > 0 || p.Filling > 0:
			return "waiting to remove pool", "", false
		}
		args = []string{"pool", "down", "--pool", x.pool.Name, "--delete"}
		limit = x.pool.quick
	} else {
		switch {
		case !recoverEmpty && (s.WatchModel != "" || s.Model != "" && s.Model != x.pool.Model):
			return "existing pool model differs from configuration", "", false
		case p.Ready+p.Filling+p.Leased >= p.Size:
			// 'up N' counts leased members toward N, so another invocation
			// cannot add a ready phone while those members are in use.
			return "at configured size", "", false
		case len(s.Limits.Waiting) != 0:
			return "waiting for other device starts", "", false
		}
		if owned && owner.OS != x.pool.OS {
			return "existing pool runtime differs from configuration", "", false
		}
		runtime := x.pool.OS
		if runtime == "" && owned {
			runtime = owner.AutoBuild
		}
		runtimes = []string{runtime}
		if !owned && x.pool.OS == "" {
			runtimes, err = x.installedPoolRuntimes(ctx)
			if err != nil {
				return "selecting pool runtime failed", err.Error(), false
			}
		}
		if recoverEmpty {
			out, code, err := x.poolCommand(ctx, x.pool.quick, "pool", "down", "--pool", x.pool.Name, "--delete")
			if err != nil || code != 0 {
				return "clearing empty pool failed", fmt.Sprintf("x86sim pool down (exit %d): %s %s", code, errString(err), strings.TrimSpace(out)), false
			}
			s.Model = ""
		}
		if !owned {
			// A new pool's template is made and recorded first, so the pool is Graftdeck's while x86sim boots its
			// members. Recorded only after pool up returned, a fresh install (Windows test PC, 15 Dec 2026) showed
			// "Cannot verify x86sim template ownership" for the minutes the first boot took, and a pool up that ran past
			// up_timeout would have left a pool that no refill adopts.
			fidelity := ""
			if want := x.wantFidelity(ctx); want != "" && want != x86simDefaultFidelity {
				fidelity = want
			}
			var runtime string
			owner, runtime, err = x.createPoolTemplate(ctx, fidelity, runtimes)
			if err != nil {
				return "creating pool template failed", err.Error(), false
			}
			owned = true
			runtimes = []string{runtime}
		}
		if owner.PendingFidelity != "" {
			if len(s.Members) != 0 || s.Model != "" {
				return "pool template is already in use", "The template was used before Graftdeck could set its fidelity.", false
			}
			if err := x.setPoolTemplateFidelity(ctx, owner); err != nil {
				return "setting pool template fidelity failed", err.Error(), false
			}
		}
	}
	var out, runtime string
	var code int
	if p.Size == 0 {
		out, code, err = x.poolCommand(ctx, limit, args...)
	} else {
		for _, runtime = range runtimes {
			command := slices.Clone(args)
			if runtime != "" {
				command = append(command, "--os", runtime)
			}
			out, code, err = x.poolCommand(ctx, limit, command...)
			// x86sim rejects the runtime before creating a template. Only that error permits trying another build.
			if err != nil || code != 1 || !strings.Contains(out, "x86sim pool: no iOS "+runtime+" runtime for "+x.pool.Model) {
				break
			}
		}
	}
	if err != nil {
		return args[1] + " failed", err.Error() + " " + tailStr(strings.TrimSpace(out), x.BuildTailBytes), false
	}
	if code != 0 {
		return fmt.Sprintf("%s exited %d", args[1], code), tailStr(strings.TrimSpace(out), x.BuildTailBytes), false
	}
	if p.Size == 0 {
		return x.disownPool()
	}
	if !owned {
		s, err := x.readPool(ctx)
		if err != nil {
			return "checking started pool failed", err.Error(), false
		}
		if s.Template == "" {
			return "checking started pool failed", "x86sim did not report a template", false
		}
		if _, err := x.recordTemplate(ctx, s.Template, runtime, ""); err != nil {
			return "recording pool ownership failed", err.Error(), false
		}
	}
	return "refill completed", "", false
}

func (x *X86Sim) emptyPoolCanBeRecovered(s x86simPoolStatus) bool {
	// x86sim status creates an empty record too, so a model-less failed up looks like a new pool.
	return x.pool.generatedName && s.Template == "" && len(s.Members) == 0 && s.WatchModel == ""
}

// Pool up boots and clones an existing template, so set non-default fidelity before its first invocation.
func (x *X86Sim) createPoolTemplate(ctx context.Context, fidelity string, runtimes []string) (x86simPoolOwner, string, error) {
	template := x.pool.Name + "-template"
	var failure error
	for _, runtime := range runtimes {
		args := []string{"device", "create", "--model", x.pool.Model, "--ios", runtime, template}
		out, code, err := x.poolCommand(ctx, x.pool.up, args...)
		if err != nil {
			return x86simPoolOwner{}, "", err
		}
		if code == 0 {
			// Persist ownership before setting fidelity so the next refill can retry a failed setter.
			owner, err := x.recordTemplate(ctx, template, runtime, fidelity)
			return owner, runtime, err
		}
		failure = fmt.Errorf("x86sim device create exited %d: %s", code, strings.TrimSpace(out))
		if !strings.Contains(out, "device create: --ios one of:") && !strings.Contains(out, "does not support "+x.pool.Model+" (Apple's simulator refuses it too)") {
			break
		}
	}
	return x86simPoolOwner{}, "", failure
}

func (x *X86Sim) setPoolTemplateFidelity(ctx context.Context, owner x86simPoolOwner) error {
	_, code, err := x.poolCommand(ctx, x.pool.quick, "--phone", owner.Template, "fidelity", owner.PendingFidelity)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("x86sim fidelity exited %d", code)
	}
	owner.PendingFidelity = ""
	return x.writePoolOwner(owner)
}

func (x *X86Sim) disownPool() (state, output string, done bool) {
	if err := os.Remove(x.poolOwnershipPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "forgetting removed pool failed", err.Error(), false
	}
	return "removed", "", true
}

// takeWait is how long a take waits: the configured wait when no member is free but one is being reset (or booting
// after a reset), else 0 (nothing to wait for: all leased, or one is free).
func takeWait(s x86simPoolStatus, wait time.Duration) time.Duration {
	if wait < time.Second {
		return 0
	}
	resetting := false
	for _, m := range s.Members {
		if m.free() {
			return 0
		}
		resetting = resetting || m.State == "resetting" || (m.State == "free" && !m.Ready && !m.Hung)
	}
	if !resetting {
		return 0
	}
	return wait
}

// PoolResetMode is the reset the next take asks for: the configured mode within a confirmed single organization,
// erase otherwise.
func (x *X86Sim) PoolResetMode() string {
	if x.pool == nil {
		return "erase"
	}
	mode, _ := x.poolReset()
	return mode
}
