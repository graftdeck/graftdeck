package session

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/graftdeck/graftdeck/internal/backend"
)

// typingBackend has device tools: snapshot, type (with or without a target argument) and tap. Its snapshot answers
// screens in turn (the last one stays), and its type answer shows what was typed, as x86sim's does.
type typingBackend struct {
	fakeBackend
	withTarget bool
	noSnapshot bool
	screens    []string // snapshot answers in turn
	snapFails  bool     // the snapshot answers isError
	answer     string   // the type tool's isError answer ("" = success)
	callErr    error
	toolCalls  []string
}

// x86sim's snapshot lines (tools/launcher/core/src/ax.rs, El::line)
const iosLogin = `device iPhone · 402x874 pt · front com.example.app
@e4 textfield "Email" value="a@b.c" (201,300)
@e5 securefield "Password" [focused] (201,350)
@e6 button "Sign In" (201,420)`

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

func (b *typingBackend) CallDeviceTool(_ context.Context, _ backend.Device, name string, args map[string]any) (json.RawMessage, error) {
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
	b := &typingBackend{withTarget: true}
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
		if err := try(target); err == nil || !strings.Contains(err.Error(), want) || len(b.typed()) != 0 || strings.Contains(err.Error(), "a@b.c") {
			t.Fatalf("target %q: %v %q", target, err, b.toolCalls)
		}
	}
	b.screens = []string{"@e4 textfield \"Email\" [focused] (201,300)\n@e5 securefield \"Password\" (201,350)"}
	if err := try(""); err == nil || !strings.Contains(err.Error(), "is not one") || len(b.typed()) != 0 {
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

// Android numbers each snapshot's elements anew: a ref from the driver's snapshot is found again in the check's own
// snapshot (by resource-id) and typed into by the new ref.
func TestTypeSecretFindsAnAndroidRefAgain(t *testing.T) {
	// Android's snapshot lines (internal/backend/android_ui.go, androidNode)
	screen := func(email, password string) string {
		return email + ` EditText resource-id="app:id/email" editable bounds=[0,100][400,150]` + "\n" +
			password + ` EditText resource-id="app:id/password" editable password bounds=[0,200][400,250]`
	}
	b := &typingBackend{withTarget: true, screens: []string{screen("e101", "e102"), screen("e201", "e202"), screen("e301", "e302")}}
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
	if len(b.typed()) != 0 {
		t.Fatalf("typed: %q", b.toolCalls)
	}
}
