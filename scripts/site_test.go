package scripts_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The guide site carries every guide of docs/guide in README's order, the panel's own renderer, and the newest release
// for its install commands.
func TestSiteBuildPutsTheGuidesTogether(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is required by site-build.sh")
	}
	out := filepath.Join(t.TempDir(), "site")
	cmd := exec.Command("bash", "site-build.sh", out)
	cmd.Env = append(os.Environ(), "SITE_RELEASE=v9.9.9-rc.1", "SITE_COMMIT=0123abc")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	for _, f := range []string{"index.html", "site.js", "site.css", "docs.js", "favicon.svg", "mark.svg", "mark-dark.svg", ".nojekyll"} {
		if _, err := os.Stat(filepath.Join(out, f)); err != nil {
			t.Errorf("missing %s: %v", f, err)
		}
	}
	renderer, err := os.ReadFile("../internal/panel/web/js/docs.js")
	must(t, err)
	if copied, err := os.ReadFile(filepath.Join(out, "docs.js")); err != nil || string(copied) != string(renderer) {
		t.Errorf("the site's docs.js is not the panel's renderer: %v", err)
	}
	var guides []struct{ Name, Title, About string }
	b, err := os.ReadFile(filepath.Join(out, "guides", "index.json"))
	must(t, err)
	must(t, json.Unmarshal(b, &guides))
	readme, err := os.ReadFile("../docs/guide/README.md")
	must(t, err)
	var names []string
	for _, g := range guides {
		names = append(names, g.Name)
		if g.Title == "" || g.About == "" || strings.Contains(g.About, "`") || strings.ToUpper(g.About[:1]) != g.About[:1] {
			t.Errorf("guide entry %+v", g)
		}
		if !strings.Contains(string(readme), "("+g.Name+".md)") {
			t.Errorf("%s is not in docs/guide/README.md", g.Name)
		}
		src, err := os.ReadFile(filepath.Join("..", "docs", "guide", g.Name+".md"))
		must(t, err)
		if got, err := os.ReadFile(filepath.Join(out, "guides", g.Name+".md")); err != nil || string(got) != string(src) {
			t.Errorf("guide %s differs from docs/guide: %v", g.Name, err)
		}
	}
	files, err := filepath.Glob("../docs/guide/*.md")
	must(t, err)
	for _, f := range files {
		if name := strings.TrimSuffix(filepath.Base(f), ".md"); name != "README" && !slices.Contains(names, name) {
			t.Errorf("guide %s is not on the site", name)
		}
	}
	if names[0] != "getting-started" {
		t.Errorf("guides not in README's order: %v", names)
	}
	if b, err := os.ReadFile(filepath.Join(out, "release.json")); err != nil || strings.TrimSpace(string(b)) != `{"tag":"v9.9.9-rc.1"}` {
		t.Errorf("release.json = %s, %v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(out, "build.json")); err != nil || strings.TrimSpace(string(b)) != `{"commit":"0123abc"}` {
		t.Errorf("build.json = %s, %v", b, err)
	}
}
