package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/logx"
)

type brokenPretranslator struct {
	fakeBackend
	err error
}

func (b *brokenPretranslator) Pretranslation(context.Context) (backend.Pretranslation, error) {
	return backend.Pretranslation{}, b.err
}
func (b *brokenPretranslator) PretranslationAction(context.Context, string) error { return nil }

// The warning says what the engine answered (it named no error before: Windows stranger test, 21:16:55).
func TestPretranslationWarningCarriesTheError(t *testing.T) {
	logs := t.TempDir()
	if err := logx.Init(logs, "debug", "json"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logx.Init("", "info", "text") })
	m := newTestManager(t, &brokenPretranslator{err: errors.New("x86sim aot status exited -1: hub not running")})
	if _, _, err := m.Pretranslation(t.Context(), "fake"); err == nil {
		t.Fatal("no error")
	}
	raw, err := os.ReadFile(filepath.Join(logs, "graftdeck.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	for line := range bytes.Lines(raw) {
		if bytes.Contains(line, []byte(`"event":"pretranslation.status"`)) {
			if err := json.Unmarshal(line, &record); err != nil {
				t.Fatal(err)
			}
		}
	}
	if record["err"] != "x86sim aot status exited -1: hub not running" || record["backend"] != "fake" || record["timeout"] != false ||
		record["duration_ms"] == nil || record["probe_timeout_ms"] != float64(pretransTimeout.Milliseconds()) {
		t.Fatalf("pre-translation warning: %v", record)
	}
}
