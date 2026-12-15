package backend

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/logx"
)

const (
	nfcHelperPackage = "dev.graftdeck.nfchelper"
	nfcHelperDigest  = "7ac391d7d6d2c325802b95c193e5236aa03808d413990e9eebae5eae0daf7c17"
	nfcHelperSource  = "helper"
	nfcAppSource     = "app-reported"

	// Leave room for the shell service and command framing in ADB's 16-bit request.
	nfcHelperArgumentLimit = 60 << 10
	nfcLogLineLimit        = 256
	nfcChunkSize           = 1536                           // 2048 base64 characters, below logcat's per-entry limit
	nfcMaxWireSize         = nfcPayloadLimit + 16*(7+2*255) // record headers, types and IDs
	nfcMaxWriteChunks      = (nfcMaxWireSize + nfcChunkSize - 1) / nfcChunkSize
)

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
	tag.helperUID, err = a.appUID(ctx, transport, nfcHelperPackage, "--user", "current")
	if err != nil {
		return err
	}
	tag.appUID, err = a.appUID(ctx, transport, tag.pkg, "--user", "current")
	if err != nil {
		return err
	}
	if tag.helperUID == tag.appUID {
		return NFCArgumentError{errors.New("Emulator NFC target must have a different UID from the helper")}
	}
	if err := a.removeNFC(ctx, d, previous); err != nil {
		return err
	}
	tag.markPresented(duration)
	argument, err := nfcHelperArgument(tag.spec)
	if err != nil {
		return err
	}
	line := a.guest(transport, "am", "start", "-W", "-n", nfcHelperPackage+"/.Present",
		"--es", "target", tag.pkg, "--es", "tag", argument)

	// Dispatch can succeed even if the ADB reply is canceled. Keep the tag
	// available to expiry and the next request once dispatch has been attempted.
	tag.timer = time.AfterFunc(time.Until(tag.shown.ExpiresAt), func() {
		a.expireEmulatorNFC(d, tag)
	})
	a.nfcTags.Store(d.ID, tag)
	out, err := a.output(ctx, "present Emulator NFC tag", line)
	if err != nil {
		return err
	}
	if !slices.Contains(strings.Split(out, "\n"), "Status: ok") {
		return fmt.Errorf("Android NFC helper did not start: %s", truncate(out, 600))
	}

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
		received := tag.delivered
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

func nfcHelperArgument(spec nfcTagSpec) (string, error) {
	data, err := json.Marshal(spec)
	if err != nil {
		return "", err
	}
	if base64.RawURLEncoding.EncodedLen(len(data)) > nfcHelperArgumentLimit {
		return "", NFCArgumentError{errors.New("encoded NFC tag exceeds the 60 KiB Emulator helper argument limit")}
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

func (a *Android) refreshEmulatorNFC(ctx context.Context, d Device, tag *androidNFCTag) error {
	if tag.removed.Load() {
		return nil
	}
	if !time.Now().Before(tag.shown.ExpiresAt) {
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
	out, err := a.output(ctx, "read Emulator NFC events", "exec "+a.adbArgs("-t", transport,
		// -d and the tag filter, then the last lines here: logcat's -t counts the buffer before the filter, so on a
		// busy device the app's write fell outside the last 256 lines and never arrived (a Windows 11 test PC, 15 Dec 2026).
		"logcat", "-d", "-b", "main", "-v", "threadtime", "-v", "uid", "-v", "usec", "-s", "GraftdeckNFC:I"))
	if err != nil {
		return err
	}
	tag.ingestNFCLogcat(out)
	return nil
}

// UID is part of logcat's prefix, outside the message supplied by the app.
var nfcLogcatLine = regexp.MustCompile(`^\S+\s+\S+\s+([0-9]+|u[0-9]+_a[0-9]+)\s+[0-9]+\s+[0-9]+\s+I\s+GraftdeckNFC\s*:\s*(\{.*\})$`)

func nfcLogUID(value string) string {
	user, app, named := strings.Cut(value, "_a")
	if !named {
		return value
	}
	userID, userErr := strconv.ParseUint(strings.TrimPrefix(user, "u"), 10, 32)
	appID, appErr := strconv.ParseUint(app, 10, 32)
	if userErr != nil || appErr != nil || appID >= 90000 {
		return ""
	}
	return strconv.FormatUint(userID*100000+10000+appID, 10)
}

type nfcLogEvent struct {
	nfcEvent
	WriteID string `json:"write_id"`
	Index   *int   `json:"index"`
	Total   int    `json:"total"`
	Data    string `json:"data"`
}

func (t *androidNFCTag) ingestNFCLogcat(out string) {
	var hashes [][32]byte
	var events []nfcLogEvent
	lines := strings.Split(strings.TrimSpace(out), "\n")
	for _, line := range lines[max(0, len(lines)-nfcLogLineLimit):] {
		parts := nfcLogcatLine.FindStringSubmatch(strings.TrimSpace(line))
		if len(parts) == 0 {
			continue
		}
		uid := nfcLogUID(parts[1])
		if uid == "" {
			continue
		}
		var source string
		switch uid {
		case t.helperUID:
			source = nfcHelperSource
		case t.appUID:
			source = nfcAppSource
		default:
			continue
		}
		var event nfcLogEvent
		if json.Unmarshal([]byte(parts[2]), &event) != nil || event.ID != t.spec.ID {
			continue
		}
		event.Source = source
		hashes = append(hashes, sha256.Sum256([]byte(line)))
		events = append(events, event)
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	// Successive dumps can overlap even after logcat rotates.
	overlap := min(len(t.logLines), len(hashes))
	for !slices.Equal(t.logLines[len(t.logLines)-overlap:], hashes[:overlap]) {
		overlap--
	}
	for _, event := range events[overlap:] {
		t.ingestNFCLogEvent(event)
	}
	t.logLines = hashes
}

func (t *androidNFCTag) ingestNFCLogEvent(log nfcLogEvent) {
	event := nfcEvent{Event: log.Event, Source: log.Source, Package: t.pkg}
	if log.Source == nfcHelperSource {
		switch log.Event {
		case "delivered":
			if log.Package != t.pkg {
				return
			}
			event.Activity, event.Action = log.Activity, log.Action
		case "error":
			event.Error = log.Error
		default:
			return
		}
	} else {
		switch log.Event {
		case "library":
		case "error":
			event.Error = log.Error
		case "transceive":
			event.Command, event.Response = log.Command, log.Response
		case "write":
			if log.NDEF == nil {
				return
			}
			message, err := encodeNDEF(*log.NDEF)
			if err != nil || len(message)+2 > *t.spec.MaxSize {
				return
			}
			event.NDEF, event.Bytes = log.NDEF, new(len(message))
		case "write_chunk":
			raw, complete := t.writeChunks.add(log)
			if !complete || len(raw)+2 > *t.spec.MaxSize {
				return
			}
			records, err := decodeNDEF(raw)
			if err != nil {
				return
			}
			if _, err := encodeNDEF(records); err != nil {
				return
			}
			event.Event, event.NDEF, event.Bytes = "write", &records, new(len(raw))
		default:
			return
		}
	}
	t.addEventLocked(event)
}

type nfcWriteChunks struct {
	id          string
	next, total int
	data        []byte
}

func (w *nfcWriteChunks) add(log nfcLogEvent) ([]byte, bool) {
	if log.Index == nil || len(log.WriteID) != 36 || log.Total < 1 || log.Total > nfcMaxWriteChunks ||
		*log.Index < 0 || *log.Index >= log.Total || len(log.Data) > base64.StdEncoding.EncodedLen(nfcChunkSize) {
		return nil, false
	}
	part, err := base64.StdEncoding.Strict().DecodeString(log.Data)
	if err != nil || len(part) == 0 || (*log.Index < log.Total-1 && len(part) != nfcChunkSize) {
		return nil, false
	}
	if *log.Index == 0 {
		*w = nfcWriteChunks{id: log.WriteID, total: log.Total}
	}
	if w.id != log.WriteID || w.total != log.Total || w.next != *log.Index || len(w.data)+len(part) > nfcMaxWireSize {
		return nil, false
	}
	w.data = append(w.data, part...)
	w.next++
	if w.next < w.total {
		return nil, false
	}
	data := w.data
	*w = nfcWriteChunks{}
	return data, true
}
