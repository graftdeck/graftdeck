package backend

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

const nfcPayloadLimit = 8192

type nfcRecord struct {
	Kind string  `json:"kind"`
	Text *string `json:"text,omitempty"`
	Lang string  `json:"lang,omitempty"`
	URI  string  `json:"uri,omitempty"`
	MIME string  `json:"mime,omitempty"`
	Type string  `json:"type,omitempty"`
	Data *string `json:"data_base64,omitempty"`
}

type nfcTagSpec struct {
	ID          string      `json:"id"`
	UID         string      `json:"uid"`
	Tech        []string    `json:"tech"`
	NDEF        []nfcRecord `json:"ndef"`
	Writable    *bool       `json:"writable"`
	MaxSize     *int        `json:"max_size"`
	ExpiresAtMS int64       `json:"expires_at_ms,omitempty"`
}

var nfcDefaultTech = []string{"NfcA", "IsoDep", "Ndef"}
var nfcTechs = []string{"NfcA", "NfcB", "NfcF", "NfcV", "IsoDep", "Ndef", "NdefFormatable", "MifareClassic", "MifareUltralight", "NfcBarcode"}
var nfcLanguage = regexp.MustCompile(`^[A-Za-z]+(?:-[A-Za-z0-9]+)*$`)

func parseNFCTag(value any) (nfcTagSpec, []byte, error) {
	var spec nfcTagSpec
	data, err := json.Marshal(value)
	if err != nil || len(data) == 0 || data[0] != '{' || json.Unmarshal(data, &spec) != nil {
		return spec, nil, errors.New("tag must be an object with valid NFC tag fields")
	}
	spec.ID = "n" + rand.Text()
	if spec.UID == "" {
		var uid [7]byte
		rand.Read(uid[:])
		uid[0] = 4
		spec.UID = fmt.Sprintf("%X", uid[:])
	}
	uid, err := hex.DecodeString(spec.UID)
	if err != nil || (len(uid) != 4 && len(uid) != 7 && len(uid) != 10) {
		return spec, nil, errors.New("tag uid must be 4, 7 or 10 bytes in hex")
	}
	spec.UID = strings.ToUpper(spec.UID)
	if spec.Tech == nil {
		spec.Tech = slices.Clone(nfcDefaultTech)
	}
	if len(spec.Tech) == 0 {
		return spec, nil, errors.New("tag tech must name at least one Android NFC technology")
	}
	for i, name := range spec.Tech {
		if !slices.Contains(nfcTechs, name) || slices.Contains(spec.Tech[:i], name) {
			return spec, nil, fmt.Errorf("invalid or duplicate tag technology %q", name)
		}
	}
	if spec.NDEF == nil {
		spec.NDEF = []nfcRecord{}
	}
	if spec.Writable == nil {
		spec.Writable = new(true)
	}
	if spec.MaxSize == nil {
		spec.MaxSize = new(2048)
	}
	if *spec.MaxSize < 64 || *spec.MaxSize > 32767 {
		return spec, nil, errors.New("tag max_size must be from 64 to 32767")
	}
	message, err := encodeNDEF(spec.NDEF)
	if err == nil && len(message)+2 > *spec.MaxSize {
		err = errors.New("encoded NDEF exceeds tag max_size minus the two-byte length")
	}
	return spec, message, err
}

// NFC Forum URI RTD identifier codes, shared with Android's NdefRecord.
var nfcURIPrefixes = []string{
	"", "http://www.", "https://www.", "http://", "https://", "tel:", "mailto:",
	"ftp://anonymous:anonymous@", "ftp://ftp.", "ftps://", "sftp://", "smb://",
	"nfs://", "ftp://", "dav://", "news:", "telnet://", "imap:", "rtsp://", "urn:",
	"pop:", "sip:", "sips:", "tftp:", "btspp://", "btl2cap://", "btgoep://",
	"tcpobex://", "irdaobex://", "file://", "urn:epc:id:", "urn:epc:tag:",
	"urn:epc:pat:", "urn:epc:raw:", "urn:epc:", "urn:nfc:",
}

// Keep the wire and status JSON limited to fields that belong to this record kind.
func (r *nfcRecord) wire() (tnf byte, typ string, payload []byte, err error) {
	switch r.Kind {
	case "text":
		*r = nfcRecord{Kind: r.Kind, Text: r.Text, Lang: r.Lang}
		if r.Text == nil {
			return 0, "", nil, errors.New("text record requires text")
		}
		if r.Lang == "" {
			r.Lang = "en"
		}
		if len(r.Lang) > 8 || !nfcLanguage.MatchString(r.Lang) {
			return 0, "", nil, errors.New("text lang must be an IANA language tag of up to 8 characters")
		}
		return 1, "T", append(append([]byte{byte(len(r.Lang))}, r.Lang...), *r.Text...), nil
	case "uri":
		*r = nfcRecord{Kind: r.Kind, URI: r.URI}
		if len(r.URI) == 0 || len(r.URI) > 2048 {
			return 0, "", nil, errors.New("uri must be from 1 to 2048 bytes")
		}
		if scheme, rest, ok := strings.Cut(r.URI, ":"); ok {
			r.URI = strings.ToLower(scheme) + ":" + rest
		}
		for code, prefix := range nfcURIPrefixes[1:] {
			if rest, ok := strings.CutPrefix(r.URI, prefix); ok {
				return 1, "U", append([]byte{byte(code + 1)}, rest...), nil
			}
		}
		return 1, "U", append([]byte{0}, r.URI...), nil
	case "mime", "external":
		tnf, sep, field := byte(2), "/", &r.MIME
		if r.Kind == "external" {
			*r = nfcRecord{Kind: r.Kind, Type: r.Type, Data: r.Data}
			tnf, sep, field = 4, ":", &r.Type
		} else {
			*r = nfcRecord{Kind: r.Kind, MIME: r.MIME, Data: r.Data}
		}
		*field = strings.ToLower(strings.TrimSpace(*field))
		typ = *field
		before, after, found := strings.Cut(typ, sep)
		if !found || before == "" || after == "" || len(typ) > 255 ||
			strings.ContainsFunc(typ, func(c rune) bool { return c <= 0x20 || c >= 0x7f }) {
			return 0, "", nil, fmt.Errorf("invalid %s record type", r.Kind)
		}
		if r.Data == nil {
			return 0, "", nil, fmt.Errorf("%s record requires data_base64", r.Kind)
		}
		b64 := strings.TrimSpace(*r.Data)
		payload, err = base64.StdEncoding.DecodeString(b64)
		if err != nil {
			payload, err = base64.RawStdEncoding.DecodeString(b64)
		}
		if err != nil {
			return 0, "", nil, errors.New("invalid record data_base64")
		}
		r.Data = new(base64.StdEncoding.EncodeToString(payload))
		return tnf, typ, payload, nil
	default:
		return 0, "", nil, fmt.Errorf("unknown NDEF record kind %q", r.Kind)
	}
}

func encodeNDEF(records []nfcRecord) ([]byte, error) {
	if len(records) > 16 {
		return nil, errors.New("NDEF may contain at most 16 records")
	}
	var data []byte
	total := 0
	for i := range records {
		tnf, typ, payload, err := records[i].wire()
		if err != nil {
			return nil, fmt.Errorf("NDEF record %d: %w", i+1, err)
		}
		total += len(payload)
		if total > nfcPayloadLimit {
			return nil, errors.New("NDEF payload exceeds 8192 bytes")
		}
		if i == 0 {
			tnf |= 0x80
		}
		if i == len(records)-1 {
			tnf |= 0x40
		}
		if len(payload) < 256 {
			data = append(data, tnf|0x10, byte(len(typ)), byte(len(payload)))
		} else {
			data = binary.BigEndian.AppendUint32(append(data, tnf, byte(len(typ))), uint32(len(payload)))
		}
		data = append(data, typ...)
		data = append(data, payload...)
	}
	return data, nil
}

func decodeNDEF(data []byte) ([]nfcRecord, error) {
	records := []nfcRecord{}
	total := 0
	invalid := errors.New("invalid NDEF message")
	for len(data) != 0 {
		if len(data) < 3 || len(records) == 16 {
			return nil, invalid
		}
		header, typeLen := data[0], int(data[1])
		if (header&0x80 != 0) != (len(records) == 0) || header&0x20 != 0 {
			return nil, invalid
		}
		payloadLen := uint32(data[2])
		data = data[3:]
		if header&0x10 == 0 {
			if len(data) < 3 {
				return nil, invalid
			}
			payloadLen = payloadLen<<24 | uint32(data[0])<<16 | uint32(data[1])<<8 | uint32(data[2])
			data = data[3:]
		}
		idLen := 0
		if header&8 != 0 {
			if len(data) == 0 {
				return nil, invalid
			}
			idLen, data = int(data[0]), data[1:]
		}
		if payloadLen > nfcPayloadLimit || len(data) < typeLen+idLen+int(payloadLen) {
			return nil, invalid
		}
		total += int(payloadLen)
		if total > nfcPayloadLimit {
			return nil, invalid
		}
		start, end := typeLen+idLen, typeLen+idLen+int(payloadLen)
		record, err := decodeNFCRecord(header&7, string(data[:typeLen]), data[start:end])
		if err != nil {
			return nil, err
		}
		records = append(records, record)
		data = data[end:]
		if header&0x40 != 0 {
			if len(data) != 0 {
				return nil, invalid
			}
			return records, nil
		}
		if len(data) == 0 {
			return nil, invalid
		}
	}
	return records, nil
}

func decodeNFCRecord(tnf byte, typ string, payload []byte) (nfcRecord, error) {
	switch {
	case tnf == 1 && typ == "T" && len(payload) > 0:
		n := 1 + int(payload[0]&0x3f)
		if n > len(payload) {
			break
		}
		data := payload[n:]
		value := string(data)
		if payload[0]&0x80 != 0 {
			if len(data)%2 != 0 {
				break
			}
			order := binary.ByteOrder(binary.BigEndian)
			switch {
			case bytes.HasPrefix(data, []byte{0xfe, 0xff}):
				data = data[2:]
			case bytes.HasPrefix(data, []byte{0xff, 0xfe}):
				order, data = binary.LittleEndian, data[2:]
			}
			words := make([]uint16, len(data)/2)
			for i := range words {
				words[i] = order.Uint16(data[i*2:])
			}
			value = string(utf16.Decode(words))
		} else if !utf8.Valid(data) {
			break
		}
		return nfcRecord{Kind: "text", Lang: string(payload[1:n]), Text: &value}, nil
	case tnf == 1 && typ == "U" && len(payload) > 0 && int(payload[0]) < len(nfcURIPrefixes):
		return nfcRecord{Kind: "uri", URI: nfcURIPrefixes[payload[0]] + string(payload[1:])}, nil
	case tnf == 2:
		return nfcRecord{Kind: "mime", MIME: typ, Data: new(base64.StdEncoding.EncodeToString(payload))}, nil
	case tnf == 4:
		return nfcRecord{Kind: "external", Type: typ, Data: new(base64.StdEncoding.EncodeToString(payload))}, nil
	}
	return nfcRecord{}, fmt.Errorf("unsupported or malformed NDEF record (TNF %d, type %q)", tnf, typ)
}

var nfcForumAID = []byte{0xd2, 0x76, 0x00, 0x00, 0x85, 0x01, 0x01}

const (
	nfcFileCC   = 0xe103
	nfcFileNDEF = 0xe104
)

type nfcType4 struct {
	cc, file, committed []byte
	app                 bool
	selected            uint16
	seen                []bool
	unread              int
	readComplete        bool
	staged              []byte
	event               func(nfcEvent)
}

func newNFCType4(spec nfcTagSpec, message []byte, event func(nfcEvent)) *nfcType4 {
	cc := []byte{0, 15, 0x20, 0, 0x3b, 0, 0x34, 4, 6, 0xe1, 4, 0, 0, 0, 0}
	binary.BigEndian.PutUint16(cc[11:], uint16(*spec.MaxSize))
	if !*spec.Writable {
		cc[14] = 0xff
	}
	file := make([]byte, *spec.MaxSize)
	binary.BigEndian.PutUint16(file, uint16(len(message)))
	copy(file[2:], message)
	return &nfcType4{cc: cc, file: file, committed: bytes.Clone(message), event: event}
}

func (t *nfcType4) deselect() {
	t.finishClear()
	t.app, t.selected = false, 0
}

func (t *nfcType4) finishClear() {
	if t.staged != nil {
		t.file, t.staged = t.staged, nil
		t.resetRead()
		t.finishWrite(0)
	}
}

func nfcSW(sw uint16) []byte { return binary.BigEndian.AppendUint16(nil, sw) }

func (t *nfcType4) answer(apdu []byte) []byte {
	if len(apdu) < 4 {
		return nfcSW(0x6700)
	}
	if apdu[0] != 0 {
		return nfcSW(0x6e00)
	}
	offset := int(binary.BigEndian.Uint16(apdu[2:4]))
	switch apdu[1] {
	case 0xa4:
		if len(apdu) < 5 {
			return nfcSW(0x6700)
		}
		end := 5 + int(apdu[4])
		if len(apdu) != end && len(apdu) != end+1 {
			return nfcSW(0x6700)
		}
		switch data := apdu[5:end]; {
		case apdu[2] == 4 && bytes.Equal(data, nfcForumAID):
			t.deselect()
			t.app = true
		case apdu[2] == 0 && t.app && len(data) == 2:
			file := binary.BigEndian.Uint16(data)
			if file != nfcFileCC && file != nfcFileNDEF {
				return nfcSW(0x6a82)
			}
			t.finishClear()
			t.selected = file
			t.resetRead()
		default:
			return nfcSW(0x6a82)
		}
	case 0xb0:
		if len(apdu) != 5 {
			return nfcSW(0x6700)
		}
		n := int(apdu[4])
		if n == 0 {
			n = 256
		}
		file := t.cc
		switch t.selected {
		case nfcFileCC:
		case nfcFileNDEF:
			t.finishClear()
			file = t.file
		default:
			return nfcSW(0x6986)
		}
		if offset+n > len(file) {
			return nfcSW(0x6b00)
		}
		if t.selected == nfcFileNDEF {
			t.recordRead(offset, n)
		}
		return append(bytes.Clone(file[offset:offset+n]), 0x90, 0)
	case 0xd6:
		if t.selected != nfcFileNDEF {
			return nfcSW(0x6986)
		}
		if t.cc[14] != 0 {
			return nfcSW(0x6982)
		}
		if len(apdu) < 6 || int(apdu[4]) != len(apdu)-5 {
			return nfcSW(0x6700)
		}
		if offset+len(apdu)-5 > len(t.file) {
			return nfcSW(0x6b00)
		}
		file := t.file
		if t.staged != nil {
			file = t.staged
		}
		data := apdu[5:]
		nlen := [2]byte{file[0], file[1]}
		if offset < 2 {
			copy(nlen[offset:], data)
		}
		size := int(binary.BigEndian.Uint16(nlen[:]))
		if size+2 > len(file) {
			t.staged = nil
			t.event(nfcEvent{Event: "error", Error: "written NDEF length exceeds tag capacity"})
			return nfcSW(0x6700)
		}
		if size == 0 && offset < 2 && t.staged == nil {
			// NLEN zero starts a write. Keep the committed file until a valid final
			// NLEN arrives, or a read/deselect commits a deliberate blank tag.
			file = bytes.Clone(t.file)
			t.staged = file
		}
		copy(file[offset:], data)
		if size != 0 {
			t.file, t.staged = file, nil
			t.resetRead()
			t.finishWrite(size)
		}
	default:
		return nfcSW(0x6d00)
	}
	return nfcSW(0x9000)
}

func (t *nfcType4) resetRead() {
	size := int(binary.BigEndian.Uint16(t.file)) + 2
	t.unread = min(size, len(t.file))
	t.seen = make([]bool, t.unread)
	t.readComplete = size > len(t.file)
}

func (t *nfcType4) recordRead(offset, n int) {
	if t.readComplete {
		return
	}
	for at := offset; at < min(offset+n, len(t.seen)); at++ {
		if !t.seen[at] {
			t.seen[at] = true
			t.unread--
		}
	}
	if t.unread == 0 {
		t.readComplete = true
		t.event(nfcEvent{Event: "read", Bytes: new(len(t.seen) - 2)})
	}
}

func (t *nfcType4) finishWrite(size int) {
	message := t.file[2 : 2+size]
	if bytes.Equal(t.committed, message) {
		return
	}
	t.committed = bytes.Clone(message)
	records, err := decodeNDEF(message)
	if err != nil {
		t.event(nfcEvent{Event: "error", Error: err.Error()})
		return
	}
	t.event(nfcEvent{Event: "write", NDEF: &records, Bytes: &size})
}
