package backend

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/graftdeck/graftdeck/internal/logx"
)

// The console serial and group can be reused. The reservation's file identities distinguish a replacement AVD,
// and the lease distinguishes consecutive sessions on a pool device. Transport IDs can change across reconnects.
type androidFingerprintOwner struct {
	Device       string         `json:"device"`
	Serial       string         `json:"serial"`
	Instance     string         `json:"instance"`
	AVD          emulatorFileID `json:"avd"`
	Registration emulatorFileID `json:"registration"`
	Lease        string         `json:"lease"`
	User         string         `json:"user"`
}

type androidFingerprintPINRecord struct {
	Owner androidFingerprintOwner `json:"owner"`
	State string                  `json:"state"`
}

const (
	androidPINPending   = "pending"
	androidPINConfirmed = "confirmed"
)

func (a *Android) androidFingerprintUser(ctx context.Context, t string) (string, error) {
	out, err := a.output(ctx, "read Android fingerprint user", a.guest(t, "am", "get-current-user"))
	if err != nil {
		return "", androidUICommandError("read the current Android user for biometrics", err)
	}
	user, err := strconv.ParseUint(out, 10, 31)
	if err != nil || strconv.FormatUint(user, 10) != out {
		return "", errors.New("Android did not report a valid current user for biometrics")
	}
	return out, nil
}

func (a *Android) androidFingerprintOwner(ctx context.Context, d Device, t string) (androidFingerprintOwner, error) {
	user, err := a.androidFingerprintUser(ctx, t)
	if err != nil {
		return androidFingerprintOwner{}, err
	}
	return a.androidFingerprintDevice(ctx, d, user)
}

func (a *Android) androidFingerprintDevice(ctx context.Context, d Device, user string) (androidFingerprintOwner, error) {
	lease := d.ID
	spares, err := a.readSpareRecords()
	if err != nil {
		return androidFingerprintOwner{}, err
	}
	if spare, pooled := spares[d.ID]; pooled {
		if spare.Session == "" || spare.Ending {
			return androidFingerprintOwner{}, errAndroidLeaseEnded
		}
		lease = spare.Session
	}
	if session := leaseSession(ctx); session != "" && a.group(session) != lease {
		return androidFingerprintOwner{}, errAndroidLeaseEnded
	}
	home, err := (emulatorVM{a}).home()
	if err != nil {
		return androidFingerprintOwner{}, err
	}
	reservation, err := readReservation(emulatorControl(home, d.ID))
	if err != nil {
		return androidFingerprintOwner{}, fmt.Errorf("read Android fingerprint device reservation: %w", err)
	}
	if err := reservation.verify(ctx, home, d.ID); err != nil {
		return androidFingerprintOwner{}, err
	}
	serial, _ := a.addresses.Load(d.ID)
	if serial != emulatorSerial(reservation.Port) {
		return androidFingerprintOwner{}, errors.New("Android Emulator serial changed while identifying the fingerprint device")
	}
	return androidFingerprintOwner{
		Device: d.ID, Serial: emulatorSerial(reservation.Port), Instance: reservation.Instance,
		AVD: reservation.AVD, Registration: reservation.Registration, Lease: lease, User: user,
	}, nil
}

func (a *Android) androidFingerprintPINPath(owner androidFingerprintOwner) string {
	key, _ := json.Marshal(owner) // contains only strings and integer file identities
	return filepath.Join(a.androidFingerprintPINDir(owner.Device), fmt.Sprintf("%x.json", sha256.Sum256(key)))
}

func (a *Android) androidFingerprintPINDir(device string) string {
	return filepath.Join(a.state, device+".fingerprint-pins")
}

func (a *Android) readAndroidFingerprintPIN(owner androidFingerprintOwner) (string, error) {
	path := a.androidFingerprintPINPath(owner)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read Android fingerprint PIN ownership: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() > androidCommandBytes {
		return "", errors.New("invalid Android fingerprint PIN ownership record")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read Android fingerprint PIN ownership: %w", err)
	}
	var record androidFingerprintPINRecord
	if json.Unmarshal(data, &record) != nil || record.Owner != owner ||
		(record.State != androidPINPending && record.State != androidPINConfirmed) {
		return "", errors.New("invalid Android fingerprint PIN ownership record")
	}
	return record.State, nil
}

// The device lock covers these updates. A complete, synced pending record must precede any request to set a PIN.
func (a *Android) writeAndroidFingerprintPIN(owner androidFingerprintOwner, state string) error {
	data, err := json.Marshal(androidFingerprintPINRecord{Owner: owner, State: state})
	if err != nil {
		return err
	}
	dir := a.androidFingerprintPINDir(owner.Device)
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	f, err := os.CreateTemp(dir, ".pin-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(data)
	if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), a.androidFingerprintPINPath(owner)); err != nil {
		return err
	}
	// The first pending record creates the device directory. Sync both directory entries before the PIN can change.
	return errors.Join(syncAndroidFingerprintPINDir(dir), syncAndroidFingerprintPINDir(a.state))
}

func (a *Android) removeAndroidFingerprintPIN(owner androidFingerprintOwner) error {
	err := os.Remove(a.androidFingerprintPINPath(owner))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err == nil {
		err = syncAndroidFingerprintPINDir(a.androidFingerprintPINDir(owner.Device))
	}
	if err != nil {
		return fmt.Errorf("remove Android fingerprint PIN ownership: %w", err)
	}
	return nil
}

func syncAndroidFingerprintPINDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

// The caller holds the device lock and has already removed the private AVD.
func (a *Android) forgetAndroidFingerprintPINs(device string) error {
	if !a.cfg.IsEmulator() {
		return nil
	}
	dir := a.androidFingerprintPINDir(device)
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("remove retired Android fingerprint PIN records: %w", err)
	}
	return nil
}

func androidCredentialMismatch(out string) bool {
	return strings.Contains(out, "didn't match") || strings.Contains(out, "has a lock credential") ||
		strings.Contains(out, "Credential can't be null or empty") || strings.Contains(out, "Profile uses unified challenge")
}

func (a *Android) verifyAndroidFingerprintPIN(ctx context.Context, t string, owner androidFingerprintOwner, old ...string) (bool, error) {
	args := append([]string{"verify", "--user", owner.User}, old...)
	out, err := a.output(ctx, "verify fingerprint PIN", a.guest(t, "locksettings", args...)+" 2>&1")
	switch {
	case err == nil && out == "Lock credential verified successfully":
		return true, nil
	case strings.Contains(out, "user has no password"):
		return false, nil
	case androidCredentialMismatch(out):
		return false, errAndroidForeignCredential
	case err != nil:
		return false, androidUICommandError("verify the fingerprint PIN", err)
	default:
		return false, errors.New("Android did not confirm the fingerprint PIN")
	}
}

// ensureAndroidFingerprintPIN reports whether a failed enrollment must reconcile and roll back its set-pin attempt.
func (a *Android) ensureAndroidFingerprintPIN(ctx context.Context, t string, owner androidFingerprintOwner) (bool, error) {
	state, err := a.readAndroidFingerprintPIN(owner)
	if err != nil {
		return false, err
	}
	if state == androidPINPending {
		return false, a.pendingAndroidFingerprintPINError(owner)
	}
	if state != "" {
		verified, err := a.verifyAndroidFingerprintPIN(ctx, t, owner, "--old", androidFingerprintPIN)
		switch {
		case errors.Is(err, errAndroidForeignCredential):
			return false, errors.Join(err, a.removeAndroidFingerprintPIN(owner))
		case err != nil:
			return false, err
		case verified:
			return false, nil
		}
		if err := a.removeAndroidFingerprintPIN(owner); err != nil {
			return false, err
		}
	}

	// Verify with an empty old credential before recording ownership. A successful verify with 1111 would
	// also match an independently configured PIN and would say nothing about who set it.
	empty, err := a.verifyAndroidFingerprintPIN(ctx, t, owner)
	if err != nil {
		return false, err
	}
	if !empty {
		return false, errors.New("Android did not confirm an empty screen lock credential")
	}
	if err := a.writeAndroidFingerprintPIN(owner, androidPINPending); err != nil {
		return false, errors.Join(fmt.Errorf("record pending Android fingerprint PIN ownership: %w", err), a.removeAndroidFingerprintPIN(owner))
	}
	if err := ctx.Err(); err != nil {
		return false, errors.Join(err, a.removeAndroidFingerprintPIN(owner))
	}

	a.forgetUIRefs(owner.Device)
	out, err := a.output(ctx, "set fingerprint PIN", a.guest(t, "locksettings", "set-pin", "--user", owner.User, androidFingerprintPIN)+" 2>&1")
	switch {
	case err == nil && out == "Pin set to '"+androidFingerprintPIN+"'":
		return true, a.confirmAndroidFingerprintPIN(owner)
	case androidCredentialMismatch(out):
		// Android explicitly refused the change. A credential may have been set after the empty check.
		return false, errors.Join(errAndroidForeignCredential, a.removeAndroidFingerprintPIN(owner))
	case err != nil:
		return true, androidUICommandError("set the fingerprint PIN", err)
	default:
		return true, errors.New("Android did not confirm setting the fingerprint PIN")
	}
}

func (a *Android) confirmAndroidFingerprintPIN(owner androidFingerprintOwner) error {
	if err := a.writeAndroidFingerprintPIN(owner, androidPINConfirmed); err != nil {
		return fmt.Errorf("confirm Android fingerprint PIN ownership: %w", err)
	}
	logx.For("android").Info("confirmed the Android fingerprint PIN", "event", "android.biometric.pin_set", "device", owner.Device, "user", owner.User)
	return nil
}

func (a *Android) rollbackAndroidFingerprintPIN(ctx context.Context, d Device, owner androidFingerprintOwner) error {
	t, err := a.transport(ctx, d)
	if err != nil {
		return err
	}
	current, err := a.androidFingerprintDevice(ctx, d, owner.User)
	if err != nil {
		return err
	}
	if current != owner {
		return errors.New("Android fingerprint PIN device or lease changed before rollback")
	}
	return a.clearAndroidFingerprintPIN(ctx, t, owner, true)
}

func (a *Android) pendingAndroidFingerprintPINError(owner androidFingerprintOwner) error {
	return fmt.Errorf("unconfirmed Graftdeck fingerprint PIN for Android user %s: inspect or remove the screen lock manually in Android Settings, then remove the pending ownership file %q before retrying enrollment", owner.User, a.androidFingerprintPINPath(owner))
}

func (a *Android) clearAndroidFingerprintPIN(ctx context.Context, t string, owner androidFingerprintOwner, sameAttempt bool) error {
	state, err := a.readAndroidFingerprintPIN(owner)
	if err != nil {
		return err
	}
	if state == "" {
		return fmt.Errorf("no Graftdeck-owned lock credential on this device for Android user %s", owner.User)
	}
	if state == androidPINPending && !sameAttempt {
		return a.pendingAndroidFingerprintPINError(owner)
	}
	verified, err := a.verifyAndroidFingerprintPIN(ctx, t, owner, "--old", androidFingerprintPIN)
	switch {
	case errors.Is(err, errAndroidForeignCredential):
		return errors.Join(err, a.removeAndroidFingerprintPIN(owner))
	case err != nil:
		return err // An indeterminate result leaves the record available for retry.
	case !verified:
		return a.removeAndroidFingerprintPIN(owner)
	}

	if state == androidPINPending {
		if err := a.confirmAndroidFingerprintPIN(owner); err != nil {
			return err
		}
	}
	a.forgetUIRefs(owner.Device)
	out, err := a.output(ctx, "clear fingerprint PIN", a.guest(t, "locksettings", "clear", "--user", owner.User, "--old", androidFingerprintPIN)+" 2>&1")
	switch {
	case androidCredentialMismatch(out):
		return errors.Join(errAndroidForeignCredential, a.removeAndroidFingerprintPIN(owner))
	case strings.Contains(out, "user has no password"), err == nil && out == "Lock credential cleared":
		logx.For("android").Info("cleared the Android fingerprint PIN", "event", "android.biometric.pin_cleared", "device", owner.Device, "user", owner.User)
		return a.removeAndroidFingerprintPIN(owner)
	case err != nil:
		return androidUICommandError("clear the fingerprint PIN", err)
	default:
		return errors.New("Android did not confirm clearing the fingerprint PIN")
	}
}
