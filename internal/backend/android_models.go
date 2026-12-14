package backend

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/graftdeck/graftdeck/internal/config"
)

// androidScreen is a model's screen size. Zero means the image chooses (Cuttlefish without --display0).
type androidScreen struct{ width, height, dpi int }

func (s androidScreen) area() int { return s.width * s.height }

func (s androidScreen) String() string {
	if s.width == 0 {
		return "the image's default size"
	}
	return fmt.Sprintf("%d × %d · %d dpi", s.width, s.height, s.dpi)
}

// parseCuttlefishDisplay reads the width, height and dpi of a --display0 value ("width=1080,height=2400,dpi=420").
func parseCuttlefishDisplay(display string) androidScreen {
	var s androidScreen
	for _, part := range strings.Split(display, ",") {
		key, value, _ := strings.Cut(strings.TrimSpace(part), "=")
		n, err := strconv.Atoi(value)
		if err != nil {
			continue
		}
		switch key {
		case "width":
			s.width = n
		case "height":
			s.height = n
		case "dpi":
			s.dpi = n
		}
	}
	if s.width <= 0 || s.height <= 0 {
		return androidScreen{}
	}
	return s
}

func (a *Android) screen(model string) androidScreen {
	if a.cfg.IsEmulator() {
		p := a.cfg.Emulator.Profiles[model]
		return androidScreen{p.Width, p.Height, p.Density}
	}
	return parseCuttlefishDisplay(a.cfg.Models[model])
}

// sortedModels lists the models smallest screen first (the image's own size before any), then by name.
func (a *Android) sortedModels() []string {
	names := make([]string, 0, len(a.cfg.Models))
	for name := range a.cfg.Models {
		// physical: only models some phone is (which organization's, the lease decides)
		if !a.cfg.IsPhysical() || slices.ContainsFunc(a.cfg.Phones, func(p config.AndroidPhone) bool { return p.Model == name }) {
			names = append(names, name)
		}
	}
	sort.Slice(names, func(i, j int) bool {
		x, y := a.screen(names[i]).area(), a.screen(names[j]).area()
		if x != y {
			return x < y
		}
		return names[i] < names[j]
	})
	return names
}

// ModelNotes gives each model's screen size, shown beside its name when a device is opened. It claims nothing about
// speed: on a Ryzen 9 5900X under WSL2 (12 Dec 2026, same slot, 2 vCPUs, 3 GB) an idle 1080 × 2400 device used about
// as much CPU six minutes after boot as the image's own 720 × 1348 (10.8 % against 12.2 %); both were near 200 % two
// minutes after boot.
func (a *Android) ModelNotes() map[string]string {
	notes := make(map[string]string, len(a.cfg.Models))
	for name := range a.cfg.Models {
		notes[name] = a.screen(name).String()
		if a.cfg.IsEmulator() {
			// the Emulator's device profile names the phone people know: "Pixel 7 · 1080 × 2400 · 420 dpi" instead of a
			// size alone beside "Phone" (New device listed four Android models nobody could tell apart, 14 Dec 2026)
			if p := emulatorDeviceLabel(a.cfg.Emulator.Profiles[name].DeviceName); p != "" {
				notes[name] = p + " · " + notes[name]
			}
		}
		if a.cfg.IsPhysical() {
			notes[name] = "a physical phone"
		}
	}
	return notes
}

// emulatorDeviceLabel names an AVD device profile as its maker does: "pixel_7" is "Pixel 7", "pixel_9_pro_fold" is
// "Pixel 9 Pro Fold". Anything else keeps its id, empty stays empty.
func emulatorDeviceLabel(id string) string {
	if id == "" {
		return ""
	}
	words := strings.Split(id, "_")
	for i, w := range words {
		switch {
		case w == "xl", w == "xxl":
			words[i] = strings.ToUpper(w)
		case w != "":
			words[i] = strings.ToUpper(w[:1]) + w[1:]
		}
	}
	return strings.Join(words, " ")
}

var androidAPILevel = regexp.MustCompile(`^android-(\d+)`)

// androidReleases maps API levels to the Android release they shipped in.
var androidReleases = map[int]string{28: "9", 29: "10", 30: "11", 31: "12", 32: "12L", 33: "13", 34: "14", 35: "15", 36: "16", 37: "17"}

// emulatorImageLabel names an SDK system image the way people say it:
// "system-images;android-36;google_apis_playstore;x86_64" becomes "Android 16 (API 36) · Google Play".
func emulatorImageLabel(spec string) string {
	parts := strings.Split(spec, ";")
	if len(parts) != 4 {
		return ""
	}
	m := androidAPILevel.FindStringSubmatch(parts[1])
	if m == nil {
		return ""
	}
	level, _ := strconv.Atoi(m[1])
	label := "Android API " + m[1]
	if release, ok := androidReleases[level]; ok {
		label = fmt.Sprintf("Android %s (API %d)", release, level)
	}
	switch parts[2] {
	case "google_apis_playstore":
		return label + " · Google Play"
	case "google_apis":
		return label + " · Google APIs"
	case "default":
		return label + " · AOSP"
	}
	return label + " · " + parts[2]
}

// cuttlefishImageLabel reads the line the image probe adds after the image's path ("Android 17 · security patch
// 2026-12-05"); it is empty when the image carries no misc_info.txt.
func cuttlefishImageLabel(detail string) string {
	for _, line := range strings.Split(detail, "\n")[1:] {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "Android ") {
			return line
		}
	}
	return ""
}
