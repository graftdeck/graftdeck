package logx

import (
	"encoding/json"
	"io"
	"os"
	"strings"
)

// Query returns the newest lines (newest first) of a JSON-lines log that match: text (case-insensitive), lowest
// level, component and session. It reads at most the file's last 16 MB.
func Query(path, text, level, component, session string, limit int) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	const window = 16 << 20
	off := int64(0)
	if fi.Size() > window {
		off = fi.Size() - window
	}
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return nil, err
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if off > 0 && len(lines) > 0 {
		lines = lines[1:] // cut by the window
	}
	rank := map[string]int{"DEBUG": 0, "INFO": 1, "WARN": 2, "ERROR": 3}
	text, level = strings.ToLower(text), strings.ToUpper(level)
	out := []string{}
	for i := len(lines) - 1; i >= 0 && len(out) < limit; i-- {
		l := lines[i]
		if text != "" && !strings.Contains(strings.ToLower(l), text) {
			continue
		}
		var m struct {
			Level     string `json:"level"`
			Component string `json:"component"`
			Session   string `json:"session_id"`
		}
		if json.Unmarshal([]byte(l), &m) != nil {
			continue
		}
		if level != "" && rank[m.Level] < rank[level] || component != "" && m.Component != component || session != "" && m.Session != session {
			continue
		}
		out = append(out, l)
	}
	return out, nil
}
