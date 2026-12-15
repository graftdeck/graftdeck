package backend

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/logx"
)

const (
	// NFCPanelTagTool uses the tag operation with the panel's status shape.
	NFCPanelTagTool   = "nfc_panel_tag"
	nfcHostNote       = "NFC needs the Android engine on the Graftdeck host (backend.android.shell is remote)"
	nfcPhoneNote      = "Real hardware NFC needs a real tag or reader"
	nfcCuttlefishNote = "Cuttlefish supports Type 4 tags and HCE APDUs over Casimir on Android 15+"
	nfcEmulatorNote   = "Android Emulator supports NFC intents. Tag I/O needs the graftdeck-nfc library in the app. HCE APDUs require Cuttlefish (Android 15+)"
	NFCIOSNote        = "iOS NFC is unsupported. Use Android Cuttlefish for Type 4 tags and HCE APDUs or the Android Emulator for tag delivery"
)

type NFCArgumentError struct{ Err error }

func (e NFCArgumentError) Error() string { return e.Err.Error() }
func (e NFCArgumentError) Unwrap() error { return e.Err }

func androidNFCTools() []androidTool {
	return []androidTool{
		{ToolDef{Name: "nfc_tag", Description: "Present, remove or check an NFC tag. " + nfcCuttlefishNote + ". " + nfcEmulatorNote + ". " +
			nfcPhoneNote + ". " + NFCIOSNote + ".",
			InputSchema: schema(`{"type":"object","properties":{"action":{"type":"string","enum":["present","remove","status"]},"seconds":{"type":"integer","minimum":1,"maximum":300,"default":30},"package":{"type":"string","description":"Emulator target package. Defaults to the session app"},"tag":{"type":"object","properties":{"uid":{"type":"string"},"tech":{"type":"array","items":{"type":"string"}},"ndef":{"type":"array","maxItems":16,"items":{"type":"object","properties":{"kind":{"type":"string","enum":["text","uri","mime","external"]},"text":{"type":"string"},"lang":{"type":"string","maxLength":8},"uri":{"type":"string","maxLength":2048},"mime":{"type":"string"},"type":{"type":"string"},"data_base64":{"type":"string"}},"required":["kind"]}},"writable":{"type":"boolean","default":true},"max_size":{"type":"integer","minimum":64,"maximum":32767,"default":2048}}}},"required":["action"]}`)}, prepareNFCTag(false)},
		{ToolDef{Name: "nfc_apdu", Description: "Send APDUs to a HostApduService on Cuttlefish (Android 15+) with the screen on. " +
			"Emulator supports tag intents and library tag I/O only. " + nfcPhoneNote + ". " + NFCIOSNote + ".",
			InputSchema: schema(`{"type":"object","properties":{"apdus":{"type":"array","minItems":1,"maxItems":32,"items":{"type":"string","minLength":8,"maxLength":522}},"aid":{"type":"string","description":"Optional hex application ID to select before sending APDUs"}},"required":["apdus"]}`)}, prepareNFCAPDUs},
	}
}

// NFCDeviceTools allows MCP to describe NFC even on installations with only iOS configured.
func NFCDeviceTools() []ToolDef {
	tools := androidNFCTools()
	return []ToolDef{tools[0].def, tools[1].def}
}

const (
	nfcEventLimit      = 64
	nfcEventBytesLimit = 128 << 10
)

type nfcEvent struct {
	Time     time.Time    `json:"time"`
	ID       string       `json:"id"`
	LastTime *time.Time   `json:"last_time,omitempty"`
	Count    uint64       `json:"count,omitempty"`
	Source   string       `json:"source,omitempty"`
	Event    string       `json:"event"`
	Package  string       `json:"package,omitempty"`
	Activity string       `json:"activity,omitempty"`
	Action   string       `json:"action,omitempty"`
	Command  string       `json:"command,omitempty"`
	Response string       `json:"response,omitempty"`
	Error    string       `json:"error,omitempty"`
	NDEF     *[]nfcRecord `json:"ndef,omitempty"`
	Bytes    *int         `json:"bytes,omitempty"`
}

type nfcWrite struct {
	Time   time.Time   `json:"time"`
	Source string      `json:"source,omitempty"`
	NDEF   []nfcRecord `json:"ndef"`
}

type nfcShownTag struct {
	ID          string      `json:"id"`
	UID         string      `json:"uid"`
	NDEF        []nfcRecord `json:"ndef"`
	Writable    bool        `json:"writable"`
	PresentedAt time.Time   `json:"presented_at"`
	ExpiresAt   time.Time   `json:"expires_at"`
}

type nfcSupport struct {
	Tag   bool `json:"tag"`
	APDU  bool `json:"apdu"`
	TagIO bool `json:"tag_io"`
}

type nfcStatus struct {
	Engine    string       `json:"engine"`
	Supported nfcSupport   `json:"supported"`
	Note      string       `json:"note"`
	Tag       *nfcShownTag `json:"tag"`
	Events    []nfcEvent   `json:"events"`
	Writes    []nfcWrite   `json:"writes"`
}

// nfcTagResult is device_nfc_tag's answer to an agent (MCP, the WebDriver gateway). Supported and Note say what this
// engine can do, as the panel's status does, so an agent need not learn it by a failed call.
type nfcTagResult struct {
	Engine    string     `json:"engine"`
	Supported nfcSupport `json:"supported"`
	Note      string     `json:"note,omitempty"`
	Delivered string     `json:"delivered"`
	ID        string     `json:"id"`
	Events    []nfcEvent `json:"events"`
	Writes    []nfcWrite `json:"writes"`
}

type androidNFCTag struct {
	spec       nfcTagSpec
	shown      nfcShownTag
	lease, pkg string
	cancel     context.CancelFunc // RF listener
	done       chan struct{}
	firstRead  chan struct{}
	rfErr      error       // published when done closes
	timer      *time.Timer // Emulator expiry, set before publishing the tag
	removed    atomic.Bool

	mu          sync.Mutex // protects event and delivery state
	events      []nfcHistoryEvent
	eventBytes  int
	delivered   bool // helper confirmed intent delivery
	logLines    [][32]byte
	helperUID   string
	appUID      string
	writeChunks nfcWriteChunks
}

type nfcHistoryEvent struct {
	nfcEvent
	size int
}

func (t *androidNFCTag) addEvent(event nfcEvent) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.addEventLocked(event)
}

func (t *androidNFCTag) addEventLocked(event nfcEvent) {
	event.Time, event.ID = time.Now().UTC(), t.spec.ID
	if event.Event == "delivered" && event.Source == nfcHelperSource {
		t.delivered = true
	}
	if event.Event == "write" && event.NDEF != nil && t.shown.Writable {
		t.shown.NDEF = *event.NDEF
	}
	if event.Event == "read" {
		event.Count, event.LastTime = 1, new(event.Time)
	}
	var previousSize int
	if n := len(t.events); n > 0 && event.Event == "read" {
		last := t.events[n-1]
		if last.Event == "read" && last.Source == event.Source && last.Bytes != nil && event.Bytes != nil && *last.Bytes == *event.Bytes {
			event.Count, event.Time = last.Count+1, last.Time
			previousSize = last.size
		}
	}
	encoded, err := json.Marshal(event)
	if err != nil || len(encoded)+1 > nfcEventBytesLimit {
		return
	}
	size := len(encoded) + 1
	if previousSize != 0 {
		t.events[len(t.events)-1] = nfcHistoryEvent{}
		t.events = t.events[:len(t.events)-1]
		t.eventBytes -= previousSize
	}
	for len(t.events) >= nfcEventLimit || t.eventBytes+size > nfcEventBytesLimit {
		t.eventBytes -= t.events[0].size
		t.events[0] = nfcHistoryEvent{}
		t.events = t.events[1:]
	}
	t.events = append(t.events, nfcHistoryEvent{event, size})
	t.eventBytes += size
}

func (t *androidNFCTag) active() bool {
	select {
	case <-t.done:
		return false
	default:
		return !t.removed.Load() && time.Now().Before(t.shown.ExpiresAt)
	}
}

func (t *androidNFCTag) stopRF() {
	if t.cancel != nil {
		t.cancel()
		<-t.done
	}
}

// discardNFC is called with the device lock before a device is stopped or its lease is reset.
func (a *Android) discardNFC(device string) {
	if value, ok := a.nfcTags.LoadAndDelete(device); ok {
		tag := value.(*androidNFCTag)
		if tag.timer != nil {
			tag.timer.Stop()
		}
		tag.stopRF()
	}
}

func (a *Android) nfcStatus() nfcStatus {
	status := nfcStatus{Engine: config.AndroidCuttlefish, Note: nfcCuttlefishNote, Supported: nfcSupport{true, true, true},
		Events: []nfcEvent{}, Writes: []nfcWrite{}}
	switch {
	case a.cfg.IsPhysical():
		status.Engine, status.Note, status.Supported = config.AndroidPhysicalEngine, nfcPhoneNote, nfcSupport{}
	case a.cfg.IsEmulator():
		status.Engine, status.Note, status.Supported = config.AndroidEmulatorEngine, nfcEmulatorNote, nfcSupport{Tag: true}
	}
	if a.remoteShell() && !a.cfg.IsPhysical() {
		status.Note, status.Supported = nfcHostNote, nfcSupport{}
	}
	return status
}

// NFCUnsupportedStatus returns the panel discovery response for an iOS session.
func NFCUnsupportedStatus() (json.RawMessage, error) {
	return nfcResult(nfcStatus{Engine: "x86sim", Note: NFCIOSNote, Events: []nfcEvent{}, Writes: []nfcWrite{}})
}

func nfcResult(value any) (json.RawMessage, error) {
	return json.Marshal(struct {
		Content    []any `json:"content"`
		Structured any   `json:"structuredContent"`
	}{[]any{}, value})
}

func prepareNFCTag(panel bool) func(*Android, map[string]any) (androidStep, error) {
	return func(a *Android, args map[string]any) (androidStep, error) {
		status := a.nfcStatus()
		action, _, err := argString(args, "action")
		if err != nil || !slices.Contains([]string{"present", "remove", "status"}, action) {
			return androidStep{}, NFCArgumentError{errors.New("NFC tag action must be present, remove or status")}
		}
		if !status.Supported.Tag {
			if panel && action == "status" {
				return androidStep{run: func(context.Context, *Android, Device) (json.RawMessage, error) {
					return nfcResult(status)
				}}, nil
			}
			return androidStep{}, ErrUnsupported{"android", "simulate NFC tags", status.Note}
		}

		var tag *androidNFCTag
		var ndef []byte
		var duration time.Duration
		if action == "present" {
			spec, message, err := parseNFCTag(args["tag"])
			if err != nil {
				return androidStep{}, NFCArgumentError{err}
			}
			if status.Engine == config.AndroidCuttlefish && (len(spec.Tech) != 3 ||
				!slices.Contains(spec.Tech, "NfcA") || !slices.Contains(spec.Tech, "IsoDep") || !slices.Contains(spec.Tech, "Ndef")) {
				return androidStep{}, NFCArgumentError{errors.New("Cuttlefish NFC tags require NfcA, IsoDep and Ndef")}
			}
			pkg, _, err := argString(args, "package")
			if err != nil {
				return androidStep{}, NFCArgumentError{err}
			}
			if pkg != "" {
				if err := androidPackageError(pkg); err != nil {
					return androidStep{}, NFCArgumentError{err}
				}
			}
			seconds, given, err := argInt(args, "seconds", 1, 300)
			if err != nil {
				return androidStep{}, NFCArgumentError{err}
			}
			if !given {
				seconds = 30
			}
			tag = &androidNFCTag{spec: spec, pkg: pkg}
			ndef, duration = message, time.Duration(seconds)*time.Second
		}

		return androidStep{budget: 45 * time.Second, run: func(ctx context.Context, a *Android, d Device) (json.RawMessage, error) {
			current, _ := a.nfcTags.Load(d.ID)
			previous, _ := current.(*androidNFCTag)
			if previous != nil && previous.lease != leaseSession(ctx) {
				a.discardNFC(d.ID)
				previous = nil
			}
			switch action {
			case "present":
				if err := a.presentNFC(ctx, d, tag, previous, ndef, duration); err != nil {
					return nil, err
				}
			case "remove":
				tag = previous
				if err := a.removeNFC(ctx, d, tag); err != nil {
					return nil, err
				}
			case "status":
				tag = previous
				if a.cfg.IsEmulator() && tag != nil {
					if err := a.refreshEmulatorNFC(ctx, d, tag); err != nil {
						return nil, err
					}
				}
			}
			if tag == nil {
				if panel {
					return nfcResult(status)
				}
				return nfcResult(nfcTagResult{Engine: status.Engine, Supported: status.Supported, Note: status.Note, Events: status.Events, Writes: status.Writes})
			}
			return tag.result(status, panel)
		}}, nil
	}
}

func (t *androidNFCTag) result(status nfcStatus, panel bool) (json.RawMessage, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delivered := ""
	select {
	case <-t.firstRead:
		delivered = "radio"
	default:
		if t.delivered {
			delivered = "intent"
		}
	}
	shown := t.shown
	for _, entry := range t.events {
		event := entry.nfcEvent
		status.Events = append(status.Events, event)
		if shown.Writable && event.Event == "write" && event.NDEF != nil {
			status.Writes = append(status.Writes, nfcWrite{Time: event.Time, Source: event.Source, NDEF: *event.NDEF})
		}
	}
	if panel {
		if t.active() {
			status.Tag = &shown
		}
		return nfcResult(status)
	}
	return nfcResult(nfcTagResult{Engine: status.Engine, Supported: status.Supported, Note: status.Note, Delivered: delivered, ID: t.spec.ID,
		Events: status.Events, Writes: status.Writes})
}

func (a *Android) presentNFC(ctx context.Context, d Device, tag, previous *androidNFCTag, ndef []byte, duration time.Duration) error {
	tag.lease = leaseSession(ctx)
	if a.cfg.IsEmulator() {
		return a.presentEmulatorNFC(ctx, d, tag, previous, duration)
	}
	path, err := (cuttlefishVM{a}).nfcSocket(ctx, d.ID)
	if err != nil {
		return err
	}
	link, err := dialRF(ctx, path)
	if err != nil {
		return err
	}
	return a.presentRFTag(ctx, d, tag, previous, link, ndef, duration)
}

func (a *Android) presentRFTag(ctx context.Context, d Device, tag, previous *androidNFCTag, link *rfLink, ndef []byte, duration time.Duration) error {
	if err := a.removeNFC(ctx, d, previous); err != nil {
		link.Close()
		return err
	}

	tag.markPresented(duration)
	// The tag can outlive the request that created it, but not the configured duration or device lease.
	rfCtx, cancel := context.WithDeadline(context.Background(), tag.shown.ExpiresAt)
	tag.cancel, tag.done, tag.firstRead = cancel, make(chan struct{}), make(chan struct{})
	a.nfcTags.Store(d.ID, tag)
	go tag.serveRF(rfCtx, link, ndef)
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	select {
	case <-tag.firstRead:
	case <-tag.done:
		select {
		case <-tag.firstRead:
		default:
			if tag.rfErr != nil {
				return tag.rfErr
			}
		}
	case <-timer.C:
	case <-ctx.Done():
		tag.stopRF()
		return ctx.Err()
	}
	return nil
}

func (t *androidNFCTag) markPresented(duration time.Duration) {
	now := time.Now().UTC()
	t.shown = nfcShownTag{t.spec.ID, t.spec.UID, t.spec.NDEF, *t.spec.Writable, now, now.Add(duration)}
	t.spec.ExpiresAtMS = t.shown.ExpiresAt.UnixMilli()
}

func (t *androidNFCTag) serveRF(ctx context.Context, link *rfLink, message []byte) {
	defer close(t.done)
	defer t.cancel()
	defer link.Close()
	deadline, _ := ctx.Deadline()
	_ = link.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { _ = link.SetDeadline(time.Now()) })
	defer stop()
	uid, _ := hex.DecodeString(t.spec.UID)
	poll := append(append([]byte{byte(len(uid))}, uid...), 1, 0x44)
	firstRead := t.firstRead
	read := false
	tag := newNFCType4(t.spec, message, func(event nfcEvent) {
		t.addEvent(event)
		read = read || event.Event == "read"
	})
	defer tag.deselect()
	var reader, local uint16
	var selected bool
	for ctx.Err() == nil {
		packet, err := link.receive()
		if err != nil {
			t.rfFailure(ctx, err)
			return
		}
		if packet.technology != rfNfcA {
			continue
		}
		response := rfPacket{receiver: packet.sender, power: 255}
		switch {
		case packet.kind == rfPollCommand && packet.protocol == rfUndetermined:
			response.kind, response.body = rfPollResponse, poll
		case packet.kind == rfSelectCommand && packet.protocol == rfIsoDep && len(packet.body) == 1 && packet.receiver != rfBroadcast:
			tag.deselect()
			reader, local, selected = packet.sender, packet.receiver, true
			response.kind, response.protocol, response.body = rfSelectResponse, rfIsoDep, []byte{4, 0x78, 0x80, 0x70, 2}
		case selected && packet.isIsoDep(rfData, reader, local):
			response.kind, response.protocol, response.body = rfData, rfIsoDep, tag.answer(packet.body)
		case selected && packet.isIsoDep(rfDeactivate, reader, local):
			tag.deselect()
			selected = false
			continue
		default:
			continue
		}
		if err := link.send(response); err != nil {
			t.rfFailure(ctx, err)
			return
		}
		if firstRead != nil && read {
			close(firstRead)
			firstRead = nil
		}
	}
}

func (t *androidNFCTag) rfFailure(ctx context.Context, err error) {
	// At the lifetime deadline the socket can time out just before the context timer fires.
	if ctx.Err() != nil || rfTimeout(err) {
		return
	}
	t.rfErr = fmt.Errorf("Casimir RF tag connection ended: %w", err)
	msg := t.rfErr.Error()
	t.addEvent(nfcEvent{Event: "error", Error: msg})
	logx.For("android").Warn(msg, "event", "android.nfc.rf_error", "id", t.spec.ID)
}

func (a *Android) removeNFC(ctx context.Context, d Device, tag *androidNFCTag) error {
	if tag == nil {
		return nil
	}
	tag.stopRF()
	if a.cfg.IsEmulator() && !tag.removed.Load() {
		return a.removeEmulatorNFC(ctx, d, tag)
	}
	return nil
}

func parseNFCAPDUs(args map[string]any) ([][]byte, bool, error) {
	var hexAPDUs []string
	raw, err := json.Marshal(args["apdus"])
	if err != nil || json.Unmarshal(raw, &hexAPDUs) != nil || len(hexAPDUs) < 1 || len(hexAPDUs) > 32 {
		return nil, false, errors.New("apdus must contain 1 to 32 hex commands")
	}
	apdus := make([][]byte, 0, len(hexAPDUs)+1)
	aidHex, _, err := argString(args, "aid")
	if err != nil {
		return nil, false, err
	}
	if aidHex != "" {
		aid, err := hex.DecodeString(aidHex)
		if err != nil || len(aid) < 5 || len(aid) > 16 {
			return nil, false, errors.New("aid must be 5 to 16 bytes of hex")
		}
		apdus = append(apdus, append([]byte{0, 0xa4, 4, 0, byte(len(aid))}, aid...))
	}
	for i, value := range hexAPDUs {
		apdu, err := hex.DecodeString(value)
		if err != nil || len(apdu) < 4 || len(apdu) > 261 {
			return nil, false, fmt.Errorf("APDU %d must be 4 to 261 bytes of hex", i+1)
		}
		apdus = append(apdus, apdu)
	}
	return apdus, aidHex != "", nil
}

func prepareNFCAPDUs(a *Android, args map[string]any) (androidStep, error) {
	status := a.nfcStatus()
	if !status.Supported.APDU {
		return androidStep{}, ErrUnsupported{"android", "send NFC APDUs", status.Note}
	}
	apdus, selectAID, err := parseNFCAPDUs(args)
	if err != nil {
		return androidStep{}, NFCArgumentError{err}
	}
	return androidStep{budget: androidHoldMax, run: func(ctx context.Context, a *Android, d Device) (json.RawMessage, error) {
		if value, ok := a.nfcTags.Load(d.ID); ok {
			tag := value.(*androidNFCTag)
			if tag.active() {
				return nil, errors.New("remove the presented NFC tag before sending HCE APDUs")
			}
			tag.stopRF()
		}
		path, err := (cuttlefishVM{a}).nfcSocket(ctx, d.ID)
		if err != nil {
			return nil, err
		}
		link, err := dialRF(ctx, path)
		if err != nil {
			return nil, err
		}
		responses, err := runNFCReader(ctx, link, apdus, selectAID)
		if err != nil {
			return nil, err
		}
		hexResponses := make([]string, len(responses))
		for i, response := range responses {
			hexResponses[i] = fmt.Sprintf("%X", response)
		}
		return nfcResult(struct {
			Responses []string `json:"responses"`
		}{hexResponses})
	}}, nil
}
