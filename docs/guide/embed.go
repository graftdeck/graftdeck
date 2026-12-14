// Package guide holds the user guides the panel shows under Docs. They are the Markdown files of this folder, the
// same ones GitHub shows, so the panel and the repository never say different things. README.md lists them in order.
package guide

import (
	"embed"
	"io/fs"
	"regexp"
	"slices"
	"strings"
)

//go:embed *.md
var files embed.FS

// Guide is one guide: its file name without .md, its title (the first "# " heading) and its Markdown.
type Guide struct {
	Name     string `json:"name"`
	Title    string `json:"title"`
	Markdown string `json:"markdown,omitempty"`
}

var link = regexp.MustCompile(`\]\(([a-z0-9-]+)\.md(?:#[^)]*)?\)`)

// List returns the guides in the order README.md links them, then any it does not link, by name. README itself is
// the index, not a guide.
func List() []Guide {
	names := []string{}
	if b, err := files.ReadFile("README.md"); err == nil {
		for _, m := range link.FindAllStringSubmatch(string(b), -1) {
			if !slices.Contains(names, m[1]) && m[1] != "readme" {
				if _, err := files.ReadFile(m[1] + ".md"); err == nil {
					names = append(names, m[1])
				}
			}
		}
	}
	rest, _ := fs.Glob(files, "*.md")
	slices.Sort(rest)
	for _, f := range rest {
		if n := strings.TrimSuffix(f, ".md"); n != "README" && !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	out := make([]Guide, 0, len(names))
	for _, n := range names {
		g, _ := Get(n)
		g.Markdown = ""
		out = append(out, g)
	}
	return out
}

var name = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// Get returns one guide by name (a file name without .md); ok is false for anything else, README included.
func Get(n string) (Guide, bool) {
	if !name.MatchString(n) {
		return Guide{}, false
	}
	b, err := files.ReadFile(n + ".md")
	if err != nil {
		return Guide{}, false
	}
	md := string(b)
	title := n
	for _, line := range strings.Split(md, "\n") {
		if t, ok := strings.CutPrefix(line, "# "); ok {
			title = strings.TrimSpace(t)
			break
		}
	}
	return Guide{Name: n, Title: title, Markdown: md}, true
}
