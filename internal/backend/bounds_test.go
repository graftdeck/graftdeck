package backend

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSyncSkipsGit(t *testing.T) {
	for _, engine := range []string{"x86sim", "xnulinux"} {
		t.Run(engine, func(t *testing.T) {
			ws := t.TempDir()
			var b Backend
			if engine == "xnulinux" {
				x, _ := fakeLinuxHost(t, `for cmd do :; done; sh -c "$cmd"`)
				x.Workspace = ws
				b = x
			} else {
				b = NewX86Sim(nil, []string{"sh", "-c"}, ws, time.Minute)
			}
			dir := filepath.Join(t.TempDir(), "O'Brien")
			os.MkdirAll(filepath.Join(dir, ".git"), 0700)
			os.WriteFile(filepath.Join(dir, ".git/config"), []byte("private"), 0600)
			os.WriteFile(filepath.Join(dir, "source"), []byte("source"), 0600)
			out, err := b.Sync(t.Context(), "s", dir)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(out, "source")); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(out, ".git")); !os.IsNotExist(err) {
				t.Fatal("copied git metadata")
			}
			switch x := b.(type) {
			case *XNULinux:
				x.SyncGit = true
			case *X86Sim:
				x.SyncGit = true
			}
			out, err = b.Sync(t.Context(), "trusted", dir)
			if err != nil {
				t.Fatal(err)
			}
			if data, err := os.ReadFile(filepath.Join(out, ".git/config")); err != nil || string(data) != "private" {
				t.Fatal("opt-in failed", err)
			}
		})
	}
}

func TestXNUShellWords(t *testing.T) {
	x, dir := fakeLinuxHost(t, `cat >/dev/null`)
	folder := filepath.Join(dir, "-App's")
	os.Mkdir(folder, 0700)
	if _, err := x.Sync(t.Context(), "s", folder); err != nil {
		t.Error(err)
	}
	d := Device{ID: "dev'ice"}
	x.Install(t.Context(), d, "app's")
	x.Build(t.Context(), "s", d, folder, "my's", io.Discard)
	b, _ := os.ReadFile(filepath.Join(dir, "args"))
	for _, word := range []string{shellQuote(d.ID), shellQuote(folder), shellQuote("my's")} {
		if !strings.Contains(string(b), word) {
			t.Errorf("missing %s", word)
		}
	}
}

func TestXNUWholeUDID(t *testing.T) {
	x, dir := fakeLinuxHost(t, "exit 0")
	id := "AAAAAAAA-0000-0000-0000-000000000001"
	if err := x.StartDevice(t.Context(), id+" extra"); err == nil {
		t.Error("accepted partial id")
	}
	if err := x.StartDevice(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "args")); strings.Count(string(b), shellQuote(id)) != 2 {
		t.Error("unquoted boot")
	}
}

func TestBadEngineIDs(t *testing.T) {
	if got := parseRuntimeList("../a      iOS 27.2 Simulator Runtime   8.3 GB  (downloaded)"); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestLinkPathRequired(t *testing.T) {
	var r linkResp
	for _, v := range []string{"@other.test/path", "//other.test/p", "p?q=1", "/\\other.test/p"} {
		b, _ := json.Marshal(map[string]any{"urls": []map[string]string{{"url": v}}})
		json.Unmarshal(b, &r)
		if _, err := linkFrom(r); err == nil {
			t.Errorf("accepted %q", v)
		}
	}
}

func TestHostedFrameExcess(t *testing.T) {
	x, _ := fakeLinuxHost(t, `echo 'frame 1 1'; head -c 8192 /dev/zero`)
	if err := x.HostedFrame(t.Context(), io.Discard, 80); err == nil {
		t.Fatal("accepted excess output")
	}
}

func TestInputQueueCancellation(t *testing.T) {
	x, dir := fakeLinuxHost(t, `echo 'screen 10 10'; touch started; exec sleep 2`)
	ev := []InputEvent{{Type: "click"}}
	done := make(chan error, 1)
	active, stop := context.WithCancel(t.Context())
	defer stop()
	x.InputCleanup = 50 * time.Millisecond
	go func() { done <- x.HostedInput(active, ev) }()
	until := time.Now().Add(time.Second)
	for time.Now().Before(until) {
		if _, err := os.Stat(filepath.Join(dir, "started")); err == nil {
			break
		}
		time.Sleep(time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := x.HostedInput(ctx, ev); err == nil || time.Since(start) > time.Second {
		t.Error("waited for input lock after cancellation")
	}
	stop()
	if err := <-done; err == nil || time.Since(start) > time.Second {
		t.Error("stuck child not stopped")
	}
}

func TestExtrasMissingObject(t *testing.T) {
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	http.DefaultTransport = engineTransport(func(r *http.Request) (*http.Response, error) {
		body := `{"ok":true}`
		if r.URL.Path == "/api/links" {
			body = `[{"id":"l1"},{"id":"../bad"}]`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	for _, out := range []string{"no json", `{"phones":[]} warning`} {
		x := NewX86Sim([]string{"sh", "-c", "echo '" + out + "'"}, nil, "", time.Minute)
		x.Serve = &X86SimServe{URL: "http://engine.test", token: "test"}
		v, err := x.Extras(t.Context())
		links, _ := v["links"].([]any)
		if err != nil || v["errors"] == nil || v["check"] != nil || len(links) != 1 ||
			v["limits"] == nil || v["pools"] == nil || v["state"] == nil {
			t.Fatal("expected partial result with check error", v, err)
		}
	}
}

func TestRelayOrigin(t *testing.T) {
	for _, p := range []string{"@evil.test", "//evil.test", "https://evil.test/", "/%2fhost", "/../out", "/%2e%2e/out", "/p#f", "/\\other", "bad/path"} {
		if u, err := RelayURL("https://relay.test:1234", p); err == nil {
			t.Errorf("bad link %q accepted as %q", p, u)
		}
	}
	if u, err := RelayURL("https://relay.test:1234", "/viewer/?t=a%2Bb&phone=d"); err != nil || u != "https://relay.test:1234/viewer/?t=a%2Bb&phone=d" {
		t.Error(u, err)
	}
}

func TestFrameHeaderLimit(t *testing.T) {
	x, _ := fakeLinuxHost(t, `echo 'frame 100 100'; exec sleep 3`)
	x.MaxFrameBytes = 100
	start := time.Now()
	if err := x.HostedFrame(t.Context(), io.Discard, 80); err == nil || time.Since(start) > time.Second {
		t.Fatal("did not reject dimensions before reading", err)
	}
}

func TestPrefixedRelayAndRootLink(t *testing.T) {
	var r linkResp
	if err := json.Unmarshal([]byte(`{"urls":[{"url":"http://host:7391?t=a%2Bb&phone=d"}]}`), &r); err != nil {
		t.Fatal(err)
	}
	got, err := linkFrom(r)
	if err != nil || got.Path != "/?t=a%2Bb&phone=d" {
		t.Fatal(got, err)
	}
	for _, base := range []string{"https://relay.test/a%20b", "https://relay.test/a%20b/"} {
		u, err := RelayURL(base, "/viewer"+got.Path)
		if err != nil || u != "https://relay.test/a%20b/viewer/?t=a%2Bb&phone=d" {
			t.Error(u, err)
		}
	}
}

func TestCreateWithLoginBanner(t *testing.T) {
	const id = "AAAAAAAA-0000-0000-0000-000000000001"
	for _, tc := range []struct {
		out string
		ok  bool
	}{
		{"welcome\\n " + id + " \\r\\nwarning", true}, {"warning: " + id, false}, {id + "\\nBBBBBBBB-0000-0000-0000-000000000001", false},
	} {
		x, _ := fakeLinuxHost(t, "printf '"+tc.out+"'")
		d, err := x.Create(t.Context(), "s", Target{Device: "phone"})
		if (err == nil) != tc.ok || tc.ok && d.ID != id {
			t.Error(d, err)
		}
	}
}

func TestHostedInputDrainsNormally(t *testing.T) {
	x, _ := fakeLinuxHost(t, "echo 'screen 10 10'; cat >/dev/null; sleep 0.10")
	x.InputCleanup = 10 * time.Millisecond
	if err := x.HostedInput(t.Context(), []InputEvent{{Type: "click"}}); err != nil {
		t.Fatal(err)
	}
}
