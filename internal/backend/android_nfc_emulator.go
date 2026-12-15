package backend

import (
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/logx"
)

const nfcHelperPackage = "dev.graftdeck.nfchelper"
const nfcHelperDigest = "7ac391d7d6d2c325802b95c193e5236aa03808d413990e9eebae5eae0daf7c17"

//go:embed assets/nfc-helper.apk
var nfcHelperAPK []byte

func (a *Android) installNFCHelper(ctx context.Context, transport string) error {
	if digest := a.androidInstalledAPKDigest(ctx, transport, nfcHelperPackage); strings.EqualFold(digest, nfcHelperDigest) {
		return nil
	}
	f, err := os.CreateTemp("", "graftdeck-nfc-*.apk")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(nfcHelperAPK)
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	out, err := a.output(ctx, "install NFC helper", a.installAPK(transport, f.Name()))
	return adbSuccess("install NFC helper", out, err)
}

func (a *Android) presentEmulatorNFC(ctx context.Context, d Device, tag, previous *androidNFCTag, duration time.Duration) error {
	if tag.pkg == "" {
		app, err := a.ForegroundApp(ctx, d)
		if err != nil {
			return err
		}
		tag.pkg = app.ID
		if tag.pkg == "" {
			return NFCArgumentError{errors.New("NFC tag presentation needs an Android app package. Launch an app or supply package")}
		}
	}
	transport, err := a.transport(ctx, d)
	if err != nil {
		return err
	}
	if err := a.installNFCHelper(ctx, transport); err != nil {
		return err
	}
	if err := a.removeNFC(ctx, d, previous); err != nil {
		return err
	}
	data, err := json.Marshal(tag.spec)
	if err != nil {
		return err
	}
	line := a.guest(transport, "am", "start", "-W", "-n", nfcHelperPackage+"/.Present",
		"--es", "target", tag.pkg, "--es", "tag", base64.RawURLEncoding.EncodeToString(data))
	out, err := a.output(ctx, "present Emulator NFC tag", line)
	if err != nil {
		return err
	}
	if !slices.Contains(strings.Split(out, "\n"), "Status: ok") {
		return fmt.Errorf("Android NFC helper did not start: %s", truncate(out, 600))
	}

	tag.markPresented(duration)
	tag.timer = time.AfterFunc(time.Until(tag.shown.ExpiresAt), func() {
		a.expireEmulatorNFC(d, tag)
	})
	a.nfcTags.Store(d.ID, tag)
	// am start waits for the helper's activity. The library broadcast follows when the helper finishes.
	end := time.Now().Add(2 * time.Second)
	if tag.shown.ExpiresAt.Before(end) {
		end = tag.shown.ExpiresAt
	}
	for {
		if err := a.readNFCLogcat(ctx, transport, tag); err != nil {
			return err
		}
		tag.mu.Lock()
		received := slices.ContainsFunc(tag.events, func(e nfcEvent) bool { return e.Event == "library" })
		tag.mu.Unlock()
		if received || !time.Now().Before(end) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(min(100*time.Millisecond, time.Until(end))):
		}
	}
}

func (a *Android) refreshEmulatorNFC(ctx context.Context, d Device, tag *androidNFCTag) error {
	if !tag.removed.Load() && !time.Now().Before(tag.shown.ExpiresAt) {
		return a.removeEmulatorNFC(ctx, d, tag)
	}
	transport, err := a.transport(ctx, d)
	if err != nil {
		return err
	}
	return a.readNFCLogcat(ctx, transport, tag)
}

func (a *Android) removeEmulatorNFC(ctx context.Context, d Device, tag *androidNFCTag) error {
	transport, err := a.transport(ctx, d)
	if err != nil {
		return err
	}
	line := a.guest(transport, "am", "broadcast", "-p", tag.pkg, "-a", "dev.graftdeck.nfc.REMOVE", "--es", "id", tag.spec.ID)
	out, err := a.output(ctx, "remove Emulator NFC tag", line)
	if err != nil {
		return err
	}
	if !strings.Contains(out, "Broadcast completed:") {
		return fmt.Errorf("Android NFC remove broadcast failed: %s", truncate(out, 600))
	}
	tag.removed.Store(true)
	if tag.timer != nil {
		tag.timer.Stop()
	}
	return a.readNFCLogcat(ctx, transport, tag)
}

func (a *Android) expireEmulatorNFC(d Device, tag *androidNFCTag) {
	ctx, cancel := context.WithTimeout(WithLeaseSession(context.Background(), tag.lease), 15*time.Second)
	defer cancel()
	unlock, err := a.lock(ctx, d.ID, true)
	if err == nil {
		defer unlock()
		current, _ := a.nfcTags.Load(d.ID)
		if current != tag || tag.removed.Load() {
			return
		}
		err = a.removeEmulatorNFC(ctx, d, tag)
	}
	if err != nil && !errors.Is(err, errAndroidLeaseEnded) {
		logx.For("android").Warn("could not finish expiring the Emulator NFC tag",
			"event", "android.nfc.expiry_error", "id", tag.spec.ID, "err", err.Error())
	}
}

func (a *Android) readNFCLogcat(ctx context.Context, transport string, tag *androidNFCTag) error {
	out, err := a.output(ctx, "read Emulator NFC events", a.guest(transport, "logcat", "-d", "-v", "raw", "-s", "GraftdeckNFC:I"))
	if err != nil {
		return err
	}
	var lines []string
	var events []nfcEvent
	for line := range strings.SplitSeq(out, "\n") {
		var event nfcEvent
		if json.Unmarshal([]byte(line), &event) == nil && event.ID == tag.spec.ID && event.Event != "" {
			lines = append(lines, line)
			events = append(events, event)
		}
	}
	tag.mu.Lock()
	defer tag.mu.Unlock()
	// Each dump includes earlier events. The tail of the previous dump may survive a logcat ring rotation.
	overlap := min(len(tag.logLines), len(lines))
	for !slices.Equal(tag.logLines[len(tag.logLines)-overlap:], lines[:overlap]) {
		overlap--
	}
	now := time.Now().UTC()
	for _, event := range events[overlap:] {
		event.Time = now
		tag.events = append(tag.events, event)
	}
	tag.logLines = lines
	return nil
}
