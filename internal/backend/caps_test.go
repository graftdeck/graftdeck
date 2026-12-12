package backend

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// x86sim's listapps --json (11 Dec 2026, 0.12.6): {"apps": {bundle: info}}.
func TestParseListAppsX86Sim(t *testing.T) {
	apps, err := parseListApps(fixture(t, "x86sim-listapps.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(apps) != 2 {
		t.Fatalf("got %d apps: %+v", len(apps), apps)
	}
	byID := map[string]App{}
	for _, a := range apps {
		byID[a.BundleID] = a
	}
	if a := byID["com.apple.Preferences"]; a.Name != "Settings" || a.Type != "System" || a.Version != "1.0" {
		t.Fatalf("Preferences = %+v", a)
	}
}

// simctl listapps through plutil: {bundle: info} with no wrapper; user apps sort first.
func TestParseListAppsSimctlUserFirst(t *testing.T) {
	in := `{"com.apple.mobilesafari":{"ApplicationType":"System","CFBundleDisplayName":"Safari","CFBundleIdentifier":"com.apple.mobilesafari"},
	"lab.experimental.helloworld":{"ApplicationType":"User","CFBundleName":"HelloWorld","CFBundleIdentifier":"lab.experimental.helloworld","CFBundleShortVersionString":"1.0"}}`
	apps, err := parseListApps([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	if len(apps) != 2 || apps[0].BundleID != "lab.experimental.helloworld" || apps[0].Name != "HelloWorld" || apps[1].Name != "Safari" {
		t.Fatalf("apps = %+v", apps)
	}
	if _, err := parseListApps([]byte("not json")); err == nil {
		t.Fatal("garbage parsed")
	}
}

// x86sim serve's /api/phones (fixture): a running phone and an off one.
func TestParsePhones(t *testing.T) {
	ds, err := parsePhones(fixture(t, "x86sim-phones.json"))
	if err != nil {
		t.Fatal(err)
	}
	var run, off *DeviceState
	for i := range ds {
		switch ds[i].State {
		case "running":
			run = &ds[i]
		case "off":
			off = &ds[i]
		}
	}
	if run == nil || off == nil {
		t.Fatalf("states: %+v", ds)
	}
	if !run.Running || run.MemoryMB <= 0 || run.UptimeMS <= 0 || run.GPU == "" || run.Model != "iPhone 17 Pro" {
		t.Fatalf("running phone = %+v", *run)
	}
	if off.Running || off.UptimeMS != 0 {
		t.Fatalf("off phone = %+v", *off)
	}
}

// x86sim serve's /api/mcp/audit (fixture): "session started" events and a tool call with device, caller and duration.
func TestParseAudit(t *testing.T) {
	es, err := parseAudit(fixture(t, "x86sim-audit.json"))
	if err != nil {
		t.Fatal(err)
	}
	var call *AuditEntry
	for i := range es {
		if es[i].Tool != "" {
			call = &es[i]
		}
	}
	if call == nil {
		t.Fatalf("no tool call in %+v", es)
	}
	if call.Tool != "snapshot" || call.Device == "" || call.OK == nil || !*call.OK || call.MS <= 0 || call.Time.Year() != 2026 || call.Who == "" {
		t.Fatalf("call = %+v", *call)
	}
}

func TestParseSimctlDevices(t *testing.T) {
	in := `{"devices":{"com.apple.CoreSimulator.SimRuntime.iOS-27-2":[
	 {"udid":"AAAAAAAA-0000-0000-0000-000000000001","name":"graftdeck-x","state":"Booted","isAvailable":true},
	 {"udid":"AAAAAAAA-0000-0000-0000-000000000002","name":"old","state":"Shutdown","isAvailable":true},
	 {"udid":"AAAAAAAA-0000-0000-0000-000000000003","name":"gone","state":"Shutdown","isAvailable":false}]}}`
	ds, err := parseSimctlDevices([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	if len(ds) != 2 {
		t.Fatalf("unavailable devices must be left out: %+v", ds)
	}
	for _, d := range ds {
		if (d.State == "Booted") != d.Running || d.OS != "iOS-27-2" {
			t.Fatalf("%+v", d)
		}
	}
}

func TestValidBundleIDRejectsShellSyntax(t *testing.T) {
	for _, ok := range []string{"lab.experimental.helloworld", "com.example.App-Beta_2"} {
		if err := validBundleID(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "a;rm -rf /", "a'b", "a b", "$(x)", strings.Repeat("a", 256)} {
		if validBundleID(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestControlTokenPicksTheServerWideControlToken(t *testing.T) {
	tok, err := controlToken([]byte(`[{"token":"V","role":"view","phone":null},{"token":"P","role":"control","phone":"s1"},{"token":"C","role":"control","phone":null}]`))
	if err != nil || tok != "C" {
		t.Fatalf("tok %q err %v", tok, err)
	}
	if _, err := controlToken([]byte(`[{"token":"V","role":"view","phone":null}]`)); err == nil {
		t.Fatal("no control token must fail")
	}
}

// fakeServe answers like x86sim serve; it checks the bearer token and the guard header on state-changing calls.
type fakeServe struct {
	token   atomic.Value
	links   []map[string]any
	revoked []string
}

func (f *fakeServe) handler(t *testing.T) http.Handler {
	mux := http.NewServeMux()
	auth := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+f.token.Load().(string) {
				http.Error(w, `{"error":"unauthorized"}`, 401)
				return
			}
			if r.Method == http.MethodPost && r.Header.Get("X-X86sim") != "1" {
				http.Error(w, `{"error":"missing X-X86sim header"}`, 403)
				return
			}
			h(w, r)
		}
	}
	mux.HandleFunc("GET /api/me", auth(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"role":"control"}`)) }))
	mux.HandleFunc("GET /api/phones", auth(func(w http.ResponseWriter, r *http.Request) { w.Write(fixture(t, "x86sim-phones.json")) }))
	mux.HandleFunc("POST /api/links", auth(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		f.links = append(f.links, map[string]any{"id": "l1", "label": "link:" + b["label"].(string), "phone": "device-a64-" + b["phone"].(string), "role": b["role"]})
		w.Write([]byte(`{"expires":1796986785,"phone":"device-a64-` + b["phone"].(string) + `","role":"control","token":"T2",
		 "urls":[{"kind":"local","url":"http://127.0.0.1:7380/?t=T2&phone=device-a64-` + b["phone"].(string) + `"},{"kind":"lan","url":"http://10.4.0.21:7380/?t=T2&phone=x"}]}`))
	}))
	mux.HandleFunc("GET /api/links", auth(func(w http.ResponseWriter, r *http.Request) { json.NewEncoder(w).Encode(f.links) }))
	mux.HandleFunc("POST /api/links/revoke", auth(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]string
		_ = json.NewDecoder(r.Body).Decode(&b)
		f.revoked = append(f.revoked, b["id"])
		w.Write([]byte(`{"revoked":1}`))
	}))
	return mux
}

// newServeBackend returns an x86sim backend whose shell reads a tokens file in a temp dir and whose serve is fake.
func newServeBackend(t *testing.T, f *fakeServe) (*X86Sim, string) {
	dir := t.TempDir()
	tokens := filepath.Join(dir, "serve-tokens.json")
	write := func(tok string) {
		os.WriteFile(tokens, []byte(`[{"token":"`+tok+`","role":"control","phone":null,"expires":null,"label":"control"}]`), 0o600)
	}
	write("A")
	f.token.Store("A")
	srv := httptest.NewServer(f.handler(t))
	t.Cleanup(srv.Close)
	x := NewX86Sim([]string{"true"}, []string{"bash", "-c"}, dir, time.Minute)
	x.Serve = &X86SimServe{URL: srv.URL, TokensFile: tokens}
	return x, tokens
}

func TestServeLiveLinkAndRevoke(t *testing.T) {
	f := &fakeServe{}
	x, _ := newServeBackend(t, f)
	ctx := context.Background()
	l, err := x.LiveLink(ctx, Device{ID: "s1"}, "graftdeck-S1", time.Hour, true)
	if err != nil {
		t.Fatal(err)
	}
	if l.Path != "/?t=T2&phone=device-a64-s1" || l.Expires.Unix() != 1796986785 {
		t.Fatalf("link = %+v (the local URL's path and query, no host)", l)
	}
	if err := x.RevokeLinks(ctx, Device{ID: "s1"}, "graftdeck-S1"); err != nil {
		t.Fatal(err)
	}
	if len(f.revoked) != 1 || f.revoked[0] != "l1" {
		t.Fatalf("revoked %v", f.revoked)
	}
	// another session's label is left alone
	f.revoked = nil
	if err := x.RevokeLinks(ctx, Device{ID: "s1"}, "graftdeck-OTHER"); err != nil || len(f.revoked) != 0 {
		t.Fatalf("revoked %v err %v", f.revoked, err)
	}
}

// After `x86sim serve rotate` the cached token is refused once; the backend re-reads the tokens file and goes on.
func TestServeRereadsRotatedToken(t *testing.T) {
	f := &fakeServe{}
	x, tokens := newServeBackend(t, f)
	ctx := context.Background()
	if _, err := x.Devices(ctx); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(tokens, []byte(`[{"token":"B","role":"control","phone":null}]`), 0o600)
	f.token.Store("B")
	ds, err := x.Devices(ctx)
	if err != nil {
		t.Fatalf("after rotation: %v", err)
	}
	if len(ds) == 0 {
		t.Fatal("no devices")
	}
}

func TestServeNotConfiguredIsUnsupported(t *testing.T) {
	x := NewX86Sim([]string{"true"}, []string{"bash", "-c"}, t.TempDir(), time.Minute)
	_, err := x.Devices(context.Background())
	var u ErrUnsupported
	if err == nil || !errorsAs(err, &u) {
		t.Fatalf("err = %v, want ErrUnsupported", err)
	}
}

// AppLog through a fake x86sim: the follow is bounded on the shell side by `timeout`, and its output reaches w.
func TestX86SimAppLogStreamsAndIsBounded(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "x86sim")
	os.WriteFile(fake, []byte("#!/bin/bash\necho \"args: $*\"\n"), 0o755)
	x := NewX86Sim([]string{fake}, []string{"bash", "-c"}, dir, time.Minute)
	x.ShellBin = fake
	x.LogFollow = 30 * time.Second
	var buf bytes.Buffer
	if err := x.AppLog(context.Background(), Device{ID: "s1"}, "lab.x.hello", 50, true, &buf); err != nil {
		t.Fatal(err)
	}
	if got := buf.String(); !strings.Contains(got, "args: --phone s1 logs lab.x.hello --lines 50 --follow") {
		t.Fatalf("output %q", got)
	}
	if err := x.AppLog(context.Background(), Device{ID: "s1"}, "x;reboot", 50, false, io.Discard); err == nil {
		t.Fatal("a bundle id with shell syntax was run")
	}
}

func errorsAs(err error, target *ErrUnsupported) bool {
	for err != nil {
		if u, ok := err.(ErrUnsupported); ok {
			*target = u
			return true
		}
		type unwrapper interface{ Unwrap() error }
		w, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = w.Unwrap()
	}
	return false
}

// Links of the whole device UI (no device) carry phone null; revoking by label must find them too.
func TestServeRevokeHubLinks(t *testing.T) {
	f := &fakeServe{}
	x, _ := newServeBackend(t, f)
	f.links = append(f.links, map[string]any{"id": "h1", "label": "link:graftdeck-panel", "phone": nil, "role": "control"},
		map[string]any{"id": "h2", "label": "link:someone", "phone": nil, "role": "control"})
	if err := x.RevokeLinks(context.Background(), Device{}, "graftdeck-panel"); err != nil {
		t.Fatal(err)
	}
	if len(f.revoked) != 1 || f.revoked[0] != "h1" {
		t.Fatalf("revoked %v", f.revoked)
	}
}

// A batch stays on the session's device and within the offered tools.
func TestScopeBatch(t *testing.T) {
	x := NewX86Sim([]string{"true"}, []string{"bash", "-c"}, t.TempDir(), time.Minute)
	x.DenyTools = []string{"sim_erase", "sim_delete"}
	offered := map[string]bool{"tap": true, "snapshot": true}
	steps, err := x.scopeBatch([]any{map[string]any{"tool": "tap", "target": "OK", "phone": "someone-else"}, map[string]any{"tool": "snapshot"}}, offered)
	if err != nil {
		t.Fatal(err)
	}
	if _, has := steps[0].(map[string]any)["phone"]; has || steps[0].(map[string]any)["target"] != "OK" {
		t.Fatalf("steps %v", steps)
	}
	for _, bad := range []any{
		[]any{map[string]any{"tool": "tap"}, map[string]any{"tool": "sim_erase"}},
		[]any{map[string]any{"tool": "batch"}},
		// a tool no deny rule names but Graftdeck does not offer (an engine-wide one): refused all the same
		[]any{map[string]any{"tool": "tap"}, map[string]any{"tool": "server_settings"}},
		[]any{"tap"},
		"tap",
	} {
		if _, err := x.scopeBatch(bad, offered); err == nil {
			t.Fatalf("accepted %v", bad)
		}
	}
}

func TestParseRuntimeList(t *testing.T) {
	out := "24A434       iOS 27.0 Simulator Runtime                  8.1 GB\n" +
		"24B5089g     iOS 27.2 beta 2 Simulator Runtime           8.2 GB\n" +
		"24A94232     iOS 27.1 Release Candidate Simulator Runtime  7.9 GB\n" +
		"24B8117      iOS 27.2 Simulator Runtime                  8.3 GB  (downloaded)\n" +
		"not a line\n"
	rs := parseRuntimeList(out)
	if len(rs) != 4 {
		t.Fatalf("%+v", rs)
	}
	if rs[0].Name != "iOS 27.0" || rs[0].Installed || rs[0].Beta || rs[0].Size != "8.1 GB" {
		t.Fatalf("%+v", rs[0])
	}
	if !rs[1].Beta || !rs[2].Beta || rs[2].Name != "iOS 27.1 Release Candidate" {
		t.Fatalf("%+v %+v", rs[1], rs[2])
	}
	if !rs[3].Installed || rs[3].Build != "24B8117" {
		t.Fatalf("%+v", rs[3])
	}
	x := &X86Sim{}
	if err := x.FetchRuntime(context.Background(), "24B8117; rm -rf /", io.Discard); err == nil {
		t.Fatal("a shell string as a build")
	}
	if err := x.DownloadXcode(context.Background(), "--evil", io.Discard); err == nil {
		t.Fatal("a flag as a version")
	}
}

// x86sim stops a boot that stalls and leaves the device off; `wait home` would wait on. Boot must end with that
// reason once the device, seen starting, has been off for the grace time.
func TestBootEndsWhenTheEngineGaveUp(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/phones" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		state := "starting"
		if calls.Add(1) > 2 { // two answers while it boots, then x86sim has given up
			state = "off"
		}
		fmt.Fprintf(w, `{"phones":[{"name":"other","state":"off"},{"name":"s1","state":%q}]}`, state)
	}))
	defer srv.Close()
	dir := t.TempDir()
	tokens := filepath.Join(dir, "serve-tokens.json")
	os.WriteFile(tokens, []byte(`[{"token":"T","role":"control","phone":null,"expires":null,"label":"control"}]`), 0o600)
	// "x86sim" here is a script whose `wait home` never returns, as the real one's did
	bin := filepath.Join(dir, "x86sim")
	os.WriteFile(bin, []byte("#!/bin/sh\necho \"$@\"\ncase \"$*\" in *wait\\ home*) sleep 60;; esac\n"), 0o755)
	x := NewX86Sim([]string{bin}, []string{"bash", "-c"}, dir, time.Minute)
	x.ShellBin = bin
	x.Serve = &X86SimServe{URL: srv.URL, TokensFile: tokens}
	x.BootOffGrace = 300 * time.Millisecond

	start := time.Now()
	err := x.Boot(context.Background(), Device{ID: "s1"})
	var gave ErrBootGaveUp
	if !errors.As(err, &gave) || gave.Device != "s1" || !strings.Contains(err.Error(), "stopped starting s1") || !strings.Contains(err.Error(), "Close a simulator") {
		t.Fatalf("boot error = %v", err)
	}
	if !strings.Contains(gave.Log, "wait home") {
		t.Errorf("the boot's own output is missing from the error: %q", gave.Log)
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Fatalf("Boot waited %s for a device the engine had given up", took)
	}

	// a device that is never seen starting is not judged: the boot command itself decides
	calls.Store(100)
	// it succeeds, and its home screen shows app icons (a cold device is ready only then)
	os.WriteFile(bin, []byte("#!/bin/sh\n[ \"$1 $3 $4\" = \"--phone snapshot --json\" ] && echo "+shellQuote(usableHomeSnapshot)+"\nexit 0\n"), 0o755)
	if err := x.Boot(context.Background(), Device{ID: "s1"}); err != nil {
		t.Fatalf("a boot whose command succeeds: %v", err)
	}
	// and with the check off, the watcher does not run at all
	x.BootOffGrace = 0
	calls.Store(0)
	if err := x.Boot(context.Background(), Device{ID: "s1"}); err != nil || calls.Load() != 0 {
		t.Fatalf("check off: %v, %d calls", err, calls.Load())
	}
}

// An app rebuilt with nothing changed keeps its fingerprint even when its Info.plist is written with other bytes (key
// order, XML or binary form); a changed value or binary gives a new one. Needs python3, as the engine hosts have.
func TestAppFingerprintIgnoresInfoPlistByteForm(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not found")
	}
	app := filepath.Join(t.TempDir(), "My App.app")
	write := func(name, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(app, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(app, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	plist := func(first, second string) string {
		return `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict>` + first + second + `</dict></plist>`
	}
	id, ver := `<key>CFBundleIdentifier</key><string>lab.test</string>`, `<key>CFBundleVersion</key><string>1</string>`
	fp := func() string {
		t.Helper()
		out, err := exec.Command("sh", "-c", fingerprintCmd(app)).Output()
		if err != nil || len(strings.TrimSpace(string(out))) < 32 {
			t.Fatalf("fingerprint: %q %v", out, err)
		}
		return strings.TrimSpace(string(out))
	}
	write("Info.plist", plist(id, ver))
	write("MyApp", "binary 1")
	write("PlugIns/Ext.appex/Info.plist", plist(ver, id))
	first := fp()
	write("Info.plist", plist(ver, id)) // same content, other bytes (key order)
	if got := fp(); got != first {
		t.Fatalf("a rewritten but equal Info.plist changed the fingerprint: %s vs %s", got, first)
	}
	write("Info.plist", plist(id, `<key>CFBundleVersion</key><string>2</string>`))
	if got := fp(); got == first {
		t.Fatal("a changed Info.plist value kept the fingerprint")
	}
	write("Info.plist", plist(id, ver))
	write("MyApp", "binary 2")
	if got := fp(); got == first {
		t.Fatal("a changed binary kept the fingerprint")
	}

	// A rebuild with nothing changed (seen with WUW TV) rewrites compiled .strings files and signs everything again:
	// the _CodeSignature files and the signature inside each binary differ, the code and the strings do not.
	macho := func(code, signature string) string {
		var b bytes.Buffer
		head := []uint32{0xfeedfacf, 0x0100000c, 0, 2, 1, 16, 0, 0}
		dataoff := uint32(32 + 16 + len(code))
		for _, v := range append(head, 0x1d, 16, dataoff, uint32(len(signature))) {
			binary.Write(&b, binary.LittleEndian, v)
		}
		return b.String() + code + signature
	}
	strings1 := `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>a</key><string>A</string><key>b</key><string>B</string></dict></plist>`
	strings2 := `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>b</key><string>B</string><key>a</key><string>A</string></dict></plist>`
	write("MyApp", macho("code 1", "signature 1"))
	write("tr.lproj/Localizable.strings", strings1)
	write("_CodeSignature/CodeResources", "seal 1")
	signed := fp()
	write("MyApp", macho("code 1", "signature 2"))
	write("tr.lproj/Localizable.strings", strings2)
	write("_CodeSignature/CodeResources", "seal 2")
	if got := fp(); got != signed {
		t.Fatalf("signing again or rewriting .strings changed the fingerprint: %s vs %s", got, signed)
	}
	write("MyApp", macho("code 2", "signature 2"))
	if got := fp(); got == signed {
		t.Fatal("a changed signed binary kept the fingerprint")
	}
	write("MyApp", macho("code 1", "signature 2"))
	write("tr.lproj/Localizable.strings", strings.Replace(strings1, "<string>A</string>", "<string>Ä</string>", 1))
	if got := fp(); got == signed {
		t.Fatal("a changed localization kept the fingerprint")
	}
}
