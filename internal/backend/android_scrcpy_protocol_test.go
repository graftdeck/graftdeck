package backend

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
)

func TestAndroidScrcpyTextByteLimits(t *testing.T) {
	for _, tc := range []struct {
		kind          string
		limit, header int
		encode        func(string) []byte
	}{
		{"type", 300, 5, scrcpyText},
		{"paste", (1 << 18) - 14, 14, scrcpyPaste},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			e := androidInput{Type: tc.kind, Text: strings.Repeat("é", tc.limit/2)}
			if err := e.validate(); err != nil {
				t.Fatal(err)
			}
			wire := tc.encode(e.Text)
			if len(wire) != tc.header+tc.limit || binary.BigEndian.Uint32(wire[tc.header-4:]) != uint32(tc.limit) {
				t.Fatalf("incorrect framing at %d bytes", tc.limit)
			}
			e.Text += "x"
			if e.validate() == nil {
				t.Fatalf("accepted %d bytes", len(e.Text))
			}
		})
	}
}

func TestAndroidScrcpyControlEncoding(t *testing.T) {
	for _, tc := range []struct {
		name string
		got  []byte
		hex  string
	}{
		{"key down", scrcpyKey(scrcpyDown, 187), "0000000000bb0000000000000000"},
		{"key up", scrcpyKey(scrcpyUp, 4), "0001000000040000000000000000"},
		{"inject UTF-8", scrcpyText("é😀"), "0100000006c3a9f09f9880"},
		{"clipboard paste", scrcpyPaste("ü\n"), "0900000000000000000100000003c3bc0a"},
		{"touch down", scrcpyTouch(scrcpyDown, 0x102030405060708, scrcpyPoint{258, 1290}, scrcpySize{720, 1348}),
			"02000102030405060708000001020000050a02d00544ffff0000000000000000"},
		{"touch move", scrcpyTouch(scrcpyMove, 42, scrcpyPoint{1, 2}, scrcpySize{720, 1348}),
			"0202000000000000002a000000010000000202d00544ffff0000000000000000"},
		{"touch up", scrcpyTouch(scrcpyUp, 42, scrcpyPoint{1, 2}, scrcpySize{720, 1348}),
			"0201000000000000002a000000010000000202d0054400000000000000000000"},
		{"rotate", []byte{scrcpyRotate}, "0b"},
		{"reset video", []byte{scrcpyResetVideo}, "11"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := hex.EncodeToString(tc.got); got != tc.hex {
				t.Fatalf("wire = %s, want %s", got, tc.hex)
			}
		})
	}
}

func scrcpyTestMedia(flags uint64, data []byte) []byte {
	b := binary.BigEndian.AppendUint64(nil, flags)
	b = binary.BigEndian.AppendUint32(b, uint32(len(data)))
	return append(b, data...)
}

func TestAndroidScrcpyReadPackets(t *testing.T) {
	wire, err := hex.DecodeString("80000001000002d000000544400000000000000000000004010203042000000000002710000000020506")
	if err != nil {
		t.Fatal(err)
	}
	r := bytes.NewReader(wire)
	meta, err := readScrcpyPacket(r, 4, nil)
	if err != nil || meta.size != (scrcpySize{720, 1348}) || len(meta.data) != 0 {
		t.Fatalf("metadata packet = %+v, %v", meta, err)
	}
	cfg, err := readScrcpyPacket(r, 4, nil)
	if err != nil || !cfg.config || cfg.key || !bytes.Equal(cfg.data, []byte{1, 2, 3, 4}) {
		t.Fatalf("config packet = %+v, %v", cfg, err)
	}
	key, err := readScrcpyPacket(r, 4, nil)
	if err != nil || key.config || !key.key || !bytes.Equal(key.data, []byte{5, 6}) || r.Len() != 0 {
		t.Fatalf("key packet = %+v, %v, %d bytes left", key, err, r.Len())
	}
	for _, tc := range []struct {
		name, hex string
		want      error
	}{
		{"truncated header", "000000000000", io.ErrUnexpectedEOF},
		{"truncated payload", "000000000000000000000004ff", io.ErrUnexpectedEOF},
		{"oversized before payload read", "0000000000000000ffffffff", nil},
		{"empty", "000000000000000000000000", nil},
		{"zero width", "800000000000000000000010", nil},
		{"oversized height", "800000000000001000010000", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, _ := hex.DecodeString(tc.hex)
			_, err := readScrcpyPacket(bytes.NewReader(data), 128, nil)
			if err == nil || !errors.Is(err, tc.want) && tc.want != nil || tc.want == nil && errors.Is(err, io.EOF) {
				t.Fatalf("%s error = %v", tc.name, err)
			}
		})
	}
}

func TestAndroidScrcpyFramesUseLatestConfigAfterRotation(t *testing.T) {
	v := &scrcpyVideo{}
	frame := func(p scrcpyPacket, limit int) []byte {
		t.Helper()
		unit, err := v.frame(p, limit, nil)
		if err != nil {
			t.Fatal(err)
		}
		return unit
	}
	const limit = 256
	if _, err := v.frame(scrcpyPacket{data: idr, key: true}, limit, nil); err == nil {
		t.Fatal("accepted a picture before video metadata")
	}
	frame(scrcpyPacket{size: scrcpySize{720, 1348}}, limit)
	frame(scrcpyPacket{data: sps, config: true}, limit)
	frame(scrcpyPacket{data: pps, config: true}, limit)
	assertScrcpyFrame(t, frame(scrcpyPacket{data: idr, key: true}, limit), joined(sps, pps, idr))
	assertScrcpyFrame(t, frame(scrcpyPacket{data: slice}, limit), slice)
	frame(scrcpyPacket{size: scrcpySize{1348, 720}}, limit)
	if got := frame(scrcpyPacket{data: idr, key: true}, limit); got != nil {
		t.Fatalf("emitted key with stale parameter sets: %x", got)
	}
	newSPS := append(bytes.Clone(sps), 0xfe)
	frame(scrcpyPacket{data: joined(newSPS, pps), config: true}, limit)
	assertScrcpyFrame(t, frame(scrcpyPacket{data: idr, key: true}, limit), joined(newSPS, pps, idr))
	if _, err := v.frame(scrcpyPacket{data: idr, key: true}, len(idr), nil); err == nil {
		t.Fatal("combined parameter sets and picture exceeded limit")
	}
}

func assertScrcpyFrame(t *testing.T, got, unit []byte) {
	t.Helper()
	if len(got) < 4 || binary.BigEndian.Uint32(got) != uint32(len(unit)) || !bytes.Equal(got[4:], unit) {
		t.Fatal(fmt.Sprintf("viewer frame = %x, want length and %x", got, unit))
	}
}
