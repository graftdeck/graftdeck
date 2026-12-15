package backend

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Casimir rf_packets.pdl. The socket supplies the actual sender ID on the receiving side.
const (
	rfData byte = iota
	rfPollCommand
	rfPollResponse
	rfSelectCommand
	rfSelectResponse
	rfDeactivate
	rfFieldInfo
)

const (
	rfNfcA         = 0
	rfUndetermined = 0
	rfIsoDep       = 4
	rfBroadcast    = 0xffff
	rfHeaderSize   = 9
	rfPollInterval = 250 * time.Millisecond
)

// ErrNFCNoHCE reports that polling found no active Type 4A listener.
var ErrNFCNoHCE = errors.New("no card emulation service answered: is an app with a HostApduService installed and the screen on?")

type rfPacket struct {
	sender, receiver                           uint16
	technology, protocol, kind, bitrate, power byte
	body                                       []byte
}

type rfLink struct {
	net.Conn
	input *bufio.Reader
}

func dialRF(ctx context.Context, path string) (*rfLink, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
	if err != nil {
		return nil, fmt.Errorf("connect to Cuttlefish Casimir RF: %w", err)
	}
	return newRFLink(conn), nil
}

func newRFLink(conn net.Conn) *rfLink {
	return &rfLink{conn, bufio.NewReaderSize(conn, 2+65535)}
}

func (l *rfLink) send(p rfPacket) error {
	if len(p.body) > 65535-rfHeaderSize {
		return errors.New("Casimir RF payload is too large")
	}
	frame := make([]byte, 2+rfHeaderSize+len(p.body))
	binary.LittleEndian.PutUint16(frame, uint16(len(frame)-2))
	binary.LittleEndian.PutUint16(frame[2:], p.sender)
	binary.LittleEndian.PutUint16(frame[4:], p.receiver)
	frame[6], frame[7], frame[8], frame[9], frame[10] = p.technology, p.protocol, p.kind, p.bitrate, p.power
	copy(frame[11:], p.body)
	n, err := l.Write(frame)
	if err == nil && n != len(frame) {
		err = io.ErrShortWrite
	}
	return err
}

func (l *rfLink) receive() (rfPacket, error) {
	// Peek keeps both a partial length and a partial frame across a polling deadline.
	prefix, err := l.input.Peek(2)
	if err != nil {
		return rfPacket{}, err
	}
	n := int(binary.LittleEndian.Uint16(prefix))
	frame, err := l.input.Peek(2 + n)
	if err != nil {
		return rfPacket{}, err
	}
	body := frame[2:]
	p := rfPacket{kind: 0xff}
	if len(body) >= rfHeaderSize {
		p = rfPacket{
			sender: binary.LittleEndian.Uint16(body), receiver: binary.LittleEndian.Uint16(body[2:]),
			technology: body[4], protocol: body[5], kind: body[6], bitrate: body[7], power: body[8],
			body: append([]byte(nil), body[9:]...),
		}
	}
	_, _ = l.input.Discard(2 + n)
	return p, nil
}

func rfTimeout(err error) bool { return errors.Is(err, os.ErrDeadlineExceeded) }

func (l *rfLink) wait(ctx context.Context, limit time.Time, matches func(rfPacket) bool) (rfPacket, error) {
	deadline, ok := ctx.Deadline()
	if ok && deadline.Before(limit) {
		limit = deadline
	}
	if err := l.SetReadDeadline(limit); err != nil {
		return rfPacket{}, err
	}
	for ctx.Err() == nil && time.Now().Before(limit) {
		p, err := l.receive()
		if err != nil {
			return rfPacket{}, cmpError(ctx.Err(), err)
		}
		if matches(p) {
			return p, nil
		}
	}
	return rfPacket{}, cmpError(ctx.Err(), os.ErrDeadlineExceeded)
}

func (p rfPacket) isType4PollResponse() bool {
	if p.kind != rfPollResponse || p.technology != rfNfcA || p.protocol != rfUndetermined ||
		p.receiver == rfBroadcast || p.receiver == p.sender || p.sender == rfBroadcast || len(p.body) < 3 {
		return false
	}
	n := int(p.body[0])
	return (n == 4 || n == 7 || n == 10) && len(p.body) == n+3 && p.body[n+1]&1 != 0
}

func (p rfPacket) isIsoDep(kind byte, sender, receiver uint16) bool {
	return p.kind == kind && p.technology == rfNfcA && p.protocol == rfIsoDep && p.sender == sender && p.receiver == receiver
}

func runNFCReader(ctx context.Context, link *rfLink, apdus [][]byte, selectAID bool) (responses [][]byte, err error) {
	defer link.Close()
	stop := context.AfterFunc(ctx, func() { _ = link.SetReadDeadline(time.Now()) })
	defer stop()
	send := func(kind, protocol byte, peer uint16, body []byte) error {
		_ = link.SetWriteDeadline(time.Now().Add(time.Second))
		return link.send(rfPacket{receiver: peer, kind: kind, protocol: protocol, power: 10, body: body})
	}
	if err := send(rfFieldInfo, rfUndetermined, rfBroadcast, []byte{1}); err != nil {
		return nil, fmt.Errorf("turn on Casimir RF field: %w", err)
	}
	defer func() {
		if offErr := send(rfFieldInfo, rfUndetermined, rfBroadcast, []byte{0}); offErr != nil && err == nil {
			err = fmt.Errorf("turn off Casimir RF field: %w", offErr)
		}
	}()

	end := time.Now().Add(5 * time.Second)
	var listener rfPacket
	for {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err := send(rfPollCommand, rfUndetermined, rfBroadcast, []byte{0, 0x52}); err != nil {
			return nil, fmt.Errorf("poll Casimir NFC-A: %w", err)
		}
		pollEnd := time.Now().Add(rfPollInterval)
		if end.Before(pollEnd) {
			pollEnd = end
		}
		p, err := link.wait(ctx, pollEnd, rfPacket.isType4PollResponse)
		if err == nil {
			listener = p
			break
		}
		if !rfTimeout(err) {
			return nil, fmt.Errorf("poll Casimir NFC-A: %w", err)
		}
		if !time.Now().Before(end) {
			return nil, ErrNFCNoHCE
		}
	}

	exchange := func(kind byte, command []byte, reply byte, wait time.Duration, validBody func([]byte) bool) (rfPacket, error) {
		// Drop packets already queued before this request. The wire has no transaction IDs.
		_, err := link.wait(ctx, time.Now().Add(time.Millisecond), func(rfPacket) bool { return false })
		if !rfTimeout(err) {
			return rfPacket{}, err
		}
		if err := send(kind, rfIsoDep, listener.sender, command); err != nil {
			return rfPacket{}, err
		}
		return link.wait(ctx, time.Now().Add(wait), func(p rfPacket) bool {
			return p.isIsoDep(reply, listener.sender, listener.receiver) && validBody(p.body)
		})
	}
	if _, err := exchange(rfSelectCommand, []byte{0}, rfSelectResponse, 2*time.Second, func(b []byte) bool {
		return len(b) >= 2 && int(b[0]) == len(b)-1
	}); err != nil {
		return nil, fmt.Errorf("select Casimir Type 4A listener: %w", err)
	}

	responses = make([][]byte, 0, len(apdus))
	for i, apdu := range apdus {
		p, err := exchange(rfData, apdu, rfData, 3*time.Second, func(b []byte) bool { return len(b) >= 2 })
		if err != nil {
			return nil, fmt.Errorf("receive response to Casimir APDU %d: %w", i+1, err)
		}
		if i == 0 && selectAID {
			if sw := binary.BigEndian.Uint16(p.body[len(p.body)-2:]); sw != 0x9000 {
				return nil, fmt.Errorf("HCE service refused AID selection (status %04X)", sw)
			}
			continue
		}
		responses = append(responses, p.body)
	}
	return responses, nil
}

func (v cuttlefishVM) nfcSocket(ctx context.Context, device string) (string, error) {
	groups, err := v.list(ctx)
	if err != nil {
		return "", err
	}
	group := findAndroidVM(groups, device)
	if group == nil || len(group.Instances) != 1 {
		return "", errors.New("NFC requires a Cuttlefish session with one running instance")
	}
	inst := group.Instances[0]
	number := inst.number()
	if number <= 0 || !strings.EqualFold(inst.Status, "running") {
		return "", errors.New("NFC requires a Cuttlefish session with one running instance")
	}

	// Prefer the group's own paths when fleet reports them. Older fleet output omits these paths.
	for _, dir := range []string{group.AssemblyDir, group.HomeDirectory, group.Home} {
		if !filepath.IsAbs(dir) {
			continue
		}
		for _, name := range []string{"cuttlefish_config.json", "cuttlefish/assembly/cuttlefish_config.json", ".cuttlefish_config.json"} {
			if socket := nfcSocketFromConfig(filepath.Join(dir, name), number, group.Name); socket != "" {
				return socket, nil
			}
		}
	}
	if socket := nfcSocketFromLaunchers(ctx, "/proc", number, group.Name); socket != "" {
		return socket, nil
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return "", fmt.Errorf("could not find the active cuttlefish_config.json with environments_uds_dir for Cuttlefish group %s instance %d", group.Name, number)
}

func nfcSocketFromConfig(file string, number int, group string) string {
	if info, err := os.Stat(file); err != nil || !info.Mode().IsRegular() {
		return ""
	}
	f, err := os.Open(file)
	if err != nil {
		return ""
	}
	defer f.Close()
	var cfg struct {
		Environments string `json:"environments_uds_dir"`
		Instances    map[string]struct {
			Serial string `json:"serial_number"`
		} `json:"instances"`
	}
	if jsonErr := json.NewDecoder(io.LimitReader(f, androidCommandBytes)).Decode(&cfg); jsonErr != nil || !filepath.IsAbs(cfg.Environments) ||
		cfg.Instances[strconv.Itoa(number)].Serial != group {
		return ""
	}
	return filepath.Join(cfg.Environments, "env-"+strconv.Itoa(number), "casimir_rf.sock")
}

// run_cvd inherits the active assembly's config. Match the instance's configured serial, which Graftdeck sets to
// its group name, before using it. Several running groups can share a host and reuse a slot number over time.
func nfcSocketFromLaunchers(ctx context.Context, proc string, number int, group string) string {
	entries, _ := os.ReadDir(proc)
	for _, entry := range entries {
		if ctx.Err() != nil {
			return ""
		}
		if _, err := strconv.Atoi(entry.Name()); err != nil || !entry.IsDir() {
			continue
		}
		dir := filepath.Join(proc, entry.Name())
		name, _ := os.ReadFile(filepath.Join(dir, "comm"))
		if strings.TrimSpace(string(name)) != "run_cvd" {
			continue
		}
		for _, source := range []struct{ file, prefix string }{
			{"environ", "CUTTLEFISH_CONFIG_FILE="},
			{"environ", "HOME="},
			{"cmdline", "--config_file="},
		} {
			data, _ := os.ReadFile(filepath.Join(dir, source.file))
			for word := range strings.SplitSeq(string(data), "\x00") {
				if file, ok := strings.CutPrefix(word, source.prefix); ok && filepath.IsAbs(file) {
					if source.prefix == "HOME=" {
						file = filepath.Join(file, ".cuttlefish_config.json")
					}
					if socket := nfcSocketFromConfig(file, number, group); socket != "" {
						return socket
					}
				}
			}
		}
	}
	return ""
}
