package backend

import (
	"bytes"
	"context"
	"encoding/binary"
	"image/jpeg"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeLinuxHost is an ssh that plays the Linux host: it keeps the command it was asked to run, answers with the
// screen's size and puts what it reads (the input records) in a file.
func fakeLinuxHost(t *testing.T, script string) (x *XNULinux, dir string) {
	t.Helper()
	dir = t.TempDir()
	ssh := filepath.Join(dir, "ssh")
	if err := os.WriteFile(ssh, []byte("#!/bin/bash\ncd "+dir+"\nprintf '%s\\n' \"$@\" >> args\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	x = NewXNULinux("10.0.0.2", "root", "", "", "/tmp/w")
	x.SSHBin, x.LinuxHost = ssh, "linuxhost"
	old := XNUInputGap
	XNUInputGap = time.Millisecond
	t.Cleanup(func() { XNUInputGap = old })
	return x, dir
}

func records(t *testing.T, file string) []evRecord {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if len(b)%8 != 0 {
		t.Fatalf("%d bytes are not whole records", len(b))
	}
	var out []evRecord
	for i := 0; i < len(b); i += 8 {
		out = append(out, evRecord{binary.LittleEndian.Uint16(b[i:]), binary.LittleEndian.Uint16(b[i+2:]), int32(binary.LittleEndian.Uint32(b[i+4:]))})
	}
	return out
}

func pt(v float64) *float64 { return &v }

var syn = evRecord{evSyn, 0, 0}

func TestHostedInputWritesTheRecordsXnuInputReads(t *testing.T) {
	x, dir := fakeLinuxHost(t, `echo "screen 1280 800"; cat > input`)
	err := x.HostedInput(context.Background(), []InputEvent{
		{Type: "click", X: pt(640), Y: pt(400)},
		{Type: "key", Keys: []string{"cmd", "space"}},
		{Type: "text", Text: "a!"},
		{Type: "scroll", DY: 2, DX: -1},
		{Type: "down", X: pt(100), Y: pt(50), Button: "right"},
		{Type: "move", X: pt(1279), Y: pt(799)},
		{Type: "up", Button: "right"},
		{Type: "key", Keys: []string{"ShiftLeft", "KeyA"}, Press: "down"},
		{Type: "key", Keys: []string{"ShiftLeft", "KeyA"}, Press: "up"},
		{Type: "click", Count: 2},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []evRecord{
		{evAbs, 0, 16396}, {evAbs, 1, 16404}, syn, {evKey, 0x110, 1}, syn, {evKey, 0x110, 0}, syn, // click at the middle
		{evKey, 125, 1}, {evKey, 57, 1}, syn, {evKey, 57, 0}, {evKey, 125, 0}, syn, // cmd-space, let go in reverse
		{evKey, 30, 1}, syn, {evKey, 30, 0}, syn, // a
		{evKey, 42, 1}, {evKey, 2, 1}, syn, {evKey, 2, 0}, {evKey, 42, 0}, syn, // ! is shift-1
		{evRel, 8, 1}, syn, {evRel, 8, 1}, syn, {evRel, 6, -1}, syn, // one notch a report
		{evAbs, 0, 2561}, {evAbs, 1, 2050}, syn, {evKey, 0x111, 1}, syn, // right button down at 100,50
		{evAbs, 0, 32767}, {evAbs, 1, 32767}, syn, // the far corner is the end of the range
		{evKey, 0x111, 0}, syn,
		{evKey, 42, 1}, {evKey, 30, 1}, syn, {evKey, 30, 0}, {evKey, 42, 0}, syn, // a browser's key-down, then its key-up
		{evKey, 0x110, 1}, syn, {evKey, 0x110, 0}, syn, {evKey, 0x110, 1}, syn, {evKey, 0x110, 0}, syn, // double click where the pointer is
	}
	got := records(t, filepath.Join(dir, "input"))
	if len(got) != len(want) {
		t.Fatalf("%d records, want %d:\n%v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("record %d = %v, want %v", i, got[i], want[i])
		}
	}
	// it went to the Linux host, and the host was told to append to the file xnu.ko reads (never to truncate it)
	args, _ := os.ReadFile(filepath.Join(dir, "args"))
	for _, s := range []string{"linuxhost\n", "p=" + xnuParams + ";", `f=$(cat $p/input_in`, `cat >> "$f"`, "stop_run"} {
		if !strings.Contains(string(args), s) {
			t.Errorf("the command for the Linux host lacks %q:\n%s", s, args)
		}
	}
	if strings.Contains(string(args), `> "$f"`) && !strings.Contains(string(args), `>> "$f"`) {
		t.Error("the input file would be truncated")
	}
}

func TestHostedInputSendsNothingWhenAnEventIsWrong(t *testing.T) {
	x, dir := fakeLinuxHost(t, `echo "screen 1280 800"; cat > input`)
	ok := InputEvent{Type: "click", X: pt(10), Y: pt(10)}
	// refused before anything connects
	for name, ev := range map[string]InputEvent{
		"no key named":    {Type: "key", Keys: []string{"cmd", "hyper"}},
		"has no key for":  {Type: "text", Text: "naïve"},
		"unknown type":    {Type: "tap"},
		"needs both":      {Type: "move", X: pt(3)},
		"no pointer butt": {Type: "click", Button: "fourth"},
		"needs dx or dy":  {Type: "scroll"},
		"press is":        {Type: "key", Keys: []string{"a"}, Press: "hold"},
		"clicks in a row": {Type: "click", Count: 9},
		"wheel notches":   {Type: "scroll", DY: -100000},
		"key needs keys":  {Type: "key"},
	} {
		err := x.HostedInput(context.Background(), []InputEvent{ok, ev})
		if err == nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "input event 2") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "args")); err == nil {
		t.Fatal("a call with a wrong event reached the Linux host")
	}
	// a point outside the screen is known only once the host said the size: the good click before it is not sent either
	err := x.HostedInput(context.Background(), []InputEvent{ok, {Type: "click", X: pt(1280), Y: pt(10)}})
	if err == nil || !strings.Contains(err.Error(), "outside the 1280x800 screen") {
		t.Fatalf("outside the screen: %v", err)
	}
	if got := records(t, filepath.Join(dir, "input")); len(got) != 0 {
		t.Fatalf("records were sent with a wrong event in the call: %v", got)
	}
	if err := x.HostedInput(context.Background(), nil); err != nil {
		t.Fatalf("no events: %v", err)
	}
}

func TestHostedInputSaysWhyTheHostTakesNone(t *testing.T) {
	x, _ := fakeLinuxHost(t, `echo "the hosted system has stopped (a halt or a panic: see its kernel log)" >&2; exit 3`)
	err := x.HostedInput(context.Background(), []InputEvent{{Type: "key", Keys: []string{"a"}}})
	if err == nil || !strings.Contains(err.Error(), "the hosted system has stopped") {
		t.Fatalf("a stopped system: %v", err)
	}
	x.LinuxHost = ""
	if err := x.HostedInput(context.Background(), []InputEvent{{Type: "key", Keys: []string{"a"}}}); err == nil || !strings.Contains(err.Error(), "linux_host") {
		t.Fatalf("no Linux host configured: %v", err)
	}
}

// A call cut short (the request went away) must not leave Command or a mouse button down in the hosted system.
func TestHostedInputCutShortLetsGoOfWhatItPressed(t *testing.T) {
	x, dir := fakeLinuxHost(t, `echo "screen 1280 800"; cat > input`)
	XNUInputGap = 80 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { // the request goes away once Command and the button are down (3 reports: 16 + 24 + 16 bytes)
		for i := 0; i < 500; i++ {
			if st, err := os.Stat(filepath.Join(dir, "input")); err == nil && st.Size() >= 56 {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		cancel()
	}()
	ev := []InputEvent{{Type: "key", Keys: []string{"cmd"}, Press: "down"}, {Type: "down", X: pt(5), Y: pt(5)}}
	for i := 0; i < 40; i++ {
		ev = append(ev, InputEvent{Type: "move", X: pt(float64(10 + i)), Y: pt(10)})
	}
	err := x.HostedInput(ctx, ev)
	if err == nil || !strings.Contains(err.Error(), "stopped after") {
		t.Fatalf("a cancelled call: %v", err)
	}
	got := records(t, filepath.Join(dir, "input"))
	if len(got) < 9 || len(got) > 30 {
		t.Fatalf("%d records for a call cut right after its third report", len(got))
	}
	tail := got[len(got)-3:]
	if tail[0] != (evRecord{evKey, 0x110, 0}) || tail[1] != (evRecord{evKey, 125, 0}) || tail[2] != syn {
		t.Fatalf("the button and Command were not let go: %v", tail)
	}
}

func TestKeyCodeKnowsNamesBrowserCodesAndCharacters(t *testing.T) {
	for name, want := range map[string]uint16{"cmd": 125, "Command": 125, "MetaLeft": 125, "return": 28, "Enter": 28, "a": 30, "KeyA": 30,
		"Digit0": 11, "0": 11, "F1": 59, "f10": 68, "F12": 88, "ArrowDown": 108, "down": 108, ",": 51, "space": 57,
		"delete": 14, "Backspace": 14, "Delete": 111, "forwarddelete": 111, "option": 56, "KeyZ": 44, "KeyM": 50} {
		if got, ok := keyCode(name); !ok || got != want {
			t.Errorf("keyCode(%q) = %d %v, want %d", name, got, ok, want)
		}
	}
	for _, name := range []string{"", "hyper", "é", "KeyÄ", "ab"} {
		if c, ok := keyCode(name); ok {
			t.Errorf("keyCode(%q) = %d", name, c)
		}
	}
}

func TestHostedFrameEncodesTheDumpAndReadsATornFrameAgain(t *testing.T) {
	// a 32x32 screen: the upper half blue, the lower red (BGRA), then xnu.ko's counter. The first read finds it odd.
	x, dir := fakeLinuxHost(t, `n=$(cat tries 2>/dev/null || echo 0); echo $((n+1)) > tries
echo "frame 32 32"; cat pixels; if [ $n = 0 ]; then printf '\001\000\000\000\000\000\000\000'; else printf '\002\000\000\000\000\000\000\000'; fi`)
	var px []byte
	for i := 0; i < 32*16; i++ {
		px = append(px, 0xff, 0, 0, 0)
	}
	for i := 0; i < 32*16; i++ {
		px = append(px, 0, 0, 0xff, 0)
	}
	os.WriteFile(filepath.Join(dir, "pixels"), px, 0o644)
	var out bytes.Buffer
	if err := x.HostedFrame(context.Background(), &out, 95); err != nil {
		t.Fatal(err)
	}
	img, err := jpeg.Decode(&out)
	if err != nil || img.Bounds().Dx() != 32 || img.Bounds().Dy() != 32 {
		t.Fatalf("jpeg: %v %v", err, img)
	}
	r, _, b, _ := img.At(5, 4).RGBA()
	if b>>8 < 180 || r>>8 > 80 {
		t.Fatalf("the upper half is not blue: r=%d b=%d", r>>8, b>>8)
	}
	r, _, b, _ = img.At(5, 28).RGBA()
	if r>>8 < 180 || b>>8 > 80 {
		t.Fatalf("the lower half is not red: r=%d b=%d", r>>8, b>>8)
	}
	if n, _ := os.ReadFile(filepath.Join(dir, "tries")); strings.TrimSpace(string(n)) != "2" {
		t.Fatalf("a frame caught mid-write was read %s time(s), want 2", strings.TrimSpace(string(n)))
	}
	// a short dump and a host without one are errors, not a broken picture
	y, d2 := fakeLinuxHost(t, `echo "frame 32 32"; head -c 99 pixels`)
	os.WriteFile(filepath.Join(d2, "pixels"), px, 0o644)
	if err := y.HostedFrame(context.Background(), &out, 0); err == nil || !strings.Contains(err.Error(), "99 bytes of a 32x32 frame") {
		t.Fatalf("a short dump: %v", err)
	}
	z, _ := fakeLinuxHost(t, `echo "no framebuffer dump (xnu.ko fb_dump, fb_width)" >&2; exit 3`)
	if err := z.HostedFrame(context.Background(), &out, 0); err == nil || !strings.Contains(err.Error(), "no framebuffer dump") {
		t.Fatalf("no dump: %v", err)
	}
}
