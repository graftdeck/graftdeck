package panel

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/logx"
	"github.com/graftdeck/graftdeck/internal/session"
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

func TestExportsRefuseUnavailableVault(t *testing.T) {
	for _, failure := range []string{"startup", "reload", "decryption", "malformed nonce"} {
		t.Run(failure, func(t *testing.T) {
			home := t.TempDir()
			v, err := vault.Open(home)
			if err != nil {
				t.Fatal(err)
			}
			st, err := store.New(filepath.Join(home, "sessions"))
			if err != nil {
				t.Fatal(err)
			}
			const org = "o_test"
			m := &session.Manager{Store: st, Backends: map[string]backend.Backend{"fake": &fake{}}}
			s := &Server{Manager: m, Secrets: v, LogsDir: filepath.Join(home, "logs"), log: logx.For("panel")}
			if _, err := v.Set(org, "LOGIN_PASSWORD", storedSecret, "user:test"); err != nil {
				t.Fatal(err)
			}
			// The old value can still appear in logs after rotation.
			if _, err := v.Set(org, "LOGIN_PASSWORD", "new-test-password", "user:test"); err != nil {
				t.Fatal(err)
			}
			sess := &store.Session{ID: "vault-test", Org: org, Backend: "fake", State: store.Closed}
			if err := st.Create(sess); err != nil {
				t.Fatal(err)
			}
			logs := filepath.Join(st.Dir(sess.ID), "logs")
			if err := os.MkdirAll(logs, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(logs, "app.log"), []byte(storedSecret+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(s.LogsDir, 0o700); err != nil {
				t.Fatal(err)
			}
			line, err := json.Marshal(map[string]string{"session_id": sess.ID, "typed": storedSecret})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(s.LogsDir, "graftdeck.jsonl"), append(line, '\n'), 0o600); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(home, vault.DataFile)
			var broken []byte
			switch failure {
			case "startup":
				if err := os.Rename(path, path+".original"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(path+".original", path); err != nil {
					t.Skipf("symbolic links unavailable: %v", err)
				}
			case "reload":
				broken = []byte("invalid vault document")
			case "decryption", "malformed nonce":
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				var doc map[string]json.RawMessage
				if err := json.Unmarshal(data, &doc); err != nil {
					t.Fatal(err)
				}
				var retired []map[string]json.RawMessage
				if err := json.Unmarshal(doc["retired"], &retired); err != nil || len(retired) != 1 {
					t.Fatalf("retired entry: %s, %v", doc["retired"], err)
				}
				if failure == "decryption" {
					retired[0]["sealed"] = json.RawMessage(`"AQID"`)
				} else {
					retired[0]["nonce"] = json.RawMessage(`"AQID"`)
				}
				doc["retired"], err = json.Marshal(retired)
				if err != nil {
					t.Fatal(err)
				}
				broken, err = json.Marshal(doc)
				if err != nil {
					t.Fatal(err)
				}
			}
			if failure == "startup" {
				s.Secrets, s.SecretsOpenError = vault.Open(home)
				if s.SecretsOpenError == nil {
					t.Fatal("the damaged vault opened")
				}
			} else if err := os.WriteFile(path, broken, 0o600); err != nil {
				t.Fatal(err)
			}
			mux := http.NewServeMux()
			mux.HandleFunc("GET /api/sessions/{id}/export", s.exportSession)
			mux.HandleFunc("GET /api/logs/export", s.exportLogs)
			for _, endpoint := range []string{"/api/sessions/" + sess.ID + "/export", "/api/logs/export"} {
				w := httptest.NewRecorder()
				mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, endpoint, nil))
				if w.Code != http.StatusServiceUnavailable || w.Header().Get("Content-Disposition") != "" ||
					!strings.Contains(w.Body.String(), "could not load the secrets vault for masking") || strings.Contains(w.Body.String(), storedSecret) {
					t.Errorf("%s: expected vault error before archive headers, got %d %s", endpoint, w.Code, w.Header().Get("Content-Type"))
				}
			}
		})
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
