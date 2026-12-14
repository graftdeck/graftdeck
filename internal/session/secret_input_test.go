package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/graftdeck/graftdeck/internal/backend"
)

// typingBackend has device tools: snapshot, type (with or without a target argument) and tap. Its snapshot answers
// screens in turn (the last one stays), and its type answer shows what was typed, as x86sim's does.
type typingBackend struct {
	fakeBackend
	engine     string
	withTarget bool
	noSnapshot bool
	screens    []string // snapshot answers in turn
	snapFails  bool     // the snapshot answers isError
	answer     string   // the type tool's isError answer ("" = success)
	callErr    error
	probeReply string
	probeFails bool
	typeReply  string
	typeFails  bool
	typeDelay  time.Duration
	toolCalls  []string
}

// x86sim's snapshot lines (tools/launcher/core/src/ax.rs, El::line)
const iosLogin = `device iPhone · 402x874 pt · front com.example.app
@e4 textfield "Email" value="a@b.c" (201,300)
@e5 securefield "Password" [focused] (201,350)
@e6 button "Sign In" (201,420)`

func (b *typingBackend) Name() string {
	if b.engine != "" {
		return b.engine
	}
	return "x86sim"
}

func (b *typingBackend) DeviceTools(context.Context) ([]backend.ToolDef, error) {
	props := `"text":{"type":"string"}`
	if b.withTarget {
		props += `,"target":{"type":"string"}`
	}
	defs := []backend.ToolDef{{Name: "tap"}, {Name: "type", InputSchema: json.RawMessage(`{"type":"object","properties":{` + props + `}}`)}}
	if !b.noSnapshot {
		defs = append(defs, backend.ToolDef{Name: "snapshot"})
	}
	return defs, nil
}

func (b *typingBackend) CallDeviceTool(_ context.Context, d backend.Device, name string, args map[string]any) (json.RawMessage, error) {
	a, _ := json.Marshal(args)
	b.toolCalls = append(b.toolCalls, name+" "+string(a))
	if name == "snapshot" {
		screen := iosLogin
		if len(b.screens) > 0 {
			screen = b.screens[0]
		}
		if len(b.screens) > 1 {
			b.screens = b.screens[1:]
		}
		return json.Marshal(map[string]any{"isError": b.snapFails, "content": []map[string]string{{"type": "text", "text": screen}}})
	}
	if name == "type" && b.callErr != nil {
		return nil, b.callErr
	}
	if name == "type" && b.answer != "" {
		return json.Marshal(map[string]any{"isError": true, "content": []map[string]string{{"type": "text", "text": b.answer}}})
	}
	if name == "type" && b.Name() == "x86sim" {
		text := args["text"].(string)
		if text != "" {
			time.Sleep(b.typeDelay)
		}
		b.audit = append(b.audit, backend.AuditEntry{Time: time.Now().UTC(), Tool: name, Device: d.ID, Who: "graftdeck"})
		reply, failed := b.typeReply, b.typeFails
		if text == "" {
			reply, failed = b.probeReply, b.probeFails
			if reply == "" {
				reply = `typed "" into @e4 textfield "Email" and its value now "a@b.c"`
			}
		} else if reply == "" {
			reply = fmt.Sprintf(`typed %d characters into %s securefield "Password"`, utf8.RuneCountInString(text), args["target"])
		}
		return json.Marshal(map[string]any{"isError": failed, "content": []map[string]string{{"type": "text", "text": reply}}})
	}
	return json.RawMessage(`{"content":[{"type":"text","text":"done"}]}`), nil
}

func (b *typingBackend) typed() []string {
	var out []string
	for _, c := range b.toolCalls {
		if strings.HasPrefix(c, "type ") {
			out = append(out, c)
		}
	}
	return out
}

func TestTypeSecretRecordsOnlyTheName(t *testing.T) {
	b := &typingBackend{engine: "fake", withTarget: true}
	m := newTestManager(t, b)
	s := up(t, m)
	if err := m.TypeSecret(t.Context(), agent, s.ID, "API_KEY", "Kx9-value", "@e5"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(b.toolCalls, ";") != `snapshot {};type {"target":"@e5","text":"Kx9-value"}` {
		t.Fatalf("calls %q", b.toolCalls)
	}
	// failures: an answer showing the value is held back; a transport error without it comes through
	b.answer = "field now Kx9-…"
	if err := m.TypeSecret(t.Context(), agent, s.ID, "API_KEY", "Kx9-value", ""); err == nil || strings.Contains(err.Error(), "Kx9") || !strings.Contains(err.Error(), "withheld") {
		t.Fatalf("echoing failure: %v", err)
	}
	b.answer, b.callErr = "", errors.New("x86sim MCP tools/call: 502 bad gateway")
	if err := m.TypeSecret(t.Context(), agent, s.ID, "API_KEY", "Kx9-value", ""); err == nil || !strings.Contains(err.Error(), "502 bad gateway") {
		t.Fatalf("plain failure: %v", err)
	}
	raw, _ := os.ReadFile(filepath.Join(m.Store.Dir(s.ID), "events.jsonl"))
	if strings.Contains(string(raw), "Kx9") || strings.Count(string(raw), `"msg":"typed secret API_KEY"`) != 1 || strings.Count(string(raw), `"args":"name=API_KEY target=@e5"`) != 2 ||
		strings.Count(string(raw), `"event":"tool.snapshot"`) != 3 {
		t.Fatalf("events %s", raw)
	}
	if x, _ := m.Store.Get(s.ID); toInt(x.Stats["tool_calls"]) != 1 {
		t.Fatalf("tool calls %v", x.Stats["tool_calls"])
	}
}

// A driver must not get a secret into a field it can read back (device_snapshot shows a text field's value): only a
// field the engine reports as a password field takes it, and the type call names the field that was checked.
func TestTypeSecretOnlyIntoPasswordFields(t *testing.T) {
	b := &typingBackend{withTarget: true}
	m := newTestManager(t, b)
	s := up(t, m)
	try := func(target string) error {
		b.toolCalls = nil
		return m.TypeSecret(t.Context(), agent, s.ID, "LOGIN", "Kx9-value", target)
	}
	// x86sim: the focused securefield, by its ref, its label or the focus
	for _, target := range []string{"@e5", "e5", "Password", ""} {
		if err := try(target); err != nil || strings.Join(b.typed(), ";") != `type {"target":"@e5","text":"Kx9-value"}` {
			t.Fatalf("target %q: %v %q", target, err, b.toolCalls)
		}
	}
	// a readable field, named or focused, a button, an unknown or a shared label: refused before anything is typed
	refusals := map[string]string{"@e4": "that textfield is not one", "Email": "that textfield is not one", "@e6": "that button is not one",
		"@e9": "not on the screen now", "Username": "no field with that id or label", "id:missing": "no field with that id or label",
		"Sign In": "no field with that id or label"}
	for target, want := range refusals {
		var calls []string
		if target == "@e4" || target == "Email" {
			calls = []string{`type {"target":"@e4","text":""}`}
		}
		if err := try(target); err == nil || !strings.Contains(err.Error(), want) || !slices.Equal(b.typed(), calls) || strings.Contains(err.Error(), "a@b.c") {
			t.Fatalf("target %q: %v %q", target, err, b.toolCalls)
		}
	}
	b.screens = []string{"@e4 textfield \"Email\" [focused] (201,300)\n@e5 securefield \"Password\" (201,350)"}
	if err := try(""); err == nil || !strings.Contains(err.Error(), "is not one") || !slices.Equal(b.typed(), []string{`type {"target":"@e4","text":""}`}) {
		t.Fatalf("focused text field: %v %q", err, b.toolCalls)
	}
	b.screens = []string{"@e6 button \"Sign In\" (201,420)"}
	if err := try(""); err == nil || !strings.Contains(err.Error(), "no field has the focus") || len(b.typed()) != 0 {
		t.Fatalf("nothing focused: %v %q", err, b.toolCalls)
	}
	// a label is looked for among fields: the text beside a field often says the same
	b.screens = []string{"@e3 text \"Password\" (201,330)\n@e5 securefield \"Password\" (201,350)"}
	if err := try("Password"); err != nil || strings.Join(b.typed(), ";") != `type {"target":"@e5","text":"Kx9-value"}` {
		t.Fatalf("label beside the field: %v %q", err, b.toolCalls)
	}
	b.screens = []string{"@e5 securefield \"Password\" (1,1)\n@e7 securefield \"Password\" (1,2)"}
	if err := try("Password"); err == nil || !strings.Contains(err.Error(), "2 fields match") || len(b.typed()) != 0 {
		t.Fatalf("two matches: %v %q", err, b.toolCalls)
	}
	// a snapshot that fails or marks no field as secure (an engine that cannot tell) never lets it through
	b.screens, b.snapFails = []string{"@e4 textfield \"Email\" value=\"a@b.c\" [focused] (1,1)"}, true
	if err := try(""); err == nil || strings.Contains(err.Error(), "a@b.c") || len(b.typed()) != 0 {
		t.Fatalf("failed snapshot: %v %q", err, b.toolCalls)
	}
	b.snapFails, b.screens = false, []string{"Input sent"}
	if err := try(""); err == nil || len(b.typed()) != 0 {
		t.Fatalf("a screen without elements: %v %q", err, b.toolCalls)
	}
	// an engine without a snapshot, or whose type cannot name the field (a tap, then a type, could land elsewhere)
	b.screens = nil
	for _, eng := range []*typingBackend{{withTarget: true, noSnapshot: true}, {withTarget: false}} {
		m := newTestManager(t, eng)
		x := up(t, m)
		if err := m.TypeSecret(t.Context(), agent, x.ID, "LOGIN", "Kx9-value", "@e5"); err == nil || !strings.Contains(err.Error(), "cannot show") || len(eng.typed()) != 0 {
			t.Fatalf("engine %+v: %v %q", eng, err, eng.toolCalls)
		}
	}
}

const swiftUIPassword = `@e8 textfield "Password" id=password (201,550)`
const secureProbeReply = `typed 0 characters into @e8 textfield "Password" and its value now 0 characters`

func TestTypeSecretX86SimProbe(t *testing.T) {
	for _, tc := range []struct {
		name       string
		reply      string
		probeFails bool
		callErr    error
		secure     bool
	}{
		{name: "SwiftUI secure field", reply: secureProbeReply, secure: true},
		{name: "plain field", reply: `typed "" into @e8 textfield "Password" and its value now "existing text"`},
		{name: "unknown shape", reply: `focused @e8 (expected typed 0 characters into this field)`},
		{name: "nonzero count", reply: `typed 1 characters into @e8 textfield "Password"`},
		{name: "tool error", reply: secureProbeReply, probeFails: true},
		{name: "transport error", callErr: errors.New("x86sim did not answer")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &typingBackend{withTarget: true, screens: []string{swiftUIPassword}, probeReply: tc.reply, probeFails: tc.probeFails, callErr: tc.callErr}
			m := newTestManager(t, b)
			s := up(t, m)
			err := m.TypeSecret(t.Context(), agent, s.ID, "LOGIN", "Kx9-value", "id:password")
			wantCalls := []string{`snapshot {}`, `type {"target":"@e8","text":""}`}
			if tc.secure {
				wantCalls = append(wantCalls, `type {"target":"@e8","text":"Kx9-value"}`)
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || err.Error() != "typing secret LOGIN: device_type_secret types only into a password field, and that textfield is not one (the engine does not report it as a secure or password field)" {
				t.Fatalf("expected fixed password-field refusal, got %v", err)
			}
			if !slices.Equal(b.toolCalls, wantCalls) {
				t.Fatalf("calls %q, want %q", b.toolCalls, wantCalls)
			}
		})
	}
}

func TestTypeSecretX86SimChecksTypeReply(t *testing.T) {
	const value = "Kx9-value"
	const echo = `typed "` + value + `" into @e8 textfield "Password" and its value now "` + value + `"`
	for _, tc := range []struct {
		name, role, reply string
		failed            bool
		callErr           error
	}{
		{name: "after probe", role: "textfield", reply: echo},
		{name: "without probe", role: "securefield", reply: echo},
		{name: "unknown shape", role: "securefield", reply: `input sent to @e8`},
		{name: "tool error", role: "textfield", reply: `typed 9 characters into @e8 then reported ` + value, failed: true},
		{name: "transport error", role: "securefield", callErr: errors.New("x86sim did not answer")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &typingBackend{
				withTarget: true,
				screens:    []string{strings.Replace(swiftUIPassword, "textfield", tc.role, 1)},
				probeReply: secureProbeReply,
				typeReply:  tc.reply,
				typeFails:  tc.failed,
				callErr:    tc.callErr,
			}
			m := newTestManager(t, b)
			s := up(t, m)
			err := m.TypeSecret(t.Context(), agent, s.ID, "LOGIN", value, "id:password")
			if err == nil || !strings.Contains(err.Error(), "types only into a password field") || strings.Contains(err.Error(), value) {
				t.Fatalf("expected password-field refusal, got %v", err)
			}
			wantCalls := []string{`snapshot {}`}
			if tc.role == "textfield" {
				wantCalls = append(wantCalls, `type {"target":"@e8","text":""}`)
			}
			wantCalls = append(wantCalls, `type {"target":"@e8","text":"`+value+`"}`)
			if !slices.Equal(b.toolCalls, wantCalls) {
				t.Fatalf("calls %q, want %q", b.toolCalls, wantCalls)
			}
			raw, err := os.ReadFile(filepath.Join(m.Store.Dir(s.ID), "events.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			if events := string(raw); !strings.Contains(events, "secret may have reached a non-secure field") || strings.Contains(events, value) || strings.Contains(events, "typed secret LOGIN") {
				t.Fatalf("events %s", events)
			}
		})
	}
}

func TestTypeSecretX86SimTimelineHidesProbe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// The real call outlasts the audit matching window for the probe.
		b := &typingBackend{withTarget: true, screens: []string{swiftUIPassword}, probeReply: secureProbeReply, typeDelay: 6 * time.Second}
		m := newTestManager(t, b)
		s := up(t, m)
		if err := m.TypeSecret(t.Context(), agent, s.ID, "LOGIN", "Kx9-value", "id:password"); err != nil {
			t.Fatal(err)
		}
		timeline, err := m.Timeline(t.Context(), s.ID)
		if err != nil {
			t.Fatal(err)
		}
		var typing []string
		for _, e := range timeline {
			if strings.Contains(e.Event, "type") {
				typing = append(typing, e.Event+" "+e.Msg)
			}
		}
		if want := []string{"tool.type typed secret LOGIN"}; !slices.Equal(typing, want) {
			t.Fatalf("type entries %q, want %q", typing, want)
		}
	})
}

// Android numbers each snapshot's elements anew: a ref from the driver's snapshot is found again in the check's own
// snapshot (by resource-id) and typed into by the new ref.
func TestTypeSecretFindsAnAndroidRefAgain(t *testing.T) {
	// Android's snapshot lines (internal/backend/android_ui.go, androidNode)
	screen := func(email, password string) string {
		return email + ` EditText resource-id="app:id/email" editable bounds=[0,100][400,150]` + "\n" +
			password + ` EditText resource-id="app:id/password" editable password bounds=[0,200][400,250]`
	}
	b := &typingBackend{engine: "android", withTarget: true, screens: []string{screen("e101", "e102"), screen("e201", "e202"), screen("e301", "e302")}}
	m := newTestManager(t, b)
	s := up(t, m)
	if _, err := m.CallDeviceTool(t.Context(), agent, s.ID, "snapshot", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	b.toolCalls = nil
	if err := m.TypeSecret(t.Context(), agent, s.ID, "LOGIN", "Kx9-value", "@e102"); err != nil || strings.Join(b.typed(), ";") != `type {"target":"@e202","text":"Kx9-value"}` {
		t.Fatalf("password ref: %v %q", err, b.toolCalls)
	}
	b.toolCalls = nil
	if err := m.TypeSecret(t.Context(), agent, s.ID, "LOGIN", "Kx9-value", "@e101"); err == nil || !strings.Contains(err.Error(), "EditText is not one") || len(b.typed()) != 0 {
		t.Fatalf("email ref: %v %q", err, b.toolCalls)
	}
	// id: in full or by its name after :id/
	for _, target := range []string{"id:app:id/password", "id:password"} {
		b.toolCalls = nil
		if err := m.TypeSecret(t.Context(), agent, s.ID, "LOGIN", "Kx9-value", target); err != nil || strings.Join(b.typed(), ";") != `type {"target":"@e302","text":"Kx9-value"}` {
			t.Fatalf("%s: %v %q", target, err, b.toolCalls)
		}
	}
	b.callErr = backend.ErrAndroidPasswordFieldUnconfirmed
	const refusal = "typing secret LOGIN: this engine cannot show that the field is a password field, so device_type_secret does not type into it"
	if err := m.TypeSecret(t.Context(), agent, s.ID, "LOGIN", "engine", "id:password"); err == nil ||
		err.Error() != refusal {
		t.Fatalf("unconfirmed password field: %v", err)
	}
}

func TestTypeSecretNeedsTypingDeviceTools(t *testing.T) {
	m := newTestManager(t, &fakeBackend{})
	s := up(t, m)
	var ns ErrNotSupported
	if err := m.TypeSecret(t.Context(), agent, s.ID, "API_KEY", "Kx9-value", ""); !errors.As(err, &ns) {
		t.Fatalf("a backend without device tools: %v", err)
	}
}

// A refusal is in fixed words and never goes through vault.Leaks: a value that shares 4 bytes with its text gets the
// real reason, and a target made of pieces of the value gets the same answer as any other unknown one (no hint of
// which pieces the value has).
func TestTypeSecretRefusalsSayTheReason(t *testing.T) {
	b := &typingBackend{withTarget: true}
	m := newTestManager(t, b)
	s := up(t, m)
	const value = "my-password-field-123"
	err := m.TypeSecret(t.Context(), agent, s.ID, "LOGIN", value, "@e4")
	if err == nil || !strings.Contains(err.Error(), "types only into a password field") || strings.Contains(err.Error(), "withheld") {
		t.Fatalf("readable field: %v", err)
	}
	var answers []string
	for _, target := range []string{"my-p", "word", "-123", "Username"} {
		err := m.TypeSecret(t.Context(), agent, s.ID, "LOGIN", value, target)
		if err == nil {
			t.Fatalf("%s typed", target)
		}
		answers = append(answers, strings.TrimPrefix(err.Error(), "typing secret LOGIN: "))
	}
	for _, a := range answers {
		if a != answers[len(answers)-1] || strings.Contains(a, "withheld") {
			t.Fatalf("answers differ by target: %q", answers)
		}
	}
	if !slices.Equal(b.typed(), []string{`type {"target":"@e4","text":""}`}) {
		t.Fatalf("typed: %q", b.toolCalls)
	}
}
