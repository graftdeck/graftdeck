package uitree

import (
	"strings"
	"testing"
)

func TestCapturePageSource(t *testing.T) {
	for name, screen := range map[string]Screen{
		"ios-edge":     iosScreen(t, "ios-edge"),
		"android-edge": androidScreen(t, "android-edge"),
	} {
		t.Run(name, func(t *testing.T) {
			want := strings.Split(string(fixture(t, name+".golden.xml")), "\n")
			got := strings.Split(screen.PageSource(), "\n")
			if len(got) != len(want) {
				t.Fatalf("got %d XML lines, want %d", len(got), len(want))
			}
			for i := range want {
				if got[i] != want[i] {
					t.Fatalf("line %d\ngot  %s\nwant %s", i+1, got[i], want[i])
				}
			}
		})
	}
}
