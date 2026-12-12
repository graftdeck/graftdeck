package session

import (
	"fmt"
	"io"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/store"
)

// writeLogHeader opens a build or test log with what runs where, so the log explains itself when it is read apart
// from the panel (downloaded, exported or shared): Graftdeck's and the engine's versions, the session, the device and
// the project. It names no account, token or repository address.
func writeLogHeader(w io.Writer, what string, s *store.Session, versions map[string]string, detail string) {
	first := []string{"== graftdeck " + what}
	for _, k := range sortedKeys(versions) {
		first = append(first, k+" "+versions[k])
	}
	first = append(first, "session "+s.ID, "started "+time.Now().UTC().Format(time.RFC3339))
	second := []string{"== engine " + s.Backend}
	if device := strings.TrimSpace(s.Device + " " + s.Runtime); device != "" {
		second = append(second, "device "+device)
	}
	if p := s.Project; p != "" {
		second = append(second, "project "+filepath.Base(strings.TrimRight(p, "/")))
	}
	if rel, _ := s.Stats[StatPrebuiltApp].(string); rel != "" {
		second = append(second, "prebuilt app "+path.Base(rel))
	}
	if detail != "" {
		second = append(second, detail)
	}
	fmt.Fprintf(w, "%s\n%s\n", strings.Join(first, " · "), strings.Join(second, " · "))
}

// writeLogFooter closes the log with how it ended: the outcome, the time it took and, on a failure, the error (which
// starts with the log's first error lines), in at most limit bytes.
func writeLogFooter(w io.Writer, what string, started time.Time, summary string, err error, limit int) {
	took := time.Since(started).Round(100 * time.Millisecond)
	line := fmt.Sprintf("\n== graftdeck %s done in %s: %s\n", what, took, summary)
	if err != nil {
		line = fmt.Sprintf("\n== graftdeck %s failed after %s: %s\n", what, took, err.Error())
	}
	if len(line) > limit {
		line = firstBytes(line, limit-4) + "\n" // firstBytes adds "…" (3 bytes)
	}
	io.WriteString(w, line)
}

func runSummary(res RunResult) string {
	if res.BundleID == "" {
		return "nothing ran"
	}
	return fmt.Sprintf("%s running (build %s, incremental %t, install skipped %t)", res.BundleID,
		res.Duration.Round(100*time.Millisecond), res.Incremental, res.InstallSkipped)
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
