package backend

import (
	"context"
	"encoding/json"
	"io"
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
	go func() { done <- x.HostedInput(t.Context(), ev) }()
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
	if err := <-done; err == nil {
		t.Error("stuck child not stopped")
	}
}

func TestExtrasMissingObject(t *testing.T) {
	x := NewX86Sim([]string{"echo"}, nil, "", time.Minute)
	if _, err := x.Extras(t.Context()); err == nil {
		t.Fatal("expected check error")
	}
}

func TestRelayOrigin(t *testing.T) {
	for _, p := range []string{"@evil.test", "//evil.test", "https://evil.test/", "/%2fhost", "/\\other", "bad/path"} {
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
