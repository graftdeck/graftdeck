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
	"image"
	"io"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/logx"
	"github.com/graftdeck/graftdeck/internal/uitree"
)

// androidUINode is one meaningful element of a UI dump: the line the snapshot prints for it and what a target
// (id:..., label text, a ref) is matched against.
type androidUINode struct {
	ref                                    string
	class, pkg, text, desc, id             string
	bounds                                 image.Rectangle
	onScreen                               bool // bounds parsed and not empty: it can be touched
	clickable, checkable, checked, focused bool
	editable, scrollable, selected         bool
	disabled, password, displayed          bool
	line                                   string // the snapshot line without the ref
}

func (n androidUINode) center() (int, int) {
	return (n.bounds.Min.X + n.bounds.Max.X) / 2, (n.bounds.Min.Y + n.bounds.Max.Y) / 2
}

// androidUIScreen is one parsed UI dump: the snapshot text and its elements (those that got a ref), in document order.
type androidUIScreen struct {
	text     string
	nodes    []androidUINode
	area     image.Rectangle     // the union of visible bounds, including plain layouts
	packages map[string]struct{} // displayed packages, including plain layouts and nodes beyond the ref limit
}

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

func (a *Android) lookupUIRef(id string, value any) (androidUINode, error) {
	ref, _ := value.(string)
	ref = strings.TrimPrefix(ref, "@") // "@e3" as agents write it on iOS, "e3" as the snapshot prints it
	a.uiMu.Lock()
	defer a.uiMu.Unlock()
	if node, ok := a.uiRefs[id][ref]; ok {
		return node, nil
	}
	return androidUINode{}, errAndroidStaleRef
}

func (a *Android) forgetUIRefs(id string) {
	a.uiMu.Lock()
	defer a.uiMu.Unlock()
	delete(a.uiRefs, id)
}

func (a *Android) rememberUIRefs(id string, nodes []androidUINode) {
	refs := make(map[string]androidUINode, len(nodes))
	for _, n := range nodes {
		if n.onScreen {
			refs[n.ref] = n
		}
	}
	a.uiMu.Lock()
	defer a.uiMu.Unlock()
	if a.uiRefs == nil {
		a.uiRefs = make(map[string]map[string]androidUINode)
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

func (a *Android) androidSnapshot(ctx context.Context, d Device, includeTree bool) (json.RawMessage, error) {
	var tree *androidUITree
	if includeTree {
		tree = &androidUITree{}
	}
	screen, err := a.readUIWithTree(ctx, d, tree)
	if err != nil {
		return nil, err
	}
	return androidUIResult(screen.text, tree)
}

// readUI dumps the screen's UI hierarchy and makes its refs the device's current ones (the old ones are forgotten
// first, also when the dump fails).
func (a *Android) readUI(ctx context.Context, d Device) (androidUIScreen, error) {
	return a.readUIWithTree(ctx, d, nil)
}

func (a *Android) readUIWithTree(ctx context.Context, d Device, tree *androidUITree) (androidUIScreen, error) {
	// Right after an app's first launch `uiautomator dump` can end without writing its file (Windows test PC, 14 Dec
	// 2026: the read then said "cat: ...xml: No such file or directory", twice in a row, 3.6 s apart). A dump that is
	// not a hierarchy is taken again a few times while the call's time lasts; each one is logged.
	var screen androidUIScreen
	var err error
	for try := 1; ; try++ {
		screen, err = a.readUIOnce(ctx, d, tree)
		if ctx.Err() != nil && errors.Is(err, errAndroidHierarchy) {
			return androidUIScreen{}, ctx.Err()
		}
		if !errors.Is(err, errAndroidHierarchy) || try == androidRedumps {
			return screen, err
		}
		select {
		case <-ctx.Done():
			return androidUIScreen{}, ctx.Err() // the call ended: say so, not the dump it was waiting to retry
		case <-time.After(androidRedumpAfter):
		}
	}
}

// androidRedumps bounds the dumps one call takes.
const androidRedumps = 4

// androidRedumpAfter is the pause before a UI dump that was not a hierarchy is taken again.
var androidRedumpAfter = 400 * time.Millisecond

func (a *Android) readUIOnce(ctx context.Context, d Device, tree *androidUITree) (androidUIScreen, error) {
	a.forgetUIRefs(d.ID)
	t, err := a.transport(ctx, d)
	if err != nil {
		return androidUIScreen{}, androidUICommandError("connect to the device", err)
	}
	var dumpSaid string
	data, running, err := a.readRunningUIA2Hierarchy(ctx, d.ID)
	if err == nil && !running {
		data, dumpSaid, err = a.dumpAndroidHierarchy(ctx, t)
	}
	if err != nil {
		return androidUIScreen{}, err
	}
	screen, err := parseAndroidHierarchy(ctx, data, a.cfg.SnapshotRefs, tree)
	if err != nil {
		if !errors.Is(err, errAndroidHierarchy) {
			return androidUIScreen{}, err
		}
		trimmed := bytes.TrimSpace(data)
		// A short, non-XML answer from uiautomator is the dump command's own diagnostic.
		var said string
		if !running && len(trimmed) <= 200 && !bytes.ContainsRune(trimmed, '<') {
			said = strings.ToValidUTF8(string(trimmed), "?")
		}
		logx.For("android").Warn("UI dump was not a hierarchy", "event", "android.ui_dump_invalid", "device", d.ID,
			"bytes", len(data), "xml_header", bytes.HasPrefix(trimmed, []byte("<?xml")),
			"has_root", bytes.Contains(data, []byte("<hierarchy")), "closed", bytes.HasSuffix(trimmed, []byte("</hierarchy>")),
			"said", said, "dump_said", dumpSaid)
		return androidUIScreen{}, err
	}
	if tree != nil {
		tree.screenSize(ctx, a, t)
	}
	a.rememberUIRefs(d.ID, screen.nodes)
	return screen, nil
}

func (a *Android) dumpAndroidHierarchy(ctx context.Context, t string) ([]byte, string, error) {
	file := path.Join(a.cfg.SnapshotDir, "graftdeck-ui-"+rand.Text()+".xml")
	var dumpSaid bytes.Buffer
	dumpErr := a.runCommand(ctx, "dump UI hierarchy", a.uiDumpCommand(t, file), nil, &dumpSaid, androidCommandBytes)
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
		return nil, "", err
	}
	diagnostic := strings.ToValidUTF8(string(bytes.TrimSpace(dumpSaid.Bytes()[:min(dumpSaid.Len(), 200)])), "?")
	return data, diagnostic, nil
}

func androidUICommandError(action string, err error) error {
	var limit androidOutputLimitError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &limit):
		return limit // an outer error can contain output from the device
	case errors.Is(err, errAndroidLeaseEnded):
		return errAndroidLeaseEnded
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("Android could not %s: %w", action, context.DeadlineExceeded)
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("Android could not %s: %w", action, context.Canceled)
	default:
		// adb can echo the screen or the URL in an error, which the caller records in the session's log.
		return fmt.Errorf("Android could not %s", action)
	}
}

func parseAndroidHierarchy(ctx context.Context, data []byte, maxRefs int, tree *androidUITree) (androidUIScreen, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	screen := androidUIScreen{packages: make(map[string]struct{})}
	var out strings.Builder
	depth, nodes := 0, 0
	root, limited := false, false
	var ancestors []int
	if tree != nil {
		// A retried dump starts a new tree, even if the previous XML parsed partway.
		*tree = androidUITree{Schema: 1, Platform: "android", Nodes: []androidUITreeNode{}}
		ancestors = []int{-1}
	}
	for {
		if err := ctx.Err(); err != nil {
			return androidUIScreen{}, err
		}
		token, err := dec.Token()
		if errors.Is(err, io.EOF) && root && depth == 0 {
			break
		}
		if err != nil {
			return androidUIScreen{}, errAndroidHierarchy
		}
		switch token := token.(type) {
		case xml.StartElement:
			if depth == 0 {
				if root || token.Name.Local != "hierarchy" {
					return androidUIScreen{}, errAndroidHierarchy
				}
				root = true
				if tree != nil {
					rotation, _ := strconv.Atoi(nodeAttr(token, "rotation"))
					tree.Rot = rotation * 90
				}
			}
			if depth > 0 {
				nodes++
				if nodes > uitree.MaxTreeElements {
					return androidUIScreen{}, fmt.Errorf("Android UI tree exceeds %d elements", uitree.MaxTreeElements)
				}
				if depth > uitree.MaxTreeDepth {
					return androidUIScreen{}, fmt.Errorf("Android UI tree exceeds %d levels", uitree.MaxTreeDepth)
				}
				node, ok := androidNode(token)
				if node.displayed {
					if node.pkg != "" {
						screen.packages[node.pkg] = struct{}{}
					}
					if r, valid := androidBounds(nodeAttr(token, "bounds")); valid {
						screen.area = screen.area.Union(r)
					}
				}
				if ok && len(screen.nodes) == maxRefs {
					limited = true
				} else if ok {
					node.ref = "e" + strconv.FormatUint(androidUIRefBase+androidUIRefSequence.Add(1), 10)
					fmt.Fprintf(&out, "%s %s\n", node.ref, node.line)
					screen.nodes = append(screen.nodes, node)
				}
				if tree != nil {
					parent := ancestors[len(ancestors)-1]
					if err := tree.addNode(token, node, parent); err != nil {
						return androidUIScreen{}, err
					}
					ancestors = append(ancestors, len(tree.Nodes)-1)
				}
			}
			depth++
		case xml.EndElement:
			depth--
			if tree != nil && depth > 0 {
				ancestors = ancestors[:len(ancestors)-1]
			}
		case xml.CharData:
			if depth == 0 && len(bytes.TrimSpace(token)) != 0 {
				return androidUIScreen{}, errAndroidHierarchy
			}
		case xml.Directive:
			return androidUIScreen{}, errAndroidHierarchy
		}
	}
	if limited {
		fmt.Fprintf(&out, "[Snapshot limited to %d elements]\n", maxRefs)
	}
	screen.text = strings.TrimSuffix(out.String(), "\n")
	if screen.text == "" {
		screen.text = "No meaningful Android UI nodes"
	}
	return screen, nil
}

func nodeAttr(token xml.StartElement, name string) string {
	for _, attr := range token.Attr {
		if attr.Name.Local == name {
			return attr.Value
		}
	}
	return ""
}

// androidNode reads one UI element. A plain layout has no line or ref.
func androidNode(token xml.StartElement) (androidUINode, bool) {
	// ADB dumps omit displayed because they already filter to visible nodes.
	n := androidUINode{displayed: true}
	var bounds, enabled string
	for _, attr := range token.Attr {
		switch attr.Name.Local {
		case "class":
			n.class = attr.Value[strings.LastIndexByte(attr.Value, '.')+1:]
		case "package":
			n.pkg = attr.Value
		case "text":
			n.text = attr.Value
		case "content-desc":
			n.desc = attr.Value
		case "resource-id":
			n.id = attr.Value
		case "bounds":
			bounds = attr.Value
		case "enabled":
			enabled = attr.Value
		case "clickable":
			n.clickable = attr.Value == "true"
		case "checkable":
			n.checkable = attr.Value == "true"
		case "checked":
			n.checked = attr.Value == "true"
		case "focused":
			n.focused = attr.Value == "true"
		case "editable":
			n.editable = attr.Value == "true"
		case "scrollable":
			n.scrollable = attr.Value == "true"
		case "password":
			// uiautomator writes node.isPassword() (AOSP cmds/uiautomator/library/core-src/com/android/uiautomator/
			// core/AccessibilityNodeInfoDumper.java): a replay recording keeps text typed into such a field out
			n.password = attr.Value == "true"
		case "selected":
			n.selected = attr.Value == "true"
		case "displayed":
			n.displayed = attr.Value != "false"
		}
	}
	// Standard uiautomator dumps may omit the editable attribute for Android text fields.
	n.editable = n.editable || n.class == "EditText" || n.class == "AutoCompleteTextView" || n.class == "MultiAutoCompleteTextView"
	n.disabled = enabled == "false"
	if !n.displayed || n.text == "" && n.desc == "" && n.id == "" && !n.clickable && !n.checkable && !n.editable && !n.scrollable {
		return n, false
	}
	class := n.class
	if class == "" {
		class = "node"
	} else if !activityClass.MatchString(class) {
		class = strconv.Quote(class)
	}
	var line strings.Builder
	line.WriteString(class)
	text := n.text
	if n.password {
		text = ""
	}
	for _, field := range []struct{ label, value string }{{"text", text}, {"content-desc", n.desc}, {"resource-id", n.id}} {
		if field.value != "" {
			fmt.Fprintf(&line, " %s=%s", field.label, strconv.Quote(field.value))
		}
	}
	for _, flag := range []struct {
		label string
		set   bool
	}{
		{"clickable", n.clickable}, {"checkable", n.checkable}, {"checked", n.checked}, {"selected", n.selected},
		{"focused", n.focused}, {"enabled=false", n.disabled}, {"editable", n.editable}, {"password", n.password},
		{"scrollable", n.scrollable},
	} {
		if flag.set {
			line.WriteByte(' ')
			line.WriteString(flag.label)
		}
	}
	n.bounds, n.onScreen = androidBounds(bounds)
	if !n.onScreen {
		bounds = "invalid"
	}
	fmt.Fprintf(&line, " bounds=%s", bounds)
	n.line = line.String()
	return n, true
}

func androidBounds(bounds string) (image.Rectangle, bool) {
	xy, ok := androidBoundsCoords(androidUIBounds, bounds)
	if !ok {
		return image.Rectangle{}, false
	}
	if _, err := androidPointArgs(nil, &xy[0], &xy[1], &xy[2], &xy[3]); err != nil || xy[0] >= xy[2] || xy[1] >= xy[3] {
		return image.Rectangle{}, false
	}
	return image.Rect(xy[0], xy[1], xy[2], xy[3]), true
}

func androidBoundsCoords(pattern *regexp.Regexp, bounds string) ([4]int, bool) {
	matches := pattern.FindStringSubmatch(bounds)
	if matches == nil {
		return [4]int{}, false
	}
	var xy [4]int
	for i, s := range matches[1:] {
		n, err := strconv.Atoi(s)
		if err != nil {
			return [4]int{}, false
		}
		xy[i] = n
	}
	return xy, true
}

func androidURLArgument(args map[string]any) any {
	raw, ok := args["url"]
	if ok {
		// The session tool caller summarizes this argument map after the call.
		args["url"] = "[redacted]"
	}
	return raw
}

// androidURL checks an open_url link (the argument's raw value: the map the session logs holds "[redacted]").
func androidURL(value any) (string, error) {
	raw, _ := value.(string)
	scheme, _, _ := strings.Cut(raw, ":")
	u, err := url.Parse(raw)
	if err != nil || !androidURLScheme.MatchString(scheme) || strings.ContainsAny(raw, " \t\r\n") {
		return "", errors.New("Android open_url needs a valid HTTP(S) URL or app deep link")
	}
	switch strings.ToLower(scheme) {
	case "http", "https":
		if u.Hostname() == "" {
			return "", errors.New("Android HTTP(S) URL needs a host")
		}
		raw = strings.ToLower(scheme) + raw[len(scheme):]
	case "file", "content", "data", "javascript", "intent", "android-app", "about", "blob":
		return "", errors.New("Android open_url only accepts HTTP(S) or app deep links")
	}
	return raw, nil
}

func (a *Android) openAndroidURL(ctx context.Context, d Device, raw string) (json.RawMessage, error) {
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
	return androidUIResult(value, nil)
}

func androidUIResult(value string, tree *androidUITree) (json.RawMessage, error) {
	result := map[string]any{"content": []map[string]string{{"type": "text", "text": value}}}
	if tree != nil {
		result["structuredContent"] = tree
	}
	return json.Marshal(result)
}
