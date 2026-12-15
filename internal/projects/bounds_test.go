package projects

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func archive(t *testing.T, kind string, entries []entry) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), "in."+kind)
	var b bytes.Buffer
	if kind == "zip" {
		b.Write(zipOf(t, entries))
	} else {
		w := tar.NewWriter(&b)
		for _, e := range entries {
			h := &tar.Header{Name: e.name, Typeflag: tar.TypeReg, Size: int64(len(e.body))}
			if e.dir {
				h.Typeflag = tar.TypeDir
			}
			if e.link != "" {
				h.Typeflag = tar.TypeSymlink
				h.Linkname = e.link
			}
			if err := w.WriteHeader(h); err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(w, e.body); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(name, b.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	return name
}

func TestArchiveLinkChain(t *testing.T) {
	for _, kind := range []string{"zip", "tar"} {
		for _, write := range []bool{false, true} {
			parent := t.TempDir()
			entries := []entry{{name: "deep/back", link: ".."}, {name: "deep/back/pass", link: ".."}}
			if write {
				entries = append(entries, entry{name: "pass/file", body: "bad"})
			}
			file := archive(t, kind, entries)
			if err := extract(file, file, filepath.Join(parent, "src"), DefaultLimits); err == nil {
				t.Errorf("%s accepted escaping link", kind)
			}
			if _, err := os.Stat(filepath.Join(parent, "file")); !os.IsNotExist(err) {
				t.Errorf("%s wrote outside", kind)
			}
		}
	}
}

func TestArchiveBudget(t *testing.T) {
	for _, kind := range []string{"zip", "tar"} {
		for _, entries := range [][]entry{
			{{name: "a", dir: true}, {name: "b", link: "a"}},
			{{name: "__MACOSX/file", body: strings.Repeat("x", 4096)}},
		} {
			file := archive(t, kind, entries)
			if err := extract(file, file, t.TempDir(), Limits{MaxFiles: 1, MaxUnpacked: 3072}); err == nil {
				t.Errorf("%s ignored limit", kind)
			}
		}
	}
}

func TestBinaryLengths(t *testing.T) {
	for _, kind := range []byte{0x5f, 0x6f, 0xdf} {
		t.Run(string(rune(kind)), func(t *testing.T) {
			b := append([]byte("bplist00"), 0xd1, 1, 1, kind, 0x13)
			if kind == 0xdf {
				b[8], b[9], b[10] = kind, 0x13, 0xff
			}
			b = append(b, bytes.Repeat([]byte{0xff}, 8)...)
			table := len(b)
			b = append(b, 8, 11)
			b = append(b, make([]byte, 32)...)
			tr := b[len(b)-32:]
			tr[6], tr[7] = 1, 1
			binary.BigEndian.PutUint64(tr[8:], 2)
			binary.BigEndian.PutUint64(tr[24:], uint64(table))
			if _, err := binaryPlistString(b, "foo"); err == nil {
				t.Fatal("accepted oversized length")
			}
		})
	}
}

func TestInspectionStaysInside(t *testing.T) {
	out := t.TempDir()
	os.Mkdir(filepath.Join(out, "X.app"), 0700)
	plist := filepath.Join(out, "X.app", "Info.plist")
	os.WriteFile(plist, readFixture(t, "Info.xml.plist"), 0600)
	for _, n := range []string{"Payload", "X.app/Info.plist", "Package.swift", "project.yml"} {
		dir := t.TempDir()
		dst := filepath.Join(dir, n)
		os.MkdirAll(filepath.Dir(dst), 0700)
		target := out
		switch n {
		case "Payload":
		case "X.app/Info.plist":
			target = plist
		default:
			target = filepath.Join(out, n)
			os.WriteFile(target, []byte("Package(name: \"Outside\")\nname: Outside"), 0600)
		}
		if err := os.Symlink(target, dst); err != nil {
			t.Fatal(err)
		}
		if x, err := Recognize(dir); err == nil && (x.Kind == "app" || x.Scheme == "Outside") {
			t.Errorf("read external %s", n)
		}
	}
}

func TestIndependentChunks(t *testing.T) {
	s := &Store{Root: t.TempDir()}
	a, _ := s.Start("o", "u", "a", 2)
	b, _ := s.Start("o", "u", "b", 1)
	r, w := io.Pipe()
	defer w.Close()
	done := make(chan error, 1)
	go func() { _, err := s.Append("o", a.ID, 0, r); done <- err }()
	if _, err := w.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	same := make(chan error, 1)
	// Xcode upload requests open the same store separately.
	otherRequest := &Store{Root: s.Root}
	go func() { _, err := otherRequest.Append("o", a.ID, 1, strings.NewReader("y")); same <- err }()
	other := make(chan error, 1)
	go func() { _, err := s.Append("o", b.ID, 0, strings.NewReader("b")); other <- err }()
	select {
	case err := <-other:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(time.Second):
		t.Error("unrelated upload blocked")
	}
	select {
	case <-same:
		t.Fatal("same upload had two writers")
	case <-time.After(20 * time.Millisecond):
	}
	w.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := <-same; err != nil {
		t.Fatal(err)
	}
	if u, err := s.Get("o", a.ID); err != nil || !u.Done || u.Received != 2 {
		t.Fatal("upload did not finish", u, err)
	}
}

func fakeGit(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(`#!/bin/sh
if [ "$1" = version ]; then
 echo "git version ${FAKE_GIT_VERSION:-2.43.0}"
 exit
fi
if [ -n "$GIT_TEST_ARGS" ]; then
 printf '%s\n' "$@" >> "$GIT_TEST_ARGS"
 env | cut -d= -f1 | sort > "$GIT_TEST_ARGS.env"
fi
while [ "$1" = -c ]; do shift 2; done
if [ "$1" = clone ]; then
 while [ "$1" != -- ]; do shift; done
 shift
 repo=$1
 d=$2
 if [ -n "$GIT_TEST_FAIL" ]; then echo "failed $repo" >&2; exit 1; fi
 mkdir -p "$d/.git"
 echo "$repo" > "$d/.git/config"
 if [ -z "$BAD" ]; then echo "name: Demo" > "$d/project.yml"; fi
else
 [ "$3 $4 $5" = "remote set-url origin" ] || exit 1
 echo "$6" > "$2/.git/config"
fi
`), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestRedactedOrigin(t *testing.T) {
	fakeGit(t)
	dst := t.TempDir()
	repo := "https://user:secret@8.8.8.8/app.git"
	if err := Clone(t.Context(), repo, "", dst); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dst, "app/.git/config"))
	if err != nil || strings.TrimSpace(string(b)) != Redact(repo) {
		t.Fatal("origin not redacted", err)
	}
}

func TestBadCheckoutRemoved(t *testing.T) {
	fakeGit(t)
	t.Setenv("BAD", "1")
	root := t.TempDir()
	s := &Store{Limits: DefaultLimits}
	if _, _, err := s.Resolve(context.Background(), root, "o", Source{Git: "https://8.8.8.8/app"}, nil); err == nil || !strings.Contains(err.Error(), "no app or project") {
		t.Fatal("empty checkout accepted")
	}
	if ents, _ := os.ReadDir(filepath.Join(root, "o")); len(ents) != 0 {
		t.Fatal("checkout left behind")
	}
}

func TestInspectionReadLimit(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "project.yml"), []byte("name: Outside"), 0600)
	if x, err := recognize(dir, 5); err == nil && x.Scheme == "Outside" {
		t.Fatal("read past the limit")
	}
	app := filepath.Join(dir, "Test.app")
	os.Mkdir(app, 0700)
	os.WriteFile(filepath.Join(app, "Info.plist"), readFixture(t, "Info.xml.plist"), 0600)
	if _, err := recognize(dir, 16); err == nil {
		t.Fatal("large plist accepted")
	}
}

func TestCheckoutLimits(t *testing.T) {
	fakeGit(t)
	root := t.TempDir()
	s := &Store{Limits: Limits{CheckoutBytes: 2, MaxClones: 1}}
	src := Source{Git: "https://8.8.8.8/project"}
	if _, _, err := s.Resolve(t.Context(), root, "o", src, nil); err == nil || !strings.Contains(err.Error(), "size limit") {
		t.Fatalf("large clone %v", err)
	}
	if ents, _ := os.ReadDir(filepath.Join(root, "o")); len(ents) != 0 {
		t.Fatal("large checkout kept")
	}
	s.clones <- struct{}{}
	if _, _, err := s.Resolve(t.Context(), root, "o", src, nil); err == nil || !strings.Contains(err.Error(), "concurrent clone") {
		t.Fatalf("capacity ignored: %v", err)
	}
}

func TestDanglingInternalArchiveLinks(t *testing.T) {
	for _, kind := range []string{"zip", "tar"} {
		file := archive(t, kind, []entry{{name: "src/X.xcodeproj/project.pbxproj", body: "x"}, {name: "src/Pods/generated", link: "../.build/next"}})
		dst := t.TempDir()
		if err := extract(file, file, dst, DefaultLimits); err != nil {
			t.Fatal(kind, err)
		}
		if got, err := os.Readlink(filepath.Join(dst, "src/Pods/generated")); err != nil || got != "../.build/next" {
			t.Fatal(got, err)
		}
		file = archive(t, kind, []entry{{name: "a", link: "b"}, {name: "b", link: "a"}})
		if err := extract(file, file, t.TempDir(), DefaultLimits); err == nil {
			t.Fatal("cycle accepted")
		}
	}
}

func TestCanceledChunkWaiter(t *testing.T) {
	s := &Store{Root: t.TempDir()}
	u, err := s.Start("o", "u", "app", 1)
	if err != nil {
		t.Fatal(err)
	}
	unlock, _ := s.lock(t.Context(), u.ID)
	defer unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := s.AppendContext(ctx, "o", u.ID, 0, strings.NewReader("x")); done <- err }()
	select {
	case err := <-done:
		if err != context.DeadlineExceeded {
			t.Fatalf("canceled retry: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("retry still queued")
	}
}

func TestCloneWaitsBeforeReservation(t *testing.T) {
	fakeGit(t)
	root := t.TempDir()
	s := &Store{Limits: Limits{MaxClones: 1}}
	s.cloneOnce.Do(func() { s.clones = make(chan struct{}, 1) })
	s.clones <- struct{}{}
	called := make(chan struct{}, 1)
	resolve := func(ctx context.Context, repo string) error {
		_, _, err := s.ResolveForSession(ctx, root, "o", Source{Git: repo}, nil, func() error { called <- struct{}{}; return nil })
		return err
	}
	if err := resolve(t.Context(), "file:///wrong"); err == nil {
		t.Fatal("accepted invalid repository")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
	defer cancel()
	if err := resolve(ctx, "https://8.8.8.8/app"); err != context.DeadlineExceeded || len(called) != 0 {
		t.Fatal("reserved for invalid or canceled clone", err)
	}
	done := make(chan error, 1)
	go func() { done <- resolve(t.Context(), "https://8.8.8.8/app") }()
	select {
	case err := <-done:
		t.Fatal("did not wait", err)
	case <-called:
		t.Fatal("reserved while queued")
	case <-time.After(25 * time.Millisecond):
	}
	<-s.clones
	if err := <-done; err != nil || len(called) != 1 {
		t.Fatal("clone never admitted", err)
	}
}
