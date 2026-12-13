package backend

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/graftdeck/graftdeck/internal/config"
)

type androidUITap struct{ x, y int }

var (
	errAndroidTapArguments = errors.New("Android tap needs either ref or x and y")
	errAndroidStaleRef     = errors.New("unknown, stale or untappable Android ref; take a new snapshot")
	errAndroidHierarchy    = errors.New("invalid Android UI hierarchy XML")
	androidUIBounds        = regexp.MustCompile(`^\[([0-9]+),([0-9]+)\]\[([0-9]+),([0-9]+)\]$`)
	androidURLScheme       = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*$`)
	androidUIRefSequence   atomic.Uint64
	androidUIRefBase       = func() uint64 {
		// An agent can keep refs after a server restart. Give each process a different start for its ref sequence.
		var seed [8]byte
		rand.Read(seed[:])
		return binary.LittleEndian.Uint64(seed[:]) >> 16
	}()
)

func (a *Android) uiTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, config.Dur(a.cfg.SnapshotWait))
}

func (a *Android) lookupUIRef(id string, value any) (androidUITap, error) {
	ref, _ := value.(string)
	ref = strings.TrimPrefix(ref, "@") // "@e3" as agents write it on iOS, "e3" as the snapshot prints it
	a.uiMu.Lock()
	defer a.uiMu.Unlock()
	if tap, ok := a.uiRefs[id][ref]; ok {
		return tap, nil
	}
	return androidUITap{}, errAndroidStaleRef
}

func (a *Android) forgetUIRefs(id string) {
	a.uiMu.Lock()
	defer a.uiMu.Unlock()
	delete(a.uiRefs, id)
}

func (a *Android) rememberUIRefs(id string, refs map[string]androidUITap) {
	a.uiMu.Lock()
	defer a.uiMu.Unlock()
	if a.uiRefs == nil {
		a.uiRefs = make(map[string]map[string]androidUITap)
	}
	// A device can disappear through a separate process without this instance seeing Release.
	if len(a.uiRefs) >= a.cfg.MaxInstances {
		for old := range a.uiRefs {
			delete(a.uiRefs, old)
			break
		}
	}
	a.uiRefs[id] = refs
}

func (a *Android) androidSnapshot(ctx context.Context, d Device) (json.RawMessage, error) {
	a.forgetUIRefs(d.ID)
	t, err := a.transport(ctx, d)
	if err != nil {
		return nil, androidUICommandError("connect to the device", err)
	}
	file := path.Join(a.cfg.SnapshotDir, "graftdeck-ui-"+rand.Text()+".xml")
	dumpErr := a.runCommand(ctx, "dump UI hierarchy", a.uiDumpCommand(t, file), nil, io.Discard, androidCommandBytes)
	var data []byte
	var readErr error
	if dumpErr == nil {
		data, readErr = a.capture(ctx, "read UI hierarchy", a.uiReadCommand(t, file), int64(a.cfg.SnapshotBytes))
	}

	// Give cleanup its own deadline because the dump or read may have used up the original one.
	cleanup, cancel := a.uiTimeout(context.WithoutCancel(ctx))
	defer cancel()
	rmErr := a.runCommand(cleanup, "remove UI hierarchy", a.uiRemoveCommand(t, file), nil, io.Discard, androidCommandBytes)
	if err := errors.Join(
		androidUICommandError("dump the UI hierarchy", dumpErr),
		androidUICommandError("read the UI hierarchy", readErr),
		androidUICommandError("remove the temporary UI hierarchy", rmErr),
	); err != nil {
		return nil, err
	}
	screen, refs, err := parseAndroidHierarchy(ctx, data, a.cfg.SnapshotRefs)
	if err != nil {
		return nil, err
	}
	a.rememberUIRefs(d.ID, refs)
	return androidUIText(screen)
}

func androidUICommandError(action string, err error) error {
	var limit androidOutputLimitError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &limit):
		return limit // an outer error can contain output from the device
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("Android could not %s: %w", action, context.DeadlineExceeded)
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("Android could not %s: %w", action, context.Canceled)
	default:
		// adb can echo the screen or the URL in an error, which the caller records in the session's log.
		return fmt.Errorf("Android could not %s", action)
	}
}

func parseAndroidHierarchy(ctx context.Context, data []byte, maxRefs int) (string, map[string]androidUITap, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	refs := make(map[string]androidUITap)
	var out strings.Builder
	count, depth := 0, 0
	root, limited := false, false
	for {
		if err := ctx.Err(); err != nil {
			return "", nil, err
		}
		token, err := dec.Token()
		if errors.Is(err, io.EOF) && root && depth == 0 {
			break
		}
		if err != nil {
			return "", nil, errAndroidHierarchy
		}
		switch token := token.(type) {
		case xml.StartElement:
			if depth == 0 {
				if root || token.Name.Local != "hierarchy" {
					return "", nil, errAndroidHierarchy
				}
				root = true
			}
			depth++
			if token.Name.Local == "node" {
				line, tap, ok := androidNodeLine(token)
				if line == "" {
					continue
				}
				if count == maxRefs {
					limited = true
					continue
				}
				ref := "e" + strconv.FormatUint(androidUIRefBase+androidUIRefSequence.Add(1), 10)
				fmt.Fprintf(&out, "%s %s\n", ref, line)
				if ok {
					refs[ref] = tap
				}
				count++
			}
		case xml.EndElement:
			depth--
		case xml.CharData:
			if depth == 0 && len(bytes.TrimSpace(token)) != 0 {
				return "", nil, errAndroidHierarchy
			}
		case xml.Directive:
			return "", nil, errAndroidHierarchy
		}
	}
	if limited {
		fmt.Fprintf(&out, "[Snapshot limited to %d elements]\n", maxRefs)
	}
	if out.Len() == 0 {
		return "No meaningful Android UI nodes", refs, nil
	}
	return strings.TrimSuffix(out.String(), "\n"), refs, nil
}

func androidNodeLine(node xml.StartElement) (string, androidUITap, bool) {
	var class, text, desc, id, bounds, enabled string
	var clickable, checkable, checked, focused, editable, scrollable, password bool
	for _, attr := range node.Attr {
		switch attr.Name.Local {
		case "class":
			class = attr.Value[strings.LastIndexByte(attr.Value, '.')+1:]
		case "text":
			text = attr.Value
		case "content-desc":
			desc = attr.Value
		case "resource-id":
			id = attr.Value
		case "bounds":
			bounds = attr.Value
		case "enabled":
			enabled = attr.Value
		case "clickable":
			clickable = attr.Value == "true"
		case "checkable":
			checkable = attr.Value == "true"
		case "checked":
			checked = attr.Value == "true"
		case "focused":
			focused = attr.Value == "true"
		case "editable":
			editable = attr.Value == "true"
		case "scrollable":
			scrollable = attr.Value == "true"
		case "password":
			// uiautomator writes node.isPassword() (AOSP cmds/uiautomator/library/core-src/com/android/uiautomator/
			// core/AccessibilityNodeInfoDumper.java): a replay recording keeps text typed into such a field out
			password = attr.Value == "true"
		}
	}
	// Standard uiautomator dumps may omit the editable attribute for Android text fields.
	editable = editable || class == "EditText" || class == "AutoCompleteTextView" || class == "MultiAutoCompleteTextView"
	if text == "" && desc == "" && id == "" && !clickable && !checkable && !editable && !scrollable {
		return "", androidUITap{}, false
	}
	if class == "" {
		class = "node"
	} else if !activityClass.MatchString(class) {
		class = strconv.Quote(class)
	}
	var line strings.Builder
	line.WriteString(class)
	for _, field := range []struct{ label, value string }{{"text", text}, {"content-desc", desc}, {"resource-id", id}} {
		if field.value != "" {
			fmt.Fprintf(&line, " %s=%s", field.label, strconv.Quote(field.value))
		}
	}
	for _, flag := range []struct {
		label string
		set   bool
	}{
		{"clickable", clickable}, {"checkable", checkable}, {"checked", checked}, {"focused", focused},
		{"enabled=false", enabled == "false"}, {"editable", editable}, {"password", password}, {"scrollable", scrollable},
	} {
		if flag.set {
			line.WriteByte(' ')
			line.WriteString(flag.label)
		}
	}
	tap, ok := androidBoundsCenter(bounds)
	if !ok {
		bounds = "invalid"
	}
	fmt.Fprintf(&line, " bounds=%s", bounds)
	return line.String(), tap, ok
}

func androidBoundsCenter(bounds string) (androidUITap, bool) {
	matches := androidUIBounds.FindStringSubmatch(bounds)
	if matches == nil {
		return androidUITap{}, false
	}
	var xy [4]int
	for i, s := range matches[1:] {
		n, err := strconv.Atoi(s)
		if err != nil {
			return androidUITap{}, false
		}
		xy[i] = n
	}
	if _, err := androidPointArgs(nil, &xy[0], &xy[1], &xy[2], &xy[3]); err != nil || xy[0] >= xy[2] || xy[1] >= xy[3] {
		return androidUITap{}, false
	}
	return androidUITap{(xy[0] + xy[2]) / 2, (xy[1] + xy[3]) / 2}, true
}

func androidURLArgument(args map[string]any) any {
	raw, ok := args["url"]
	if ok {
		// The session tool caller summarizes this argument map after the call.
		args["url"] = "[redacted]"
	}
	return raw
}

func (a *Android) openAndroidURL(ctx context.Context, d Device, value any) (json.RawMessage, error) {
	raw, _ := value.(string)
	scheme, _, _ := strings.Cut(raw, ":")
	u, err := url.Parse(raw)
	if err != nil || !androidURLScheme.MatchString(scheme) || strings.ContainsAny(raw, " \t\r\n") {
		return nil, errors.New("Android open_url needs a valid HTTP(S) URL or app deep link")
	}
	switch strings.ToLower(scheme) {
	case "http", "https":
		if u.Hostname() == "" {
			return nil, errors.New("Android HTTP(S) URL needs a host")
		}
		raw = strings.ToLower(scheme) + raw[len(scheme):]
	case "file", "content", "data", "javascript", "intent", "android-app", "about", "blob":
		return nil, errors.New("Android open_url only accepts HTTP(S) or app deep links")
	}
	t, err := a.transport(ctx, d)
	if err != nil {
		return nil, androidUICommandError("connect to the device", err)
	}
	a.forgetUIRefs(d.ID)
	out, err := a.capture(ctx, "open URL", a.openURLCommand(t, raw), androidCommandBytes)
	if err != nil {
		return nil, androidUICommandError("open the URL", err)
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "Error") || strings.HasPrefix(line, "Exception") {
			return nil, errors.New("Android could not open the URL")
		}
	}
	return androidUIText("URL opened")
}

func androidUIText(value string) (json.RawMessage, error) {
	return json.Marshal(map[string]any{"content": []map[string]string{{"type": "text", "text": value}}})
}
