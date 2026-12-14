package scripts_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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
	for _, f := range []string{"index.html", "site.js", "site.css", "docs.js", "favicon.svg", "mark.svg", "mark-dark.svg", ".nojekyll", "demo.mp4", "demo.gif"} {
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
	if b, err := os.ReadFile(filepath.Join(out, "build.json")); err != nil || strings.TrimSpace(string(b)) != `{"commit":"0123abc","release":"v9.9.9-rc.1"}` {
		t.Errorf("build.json = %s, %v", b, err)
	}
}

// The site's front page repeats the README's install commands and tagline; they must not drift apart (the guides
// themselves come from docs/guide, see TestSiteBuildPutsTheGuidesTogether).
func TestSiteOverviewMatchesTheReadme(t *testing.T) {
	site, err := os.ReadFile("../site/site.js")
	must(t, err)
	tagged := regexp.MustCompile(`https://github\.com/graftdeck/graftdeck/releases/download/v[0-9][^/\s]*`)
	releases := map[string]string{} // the release each document's install commands name
	for _, doc := range []string{"../README.md", "../docs/guide/getting-started.md"} {
		b, err := os.ReadFile(doc)
		must(t, err)
		for _, u := range tagged.FindAllString(string(b), -1) {
			if prev, ok := releases[doc]; ok && prev != u {
				t.Errorf("%s names two releases in its install commands: %s and %s", doc, prev, u)
			}
			releases[doc] = u
		}
		for _, want := range []string{`irm DOWNLOAD/install.ps1 | iex`, `curl -fsSLO DOWNLOAD/install.sh && bash install.sh`} {
			found := false
			for _, line := range strings.Split(string(b), "\n") {
				if tagged.ReplaceAllString(strings.TrimSpace(line), "DOWNLOAD") == want {
					found = true
				}
			}
			if !found {
				t.Errorf("%s has no install command %q (with a release's download address)", doc, want)
			}
			if !strings.Contains(string(site), "`"+strings.ReplaceAll(want, "DOWNLOAD", "${download}")+"`") {
				t.Errorf("site/site.js does not offer %q as %s does", want, doc)
			}
		}
	}
	if releases["../README.md"] != releases["../docs/guide/getting-started.md"] {
		t.Errorf("README.md installs %s but the getting-started guide installs %s", releases["../README.md"], releases["../docs/guide/getting-started.md"])
	}
	readme, err := os.ReadFile("../README.md")
	must(t, err)
	tagline := regexp.MustCompile(`(?m)^\*\*(.+?)\. No Mac required\.\*\*$`).FindSubmatch(readme)
	if tagline == nil || !strings.Contains(string(site), "<h1>"+string(tagline[1])+"</h1>") {
		t.Errorf("the site's heading is not the README's tagline %q", tagline)
	}
	// the same demo on both: README shows docs/screens/demo.gif, the site plays demo.mp4 with the GIF inside
	if !strings.Contains(string(readme), `<img src="docs/screens/demo.gif"`) || !strings.Contains(string(site), `<video src="demo.mp4"`) ||
		!strings.Contains(string(site), `<img src="demo.gif"`) {
		t.Error("README.md and the site do not both show the demo")
	}
}
