package uitree

import (
	"slices"
	"strconv"
	"testing"
)

func TestCaptureLocatorUniqueness(t *testing.T) {
	s := androidScreen(t, "android-edge")
	for _, i := range []int{1, 2} {
		want := []Locator{{
			Tool: "Appium", Strategy: "xpath",
			Value: "/hierarchy[1]/android.widget.FrameLayout[1]/android.widget.Button[" + strconv.Itoa(i) + "]",
		}}
		if got := s.Locators(i); !slices.Equal(got, want) {
			t.Errorf("duplicate node %d locators = %+v, want %+v", i, got, want)
		}
	}
}
