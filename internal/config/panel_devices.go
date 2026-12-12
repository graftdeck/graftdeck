package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/graftdeck/graftdeck/internal/store"
)

// PoolMemory is the installer's planning estimate for warm devices on one host, in MiB.
type PoolMemory struct {
	IOSMiB     int `json:"ios_mib"`
	AndroidMiB int `json:"android_mib"`
	ReserveMiB int `json:"reserve_mib"`
}

func (c Config) validatePanelDevices() []string {
	var errs []string
	switch c.Session.DefaultPlatform {
	case "", "ios", "android":
	default:
		errs = append(errs, "session.default_platform must be empty, ios or android")
	}
	switch name := c.Session.DefaultIOSEngine; name {
	case "":
	case "x86sim", "xnulinux":
		if !slices.Contains(c.Backend.Enabled, name) {
			errs = append(errs, "session.default_ios_engine must be enabled")
		}
	default:
		errs = append(errs, "session.default_ios_engine must be empty, x86sim or xnulinux")
	}
	if name := c.Session.DefaultDevice; name != "" && !validDeviceModel(name) {
		errs = append(errs, "session.default_device must be a device model")
	}
	p := c.Panel.PoolMemory
	if p.IOSMiB <= 0 || p.AndroidMiB <= 0 || p.ReserveMiB < 0 {
		errs = append(errs, "panel.pool_memory needs positive device costs and a nonnegative reserve")
	}
	if strings.TrimSpace(c.Panel.RestartCommand) == "" || strings.ContainsAny(c.Panel.RestartCommand, "\x00\r\n") {
		errs = append(errs, "panel.restart_command must be one operator command")
	}
	if c.Panel.EngineCheckBytes <= 0 {
		errs = append(errs, "panel.engine_check_bytes must be positive")
	}
	if err := c.validateDefaultPlatform(); err != nil {
		errs = append(errs, err.Error())
	}
	return errs
}

func (c Config) validateDefaultPlatform() error {
	if p := c.Session.DefaultPlatform; p == "ios" || p == "android" {
		for _, name := range c.Backend.Enabled {
			if (p == "android") == (name == "android") {
				return nil
			}
		}
		return fmt.Errorf("session.default_platform %q has no enabled engine", p)
	}
	return nil
}

func validDeviceModel(s string) bool {
	return s != "" && strings.TrimSpace(s) == s && !strings.HasPrefix(s, "-") && !strings.ContainsAny(s, "\x00\r\n")
}

var configWrites sync.Mutex

// UpdateFile keeps the read, edit and backup together when the panel and MCP save concurrently.
func UpdateFile(path string, edit func([]byte) ([]byte, error)) (Config, error) {
	configWrites.Lock()
	defer configWrites.Unlock()
	if path == "" {
		return Config{}, errors.New("configuration file is not wired in this build")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return Config{}, err
	}
	unlock, busy, err := store.TryLockFile(path + ".lock")
	if err != nil {
		return Config{}, err
	}
	if busy {
		return Config{}, errors.New("another process is saving the configuration; try again")
	}
	defer unlock()
	old, err := ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	file, err := edit(old)
	if err != nil {
		return Config{}, err
	}
	return save(path, file, old)
}

func ReadFile(path string) ([]byte, error) {
	if path == "" {
		return nil, errors.New("configuration file is not wired in this build")
	}
	file, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return file, err
}

// SetFileField changes one JSON setting while keeping the other settings and whole-line comments.
func SetFileField(file []byte, dotted string, value any) ([]byte, error) {
	if len(bytes.TrimSpace(file)) == 0 {
		file = []byte("{}\n")
	}
	masked := bytes.Clone(file)
	for line := range bytes.SplitSeq(masked, []byte("\n")) {
		if bytes.HasPrefix(bytes.TrimSpace(line), []byte("//")) {
			for i := range line {
				line[i] = ' '
			}
		}
	}
	if !json.Valid(masked) {
		return nil, errors.New("configuration must be one JSON object")
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return setField(file, masked, strings.Split(dotted, "."), raw, 1)
}

func setField(file, masked []byte, keys []string, value []byte, depth int) ([]byte, error) {
	if bytes.Equal(bytes.TrimSpace(masked), []byte("null")) {
		return setField([]byte("{}"), []byte("{}"), keys, value, depth)
	}
	dec := json.NewDecoder(bytes.NewReader(masked))
	start, err := dec.Token()
	if err != nil || start != json.Delim('{') {
		return nil, errors.New("configuration section must be a JSON object")
	}
	end := int(dec.InputOffset())
	var from, to int
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil, err
		}
		pos := int(dec.InputOffset())
		if err := dec.Decode(new(json.RawMessage)); err != nil {
			return nil, err
		}
		end = int(dec.InputOffset())
		if strings.EqualFold(key.(string), keys[0]) {
			for masked[pos] != ':' {
				pos++
			}
			pos++
			from = end - len(bytes.TrimLeft(masked[pos:end], " \t\r\n"))
			to = end
		}
	}
	if to != 0 {
		if len(keys) > 1 {
			value, err = setField(file[from:to], masked[from:to], keys[1:], value, depth+1)
			if err != nil {
				return nil, err
			}
		}
		return slices.Concat(file[:from], value, file[to:]), nil
	}
	for _, key := range slices.Backward(keys[1:]) {
		value = fmt.Appendf(nil, "{%q: %s}", key, value)
	}
	comma := ""
	if masked[end-1] != '{' {
		comma = ","
	}
	line := fmt.Appendf(nil, "%s\n%s%q: %s", comma, strings.Repeat("  ", depth), keys[0], value)
	tail := file[end:]
	if !bytes.Contains(tail, []byte("\n")) {
		tail = slices.Concat([]byte("\n"+strings.Repeat("  ", depth-1)), tail)
	}
	return slices.Concat(file[:end], line, tail), nil
}
