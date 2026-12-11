package projects

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestBundleIDFromXMLAndBinaryPlists(t *testing.T) {
	for _, name := range []string{"Info.xml.plist", "Info.bin.plist"} {
		dir := filepath.Join(t.TempDir(), "Hello.app")
		os.MkdirAll(dir, 0o755)
		os.WriteFile(filepath.Join(dir, "Info.plist"), readFixture(t, name), 0o644)
		id, err := BundleID(dir)
		if err != nil || id != "dev.graftdeck.hello" {
			t.Fatalf("%s: %q %v", name, id, err)
		}
	}
	if _, err := BundleID(t.TempDir()); err == nil {
		t.Fatal("a folder without Info.plist is an app")
	}
	bad := filepath.Join(t.TempDir(), "X.app")
	os.MkdirAll(bad, 0o755)
	os.WriteFile(filepath.Join(bad, "Info.plist"), []byte("bplist00 truncated"), 0o644)
	if _, err := BundleID(bad); err == nil {
		t.Fatal("a broken binary plist was read")
	}
}

type entry struct {
	name, body, link string
	dir              bool
}

func zipOf(t *testing.T, es []entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range es {
		h := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		switch {
		case e.link != "":
			h.SetMode(os.ModeSymlink | 0o777)
			w, _ := zw.CreateHeader(h)
			w.Write([]byte(e.link))
		case e.dir:
			h.Name += "/"
			h.SetMode(os.ModeDir | 0o755)
			zw.CreateHeader(h)
		default:
			h.SetMode(0o644)
			w, _ := zw.CreateHeader(h)
			w.Write([]byte(e.body))
		}
	}
	zw.Close()
	return buf.Bytes()
}

// upload sends b in two chunks (the second after a "broken connection") and unpacks it.
func upload(t *testing.T, s *Store, name string, b []byte) (Unpacked, error) {
	t.Helper()
	u, err := s.Start("o1", "user:1", name, int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	half := len(b) / 2
	if _, err := s.Append("o1", u.ID, 0, bytes.NewReader(b[:half])); err != nil {
		t.Fatal(err)
	}
	// a chunk that does not start where the file ends is refused with the right offset
	var off ErrOffset
	if _, err := s.Append("o1", u.ID, 0, bytes.NewReader(b[half:])); !errors.As(err, &off) || off.Want != int64(half) {
		t.Fatalf("wrong offset: %v", err)
	}
	got, _ := s.Get("o1", u.ID)
	if got.Received != int64(half) || got.Done {
		t.Fatalf("resume point %+v", got)
	}
	if done, err := s.Append("o1", u.ID, int64(half), bytes.NewReader(b[half:])); err != nil || !done.Done {
		t.Fatalf("last chunk: %+v %v", done, err)
	}
	return s.Unpack("o1", u.ID)
}

func TestUploadsUnpackProjectsAndApps(t *testing.T) {
	s := &Store{Root: t.TempDir(), Limits: DefaultLimits}
	info := string(readFixture(t, "Info.bin.plist"))

	// a project folder zipped with its top folder
	p, err := upload(t, s, "MyApp.zip", zipOf(t, []entry{{name: "MyApp", dir: true}, {name: "MyApp/MyApp.xcodeproj/project.pbxproj", body: "x"},
		{name: "MyApp/Sources/App.swift", body: "import SwiftUI"}, {name: "__MACOSX/._junk", body: "x"}}))
	if err != nil || p.Kind != "project" || filepath.Base(p.Dir) != "MyApp" {
		t.Fatalf("project: %+v %v", p, err)
	}
	if _, err := os.Stat(filepath.Join(p.Dir, "Sources", "App.swift")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(p.Dir), "__MACOSX")); err == nil {
		t.Fatal("__MACOSX unpacked")
	}

	// a built .app, zipped, with a framework link inside it
	a, err := upload(t, s, "Hello.app.zip", zipOf(t, []entry{{name: "Hello.app/Info.plist", body: info}, {name: "Hello.app/Hello", body: "bin"},
		{name: "Hello.app/Frameworks/Current", link: "../Hello"}}))
	if err != nil || a.Kind != "app" || a.App != "Hello.app" || a.BundleID != "dev.graftdeck.hello" {
		t.Fatalf("app: %+v %v", a, err)
	}

	// an .ipa: Payload/X.app
	i, err := upload(t, s, "Hello.ipa", zipOf(t, []entry{{name: "Payload/Hello.app/Info.plist", body: info}}))
	if err != nil || i.Kind != "app" || i.App != "Payload/Hello.app" {
		t.Fatalf("ipa: %+v %v", i, err)
	}

	// a tar.gz project
	var tb bytes.Buffer
	gz := gzip.NewWriter(&tb)
	tw := tar.NewWriter(gz)
	body := []byte("// swift-tools-version:6.0")
	tw.WriteHeader(&tar.Header{Name: "Pkg/Package.swift", Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
	tw.Write(body)
	tw.Close()
	gz.Close()
	if g, err := upload(t, s, "pkg.tar.gz", tb.Bytes()); err != nil || g.Kind != "project" {
		t.Fatalf("tar.gz: %+v %v", g, err)
	}

	// nothing recognizable
	if _, err := upload(t, s, "notes.zip", zipOf(t, []entry{{name: "notes.txt", body: "hi"}})); err == nil || !strings.Contains(err.Error(), "no app or project") {
		t.Fatalf("unrecognized: %v", err)
	}
}

func TestUnsafeArchivesAreRefused(t *testing.T) {
	s := &Store{Root: t.TempDir(), Limits: DefaultLimits}
	outside := filepath.Join(filepath.Dir(s.Root), "evil.txt")
	cases := map[string][]entry{
		"zip slip":         {{name: "../evil.txt", body: "x"}},
		"absolute path":    {{name: "/tmp/evil.txt", body: "x"}},
		"link out":         {{name: "App/link", link: "../../../../etc/passwd"}},
		"absolute link":    {{name: "App/link", link: "/etc/passwd"}},
		"nested slip":      {{name: "App/../../evil.txt", body: "x"}},
		"backslash escape": {{name: "..\\evil.txt", body: "x"}},
	}
	for name, es := range cases {
		if _, err := upload(t, s, name+".zip", zipOf(t, es)); err == nil || !strings.Contains(err.Error(), "outside") && !strings.Contains(err.Error(), "unsafe") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := os.Stat(outside); err == nil {
		t.Fatal("a file was written outside the upload")
	}
	// limits
	small := &Store{Root: t.TempDir(), Limits: Limits{MaxUpload: 1 << 20, MaxUnpacked: 100, MaxFiles: 2}}
	if _, err := small.Start("o1", "u", "big.zip", 2<<20); err == nil {
		t.Fatal("an upload over the limit was accepted")
	}
	if _, err := upload(t, small, "many.zip", zipOf(t, []entry{{name: "a", body: "1"}, {name: "b", body: "2"}, {name: "c", body: "3"}})); err == nil || !strings.Contains(err.Error(), "more than 2 files") {
		t.Fatalf("file count: %v", err)
	}
	if _, err := upload(t, small, "huge.zip", zipOf(t, []entry{{name: "a", body: strings.Repeat("x", 500)}})); err == nil || !strings.Contains(err.Error(), "unpacks to more") {
		t.Fatalf("unpacked size: %v", err)
	}
	// ids and organizations are checked: no reading another org's upload, no path tricks
	u, _ := s.Start("o1", "u", "a.zip", 10)
	if _, err := s.Get("o2", u.ID); err == nil {
		t.Fatal("another organization read the upload")
	}
	if _, err := s.Get("o1", "../../x"); err == nil {
		t.Fatal("a path as an id")
	}
	if _, err := s.Append("o1", u.ID, 0, strings.NewReader(strings.Repeat("y", 11))); err == nil {
		t.Fatal("more bytes than announced")
	}
}

func TestCloneRefusesBadInput(t *testing.T) {
	for _, c := range [][2]string{{"http://example.com/x.git", ""}, {"file:///etc", ""}, {"git@github.com:x/y.git", ""}, {"https://example.com/x.git", "--upload-pack=evil"},
		{"https://example.com/x.git", "a b"}} {
		if err := Clone(context.Background(), c[0], c[1], t.TempDir()); err == nil {
			t.Errorf("accepted %v", c)
		}
	}
	if got := Redact("https://user:secret@example.com/x.git"); strings.Contains(got, "secret") {
		t.Fatal(got)
	}
}

func TestSchemeIsTheProjectsNotTheFolders(t *testing.T) {
	s := &Store{Root: t.TempDir(), Limits: DefaultLimits}
	// a zip without a top folder unpacks into src: the scheme comes from the project inside
	p, err := upload(t, s, "flat.zip", zipOf(t, []entry{{name: "Weather.xcodeproj/project.pbxproj", body: "x"}, {name: "Sources/App.swift", body: "x"}}))
	if err != nil || filepath.Base(p.Dir) != "src" || p.Scheme != "Weather" {
		t.Fatalf("flat zip: %+v %v", p, err)
	}
	ws, err := upload(t, s, "ws.zip", zipOf(t, []entry{{name: "App/Shop.xcworkspace/contents.xcworkspacedata", body: "x"}, {name: "App/Shop.xcodeproj/project.pbxproj", body: "x"}}))
	if err != nil || ws.Scheme != "Shop" {
		t.Fatalf("workspace: %+v %v", ws, err)
	}
	pkg, err := upload(t, s, "pkg.zip", zipOf(t, []entry{{name: "Package.swift", body: "// swift-tools-version:6.0\nimport PackageDescription\nlet package = Package(\n  name: \"Notes\",\n  products: [])"}}))
	if err != nil || pkg.Scheme != "Notes" {
		t.Fatalf("package: %+v %v", pkg, err)
	}
	for in, want := range map[string]string{"https://github.com/me/Weather.git": "Weather", "https://example.com/a/b/": "b", "https://x.example/": "repo"} {
		if got := RepoName(in); got != want {
			t.Errorf("RepoName(%q) = %q, want %q", in, got, want)
		}
	}
}
