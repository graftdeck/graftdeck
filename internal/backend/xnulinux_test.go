package backend

import (
	"regexp"
	"testing"
)

// Every Metal client in the hosted macOS prints XnuCpuMetal/metal2vulkan lines on stderr; they must not push the real
// error ("Unable to lookup in current state: Shutdown") out of an error message.
func TestFilterLinesDropsConfiguredNoise(t *testing.T) {
	ignore := []*regexp.Regexp{regexp.MustCompile(`^XnuCpuMetal: `), regexp.MustCompile(`^metal2vulkan: `)}
	in := "XnuCpuMetal: xm2v_device_open failed (cache=/x): device open: Vulkan(VkResultCode(-3))\n" +
		"metal2vulkan: the device llvmpipe: its float multiply rounds\n" +
		"An error was encountered processing the command (domain=com.apple.CoreSimulator.SimError, code=405):\n" +
		"Unable to lookup in current state: Shutdown\n"
	want := "An error was encountered processing the command (domain=com.apple.CoreSimulator.SimError, code=405):\n" +
		"Unable to lookup in current state: Shutdown\n"
	if got := filterLines(in, ignore); got != want {
		t.Fatalf("filterLines =\n%q\nwant\n%q", got, want)
	}
}

func TestFilterLinesKeepsEverythingWithoutPatterns(t *testing.T) {
	in := "XnuCpuMetal: a\nreal error\n"
	if got := filterLines(in, nil); got != in {
		t.Fatalf("filterLines with no patterns changed the text: %q", got)
	}
	// a line that only contains the word elsewhere is not noise
	ignore := []*regexp.Regexp{regexp.MustCompile(`^XnuCpuMetal: `)}
	in = "simctl: XnuCpuMetal: failed to load\n"
	if got := filterLines(in, ignore); got != in {
		t.Fatalf("filterLines dropped a line that does not start with the pattern: %q", got)
	}
}
