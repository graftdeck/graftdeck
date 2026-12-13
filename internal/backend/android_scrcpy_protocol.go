package backend

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"time"
)

// scrcpy v5.0.1 and v5.1 (whose server protocol is the same) Streamer.java and app/src/demuxer.c use one codec ID,
// then 12-byte session and media headers. Media payloads are complete units.
const (
	scrcpySessionFlag = 1 << 63
	scrcpyConfigFlag  = 1 << 62
	scrcpyKeyFlag     = 1 << 61
)

type scrcpySize struct{ width, height int }

type scrcpyPacket struct {
	size        scrcpySize
	config, key bool
	data        []byte
}

var errScrcpyVideoBudget = errors.New("scrcpy video byte-rate budget exceeded")

type scrcpyVideoBudget struct {
	rate, burst   int
	maxConfig     int
	input, output scrcpyAllowance
}

type scrcpyAllowance struct {
	bytes float64
	last  time.Time
}

func (limits *scrcpyVideoBudget) take(b *scrcpyAllowance, n int, now time.Time) bool {
	if b.last.IsZero() {
		b.bytes = float64(limits.burst)
	} else {
		b.bytes = min(float64(limits.burst), b.bytes+now.Sub(b.last).Seconds()*float64(limits.rate))
	}
	b.last = now
	if b.bytes < float64(n) {
		return false
	}
	b.bytes -= float64(n)
	return true
}

func readScrcpyPacket(r io.Reader, limit int, budget *scrcpyVideoBudget) (scrcpyPacket, error) {
	var head [12]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return scrcpyPacket{}, err
	}
	flags := binary.BigEndian.Uint64(head[:8])
	n := binary.BigEndian.Uint32(head[8:])
	if flags&scrcpySessionFlag != 0 {
		if budget != nil && !budget.take(&budget.input, len(head), time.Now()) {
			return scrcpyPacket{}, errScrcpyVideoBudget
		}
		w := binary.BigEndian.Uint32(head[4:])
		if w == 0 || w > 65535 || n == 0 || n > 65535 {
			return scrcpyPacket{}, errors.New("invalid scrcpy video dimensions")
		}
		return scrcpyPacket{size: scrcpySize{int(w), int(n)}}, nil
	}
	if n == 0 || uint64(n) > uint64(limit) || limit < 1 {
		return scrcpyPacket{}, fmt.Errorf("scrcpy packet size %d is out of bounds", n)
	}
	// The header gives the cost before allocating or reading any media bytes.
	if budget != nil && !budget.take(&budget.input, len(head)+int(n), time.Now()) {
		return scrcpyPacket{}, errScrcpyVideoBudget
	}
	data := make([]byte, int(n))
	if _, err := io.ReadFull(r, data); err != nil {
		return scrcpyPacket{}, err
	}
	return scrcpyPacket{config: flags&scrcpyConfigFlag != 0, key: flags&scrcpyKeyFlag != 0, data: data}, nil
}

type scrcpyVideo struct {
	size     scrcpySize
	sps, pps []byte
	needsKey bool
}

func (v *scrcpyVideo) updateConfig(data []byte, limit int) error {
	for start, n := startCode(data, 0); start >= 0 && start+n < len(data); {
		next, nextLen := startCode(data, start+n+1)
		end := len(data)
		if next >= 0 {
			end = next
		}
		kind := data[start+n] & 31
		if kind == 7 || kind == 8 {
			dst, other := &v.sps, v.pps
			if kind == 8 {
				dst, other = &v.pps, v.sps
			}
			if end-start > limit-len(other) {
				return errors.New("scrcpy codec configuration exceeds the cache limit")
			}
			*dst = append((*dst)[:0], data[start:end]...)
		}
		start, n = next, nextLen
	}
	return nil
}

func (v *scrcpyVideo) frame(p scrcpyPacket, limit int, budget *scrcpyVideoBudget) ([]byte, error) {
	if p.size.width != 0 {
		*v = scrcpyVideo{size: p.size, needsKey: true}
		return nil, nil
	}
	if v.size.width == 0 {
		return nil, errors.New("scrcpy stream has no initial session header")
	}
	configLimit := limit
	if budget != nil && budget.maxConfig > 0 {
		configLimit = min(configLimit, budget.maxConfig)
	}
	if p.config {
		return nil, v.updateConfig(p.data, configLimit)
	}
	if v.needsKey && !p.key {
		return nil, nil
	}
	n := len(p.data)
	if p.key {
		if len(v.sps) == 0 || len(v.pps) == 0 {
			// Some encoders include the parameter sets directly in the key frame.
			if err := v.updateConfig(p.data, configLimit); err != nil {
				return nil, err
			}
		}
		if len(v.sps) == 0 || len(v.pps) == 0 {
			return nil, nil
		}
		n += len(v.sps) + len(v.pps)
	}
	if n > limit {
		return nil, errors.New("scrcpy access unit exceeds the frame limit")
	}
	// Each key frame copies the cached parameter sets again. Charge the
	// complete viewer frame without reducing the incoming packet allowance.
	if budget != nil && !budget.take(&budget.output, 4+n, time.Now()) {
		return nil, errScrcpyVideoBudget
	}
	unit := make([]byte, 4, 4+n)
	binary.BigEndian.PutUint32(unit, uint32(n))
	if p.key {
		unit = append(unit, v.sps...)
		unit = append(unit, v.pps...)
		v.needsKey = false
	}
	return append(unit, p.data...), nil
}

// scrcpy v5.0.1 and v5.1 (whose server protocol is the same) app/src/control_msg.[ch] and ControlMessageReader.java
// define the message IDs, actions and big-endian control fields.
const (
	scrcpyInjectKey   = 0
	scrcpyInjectText  = 1
	scrcpyInjectTouch = 2
	scrcpyClipboard   = 9
	scrcpyRotate      = 11
	scrcpyResetVideo  = 17

	scrcpyDown = 0
	scrcpyUp   = 1
	scrcpyMove = 2

	scrcpyTypeBytes      = 300
	scrcpyClipboardBytes = (1 << 18) - 14
	// A JSON string may encode each byte with up to six ASCII bytes.
	scrcpyInputJSONBytes = 6*scrcpyClipboardBytes + 4096
)

func scrcpyKey(action byte, code uint32) []byte {
	b := make([]byte, 14)
	b[0], b[1] = scrcpyInjectKey, action
	binary.BigEndian.PutUint32(b[2:], code)
	return b
}

func scrcpyText(text string) []byte {
	b := make([]byte, 1, 5+len(text))
	b[0] = scrcpyInjectText
	b = binary.BigEndian.AppendUint32(b, uint32(len(text)))
	return append(b, text...)
}

func scrcpyPaste(text string) []byte {
	b := make([]byte, 10, 14+len(text))
	// Sequence zero disables clipboard acknowledgements. Clipboard autosync
	// is also off so the host never reads the device's clipboard contents.
	b[0], b[9] = scrcpyClipboard, 1
	b = binary.BigEndian.AppendUint32(b, uint32(len(text)))
	return append(b, text...)
}

type scrcpyPoint struct{ x, y int }

func scrcpyTouch(action byte, id uint64, point scrcpyPoint, size scrcpySize) []byte {
	b := make([]byte, 32)
	b[0], b[1] = scrcpyInjectTouch, action
	binary.BigEndian.PutUint64(b[2:], id)
	binary.BigEndian.PutUint32(b[10:], uint32(point.x))
	binary.BigEndian.PutUint32(b[14:], uint32(point.y))
	binary.BigEndian.PutUint16(b[18:], uint16(size.width))
	binary.BigEndian.PutUint16(b[20:], uint16(size.height))
	if action != scrcpyUp {
		binary.BigEndian.PutUint16(b[22:], 0xffff)
	}
	return b
}
