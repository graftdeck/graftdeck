package backend

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/logx"
)

func androidSystemTools() []androidTool {
	return []androidTool{
		{ToolDef{Name: "screenshot", Description: "The Android screen as an image (PNG, or format=jpeg with quality 1-100), in device pixels like the snapshot's bounds: target (as tap) crops to one element, region=[x, y, width, height] to a part of the screen, scale=N divides the size. The picture comes back in the answer (Android writes no file: no path).",
			InputSchema: schema(`{"type":"object","properties":{"target":` + androidTargetSchema + `,"region":{"type":"array","items":{"type":"integer"},"minItems":4,"maxItems":4},"scale":{"type":"integer","minimum":1,"maximum":8},"format":{"type":"string","enum":["png","jpeg"]},"quality":{"type":"integer","minimum":1,"maximum":100}}}`), Annotations: androidReads}, prepareScreenshot},
		{ToolDef{Name: "screen_compare", Description: "Compare the Android screen against a baseline PNG kept for this session (baseline: its name; a path's folders are ignored, so login.png and /tmp/login.png are the same): a pixel is changed when R, G or B differs by more than tolerance (0-255, default 8); pass when the changed pixels are at most threshold (\"0.1%\" of the pixels compared, the default, or a pixel count such as \"200\"). masks: rectangles [x, y, w, h] left out; mask_elements: elements (as tap) left out. record_missing: when the baseline does not exist yet, keep this screen as it and pass. diff: also answer with the baseline in grey, changes red, masks blue. Baselines end with the session.",
			InputSchema: schema(`{"type":"object","properties":{"baseline":{"type":"string"},"tolerance":{"type":"integer","minimum":0,"maximum":255},"threshold":{"type":["string","number"]},"masks":{"type":"array","items":{"type":"array","items":{"type":"integer"},"minItems":4,"maxItems":4}},"mask_elements":{"type":"array","items":{"type":"string"}},"diff":{"type":["boolean","string"]},"record_missing":{"type":"boolean"}},"required":["baseline"]}`)}, prepareScreenCompare},
		{ToolDef{Name: "sim_orientation", Description: "The Android display's orientation: set one (portrait, landscapeLeft, portraitUpsideDown, landscapeRight; locks auto-rotate) or rotate left / right; with neither, just reports it. An app that fixes its own orientation stays as it is.",
			InputSchema: schema(`{"type":"object","properties":{"set":{"type":"string","enum":["portrait","portraitUpsideDown","landscapeLeft","landscapeRight","faceUp","faceDown"]},"rotate":{"type":"string","enum":["left","right"]}}}`)}, prepareOrientation},
		{ToolDef{Name: "sim_location", Description: "Set the Android device's simulated GPS location: action set with lat and lon (the Android Emulator console's geo fix). Only the Android Emulator engine can: Cuttlefish has no such console, and clear, list, scenario and route are iOS only.",
			InputSchema: schema(`{"type":"object","properties":{"action":{"type":"string","enum":["set","clear","list","scenario","route"]},"lat":{"type":"number","minimum":-90,"maximum":90},"lon":{"type":"number","minimum":-180,"maximum":180}},"required":["action"]}`)}, prepareLocation},
		{ToolDef{Name: "app_clear_data", Description: "Clear an Android app's data, cache and granted permissions (pm clear), as Settings › Storage › Clear storage does: its next start is as just installed. bundle_id: the package name.",
			InputSchema: schema(`{"type":"object","properties":{"bundle_id":{"type":"string"}},"required":["bundle_id"]}`),
			Annotations: json.RawMessage(`{"destructiveHint":true}`)}, prepareClearData},
		{ToolDef{Name: "app_logs", Description: "An Android app's crash and ANR reports (the newest five from Android's dropbox: data_app_crash, data_app_native_crash, data_app_anr) and its last log lines (lines, default 60, at most 2000), in one answer. bundle_id: the package name.",
			InputSchema: schema(`{"type":"object","properties":{"bundle_id":{"type":"string"},"lines":{"type":"integer","minimum":1,"maximum":2000}},"required":["bundle_id"]}`), Annotations: androidReads}, prepareAppLogs},
	}
}

func androidImageResult(caption string, img []byte, mime string) (json.RawMessage, error) {
	return json.Marshal(map[string]any{"content": []map[string]string{
		{"type": "image", "data": base64.StdEncoding.EncodeToString(img), "mimeType": mime},
		{"type": "text", "text": caption},
	}})
}

// androidRect reads [x, y, width, height].
func androidRect(v any) (image.Rectangle, error) {
	list, ok := v.([]any)
	if !ok || len(list) != 4 {
		return image.Rectangle{}, errors.New("a rectangle is [x, y, width, height] in pixels")
	}
	var n [4]int
	for i, item := range list {
		x, _, err := argInt(map[string]any{"v": item}, "v", 0, 16384)
		if err != nil {
			return image.Rectangle{}, errors.New("a rectangle is [x, y, width, height] in whole pixels from 0 to 16384")
		}
		n[i] = x
	}
	if n[2] == 0 || n[3] == 0 {
		return image.Rectangle{}, errors.New("a rectangle needs a width and a height")
	}
	return image.Rect(n[0], n[1], n[0]+n[2], n[1]+n[3]), nil
}

// screenImage is the device's screen, decoded, and its PNG bytes.
func (a *Android) screenImage(ctx context.Context, d Device) (image.Image, []byte, error) {
	var buf bytes.Buffer
	if err := a.Screenshot(ctx, d, &buf); err != nil {
		return nil, nil, err
	}
	img, err := png.Decode(bytes.NewReader(buf.Bytes()))
	if err != nil {
		return nil, nil, fmt.Errorf("adb screencap did not return a PNG: %w", err)
	}
	return img, buf.Bytes(), nil
}

func prepareScreenshot(_ *Android, args map[string]any) (androidStep, error) {
	for _, key := range []string{"path", "marks", "ocr"} {
		if v, ok := args[key]; ok && v != nil && v != false && v != "" {
			return androidStep{}, fmt.Errorf("Android screenshot has no %s: the picture comes back in the answer; take a snapshot for the elements", key)
		}
	}
	var t androidTarget
	raw, hasTarget := args["target"]
	var err error
	if hasTarget {
		if t, err = parseAndroidTarget(raw); err != nil {
			return androidStep{}, err
		}
	}
	var region image.Rectangle
	if v, ok := args["region"]; ok {
		if hasTarget {
			return androidStep{}, errors.New("Android screenshot takes target or region, not both")
		}
		if region, err = androidRect(v); err != nil {
			return androidStep{}, err
		}
	}
	scale, ok, err := argInt(args, "scale", 1, 8)
	if err != nil {
		return androidStep{}, err
	}
	if !ok {
		scale = 1
	}
	format, _, err := argString(args, "format")
	if err != nil || format != "" && format != "png" && format != "jpeg" {
		return androidStep{}, errors.New("Android screenshot format is png or jpeg")
	}
	quality, ok, err := argInt(args, "quality", 1, 100)
	if err != nil {
		return androidStep{}, err
	}
	if !ok {
		quality = 80
	}
	return androidStep{run: func(ctx context.Context, a *Android, d Device) (json.RawMessage, error) {
		crop := region
		if hasTarget {
			n, err := a.locate(ctx, d, t)
			if err != nil {
				return nil, err
			}
			crop = n.bounds.Inset(-8) // a margin, as x86sim's crop has
		}
		img, raw, err := a.screenImage(ctx, d)
		if err != nil {
			return nil, err
		}
		if !crop.Empty() || scale > 1 || format == "jpeg" {
			if !crop.Empty() {
				crop = crop.Intersect(img.Bounds())
				if crop.Empty() {
					return nil, errors.New("Android screenshot region is outside the screen")
				}
				img = cropImage(img, crop)
			}
			if scale > 1 {
				img = shrinkImage(img, scale)
			}
			var buf bytes.Buffer
			if format == "jpeg" {
				err = jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality})
			} else {
				err = png.Encode(&buf, img)
			}
			if err != nil {
				return nil, err
			}
			raw = buf.Bytes()
		}
		mime := "image/png"
		if format == "jpeg" {
			mime = "image/jpeg"
		}
		b := img.Bounds()
		return androidImageResult(fmt.Sprintf("Android screen %dx%d px", b.Dx(), b.Dy()), raw, mime)
	}}, nil
}

func cropImage(img image.Image, r image.Rectangle) image.Image {
	out := image.NewNRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	draw.Draw(out, out.Bounds(), img, r.Min, draw.Src)
	return out
}

// shrinkImage divides the size by n, taking every n-th pixel.
func shrinkImage(img image.Image, n int) image.Image {
	b := img.Bounds()
	out := image.NewNRGBA(image.Rect(0, 0, max(1, b.Dx()/n), max(1, b.Dy()/n)))
	for y := range out.Rect.Dy() {
		for x := range out.Rect.Dx() {
			out.Set(x, y, img.At(b.Min.X+x*n, b.Min.Y+y*n))
		}
	}
	return out
}

var androidBaselineName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

const androidBaselinesPerSession = 64

// baselineDir holds one session's screen_compare baselines on the Graftdeck host: a session's name for a baseline is
// its own (the next session on a pool device does not see them), and Release removes them.
func (a *Android) baselineDir(session string) string {
	return filepath.Join(a.state, "baselines", a.group(session))
}

func (a *Android) removeBaselines(session string) {
	if err := os.RemoveAll(a.baselineDir(session)); err != nil {
		logx.For("android").Warn("could not remove screen_compare baselines", "event", "android.baselines", "err", err.Error())
	}
}

// androidBaseline is the baseline's file name: x86sim takes a path, so a script's path keeps working by its file name.
func androidBaseline(v any) (string, error) {
	raw, _ := v.(string)
	name := path.Base(strings.ReplaceAll(raw, `\`, "/"))
	if !strings.HasSuffix(strings.ToLower(name), ".png") {
		name += ".png"
	}
	if raw == "" || !androidBaselineName.MatchString(name) {
		return "", errors.New("Android screen_compare baseline is a name of letters, digits, '.', '_' and '-' (a path's folders are ignored)")
	}
	return name, nil
}

// androidThreshold reads "0.1%" (of the pixels compared) or a pixel count.
func androidThreshold(v any) (percent float64, pixels int, err error) {
	bad := errors.New(`Android screen_compare threshold is a share such as "0.1%" or a pixel count such as "200"`)
	switch x := v.(type) {
	case nil:
		return 0.1, -1, nil
	case string:
		if s, ok := strings.CutSuffix(strings.TrimSpace(x), "%"); ok {
			p, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
			if err != nil || p < 0 || p > 100 {
				return 0, 0, bad
			}
			return p, -1, nil
		}
		n, err := strconv.Atoi(strings.TrimSpace(x))
		if err != nil || n < 0 {
			return 0, 0, bad
		}
		return 0, n, nil
	default:
		n, _, err := argInt(map[string]any{"v": v}, "v", 0, 1<<30)
		if err != nil {
			return 0, 0, bad
		}
		return 0, n, nil
	}
}

type androidCompare struct {
	name         string
	tolerance    int
	percent      float64
	pixels       int // -1: percent
	masks        []image.Rectangle
	maskTargets  []androidTarget
	diff, record bool
}

func prepareScreenCompare(_ *Android, args map[string]any) (androidStep, error) {
	if v, ok := args["image"]; ok && v != nil && v != "" {
		return androidStep{}, errors.New("Android screen_compare compares the screen; it reads no image file")
	}
	c := androidCompare{tolerance: 8}
	var err error
	if c.name, err = androidBaseline(args["baseline"]); err != nil {
		return androidStep{}, err
	}
	if v, ok, err := argInt(args, "tolerance", 0, 255); err != nil {
		return androidStep{}, err
	} else if ok {
		c.tolerance = v
	}
	if c.percent, c.pixels, err = androidThreshold(args["threshold"]); err != nil {
		return androidStep{}, err
	}
	if v, ok := args["masks"]; ok {
		list, isList := v.([]any)
		if !isList || len(list) > 256 {
			return androidStep{}, errors.New("Android screen_compare masks is a list of at most 256 [x, y, width, height]")
		}
		for _, m := range list {
			r, err := androidRect(m)
			if err != nil {
				return androidStep{}, fmt.Errorf("mask: %w", err)
			}
			c.masks = append(c.masks, r)
		}
	}
	if v, ok := args["mask_elements"]; ok {
		list, isList := v.([]any)
		if !isList || len(list) > 64 {
			return androidStep{}, errors.New("Android screen_compare mask_elements is a list of at most 64 targets")
		}
		for _, m := range list {
			t, err := parseAndroidTarget(m)
			if err != nil {
				return androidStep{}, err
			}
			c.maskTargets = append(c.maskTargets, t)
		}
	}
	switch v := args["diff"].(type) {
	case bool:
		c.diff = v
	case string:
		c.diff = v != "" // x86sim's diff is a path; here the picture comes back in the answer
	case nil:
	default:
		return androidStep{}, errors.New("diff must be true or false")
	}
	if c.record, _, err = argBool(args, "record_missing"); err != nil {
		return androidStep{}, err
	}
	return androidStep{run: func(ctx context.Context, a *Android, d Device) (json.RawMessage, error) {
		return a.screenCompare(ctx, d, c)
	}}, nil
}

func (a *Android) screenCompare(ctx context.Context, d Device, c androidCompare) (json.RawMessage, error) {
	session := leaseSession(ctx)
	if session == "" {
		return nil, errors.New("Android screen_compare keeps baselines per session; call it through a session")
	}
	masks := slices.Clone(c.masks)
	if len(c.maskTargets) > 0 {
		var screen androidUIScreen
		read := false
		for _, t := range c.maskTargets {
			var found []androidUINode
			if t.ref != "" {
				n, err := a.lookupUIRef(d.ID, t.ref)
				if err != nil {
					return nil, err
				}
				found = []androidUINode{n}
			} else {
				if !read {
					var err error
					if screen, err = a.readUI(ctx, d); err != nil {
						return nil, err
					}
					read = true
				}
				found = onScreen(t.match(screen.nodes, nil))
			}
			for _, n := range found {
				masks = append(masks, n.bounds)
			}
		}
	}
	shot, raw, err := a.screenImage(ctx, d)
	if err != nil {
		return nil, err
	}
	dir := a.baselineDir(session)
	file := filepath.Join(dir, c.name)
	base, err := a.readBaseline(file)
	if errors.Is(err, os.ErrNotExist) {
		if !c.record {
			return nil, fmt.Errorf("no baseline %s in this session; pass record_missing=true to keep this screen as it", c.name)
		}
		if err := writeBaseline(dir, file, raw); err != nil {
			return nil, err
		}
		b := shot.Bounds()
		return androidResult(false, fmt.Sprintf("PASS: recorded baseline %s (%dx%d px) for this session", c.name, b.Dx(), b.Dy()))
	}
	if err != nil {
		return nil, err
	}
	if base.Bounds().Size() != shot.Bounds().Size() {
		bs, ss := base.Bounds().Size(), shot.Bounds().Size()
		return androidResult(true, fmt.Sprintf("FAIL: the screen is %dx%d px and baseline %s is %dx%d px (rotated, or another device model)", ss.X, ss.Y, c.name, bs.X, bs.Y))
	}
	r := comparePixels(base, shot, c.tolerance, masks, c.diff)
	allowed := c.pixels
	if allowed < 0 {
		allowed = int(c.percent / 100 * float64(r.compared))
	}
	pass := r.changed <= allowed
	verdict := "PASS"
	if !pass {
		verdict = "FAIL"
	}
	text := fmt.Sprintf("%s: %d of %d compared pixels changed (%.3f%%; at most %d pass), tolerance %d", verdict, r.changed, r.compared,
		100*float64(r.changed)/float64(max(1, r.compared)), allowed, c.tolerance)
	if r.changed > 0 {
		text += fmt.Sprintf("; changes within [%d, %d, %d, %d]", r.box.Min.X, r.box.Min.Y, r.box.Dx(), r.box.Dy())
	}
	if !c.diff {
		return androidResult(!pass, text)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, r.diff); err != nil {
		return nil, err
	}
	out, err := androidImageResult(text, buf.Bytes(), "image/png")
	if err != nil || pass {
		return out, err
	}
	var withError map[string]any
	if err := json.Unmarshal(out, &withError); err != nil {
		return nil, err
	}
	withError["isError"] = true
	return json.Marshal(withError)
}

// androidBaselinePixels bounds a baseline's size before it is decoded (a session writes only screens, but the file is
// read back from disk).
const androidBaselinePixels = 8192 * 8192

func (a *Android) readBaseline(file string) (image.Image, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, int64(a.cfg.MaxFrameBytes)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > a.cfg.MaxFrameBytes {
		return nil, errors.New("Android screen_compare baseline is larger than max_frame_bytes")
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width*cfg.Height > androidBaselinePixels {
		return nil, errors.New("Android screen_compare baseline is not a PNG of at most 8192x8192 px")
	}
	return png.Decode(bytes.NewReader(data))
}

func writeBaseline(dir, file string, data []byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	if len(entries) >= androidBaselinesPerSession {
		return fmt.Errorf("this session keeps at most %d screen_compare baselines", androidBaselinesPerSession)
	}
	tmp, err := os.CreateTemp(dir, ".baseline-*")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(data)
	if err := errors.Join(werr, tmp.Close()); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), file)
}

type pixelDiff struct {
	changed, compared int
	box               image.Rectangle
	diff              *image.NRGBA
}

// comparePixels counts the pixels outside masks whose R, G or B differs by more than tolerance (8 bits a channel).
func comparePixels(base, shot image.Image, tolerance int, masks []image.Rectangle, withDiff bool) pixelDiff {
	b := base.Bounds()
	size := image.Rect(0, 0, b.Dx(), b.Dy())
	x, y := toNRGBA(base), toNRGBA(shot)
	var out pixelDiff
	if withDiff {
		out.diff = image.NewNRGBA(size)
	}
	masked := image.NewAlpha(size)
	for _, m := range masks {
		draw.Draw(masked, m, image.Opaque, image.Point{}, draw.Src)
	}
	for py := range size.Dy() {
		for px := range size.Dx() {
			i := py*x.Stride + px*4
			j := py*y.Stride + px*4
			if masked.AlphaAt(px, py).A != 0 {
				if withDiff {
					out.diff.SetNRGBA(px, py, color.NRGBA{0, 0, 255, 255})
				}
				continue
			}
			out.compared++
			changed := false
			for c := range 3 {
				if d := int(x.Pix[i+c]) - int(y.Pix[j+c]); d > tolerance || -d > tolerance {
					changed = true
				}
			}
			if changed {
				out.changed++
				out.box = out.box.Union(image.Rect(px, py, px+1, py+1))
			}
			if withDiff {
				if changed {
					out.diff.SetNRGBA(px, py, color.NRGBA{255, 0, 0, 255})
				} else {
					g := uint8((299*int(x.Pix[i]) + 587*int(x.Pix[i+1]) + 114*int(x.Pix[i+2])) / 1000)
					out.diff.SetNRGBA(px, py, color.NRGBA{g, g, g, 255})
				}
			}
		}
	}
	return out
}

func toNRGBA(img image.Image) *image.NRGBA {
	b := img.Bounds()
	out := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(out, out.Bounds(), img, b.Min, draw.Src)
	return out
}

// Surface.ROTATION_* to x86sim's orientation names. ROTATION_90 is the device turned 90 degrees counter-clockwise
// (android.view.Display#getRotation: "if the device is rotated 90 degrees counter-clockwise ... the returned value
// here will be Surface.ROTATION_90"), which is iOS's landscapeLeft (home button on the right), and Rotate Left.
var androidOrientations = []string{"portrait", "landscapeLeft", "portraitUpsideDown", "landscapeRight"}

func prepareOrientation(_ *Android, args map[string]any) (androidStep, error) {
	set, hasSet, err := argString(args, "set")
	if err != nil {
		return androidStep{}, err
	}
	rotate, hasRotate, err := argString(args, "rotate")
	if err != nil {
		return androidStep{}, err
	}
	want := -1
	switch {
	case hasSet && hasRotate:
		return androidStep{}, errors.New("Android sim_orientation takes set or rotate, not both")
	case set == "faceUp" || set == "faceDown":
		return androidStep{}, errors.New("Android has no face-up or face-down display orientation")
	case hasSet:
		if want = slices.Index(androidOrientations, set); want < 0 {
			return androidStep{}, fmt.Errorf("Android orientation is one of %s", strings.Join(androidOrientations, ", "))
		}
	case hasRotate && rotate != "left" && rotate != "right":
		return androidStep{}, errors.New("Android sim_orientation rotate is left or right")
	}
	return androidStep{run: func(ctx context.Context, a *Android, d Device) (json.RawMessage, error) {
		t, err := a.transport(ctx, d)
		if err != nil {
			return nil, err
		}
		now, locked, err := a.userRotation(ctx, t)
		if err != nil {
			return nil, err
		}
		switch {
		case hasRotate && rotate == "left":
			want = (now + 1) % 4
		case hasRotate:
			want = (now + 3) % 4
		}
		if want < 0 {
			lock := "auto-rotate on"
			if locked {
				lock = "locked"
			}
			return androidResult(false, fmt.Sprintf("orientation %s (Android rotation %d, %s)", androidOrientations[now], now, lock))
		}
		a.forgetUIRefs(d.ID)
		if _, err := a.output(ctx, "rotate Android display", a.guest(t, "wm", "user-rotation", "lock", strconv.Itoa(want))); err != nil {
			return nil, err
		}
		return androidResult(false, fmt.Sprintf("orientation %s (Android rotation %d, locked)", androidOrientations[want], want))
	}}, nil
}

// userRotation reads the rotation the user (or Graftdeck) chose: `wm user-rotation` answers "lock N" or "free"; free
// means auto-rotate, whose last rotation is the user_rotation setting (as the live screen's rotate reads it).
func (a *Android) userRotation(ctx context.Context, t string) (int, bool, error) {
	mode, err := a.output(ctx, "Android rotation", a.guest(t, "wm", "user-rotation"))
	if err != nil {
		return 0, false, err
	}
	value, locked := strings.CutPrefix(mode, "lock ")
	if !locked {
		if mode != "free" {
			return 0, false, errors.New("Android rotation state unavailable")
		}
		if value, err = a.output(ctx, "Android user rotation", a.guest(t, "settings", "get", "system", "user_rotation")); err != nil {
			return 0, false, err
		}
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 0 || n > 3 {
		return 0, false, errors.New("invalid Android rotation")
	}
	return n, locked, nil
}

var androidEmulatorSerial = regexp.MustCompile(`^emulator-[0-9]{1,5}$`)

func prepareLocation(a *Android, args map[string]any) (androidStep, error) {
	action, _, err := argString(args, "action")
	if err != nil {
		return androidStep{}, err
	}
	if action != "set" {
		return androidStep{}, fmt.Errorf("Android sim_location takes action set (with lat and lon); %q is iOS only", action)
	}
	lat, hasLat, errLat := argNumber(args, "lat")
	lon, hasLon, errLon := argNumber(args, "lon")
	if errors.Join(errLat, errLon) != nil || !hasLat || !hasLon || lat < -90 || lat > 90 || lon < -180 || lon > 180 {
		return androidStep{}, errors.New("Android sim_location set needs lat (-90 to 90) and lon (-180 to 180)")
	}
	if !a.cfg.IsEmulator() {
		return androidStep{}, errors.New("sim_location works on the Android Emulator engine only: Graftdeck sets a location through the Emulator console's geo fix, and Cuttlefish has no such console")
	}
	return androidStep{run: func(ctx context.Context, a *Android, d Device) (json.RawMessage, error) {
		// the transport checks the session's lease and that the console's AVD is this session's (verifyTransport);
		// the console command itself goes by serial: adb's emu finds the console port in "emulator-<port>"
		if _, err := a.transport(ctx, d); err != nil {
			return nil, err
		}
		serial, _ := a.addresses.Load(d.ID)
		s, _ := serial.(string)
		if !androidEmulatorSerial.MatchString(s) {
			return nil, errors.New("Android Emulator console is unknown for this device")
		}
		// The console's order is longitude first: "geo fix <longitude> <latitude>" (Android Emulator console docs).
		out, err := a.output(ctx, "Android Emulator geo fix", "exec "+a.adbArgs("-s", s, "emu", "geo", "fix",
			strconv.FormatFloat(lon, 'f', -1, 64), strconv.FormatFloat(lat, 'f', -1, 64)))
		if err != nil || strings.Contains(out, "KO") {
			return nil, errors.New("Android Emulator console refused the location")
		}
		return androidResult(false, fmt.Sprintf("location set to %s, %s", strconv.FormatFloat(lat, 'f', -1, 64), strconv.FormatFloat(lon, 'f', -1, 64)))
	}}, nil
}

func preparePackage(args map[string]any) (string, error) {
	pkg, _, err := argString(args, "bundle_id")
	if err != nil {
		return "", err
	}
	if err := androidPackageError(pkg); err != nil {
		return "", err
	}
	return pkg, nil
}

func prepareClearData(_ *Android, args map[string]any) (androidStep, error) {
	pkg, err := preparePackage(args)
	if err != nil {
		return androidStep{}, err
	}
	return androidStep{run: func(ctx context.Context, a *Android, d Device) (json.RawMessage, error) {
		t, err := a.transport(ctx, d)
		if err != nil {
			return nil, err
		}
		a.forgetUIRefs(d.ID)
		// pm clear answers "Failed" (an unknown package) with exit status 0, so its answer decides
		out, err := a.output(ctx, "Android clear app data", a.guest(t, "pm", "clear", pkg))
		if err != nil || out != "Success" {
			return nil, fmt.Errorf("Android could not clear the data of %s (is it installed?)", pkg)
		}
		return androidResult(false, "cleared the data of "+pkg)
	}}, nil
}

func prepareAppLogs(_ *Android, args map[string]any) (androidStep, error) {
	pkg, err := preparePackage(args)
	if err != nil {
		return androidStep{}, err
	}
	if v, _, err := argBool(args, "relaunch"); err != nil || v {
		return androidStep{}, errors.New("Android app_logs has no relaunch: start the app with session_app")
	}
	lines, ok, err := argInt(args, "lines", 1, 2000)
	if err != nil {
		return androidStep{}, err
	}
	if !ok {
		lines = 60
	}
	return androidStep{budget: time.Minute, run: func(ctx context.Context, a *Android, d Device) (json.RawMessage, error) {
		t, err := a.transport(ctx, d)
		if err != nil {
			return nil, err
		}
		var reports []androidReport
		for _, tag := range []string{"data_app_crash", "data_app_native_crash", "data_app_anr"} {
			keep := &androidReports{pkg: pkg}
			if err := a.stream(ctx, "Android crash reports", a.guest(t, "dumpsys", "dropbox", "--print", tag), keep); err != nil {
				return nil, err
			}
			reports = append(reports, keep.done()...)
		}
		// headers start with the time (yyyy-MM-dd HH:mm:ss), so they sort by time
		slices.SortStableFunc(reports, func(x, y androidReport) int { return strings.Compare(x.header, y.header) })
		reports = reports[max(0, len(reports)-androidReportsKept):]
		var out strings.Builder
		fmt.Fprintf(&out, "Crash and ANR reports of %s (Android dropbox, newest last):\n", pkg)
		if len(reports) == 0 {
			out.WriteString("(none)\n")
		}
		for _, r := range reports {
			fmt.Fprintf(&out, "--- %s\n%s\n", r.header, strings.TrimRight(r.body, "\n"))
		}
		fmt.Fprintf(&out, "\nLog (last %d lines):\n", lines)
		log := &logx.Tail{Limit: 256 << 10}
		if err := a.AppLog(ctx, d, pkg, lines, false, log); err != nil {
			return nil, err
		}
		out.WriteString(log.String())
		return androidResult(false, out.String())
	}}, nil
}

const (
	androidReportsKept  = 5
	androidReportBytes  = 8 << 10
	androidDropBoxBreak = "========================================"
)

type androidReport struct{ header, body string }

// androidReports keeps the entries of `dumpsys dropbox --print TAG` that belong to one package: each entry starts
// with a line of '=' and a "<time> <tag> (text, N bytes)" line, and an app's crash or ANR text has "Process: <name>"
// and "Package: <pkg> v<code> (<version>)" lines (ActivityManagerService.appendDropBoxProcessHeaders). Bodies are cut
// to 8 KB; the newest entries are kept.
type androidReports struct {
	pkg     string
	part    []byte
	cur     *androidReport
	size    int
	mine    bool
	reports []androidReport
}

func (r *androidReports) Write(p []byte) (int, error) {
	r.part = append(r.part, p...)
	for {
		i := bytes.IndexByte(r.part, '\n')
		if i < 0 {
			break
		}
		r.line(strings.TrimRight(string(r.part[:i]), "\r"))
		r.part = r.part[i+1:]
	}
	return len(p), nil
}

func (r *androidReports) line(line string) {
	switch {
	case line == androidDropBoxBreak:
		r.finish()
		r.cur = &androidReport{}
		return
	case r.cur == nil:
		return
	case r.cur.header == "":
		r.cur.header = line
		return
	}
	if name, ok := strings.CutPrefix(line, "Process: "); ok && (name == r.pkg || strings.HasPrefix(name, r.pkg+":")) {
		r.mine = true
	}
	if strings.HasPrefix(line, "Package: "+r.pkg+" ") {
		r.mine = true
	}
	if r.size < androidReportBytes {
		r.cur.body += line + "\n"
		r.size += len(line) + 1
		if r.size >= androidReportBytes {
			r.cur.body += "[cut at 8 KB]\n"
		}
	}
}

func (r *androidReports) finish() {
	if r.cur != nil && r.mine {
		r.reports = append(r.reports, *r.cur)
		if len(r.reports) > androidReportsKept {
			r.reports = r.reports[1:]
		}
	}
	r.cur, r.size, r.mine = nil, 0, false
}

func (r *androidReports) done() []androidReport {
	if len(r.part) > 0 {
		r.line(strings.TrimRight(string(r.part), "\r"))
		r.part = nil
	}
	r.finish()
	return r.reports
}
