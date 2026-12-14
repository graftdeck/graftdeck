package panel

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/graftdeck/graftdeck/internal/identity"
)

// Every member reads the guides (docs/guide, built in): the list in the index's order, one guide's Markdown, and
// nothing else under that path.
func TestDocsServeTheBuiltInGuides(t *testing.T) {
	f := fixture(t)
	_, cred := f.member(t, identity.Viewer)
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, f.req("GET", "/api/docs", cred, ""))
	var list struct {
		Guides []struct{ Name, Title, Markdown string }
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &list) != nil || len(list.Guides) == 0 || list.Guides[0].Name != "getting-started" {
		t.Fatalf("list: %d %s", w.Code, w.Body)
	}
	for _, g := range list.Guides {
		if g.Markdown != "" || g.Title == "" {
			t.Fatalf("list entry %+v", g)
		}
	}
	w = httptest.NewRecorder()
	f.h.ServeHTTP(w, f.req("GET", "/api/docs/"+list.Guides[0].Name, cred, ""))
	var one struct{ Name, Title, Markdown string }
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &one) != nil || !strings.HasPrefix(one.Markdown, "# "+one.Title) {
		t.Fatalf("guide: %d %s", w.Code, w.Body)
	}
	for _, bad := range []string{"README", "embed", "..%2Fpanel.go", "nope"} {
		w = httptest.NewRecorder()
		f.h.ServeHTTP(w, f.req("GET", "/api/docs/"+bad, cred, ""))
		if w.Code != http.StatusNotFound {
			t.Errorf("%s: %d %s", bad, w.Code, w.Body)
		}
	}
	w = httptest.NewRecorder()
	f.h.ServeHTTP(w, f.req("GET", "/api/docs", "", ""))
	if w.Code != http.StatusUnauthorized {
		t.Errorf("signed out: %d", w.Code)
	}
}
