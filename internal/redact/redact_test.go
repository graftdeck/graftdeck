package redact

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// Secrets in the forms Graftdeck's logs, build logs and terminal recordings carry them are masked; what is around them
// stays.
func TestMasksSecrets(t *testing.T) {
	m := New("0123456789abcdef0123456789abcdef") // the setup key: 48 hex without a prefix in a real installation
	for _, c := range []struct{ in, want string }{
		{`token gdk_0123456789abcdef0123456789abcdef0123456789abcdef revoked`, `token [masked] revoked`},
		{`invite link https://panel.example.com/#/invite/gdi_00112233445566778899aabbccddeeff0011223344556677`, `invite link https://panel.example.com/#/invite/[masked]`},
		{`graftdeck_session=gds_aabbccddeeff00112233445566778899aabbccddeeff0011; Path=/`, `graftdeck_session=[masked]; Path=/`},
		{`reset gdr_0011223344556677 and code=gdx_8899aabbccddeeff`, `reset [masked] and code=[masked]`},
		{`refresh gdo_ffeeddccbbaa99887766554433221100ffeeddccbbaa9988`, `refresh [masked]`},
		{`curl -H "Authorization: Bearer 0123456789abcdef0123456789abcdef" http://127.0.0.1:7390/api/me`, `curl -H "Authorization: Bearer [masked]" http://127.0.0.1:7390/api/me`},
		{`map[Authorization:[Bearer eyJhbGciOi.eyJzdWIiOi.c2lnbmF0dXJl] Accept:[*/*]]`, `map[Authorization:[Bearer [masked]] Accept:[*/*]]`},
		{`Authorization: Basic dXNlcjpwYXNzd29yZA==`, `Authorization: Basic [masked]`},
		{`sent bearer abcdefgh12345678 to the relay`, `sent bearer [masked] to the relay`},
		{`Cookie: graftdeck_session_7390=abc; theme=dark`, `Cookie: [masked]`},
		{`< Set-Cookie: __Host-graftdeck_session=abc123; Path=/; HttpOnly`, `< Set-Cookie: [masked]`},
		{`GET /cb?client_id=gdc_0123456789abcdef01234567&access_token=ya29.a0AfH6&state=xyz`, `GET /cb?client_id=gdc_0123456789abcdef01234567&access_token=[masked]&state=xyz`},
		{`login password=hunter2 user=okan`, `login password=[masked] user=okan`},
		{`export GITHUB_TOKEN=ghp_0123456789abcdefghijABCDEFGHIJ012345`, `export GITHUB_TOKEN=[masked]`},
		{`db_password="s3cret!" api_secret='xyz'`, `db_password=[masked] api_secret=[masked]`},
		{`https://maps.googleapis.com/x?key=AIzaSyA1b2C3d4E5f6G7h8I9j0KlMnOpQrStUv&sig=abc`, `https://maps.googleapis.com/x?key=[masked]&sig=[masked]`},
		{`{"user":"x","password":"hunter2","client_secret":"a\"b","n":1}`, `{"user":"x","password":"[masked]","client_secret":"[masked]","n":1}`},
		{`{"msg":"payload {\"api_key\":\"abc123\",\"ok\":true}"}`, `{"msg":"payload {\"api_key\":\"[masked]\",\"ok\":true}"}`},
		{`clone https://oauth2:glpat-abcdefghij0123456789@gitlab.example.com/team/app.git failed`, `clone https://[masked]@gitlab.example.com/team/app.git failed`},
		{`git clone https://x-access-token:ghs_abc@github.com/o/r.git`, `git clone https://[masked]@github.com/o/r.git`},
		{`fetch https://okan@example.com:pw@host.example.com/r.git`, `fetch https://[masked]@host.example.com/r.git`},
		{`viewer http://127.0.0.1:7392/?t=Zm9vYmFyYmF6&phone=DEV-1`, `viewer http://127.0.0.1:7392/?t=[masked]&phone=DEV-1`},
		{`aws AKIAIOSFODNN7EXAMPLE`, `aws [masked]`},
		{`jwt eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U`, `jwt [masked]`},
		{`setup key 0123456789abcdef0123456789abcdef in panel.token`, `setup key [masked] in panel.token`},
		{`opened by okan@example.com for dev.team+ci@mail.example.co.uk`, `opened by [email] for [email]`},
		{`opened by gdk_0123456789abcdef@example.com`, `opened by [email]`},
		{`{"actor":"human:okan@example.com"}`, `{"actor":"human:[email]"}`},
		{`key=4f3c2b1a0e9d8c7b6a5f`, `key=[masked]`},
		{`key=abc123def`, `key=[masked]`},
		{`{"key":"sk-12345"}`, `{"key":"[masked]"}`},
		{`login password="my pass" ok`, `login password=[masked] ok`},
		{`DB_PASSWORD="p:ss,w0rd" next`, `DB_PASSWORD=[masked] next`},
		{`secret='two words' done`, `secret=[masked] done`},
		{`{"args":"url=\"https://x.example/cb?a=1\\u0026key=AIzaSy0123456789\\u0026sig=abc\\u0026t=Zm9vYmFy\""}`,
			`{"args":"url=\"https://x.example/cb?a=1\\u0026key=[masked]\\u0026sig=[masked]\\u0026t=[masked]\""}`},
	} {
		if got := m.String(c.in); got != c.want {
			t.Errorf("\n in: %s\ngot: %s\nwant %s", c.in, got, c.want)
		}
	}
}

func TestMasksHomeDirPaths(t *testing.T) {
	m := New().WithHomeDir("/home/agent")
	for _, c := range []struct{ in, want string }{
		{"CompileSwift /home/agent/Library/Developer/Hello.swift\n", "CompileSwift ~/Library/Developer/Hello.swift\n"},
		{"Home: /home/agent\n/home/agent", "Home: ~\n~"},
		{`{"cwd":"/home/agent","file":"/home/agent/src/main.go"}`, `{"cwd":"~","file":"~/src/main.go"}`},
		{`CompileSwift /home/agent2/src/main.go /src/main.go /mnt/home/agent/src/main.go`,
			`CompileSwift /home/agent2/src/main.go /src/main.go /mnt/home/agent/src/main.go`},
		{`{"cwd":"/home/agent files"}`, `{"cwd":"/home/agent files"}`},
	} {
		if got := m.String(c.in); got != c.want {
			t.Errorf("masking %q: got %q, want %q", c.in, got, c.want)
		}
	}
}

// Ordinary log lines go through unchanged: paths, error text, ids, digests, versions, asset names, key presses.
func TestLeavesOrdinaryTextAlone(t *testing.T) {
	m := New("0123456789abcdef0123456789abcdef")
	for _, in := range []string{
		`/Users/dev/Library/Developer/Xcode/DerivedData/Hello-abc/Build/Products/Debug-iphonesimulator/Hello.app/Hello`,
		`/src/Hello/TokenStore.swift:42:17: error: cannot find 'tokenizer' in scope`,
		`CompileAssetCatalog Assets.car AppIcon60x60@2x.png AppIcon76x76@2x~ipad.png Icon@3x.png Default@1.5x.png`,
		`session 20261212-101010-0123456789abcdef01234567 failed: build: exit status 65`,
		`workspace digest 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08 commit 4b825dc642cb6eb9a060e54bf8d69288fbee4904`,
		`client gdc_0123456789abcdef01234567 registered`,
		`installed x86sim@0.13.2 and swift-6.4.3`,
		`{"ts":"2026-12-12T10:00:00Z","level":"INFO","msg":"device tool","event":"tool.key","args":"key=\"Home\"","ok":true,"duration_ms":12}`,
		`{"event":"build.end","ok":false,"first_error":"error: no such module 'KeychainAccess'","passed":3,"tokens":12,"project_key":"9f86d0"}`,
		`WWW-Authenticate: Bearer realm="graftdeck"`,
		`token: the setup key works only from the machine Graftdeck runs on`,
		`Test Case '-[HelloTests testLogin]' passed (0.012 seconds). passed=3 failed=1 skipped=0`,
		`ssh admin@10.0.0.5 -p 2222`,
		`key=KEYCODE_VOLUME_DOWN`,
		`{"args":"key=\"66\""}`,
		`{"key":"Back"}`,
	} {
		if got := m.String(in); got != in {
			t.Errorf("changed an ordinary line:\n in: %s\ngot: %s", in, got)
		}
	}
}

// A private key block is masked whole: across lines in a file, inside one JSON-encoded line, and when it is cut off.
func TestMasksPrivateKeyBlocks(t *testing.T) {
	m := New()
	in := "before\n-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEAu1SU1LfVLPHCozMxH2Mo4lgOEePzNm0tRgeLezV6ffAt0gun\nProc-Type: 4,ENCRYPTED\n" +
		"VXuaHKeP1A==\n-----END RSA PRIVATE KEY-----\nafter\n"
	if got, want := m.String(in), "before\n[masked private key]\nafter\n"; got != want {
		t.Errorf("multi-line block:\n%q\nwant %q", got, want)
	}
	line := `{"msg":"key","pem":"-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAA\n-----END OPENSSH PRIVATE KEY-----\n","n":1}` + "\n"
	got := m.String(line)
	if got != `{"msg":"key","pem":"[masked private key]\n","n":1}`+"\n" || !json.Valid([]byte(got)) {
		t.Errorf("one-line block: %s", got)
	}
	cut := `{"err":"read -----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAAS…","level":"ERROR"}` + "\n" + `{"msg":"next"}` + "\n"
	if got := m.String(cut); got != `{"err":"read [masked private key]","level":"ERROR"}`+"\n"+`{"msg":"next"}`+"\n" {
		t.Errorf("cut-off block: %s", got)
	}
	// a BEGIN line with no END: the base64 goes, the text after it stays
	open := "-----BEGIN EC PRIVATE KEY-----\nMHcCAQEEIIrYSSNQFaA2Hwf1duRSxKtLYX5CB04fSeQ6tF1aY/PuoAoGCCqGSM49\n** BUILD FAILED **\n"
	if got := m.String(open); got != "[masked private key]\n** BUILD FAILED **\n" {
		t.Errorf("block without END: %q", got)
	}
}

// Masked JSON lines stay valid JSON, so activity.jsonl and graftdeck.jsonl in an export can still be read by tools.
func TestMaskedJSONLinesStayValid(t *testing.T) {
	m := New()
	for _, in := range []string{
		`{"msg":"login password=","next":"field"}`,
		`{"msg":"x password=\"a b\" y","cookie":"a=b; c=d","authorization":"Bearer abcdefgh12345678"}`,
		`{"err":"git clone https://u:p@h/x.git: exit 128","token":"t_1","to":"okan@example.com"}`,
		`{"h":"Set-Cookie: a=b; Path=/","a":"Authorization: Bearer gdk_0123456789abcdef"}`,
		`{"args":"key=\"0123456789abcdefABCD\" text=\"hi\"","sig":"","password":""}`,
	} {
		got := m.String(in)
		if !json.Valid([]byte(got)) {
			t.Errorf("not JSON any more:\n in: %s\ngot: %s", in, got)
		}
	}
}

// A very long line is masked in pieces; a secret in it is still masked and nothing is lost.
func TestLongLines(t *testing.T) {
	m := New()
	filler := strings.Repeat("abc ", maxLine/2)
	in := filler + "password=hunter2 " + filler + "\nnext gdk_0123456789abcdef\n"
	var out bytes.Buffer
	n, err := m.Copy(context.Background(), &out, strings.NewReader(in))
	if err != nil || n != int64(len(in)) {
		t.Fatalf("read %d of %d: %v", n, len(in), err)
	}
	if strings.Contains(out.String(), "hunter2") || strings.Contains(out.String(), "gdk_0123") || out.Len() != len(in)-len("hunter2")+len(Mask)-len("gdk_0123456789abcdef")+len(Mask) {
		t.Fatalf("long line: %d bytes, secrets left: %v", out.Len(), strings.Contains(out.String(), "hunter2"))
	}
}

// CopyLines keeps only the lines asked for, ends each with a newline, and stops when its context ends.
func TestCopyLinesFiltersAndStops(t *testing.T) {
	m := New()
	in := "{\"session_id\":\"a\",\"msg\":\"token=abc\"}\n{\"session_id\":\"b\"}\n{\"session_id\":\"a\",\"msg\":\"last\"}"
	var out bytes.Buffer
	_, err := m.CopyLines(context.Background(), &out, strings.NewReader(in), func(l []byte) bool { return bytes.Contains(l, []byte(`"a"`)) })
	if err != nil || out.String() != "{\"session_id\":\"a\",\"msg\":\"token=[masked]\"}\n{\"session_id\":\"a\",\"msg\":\"last\"}\n" {
		t.Fatalf("%v %q", err, out.String())
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := m.Copy(ctx, &out, strings.NewReader("x\n")); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled copy went on: %v", err)
	}
}

// A literal that starts another (an old password and the new one made from it) leaves no part of the longer behind,
// whatever order they come in; one shorter than MinLiteral is left alone.
func TestLongerLiteralsFirst(t *testing.T) {
	for _, m := range []*Masker{New("rotate-me-1", "rotate-me-12"), New("rotate-me-12", "rotate-me-1")} {
		if got := m.String("old rotate-me-1 new rotate-me-12\n"); got != "old [masked] new [masked]\n" {
			t.Fatalf("masked %q", got)
		}
	}
	if got := New(strings.Repeat("7", MinLiteral-1)).String("pin 7777777"); got != "pin 7777777" {
		t.Fatalf("a short literal masked: %q", got)
	}
}
