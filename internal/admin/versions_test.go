package admin

import (
	"context"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/backend"
)

type memoryProbeEngine struct{ backend.Backend }

func (memoryProbeEngine) Name() string { return "x86sim" }
func (memoryProbeEngine) Toolchain(context.Context) (backend.ToolchainInfo, error) {
	return backend.ToolchainInfo{Host: backend.Host{FreeMB: 16 * 1024}}, nil
}

func TestRuntimeMemoryUsesOnlyRecentToolchainChecks(t *testing.T) {
	for _, tc := range []struct {
		name string
		age  time.Duration
		want float64
	}{
		{"fresh", time.Second, 6 * 1024},
		{"stale", time.Minute, 16 * 1024},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Service{Cache: &Cache{vals: map[string]*Cached{
				"toolchain/x86sim": {Val: backend.ToolchainInfo{Host: backend.Host{FreeMB: 6 * 1024}}, At: time.Now().Add(-tc.age)},
			}}}
			if host := s.runtimeHostMemory(t.Context(), memoryProbeEngine{}); host.FreeMB != tc.want {
				t.Fatalf("free memory = %v MiB, want %v MiB", host.FreeMB, tc.want)
			}
		})
	}
}
