package uitree

import (
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
)

func TestSnapshotElementLimits(t *testing.T) {
	for _, tc := range []struct {
		name string
		max  int
		data func(int) []byte
		read func([]byte) (Screen, error)
	}{
		{"iOS", 4998, func(n int) []byte {
			return []byte(`{"front":["app"],"elements":[` +
				strings.TrimSuffix(strings.Repeat(`{"app":"app","layer":"app"},`, n), ",") + "]}")
		}, FromX86Sim},
		{"Android", 5000, func(n int) []byte {
			nodes := make([]androidNode, n)
			for i := range nodes {
				nodes[i] = androidNode{Index: i, Parent: -1}
			}
			raw, err := json.Marshal(map[string]any{"nodes": nodes})
			if err != nil {
				t.Fatal(err)
			}
			return raw
		}, FromAndroid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if s, err := tc.read(tc.data(tc.max)); err != nil || len(s.Elements) != 5000 {
				t.Fatalf("at limit: %d elements, %v", len(s.Elements), err)
			}
			if s, err := tc.read(tc.data(tc.max + 1)); err == nil || !strings.Contains(err.Error(), "5000 elements") || len(s.Elements) != 0 {
				t.Fatalf("over limit: %d elements, %v", len(s.Elements), err)
			}
		})
	}
	// Filtered iOS elements still cost memory to decode.
	items := strings.Repeat("{},", 5000) + "{}"
	if _, err := FromX86Sim([]byte(`{"elements":[` + items + `]}`)); err == nil || !strings.Contains(err.Error(), "5000 elements") {
		t.Fatalf("oversize raw iOS array: %v", err)
	}
}

func TestSnapshotByteLimit(t *testing.T) {
	raw := []byte(`{"front":["` + strings.Repeat("a", 16<<20) + `"]}`)
	for _, read := range []func([]byte) (Screen, error){FromX86Sim, FromAndroid} {
		if _, err := read(raw); err == nil || !strings.Contains(err.Error(), "16777216 bytes") {
			t.Fatalf("oversize snapshot: %v", err)
		}
	}
}

func TestAndroidSnapshotDepthLimit(t *testing.T) {
	read := func(depth int) (Screen, error) {
		var raw strings.Builder
		raw.WriteString(`{"nodes":[`)
		for i := range depth {
			if i > 0 {
				raw.WriteByte(',')
			}
			fmt.Fprintf(&raw, `{"index":%d,"parent":%d}`, i, i-1)
		}
		raw.WriteString("]}")
		return FromAndroid([]byte(raw.String()))
	}
	if s, err := read(256); err != nil || len(s.Elements) != 256 {
		t.Fatalf("at limit: %d nodes, %v", len(s.Elements), err)
	}
	if s, err := read(257); err == nil || !strings.Contains(err.Error(), "256 levels") || len(s.Elements) != 0 {
		t.Fatalf("over limit: %d nodes, %v", len(s.Elements), err)
	}
}

func TestPageSourceLimits(t *testing.T) {
	t.Run("indentation", func(t *testing.T) {
		s := Screen{Platform: android, Elements: make([]Element, 256)}
		for i := range s.Elements {
			s.Elements[i] = Element{Index: i, Parent: i - 1, Type: "node"}
		}
		source := s.PageSource()
		for _, line := range strings.Split(source, "\n") {
			if indent := len(line) - len(strings.TrimLeft(line, " ")); indent > 128 {
				t.Fatalf("indentation is %d bytes, want at most 128", indent)
			}
		}
		if strings.Contains(source, "truncated") || strings.Count(source, "<node ") != 256 {
			t.Fatal("indentation removed nodes from the source")
		}
	})
	t.Run("escaped size and balanced XML", func(t *testing.T) {
		s := Screen{Platform: android, Elements: []Element{
			{Parent: -1, Type: "parent"},
			{Parent: 0, Type: "first", Text: "keep me"},
			{Parent: 0, Type: "large", Text: strings.Repeat("&", 500000)},
			{Parent: 0, Type: "after"},
		}}
		source := s.PageSource()
		if len(source) > 2<<20 || !strings.Contains(source, "Page source truncated") ||
			!strings.Contains(source, "keep me") || strings.Contains(source, "<large") || strings.Contains(source, "<after") {
			t.Fatalf("unexpected truncation: %d bytes, prefix %.100q", len(source), source)
		}
		d := xml.NewDecoder(strings.NewReader(source))
		for {
			if _, err := d.Token(); err == io.EOF {
				break
			} else if err != nil {
				t.Fatalf("truncated source is malformed: %v", err)
			}
		}
	})
}

func TestSelectorLimits(t *testing.T) {
	i := iosScreen(t, "ios-app")
	a := androidScreen(t, "android-dump")
	for _, tc := range []struct {
		name       string
		screen     Screen
		strategy   string
		selector   func(int) string
		limit      int
		diagnostic string
	}{
		{"bytes", i, "id", func(n int) string { return strings.Repeat("x", n) }, 4096, "bytes"},
		{"class chain steps", i, iosChain, func(n int) string { return strings.Repeat("*/", n-1) + "*" }, 64, "steps"},
		{"class chain filters", i, iosChain, func(n int) string { return "*" + strings.Repeat("[1]", n) }, 64, "predicates"},
		{"class chain conditions", i, iosChain, func(n int) string {
			return "*[`" + strings.Repeat("enabled == true AND ", n-2) + "enabled == true`]/*[`enabled == true AND enabled == true`]"
		}, 63, "conditions"},
		{"iOS predicate", i, iosPredicate, func(n int) string { return strings.Repeat("enabled == true OR ", n-1) + "enabled == true" }, 64, "conditions"},
		{"UiSelector predicates", a, uiAutomator, func(n int) string { return "new UiSelector()" + strings.Repeat(".index(0)", n) }, 64, "predicates"},
		{"XPath steps", a, xpathStrategy, func(n int) string { return strings.Repeat("/.", n) }, 64, "steps"},
		{"XPath filters", a, xpathStrategy, func(n int) string { return "//*" + strings.Repeat("[1]", n) }, 64, "predicates"},
		{"XPath conditions", a, xpathStrategy, func(n int) string { return "//*[" + strings.Repeat("@class or ", n-1) + "@class]" }, 64, "conditions"},
		{"XPath unions", a, xpathStrategy, func(n int) string { return strings.Repeat("/ | ", n-1) + "/" }, 64, "union branches"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tc.screen.Find(tc.strategy, tc.selector(tc.limit)); err != nil {
				t.Fatalf("at limit: %v", err)
			}
			if _, err := tc.screen.Find(tc.strategy, tc.selector(tc.limit+1)); !errors.Is(err, ErrInvalidSelector) ||
				!strings.Contains(err.Error(), tc.diagnostic) {
				t.Fatalf("over limit: %v, want %s", err, tc.diagnostic)
			}
		})
	}
}

func TestSelectorRegexpLimits(t *testing.T) {
	i := iosScreen(t, "ios-app")
	a := androidScreen(t, "android-dump")
	for _, tc := range []struct{ pattern, diagnostic string }{
		{strings.Repeat("x", 257), "256 bytes"},
		{"x{65}", "counted repeat exceeds 64"},
		{"x{1,65}", "counted repeat exceeds 64"},
		{"x{65,}", "counted repeat exceeds 64"},
		{"(x{8}){8}", "nested counted"},
		{"(x{2})+", "nested counted"},
		{"(x+){2}", "nested counted"},
		{strings.Repeat("x", 256), ""},
		{"x{2,64}", ""},
	} {
		for _, err := range []error{
			findError(i, iosPredicate, "label MATCHES "+quoteValue(tc.pattern, false)),
			findError(a, uiAutomator, "new UiSelector().textMatches("+quoteValue(tc.pattern, false)+")"),
		} {
			if tc.diagnostic == "" {
				if err != nil {
					t.Errorf("%.32q at limit: %v", tc.pattern, err)
				}
			} else if !errors.Is(err, ErrInvalidSelector) || !strings.Contains(err.Error(), tc.diagnostic) {
				t.Errorf("%.32q: %v, want %s", tc.pattern, err, tc.diagnostic)
			}
		}
	}
	if _, err := i.Find(iosPredicate, "label MATCHES[c] "+quoteValue(strings.Repeat("x", 256), false)); err != nil {
		t.Fatalf("case-insensitive regexp at limit: %v", err)
	}
	overlong := "a" + strings.Repeat("\u0301", 128)
	if err := findError(i, iosPredicate, "label MATCHES[d] "+quoteValue(overlong, false)); !errors.Is(err, ErrInvalidSelector) ||
		!strings.Contains(err.Error(), "256 bytes") {
		t.Fatalf("overlong regexp with diacritics: %v", err)
	}
}

func findError(s Screen, strategy, selector string) error {
	_, err := s.Find(strategy, selector)
	return err
}

func TestClassChainVisitsOverlappingDescendantsOnce(t *testing.T) {
	// Sibling and descendant indices can interleave in a normalized capture.
	s := Screen{Platform: ios, Elements: []Element{
		{Parent: -1}, {Parent: 0}, {Parent: 0}, {Parent: 1}, {Parent: 2}, {Parent: 3},
	}}
	tree := s.links(false)
	contexts := []int{0, 1, 2, 3}
	for _, positional := range []bool{false, true} {
		calls := make([]int, len(s.Elements))
		filters := []nodeFilter{{test: func(i int) bool { calls[i]++; return true }}}
		want := []int{1, 2, 3, 4, 5}
		if positional {
			filters = append(filters, nodeFilter{position: -1})
			want = []int{4, 5}
		}
		got := s.classDescendants(tree, contexts, "*", filters)
		if !slices.Equal(got, want) || !slices.Equal(calls, []int{0, 1, 1, 1, 1, 1}) {
			t.Fatalf("positional=%v: result %v, want %v, visits %v", positional, got, want, calls)
		}
	}
	got, err := s.Find(iosChain, "**/*/**/*[-1]")
	if err != nil || !slices.Equal(got, []int{4, 5}) {
		t.Fatalf("overlapping class chain: %v (%v)", got, err)
	}
}

func TestXPathUnionDeduplicatesBeforeAccumulating(t *testing.T) {
	s := Screen{Platform: android, Elements: make([]Element, 200)}
	want := make([]int, len(s.Elements))
	for i := range s.Elements {
		s.Elements[i] = Element{Parent: -1, Type: "node"}
		want[i] = i
	}
	nodes, err := s.Find(xpathStrategy, "("+strings.Repeat("//node | ", 63)+"//node)")
	if err != nil || !slices.Equal(nodes, want) || cap(nodes) > 2*len(want) {
		t.Fatalf("union: %d results, backing capacity %d, error %v", len(nodes), cap(nodes), err)
	}
}
