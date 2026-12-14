package guide

import (
	"strings"
	"testing"
)

func TestGuidesFollowTheIndexAndRefuseAnythingElse(t *testing.T) {
	list := List()
	if len(list) == 0 {
		t.Fatal("no guides")
	}
	for i, g := range list {
		if g.Name == "README" || g.Title == "" || g.Markdown != "" {
			t.Fatalf("guide %d: %+v", i, g)
		}
		full, ok := Get(g.Name)
		if !ok || !strings.HasPrefix(strings.TrimSpace(full.Markdown), "# ") {
			t.Fatalf("%s: not readable as a guide that starts with its title", g.Name)
		}
	}
	if list[0].Name != "getting-started" {
		t.Fatalf("the index does not come first: %s", list[0].Name)
	}
	for _, bad := range []string{"README", "../README", "embed.go", "embed", "", "x/../getting-started", "Getting-Started", strings.Repeat("a", 65)} {
		if _, ok := Get(bad); ok {
			t.Errorf("Get(%q) answered", bad)
		}
	}
}
