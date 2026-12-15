package backend

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func nfcDeviceResult[T any](t *testing.T, raw json.RawMessage, err error) T {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	var res struct {
		Structured T `json:"structuredContent"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatalf("NFC result %s: %v", raw, err)
	}
	return res.Structured
}

type nfcTestResult struct {
	raw json.RawMessage
	err error
}

func callNFCTestAsync(ctx context.Context, a *Android, d Device, tool string, args map[string]any) <-chan nfcTestResult {
	done := make(chan nfcTestResult, 1)
	go func() {
		result, err := a.CallDeviceTool(ctx, d, tool, args)
		done <- nfcTestResult{result, err}
	}()
	return done
}

func fakeNFCSocket(t *testing.T) (a *Android, d Device, listener *net.UnixListener) {
	t.Helper()
	a, root := androidFixture(t)
	a.cfg.InstanceBase = 7
	d = startFakeAndroid(t, a, "nfc", "")
	// Keep below the platform's sockaddr_un length even when TMPDIR is long.
	envs, err := os.MkdirTemp("/tmp", "gd-nfc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(envs) })
	assembly := filepath.Join(root, "CVD assembly")
	writeAndroidFile(t, filepath.Join(root, "nfc-assembly-"+d.ID), []byte(assembly), 0600)
	data, _ := json.Marshal(map[string]any{
		"environments_uds_dir": envs,
		"instances":            map[string]any{"7": map[string]any{"serial_number": d.ID}},
	})
	writeAndroidFile(t, filepath.Join(assembly, "cuttlefish_config.json"), data, 0600)
	path := filepath.Join(envs, "env-7", "casimir_rf.sock")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	listener, err = net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if errors.Is(err, os.ErrPermission) && os.Getenv("GRAFTDECK_NFC_REQUIRE_UNIX") == "" {
		t.Logf("Unix socket bind denied (%v), exercising the RF stream over net.Pipe", err)
		got, lookupErr := (cuttlefishVM{a}).nfcSocket(t.Context(), d.ID)
		if lookupErr != nil || got != path {
			t.Fatalf("Cuttlefish socket discovery = %q, %v, want %q", got, lookupErr, path)
		}
		return a, d, nil
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	_ = listener.SetDeadline(time.Now().Add(8 * time.Second))
	return a, d, listener
}

func acceptNFCPhone(t *testing.T, listener *net.UnixListener) net.Conn {
	t.Helper()
	conn, err := listener.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(8 * time.Second))
	return conn
}

func startNFCPhone(t *testing.T, ctx context.Context, a *Android, d Device, listener *net.UnixListener, tool string, args map[string]any) (net.Conn, <-chan nfcTestResult) {
	t.Helper()
	if listener != nil {
		done := callNFCTestAsync(ctx, a, d, tool, args)
		return acceptNFCPhone(t, listener), done
	}

	client, phone := net.Pipe()
	t.Cleanup(func() { client.Close(); phone.Close() })
	_ = phone.SetDeadline(time.Now().Add(8 * time.Second))
	link := newRFLink(client)
	done := make(chan nfcTestResult, 1)
	if tool == "nfc_apdu" {
		apdus, selectAID, err := parseNFCAPDUs(args)
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			response, err := runNFCReader(ctx, link, apdus, selectAID)
			if err != nil {
				done <- nfcTestResult{err: err}
				return
			}
			var responses []string
			for _, data := range response {
				responses = append(responses, fmt.Sprintf("%X", data))
			}
			raw, err := nfcResult(map[string]any{"responses": responses})
			done <- nfcTestResult{raw, err}
		}()
	} else {
		spec, message, err := parseNFCTag(args["tag"])
		if err != nil {
			t.Fatal(err)
		}
		tag := &androidNFCTag{spec: spec}
		go func() {
			err := a.presentRFTag(ctx, d, tag, nil, link, message, time.Duration(args["seconds"].(int))*time.Second)
			if err != nil {
				done <- nfcTestResult{err: err}
				return
			}
			raw, err := tag.result(a.nfcStatus(), true)
			done <- nfcTestResult{raw, err}
		}()
	}
	return phone, done
}

func phoneNFCFrame(sender, receiver uint16, tech, proto, kind byte, data ...byte) []byte {
	dst := binary.LittleEndian.AppendUint16(nil, uint16(9+len(data)))
	dst = binary.LittleEndian.AppendUint16(dst, sender)
	dst = binary.LittleEndian.AppendUint16(dst, receiver)
	return append(append(dst, tech, proto, kind, 0, 255), data...)
}

func nfcSend(t *testing.T, conn net.Conn, frames ...[]byte) {
	t.Helper()
	if _, err := conn.Write(bytes.Join(frames, nil)); err != nil {
		t.Fatal(err)
	}
}

func expectNFCFrame(t *testing.T, conn net.Conn, receiver uint16, proto, kind byte, data ...byte) {
	t.Helper()
	var prefix [2]byte
	if _, err := io.ReadFull(conn, prefix[:]); err != nil {
		t.Fatalf("waiting for RF type %d: %v", kind, err)
	}
	frame := make([]byte, binary.LittleEndian.Uint16(prefix[:]))
	if _, err := io.ReadFull(conn, frame); err != nil {
		t.Fatal(err)
	}
	want := phoneNFCFrame(0, receiver, 0, proto, kind, data...)[2:]
	if (kind == rfFieldInfo || kind == rfPollCommand || kind == rfSelectCommand) || proto == 4 && receiver == 42 {
		want[8] = 10
	}
	if !bytes.Equal(frame, want) {
		t.Fatalf("RF frame %X, want %X", frame, want)
	}
}

func TestAndroidNFCReaderSkipsUnrelatedAndStalePackets(t *testing.T) {
	a, d, listener := fakeNFCSocket(t)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	conn, done := startNFCPhone(t, ctx, a, d, listener, "nfc_apdu", map[string]any{"aid": "F04744444E4643", "apdus": []string{"80010000", "80020000"}})
	expectNFCFrame(t, conn, 0xffff, 0, 6, 1)
	expectNFCFrame(t, conn, 0xffff, 0, 1, 0, 0x52)
	right := phoneNFCFrame(42, 17, 0, 0, 2, 4, 1, 2, 3, 4, 1, 0x44)
	nfcSend(t, conn,
		phoneNFCFrame(42, 0xffff, 0, 0, 1, 0, 0x26),
		phoneNFCFrame(42, 0xffff, 1, 0, 1, 0, 0),
		phoneNFCFrame(42, 0xffff, 0, 0, 6, 1),
		phoneNFCFrame(13, 17, 0, 0, 2, 4, 1, 2, 3, 4, 0, 0x44),
		phoneNFCFrame(42, 17, 1, 0, 2, 4, 1, 2, 3, 4, 1, 0x44),
		phoneNFCFrame(42, 17, 0, 4, 4, 1, 0x78), // stale ATS, before this reader selected
		right[:5])
	expectNFCFrame(t, conn, 0xffff, 0, 1, 0, 0x52)
	nfcSend(t, conn, right[5:])
	expectNFCFrame(t, conn, 42, 4, 3, 0)
	nfcSend(t, conn,
		phoneNFCFrame(65, 17, 0, 4, 4, 1, 0x78),
		phoneNFCFrame(42, 17, 0, 4, 4, 4, 0x78, 0x80, 0x70, 2),
		phoneNFCFrame(42, 17, 0, 4, 0, 0x6f, 0)) // stale DATA behind the ATS
	expectNFCFrame(t, conn, 42, 4, 0, 0, 0xa4, 4, 0, 7, 0xf0, 0x47, 0x44, 0x44, 0x4e, 0x46, 0x43)
	nfcSend(t, conn, phoneNFCFrame(42, 17, 0, 4, 0, 0x90, 0))
	expectNFCFrame(t, conn, 42, 4, 0, 0x80, 1, 0, 0)
	nfcSend(t, conn,
		phoneNFCFrame(65, 17, 0, 4, 0, 0x6a, 0x82),
		phoneNFCFrame(42, 16, 0, 4, 0, 0x6f, 0), // stale DATA for another RF address
		phoneNFCFrame(42, 17, 0, 0, 0, 0x6d, 0),
		phoneNFCFrame(42, 17, 0, 4, 0, 'P', 'O', 'N', 'G', 0x90, 0))
	expectNFCFrame(t, conn, 42, 4, 0, 0x80, 2, 0, 0)
	nfcSend(t, conn, phoneNFCFrame(42, 17, 0, 4, 0, 0x6d, 0))
	expectNFCFrame(t, conn, 0xffff, 0, 6, 0)
	got := <-done
	res := nfcDeviceResult[struct{ Responses []string }](t, got.raw, got.err)
	if !slices.Equal(res.Responses, []string{"504F4E479000", "6D00"}) {
		t.Fatalf("APDU results = %v", res.Responses)
	}
}

func TestAndroidNFCReaderTimesOutWithFieldOff(t *testing.T) {
	a, d, listener := fakeNFCSocket(t)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	conn, done := startNFCPhone(t, ctx, a, d, listener, "nfc_apdu", map[string]any{"apdus": []string{"80010000"}})
	expectNFCFrame(t, conn, 0xffff, 0, 6, 1)
	expectNFCFrame(t, conn, 0xffff, 0, 1, 0, 0x52)
	var last [13]byte
	for {
		var prefix [2]byte
		if _, err := io.ReadFull(conn, prefix[:]); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		n := binary.LittleEndian.Uint16(prefix[:])
		if n > uint16(len(last)-2) {
			t.Fatalf("unexpected RF frame length %d", n)
		}
		if _, err := io.ReadFull(conn, last[2:2+n]); err != nil {
			t.Fatal(err)
		}
		copy(last[:2], prefix[:])
	}
	if got := hex.EncodeToString(last[:11]); got != "0a000000ffff000006000a" || last[11] != 0 {
		t.Fatalf("last framing before EOF = %X, want FIELD_INFO off", last)
	}
	got := <-done
	if !errors.Is(got.err, ErrNFCNoHCE) || !strings.Contains(got.err.Error(), "HostApduService") {
		t.Fatalf("missing HCE: %v", got.err)
	}
}

func TestAndroidNFCTagRadioReadAndWrite(t *testing.T) {
	a, d, listener := fakeNFCSocket(t)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	conn, done := startNFCPhone(t, ctx, a, d, listener, NFCPanelTagTool, map[string]any{"action": "present", "seconds": 5, "tag": map[string]any{
		"uid": "04A1B2C3D4E5F6", "ndef": []map[string]any{{"kind": "text", "text": "hello"}},
	}})
	nfcSend(t, conn, phoneNFCFrame(9, 0xffff, 1, 0, 1, 0, 0),
		phoneNFCFrame(9, 0xffff, 0, 0, 1, 0, 0x26))
	expectNFCFrame(t, conn, 9, 0, 2, 7, 4, 0xa1, 0xb2, 0xc3, 0xd4, 0xe5, 0xf6, 1, 0x44)
	nfcSend(t, conn, phoneNFCFrame(9, 17, 0, 4, 3, 0x80))
	expectNFCFrame(t, conn, 9, 4, 4, 4, 0x78, 0x80, 0x70, 2)
	xchg := func(cmd string, want ...byte) {
		t.Helper()
		data, _ := hex.DecodeString(cmd)
		nfcSend(t, conn, phoneNFCFrame(9, 17, 0, 4, 0, data...))
		expectNFCFrame(t, conn, 9, 4, 0, append(want, 0x90, 0)...)
	}
	xchg("00A4040007D276000085010100")
	xchg("00A4000C02E103")
	xchg("00B000000F", 0, 15, 0x20, 0, 0x3b, 0, 0x34, 4, 6, 0xe1, 4, 8, 0, 0, 0)
	xchg("00A4000C02E104")
	xchg("00B0000002", 0, 12)
	select {
	case result := <-done:
		t.Fatalf("present returned before complete NDEF read: %s %v", result.raw, result.err)
	default:
	}
	xchg("00B000020C", 0xd1, 1, 8, 'T', 2, 'e', 'n', 'h', 'e', 'l', 'l', 'o')
	result := <-done
	status := nfcDeviceResult[nfcStatus](t, result.raw, result.err)
	if status.Tag == nil || status.Tag.UID != "04A1B2C3D4E5F6" || len(status.Events) != 1 || status.Events[0].Event != "read" ||
		status.Events[0].ID != status.Tag.ID || !status.Supported.TagIO || status.Tag.ExpiresAt.Sub(status.Tag.PresentedAt) != 5*time.Second {
		t.Fatalf("present status = %+v", status)
	}
	xchg("00D60000020000")
	xchg("00D6000208D101045402656E21")
	xchg("00D60000020008")
	nfcSend(t, conn, phoneNFCFrame(9, 17, 0, 4, 5, 3, 1))
	nfcSend(t, conn, phoneNFCFrame(9, 17, 0, 4, 3, 0))
	expectNFCFrame(t, conn, 9, 4, 4, 4, 0x78, 0x80, 0x70, 2)
	nfcSend(t, conn, phoneNFCFrame(9, 17, 0, 4, 0, 0, 0xb0, 0, 0, 2))
	expectNFCFrame(t, conn, 9, 4, 0, 0x69, 0x86)
	raw, err := a.CallDeviceTool(ctx, d, "nfc_tag", map[string]any{"action": "status"})
	tool := nfcDeviceResult[nfcTagResult](t, raw, err)
	if tool.Delivered != "radio" || len(tool.Writes) != 1 || *tool.Writes[0].NDEF[0].Text != "!" {
		t.Fatalf("writes = %+v", tool)
	}
	raw, err = a.CallDeviceTool(ctx, d, NFCPanelTagTool, map[string]any{"action": "remove"})
	removed := nfcDeviceResult[nfcStatus](t, raw, err)
	if removed.Tag != nil || len(removed.Events) != 2 || len(removed.Writes) != 1 {
		t.Fatalf("removed status = %+v", removed)
	}
	if _, err := conn.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("RF connection after remove: %v", err)
	}
}

func TestAndroidNFCTagRFExpires(t *testing.T) {
	a, d, listener := fakeNFCSocket(t)
	conn, done := startNFCPhone(t, t.Context(), a, d, listener, NFCPanelTagTool, map[string]any{"action": "present", "seconds": 1, "tag": map[string]any{}})
	result := <-done
	status := nfcDeviceResult[nfcStatus](t, result.raw, result.err)
	if status.Tag != nil || len(status.Events) != 0 {
		t.Fatalf("expired status = %+v", status)
	}
	if _, err := conn.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("RF connection after expiry: %v", err)
	}
}

func TestAndroidNFCTagEndsWithDeviceRelease(t *testing.T) {
	a, d, listener := fakeNFCSocket(t)
	ctx := WithLeaseSession(t.Context(), "nfc")
	conn, done := startNFCPhone(t, ctx, a, d, listener, NFCPanelTagTool, map[string]any{
		"action": "present", "seconds": 30, "tag": map[string]any{},
	})
	nfcSend(t, conn, phoneNFCFrame(9, 17, 0, 4, 3, 0))
	expectNFCFrame(t, conn, 9, 4, 4, 4, 0x78, 0x80, 0x70, 2)
	for _, command := range []string{"00A4040007D2760000850101", "00A4000C02E104", "00B0000002"} {
		data, _ := hex.DecodeString(command)
		nfcSend(t, conn, phoneNFCFrame(9, 17, 0, 4, 0, data...))
		if command == "00B0000002" {
			expectNFCFrame(t, conn, 9, 4, 0, 0, 0, 0x90, 0)
		} else {
			expectNFCFrame(t, conn, 9, 4, 0, 0x90, 0)
		}
	}
	result := <-done
	if status := nfcDeviceResult[nfcStatus](t, result.raw, result.err); status.Tag == nil {
		t.Fatal("tag not present before release")
	}
	if err := a.Release(ctx, d); err != nil {
		t.Fatalf("release: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := conn.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("RF connection after lease release: %v", err)
	}
	if _, ok := a.nfcTags.Load(d.ID); ok {
		t.Fatal("released device retained its NFC history")
	}
}

func TestAndroidNFCAPDULimits(t *testing.T) {
	for _, bad := range []any{nil, []string{}, make([]string, 33), []string{"9000"}, []string{strings.Repeat("ab", 262)}, []string{"00A4x400"}} {
		if _, _, err := parseNFCAPDUs(map[string]any{"apdus": bad}); err == nil {
			t.Fatal("invalid APDU list was accepted")
		}
	}
	if apdus, _, err := parseNFCAPDUs(map[string]any{"apdus": []string{strings.Repeat("ab", 261)}}); err != nil || len(apdus[0]) != 261 {
		t.Fatalf("261-byte APDU: %v", err)
	}
}

func TestAndroidNFCConfigBindsSlotToGroup(t *testing.T) {
	root := t.TempDir()
	writeAndroidFile(t, filepath.Join(root, "27", "comm"), []byte("run_cvd\n"), 0600)
	config := filepath.Join(root, "cuttlefish_config.json")
	writeAndroidFile(t, filepath.Join(root, "27", "environ"), []byte("PATH=/bin\x00CUTTLEFISH_CONFIG_FILE="+config+"\x00"), 0600)
	writeAndroidFile(t, config, []byte(fmt.Sprintf(`{"environments_uds_dir":%q,"instances":{"7":{"serial_number":"session-abc"}}}`, root)), 0600)
	if got := nfcSocketFromLaunchers(t.Context(), root, 7, "session-abc"); got != filepath.Join(root, "env-7", "casimir_rf.sock") {
		t.Fatalf("launcher socket = %q", got)
	}
	if got := nfcSocketFromLaunchers(t.Context(), root, 7, "session-xyz"); got != "" {
		t.Fatalf("used the same slot in another group: %q", got)
	}
}

func TestAndroidNFCType4ReadOnlyRefusesUpdate(t *testing.T) {
	writable, size := false, 256
	var events []nfcEvent
	tag := newNFCType4(nfcTagSpec{Writable: &writable, MaxSize: &size}, []byte{0xd1, 1, 2, 'U', 4, 'x'}, func(e nfcEvent) { events = append(events, e) })
	check := func(apdu, expected string) {
		t.Helper()
		cmd, _ := hex.DecodeString(apdu)
		if got := fmt.Sprintf("%X", tag.answer(cmd)); got != expected {
			t.Fatalf("%s -> %s, want %s", apdu, got, expected)
		}
	}
	check("00A4040007D2760000850101", "9000")
	check("00A4000C02E103", "9000")
	check("00B000000F", "000F20003B00340406E104010000FF9000")
	check("00A4000C02E104", "9000")
	check("00D60000020000", "6982")
	check("00B0000008", "0006D101025504789000")
	check("00FF0000", "6D00")
	check("00D600FF020000", "6982")
	if len(events) != 1 || events[0].Event != "read" {
		t.Fatalf("read-only events: %+v", events)
	}
}

func TestAndroidNFCNDEFRecordRoundTripAndLimits(t *testing.T) {
	spec, data, err := parseNFCTag(map[string]any{"ndef": []map[string]any{
		{"kind": "text", "text": ""}, {"kind": "uri", "uri": "https://graftdeck.dev/nfc"},
		{"kind": "mime", "mime": "application/json", "data_base64": "e30="},
		{"kind": "external", "type": "example.com:item", "data_base64": strings.Repeat("AQID", 100)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := decodeNDEF(data)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := json.Marshal(spec.NDEF)
	got, _ := json.Marshal(decoded)
	if !bytes.Equal(got, want) || !strings.HasPrefix(spec.UID, "04") || len(spec.UID) != 14 ||
		!*spec.Writable || *spec.MaxSize != 2048 || !slices.Equal(spec.Tech, nfcDefaultTech) {
		t.Fatalf("decoded %s, want %s, tag %+v", got, want, spec)
	}
	for _, value := range []map[string]any{
		{"uid": "0011"}, {"tech": []string{"NfcA", "NfcA"}}, {"max_size": 32768}, {"max_size": 64, "ndef": spec.NDEF},
		{"ndef": make([]nfcRecord, 17)}, {"ndef": []nfcRecord{{Kind: "text", Text: new(strings.Repeat("x", 8192))}}},
		{"ndef": []nfcRecord{{Kind: "uri", URI: strings.Repeat("x", 2049)}}},
		{"ndef": []nfcRecord{{Kind: "text", Text: new("x"), Lang: "en-123456"}}},
		{"ndef": []nfcRecord{{Kind: "mime", MIME: "application/json", Data: new("bad!")}}},
	} {
		if _, _, err := parseNFCTag(value); err == nil {
			t.Errorf("invalid NFC tag passed: keys %v", len(value))
		}
	}
	if _, err := decodeNDEF(data[:len(data)-1]); err == nil {
		t.Fatal("truncated long NDEF record was accepted")
	}
}

func TestAndroidNFCHelperEmbeddedDigest(t *testing.T) {
	if got := fmt.Sprintf("%x", sha256.Sum256(nfcHelperAPK)); got != nfcHelperDigest {
		t.Fatalf("embedded APK digest %s, want %s", got, nfcHelperDigest)
	}
}

func TestAndroidNFCEmulatorPresentStatusRemove(t *testing.T) {
	a, root := androidEmulatorFixture(t)
	d := startFakeAndroid(t, a, "emulator-nfc", "")
	writeAndroidFile(t, filepath.Join(root, "nfc-log"), []byte("{\"id\":\"old\",\"event\":\"error\",\"error\":\"unrelated\"}\n"), 0600)
	writeAndroidFile(t, filepath.Join(root, "front-app"), []byte("dev.graftdeck.foreground\n"), 0600)
	present := func(pkg string, seconds int) nfcTagResult {
		t.Helper()
		raw, err := a.CallDeviceTool(t.Context(), d, "nfc_tag", map[string]any{"action": "present", "package": pkg, "seconds": seconds,
			"tag": map[string]any{"id": "client-id", "ndef": []nfcRecord{{Kind: "text", Text: new("hello")}}}})
		return nfcDeviceResult[nfcTagResult](t, raw, err)
	}
	first := present("", 30)
	var sent nfcTagSpec
	if err := json.Unmarshal([]byte(emulatorTestRead(t, filepath.Join(root, "nfc-presented"))), &sent); err != nil {
		t.Fatal(err)
	}
	if first.ID == "client-id" || sent.ID != first.ID || len(sent.UID) != 14 || *sent.NDEF[0].Text != "hello" ||
		first.Delivered != "library" || len(first.Events) != 2 || first.Events[0].Event != "delivered" ||
		first.Events[1].Event != "library" || first.Events[1].Package != "dev.graftdeck.foreground" {
		t.Fatalf("present = %+v, sent %+v", first, sent)
	}
	log := filepath.Join(root, "nfc-log")
	write := fmt.Sprintf(`{"id":%q,"event":"write","ndef":[{"kind":"text","text":"updated","lang":"en"}],"bytes":14}`, first.ID)
	writeAndroidFile(t, log, []byte(emulatorTestRead(t, log)+write+"\n"), 0600)
	for range 2 {
		raw, err := a.CallDeviceTool(t.Context(), d, NFCPanelTagTool, map[string]any{"action": "status"})
		status := nfcDeviceResult[nfcStatus](t, raw, err)
		if status.Engine != "emulator" || status.Tag == nil || !status.Supported.TagIO || status.Supported.APDU || len(status.Events) != 3 ||
			len(status.Writes) != 1 || *status.Tag.NDEF[0].Text != "updated" || status.Writes[0].Time.IsZero() {
			t.Fatalf("Emulator status = %+v", status)
		}
	}
	raw, err := a.CallDeviceTool(t.Context(), d, NFCPanelTagTool, map[string]any{"action": "remove"})
	removed := nfcDeviceResult[nfcStatus](t, raw, err)
	if removed.Tag != nil || len(removed.Events) != 3 || emulatorTestRead(t, filepath.Join(root, "nfc-removed")) != "dev.graftdeck.foreground "+first.ID+"\n" {
		t.Fatalf("Emulator removal = %+v", removed)
	}
	second := present("dev.graftdeck.explicit", 30)
	if len(second.Events) != 2 || first.ID == second.ID || second.Events[0].Package != "dev.graftdeck.explicit" {
		t.Fatalf("second present = %+v", second)
	}
	if got := emulatorTestRead(t, filepath.Join(root, "nfc-installs")); got != "1\n" {
		t.Fatalf("matching APK should be reused: %q", got)
	}
	writeAndroidFile(t, filepath.Join(root, "nfc-helper-5554.apk"), []byte("old APK"), 0600)
	third := present("dev.graftdeck.explicit", 1)
	if got := emulatorTestRead(t, filepath.Join(root, "nfc-installs")); got != "1\n1\n" {
		t.Fatalf("mismatched APK should be replaced: %q", got)
	}
	if got := emulatorTestRead(t, filepath.Join(root, "nfc-helper-5554.apk")); !bytes.Equal([]byte(got), nfcHelperAPK) {
		t.Fatal("Emulator received another APK")
	}
	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(emulatorTestRead(t, filepath.Join(root, "nfc-removed")), "dev.graftdeck.explicit "+third.ID+"\n") {
		if !time.Now().Before(deadline) {
			t.Fatal("Emulator never received the expiry broadcast")
		}
		time.Sleep(20 * time.Millisecond)
	}
	raw, err = a.CallDeviceTool(t.Context(), d, NFCPanelTagTool, map[string]any{"action": "status"})
	if status := nfcDeviceResult[nfcStatus](t, raw, err); status.Tag != nil || len(status.Events) != 2 {
		t.Fatalf("expired Emulator status = %+v", status)
	}
	if _, err := a.CallDeviceTool(t.Context(), d, "nfc_apdu", map[string]any{"apdus": []string{"80010000"}}); err == nil || !strings.Contains(err.Error(), "Cuttlefish (Android 15+)") {
		t.Fatalf("Emulator APDU should explain support: %v", err)
	}
}

func TestAndroidNFCRejectsPhysicalAndRemoteEngines(t *testing.T) {
	physical, root := physicalFixture(t, "PHONE1 device 11 PHONE1 o_a")
	phoneCtx := orgCtx(t, "o_a")
	phone, err := physical.Create(phoneCtx, "nfc", Target{})
	if err != nil {
		t.Fatal(err)
	}
	if err := physical.Boot(phoneCtx, phone); err != nil {
		t.Fatal(err)
	}

	remote, _ := androidFixture(t)
	remote.cfg.Shell = []string{"ssh", "unreachable.example"}
	before := len(androidCallLines(t, root))
	for _, tc := range []struct {
		a    *Android
		d    Device
		want string
	}{{physical, phone, "real tag or reader"}, {remote, Device{ID: remote.group("nfc")}, "engine on the Graftdeck host"}} {
		for _, tool := range []string{"nfc_tag", "nfc_apdu"} {
			_, err := tc.a.CallDeviceTool(t.Context(), tc.d, tool, map[string]any{"action": "status"})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%s with %s: %v", tool, tc.want, err)
			}
		}
	}
	if len(androidCallLines(t, root)) != before {
		t.Fatal("an NFC request reached the physical phone over ADB")
	}
}
