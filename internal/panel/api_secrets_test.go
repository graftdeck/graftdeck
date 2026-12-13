package panel

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/logx"
	"github.com/graftdeck/graftdeck/internal/store"
	"github.com/graftdeck/graftdeck/internal/vault"
)

// a quote, a backslash and the characters encoding/json escapes as \u003c… but log/slog writes as they are
const storedSecret = `app-login-Pa55"w&rd<\9`

func vaultEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	v, err := vault.Open(e.home)
	if err != nil {
		t.Fatal(err)
	}
	e.s.Secrets = v
	return e
}

func TestSecretsAreSetByAdminsAndNeverReadBack(t *testing.T) {
	e := vaultEnv(t)
	if code, b := e.do(t, "PUT", "/api/org/secrets/LOGIN_PASSWORD", map[string]any{"value": storedSecret}); code != 200 || strings.Contains(string(b), storedSecret) {
		t.Fatalf("set: %d %s", code, b)
	}
	code, b := e.do(t, "GET", "/api/org/secrets", nil)
	if code != 200 || !strings.Contains(string(b), `"name":"LOGIN_PASSWORD"`) || strings.Contains(string(b), storedSecret) {
		t.Fatalf("list: %d %s", code, b)
	}
	if got, err := e.s.Secrets.Value(e.org, "LOGIN_PASSWORD"); err != nil || got != storedSecret {
		t.Fatalf("stored %q %v", got, err)
	}
	dev := e.member(t, "dev@example.com", identity.Developer)
	for _, req := range [][2]string{{"GET", "/api/org/secrets"}, {"PUT", "/api/org/secrets/LOGIN_PASSWORD"}, {"DELETE", "/api/org/secrets/LOGIN_PASSWORD"}} {
		if code, _, _ := e.send(t, dev, req[0], req[1], map[string]any{"value": "x"}); code != 403 {
			t.Errorf("a developer %s %s: %d", req[0], req[1], code)
		}
	}
	if code, b := e.do(t, "PUT", "/api/org/secrets/bad%20name", map[string]any{"value": "x"}); code != 400 {
		t.Fatalf("bad name: %d %s", code, b)
	}
	// another organization's admin sees and deletes nothing of it
	u, _ := e.s.Identity.UserByEmail("owner@example.com")
	other, err := e.s.Identity.CreateOrg("Other", u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if code, _, _ := e.send(t, e.owner, "POST", "/api/me/org", map[string]any{"org": other.ID}); code != 200 {
		t.Fatal("switch")
	}
	if _, b := e.do(t, "GET", "/api/org/secrets", nil); strings.Contains(string(b), "LOGIN_PASSWORD") {
		t.Fatalf("another organization lists it: %s", b)
	}
	if code, _ := e.do(t, "DELETE", "/api/org/secrets/LOGIN_PASSWORD", nil); code != 404 {
		t.Fatalf("another organization deleted it: %d", code)
	}
	e.send(t, e.owner, "POST", "/api/me/org", map[string]any{"org": e.org})
	if code, _ := e.do(t, "DELETE", "/api/org/secrets/LOGIN_PASSWORD", nil); code != 200 {
		t.Fatalf("delete: %d", code)
	}
	entries, _ := e.s.Audit.Query(e.org, 50)
	var set, deleted bool
	for _, x := range entries {
		set = set || x.Action == "secret.set" && x.Target == "LOGIN_PASSWORD"
		deleted = deleted || x.Action == "secret.delete" && x.Target == "LOGIN_PASSWORD"
	}
	raw, _ := os.ReadFile(filepath.Join(e.home, "audit.jsonl"))
	if !set || !deleted || bytes.Contains(raw, []byte(storedSecret)) {
		t.Fatalf("audit %s", raw)
	}
}

// An app under test can print what was typed into it: exports mask the organization's stored secrets.
func TestExportsMaskStoredSecrets(t *testing.T) {
	e := vaultEnv(t)
	if code, b := e.do(t, "PUT", "/api/org/secrets/LOGIN_PASSWORD", map[string]any{"value": storedSecret}); code != 200 {
		t.Fatalf("set: %d %s", code, b)
	}
	sess, err := e.m.Up(context.Background(), store.Actor{Kind: "human", Name: "Owner", Org: e.org, Owner: "user:x"}, "", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	logs := filepath.Join(e.m.Store.Dir(sess.ID), "logs")
	os.MkdirAll(logs, 0o700)
	os.WriteFile(filepath.Join(logs, "app.log"), []byte("login with "+storedSecret+"\n{\"field\":\""+storedSecret+"\"}\n"), 0o600)
	logx.For("app").Info("echo", "session_id", sess.ID, "typed", storedSecret)

	resp, b := e.get(t, e.owner, "/api/sessions/"+sess.ID+"/export")
	if resp.StatusCode != 200 {
		t.Fatalf("export: %d %s", resp.StatusCode, b)
	}
	files, _ := unzip(t, b)
	if !strings.Contains(files["logs/app.log"], "login with [masked]") {
		t.Fatalf("app.log in the export: %q", files["logs/app.log"])
	}
	for name, content := range files {
		for _, form := range vault.Forms(storedSecret) {
			if strings.Contains(content, form) {
				t.Fatalf("%s holds the secret (%s): %s", name, form, content)
			}
		}
	}
	resp, b = e.get(t, e.owner, "/api/logs/export")
	if resp.StatusCode != 200 {
		t.Fatalf("log export: %d", resp.StatusCode)
	}
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(zr)
	if !bytes.Contains(raw, []byte(`"typed":"[masked]"`)) {
		t.Fatalf("log export: %s", raw)
	}
	for _, form := range vault.Forms(storedSecret) {
		if bytes.Contains(raw, []byte(form)) {
			t.Fatalf("log export holds the secret (%s): %s", form, raw)
		}
	}
}

// A replaced or deleted secret's old value is still masked: an app's saved log from before can hold it. A value too
// short to mask is not stored.
func TestExportsMaskRetiredSecrets(t *testing.T) {
	e := vaultEnv(t)
	const old, second = "first-Pa55word", "second-Pa55word"
	for _, v := range []string{old, second} {
		if code, b := e.do(t, "PUT", "/api/org/secrets/LOGIN_PASSWORD", map[string]any{"value": v}); code != 200 {
			t.Fatalf("set: %d %s", code, b)
		}
	}
	if code, b := e.do(t, "PUT", "/api/org/secrets/API_KEY", map[string]any{"value": "removed-api-key"}); code != 200 {
		t.Fatalf("set: %d %s", code, b)
	}
	if code, _ := e.do(t, "DELETE", "/api/org/secrets/API_KEY", nil); code != 200 {
		t.Fatal("delete")
	}
	if code, b := e.do(t, "PUT", "/api/org/secrets/PIN", map[string]any{"value": "4711"}); code != 400 || !strings.Contains(string(b), "8 to 4096 bytes") {
		t.Fatalf("a short value: %d %s", code, b)
	}
	sess, err := e.m.Up(context.Background(), store.Actor{Kind: "human", Name: "Owner", Org: e.org, Owner: "user:x"}, "", backend.Target{}, "")
	if err != nil {
		t.Fatal(err)
	}
	logs := filepath.Join(e.m.Store.Dir(sess.ID), "logs")
	os.MkdirAll(logs, 0o700)
	os.WriteFile(filepath.Join(logs, "app.log"), []byte("login with "+old+"\nnow "+second+"\nkey removed-api-key\n"), 0o600)
	resp, b := e.get(t, e.owner, "/api/sessions/"+sess.ID+"/export")
	if resp.StatusCode != 200 {
		t.Fatalf("export: %d %s", resp.StatusCode, b)
	}
	files, _ := unzip(t, b)
	if got := files["logs/app.log"]; got != "login with [masked]\nnow [masked]\nkey [masked]\n" {
		t.Fatalf("app.log in the export: %q", got)
	}
}
