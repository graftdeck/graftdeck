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
	"time"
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

func appDir(t *testing.T, fixture string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "Hello.app")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "Info.plist"), readFixture(t, fixture), 0o644)
	return dir
}

// A build for a real iPhone and a build for the simulator are told apart by the app's own Info.plist.
func TestAppInfoTitleAndPlatform(t *testing.T) {
	for fixture, want := range map[string]AppInfo{
		"Info.device.bin.plist":    {BundleID: "dev.graftdeck.hello", Title: "Hello Device", Platform: "device"},
		"Info.sim.xml.plist":       {BundleID: "dev.graftdeck.hello", Title: "Hello", Platform: "simulator"},
		"Info.platforms.bin.plist": {BundleID: "dev.graftdeck.hello", Title: "Hello", Platform: "simulator"}, // only the list of platforms; the name is the .app's
		"Info.xml.plist":           {BundleID: "dev.graftdeck.hello", Title: "Héllo wörld ✓", Platform: ""},
	} {
		got, err := ReadAppInfo(appDir(t, fixture))
		if err != nil || got != want {
			t.Errorf("%s: %+v %v, want %+v", fixture, got, err, want)
		}
	}
}

// send puts b into the store as one finished upload of org o1.
func send(t *testing.T, s *Store, owner, name string, b []byte) Upload {
	t.Helper()
	u, err := s.Start("o1", owner, name, int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	if u, err = s.Append("o1", u.ID, 0, bytes.NewReader(b)); err != nil || !u.Done {
		t.Fatalf("%+v %v", u, err)
	}
	return u
}

// The library lists what an organization uploaded and remembers what each upload holds: it is unpacked once.
func TestLibraryRemembersWhatAnUploadHolds(t *testing.T) {
	s := &Store{Root: t.TempDir(), Limits: DefaultLimits}
	ipa := send(t, s, "user:1", "Hello.ipa", zipOf(t, []entry{{name: "Payload/Hello.app/Info.plist", body: string(readFixture(t, "Info.device.bin.plist"))}}))
	proj := send(t, s, "user:2", "Weather.zip", zipOf(t, []entry{{name: "Weather.xcodeproj/project.pbxproj", body: "x"}}))
	bad := send(t, s, "user:1", "notes.zip", zipOf(t, []entry{{name: "notes.txt", body: "hi"}}))
	half, _ := s.Start("o1", "user:1", "half.zip", 100) // not finished: not in the library
	l, err := s.List("o1")
	if err != nil || len(l) != 3 {
		t.Fatalf("list: %+v %v", l, err)
	}
	by := map[string]Upload{}
	for _, u := range l {
		by[u.ID] = u
	}
	if _, ok := by[half.ID]; ok {
		t.Fatal("an unfinished upload is listed")
	}
	if i := by[ipa.ID].Info; i == nil || *i != (Info{Kind: "app", Title: "Hello Device", Platform: "device", BundleID: "dev.graftdeck.hello"}) {
		t.Fatalf("ipa: %+v", by[ipa.ID].Info)
	}
	if i := by[proj.ID].Info; i == nil || i.Kind != "project" || i.Title != "Weather" || i.Platform != "ios" {
		t.Fatalf("project: %+v", by[proj.ID].Info)
	}
	if i := by[bad.ID].Info; i == nil || !strings.Contains(i.Error, "no app or project") {
		t.Fatalf("unrecognized: %+v", by[bad.ID].Info)
	}
	// remembered: with the file and the unpacked folder gone, the list still knows (it does not unpack again)
	d, _ := s.Dir("o1", ipa.ID)
	os.RemoveAll(filepath.Join(d, "src"))
	os.WriteFile(filepath.Join(d, "file"), []byte("not a zip any more"), 0o600)
	l, _ = s.List("o1")
	for _, u := range l {
		if u.ID == ipa.ID && (u.Info == nil || u.Info.Platform != "device") {
			t.Fatalf("not remembered: %+v", u.Info)
		}
	}
	if l, err := s.List("o2"); err != nil || len(l) != 0 {
		t.Fatalf("another organization: %+v %v", l, err)
	}
	if _, err := s.List("../o1"); err == nil {
		t.Fatal("a path as an organization")
	}
	// deleting removes it with what was unpacked
	if err := s.Delete("o1", proj.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete("o2", ipa.ID); err == nil {
		t.Fatal("another organization deleted it")
	}
	if l, _ := s.List("o1"); len(l) != 2 {
		t.Fatalf("after delete: %d", len(l))
	}
}

func TestDeduplicationLeavesExistingLibraryEntries(t *testing.T) {
	root := t.TempDir()
	legacy := &Store{Root: root, Limits: DefaultLimits, KeepDuplicates: true}
	data := zipOf(t, []entry{{name: "project.yml", body: "name: Weather"}})
	first := send(t, legacy, "user:1", "Weather.zip", data)
	second := send(t, legacy, "user:2", "Weather again.zip", data)
	first.Info = &Info{Kind: "project", Title: "Weather"}
	if err := legacy.save(filepath.Join(root, first.Org, first.ID), first); err != nil {
		t.Fatal(err)
	}
	s := &Store{Root: root, Limits: DefaultLimits}
	got := send(t, s, "user:3", "Renamed.zip", data)
	if got.ID != first.ID && got.ID != second.ID {
		t.Fatalf("legacy bytes were not reused: %s", got.ID)
	}
	apps, err := s.List(first.Org)
	if err != nil || len(apps) != 2 {
		t.Fatalf("pre-existing duplicates should still be present: %+v, %v", apps, err)
	}
	for _, app := range apps {
		if app.Info == nil || app.Info.Platform != "ios" {
			t.Fatalf("iOS platform was not recognized from project.yml: %+v", app.Info)
		}
	}
}

func TestSimultaneousUploadsShareOneLibraryEntry(t *testing.T) {
	s := &Store{Root: t.TempDir(), Limits: DefaultLimits}
	data := zipOf(t, []entry{{name: "Package.swift", body: `let package = Package(name: "Weather")`}})
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	type result struct {
		upload Upload
		err    error
	}
	out := make(chan result, 2)
	start := make(chan struct{})
	for range 2 {
		u, err := s.Start("org", "user:1", "Weather.zip", int64(len(data)))
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			select {
			case <-start:
			case <-ctx.Done():
			}
			done, err := s.AppendContext(ctx, u.Org, u.ID, 0, bytes.NewReader(data))
			out <- result{done, err}
		}()
	}
	close(start)
	var used string
	for range 2 {
		select {
		case r := <-out:
			if r.err != nil || !r.upload.Done || used != "" && r.upload.ID != used {
				t.Fatalf("concurrent completion: %+v, %v, want ID %q", r.upload, r.err, used)
			}
			used = r.upload.ID
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if list, err := s.List("org"); err != nil || len(list) != 1 || list[0].ID != used || list[0].Info.Platform != "ios" {
		t.Fatalf("concurrent library: %+v, %v", list, err)
	}
}

// Every member of the organization may run an upload, as often as they like; running it counts as use.
func TestAnUploadRunsForEveryMemberAndStaysInUse(t *testing.T) {
	s := &Store{Root: t.TempDir(), Limits: DefaultLimits}
	u := send(t, s, "user:1", "Hello.ipa", zipOf(t, []entry{{name: "Payload/Hello.app/Info.plist", body: string(readFixture(t, "Info.sim.xml.plist"))}}))
	d, _ := s.Dir("o1", u.ID)
	old := time.Now().Add(-40 * 24 * time.Hour)
	os.Chtimes(d, old, old)
	if got, _ := s.Get("o1", u.ID); time.Since(got.Active) < 39*24*time.Hour || got.LastUsed != nil {
		t.Fatalf("before use: %+v", got)
	}
	// listing it (which remembers what it holds) is not a use: an old upload stays old
	if l, _ := s.List("o1"); len(l) != 1 || l[0].Info == nil || time.Since(l[0].Active) < 39*24*time.Hour {
		t.Fatalf("listed: %+v", l)
	}
	var first string
	for i := 0; i < 2; i++ { // a second session from the same upload finds it unpacked
		dir, x, err := s.Resolve(context.Background(), "", "o1", Source{Upload: u.ID}, nil)
		if err != nil || x == nil || x.Kind != "app" || x.Platform != "simulator" || x.App != "Payload/Hello.app" {
			t.Fatalf("run %d: %q %+v %v", i, dir, x, err)
		}
		if i == 0 {
			first = dir
		} else if dir != first {
			t.Fatalf("unpacked twice: %q then %q", first, dir)
		}
	}
	got, _ := s.Get("o1", u.ID)
	if got.LastUsed == nil || time.Since(*got.LastUsed) > time.Minute || time.Since(got.Active) > time.Minute {
		t.Fatalf("use not recorded: %+v", got)
	}
	if s.Prune(30*24*time.Hour) != 0 { // 40 days old, used just now
		t.Fatal("an upload in use was pruned")
	}
	if _, _, err := s.Resolve(context.Background(), "", "o2", Source{Upload: u.ID}, nil); err == nil {
		t.Fatal("another organization ran it")
	}
	// an upload that holds nothing usable says so every time
	bad := send(t, s, "user:1", "notes.zip", zipOf(t, []entry{{name: "notes.txt", body: "hi"}}))
	if _, _, err := s.Resolve(context.Background(), "", "o1", Source{Upload: bad.ID}, nil); err == nil || !strings.Contains(err.Error(), "no app or project") {
		t.Fatalf("unrecognized: %v", err)
	}
}

func TestDeduplicationKeepsExtractionFormat(t *testing.T) {
	s := &Store{Root: t.TempDir(), Limits: DefaultLimits}
	data := zipOf(t, []entry{{name: "Package.swift", body: `let package = Package(name: "Weather")`}})
	wrong := send(t, s, "user:1", "Weather.tar", data)
	proper := send(t, s, "user:2", "Weather.zip", data)
	if proper.ID == wrong.ID {
		t.Fatal("uploads with different extraction formats shared an entry")
	}
	if x, err := s.Unpack(proper.Org, proper.ID); err != nil || x.Platform != "ios" {
		t.Fatalf("zip extraction = %+v, %v", x, err)
	}
	if duplicate := send(t, s, "user:3", "Renamed.IPA", data); duplicate.ID != proper.ID {
		t.Fatal("equivalent zip extraction formats did not share an entry")
	}
}

// An upload belongs to an organization; a fresh installation has none until its first account, and the error says so
// instead of naming an upload id that never existed.
func TestUploadNeedsAnOrganization(t *testing.T) {
	s := &Store{Root: t.TempDir(), Limits: DefaultLimits}
	if _, err := s.Start("", "local:setup-key", "Hello.apk", 10); !errors.Is(err, ErrNoOrg) || !strings.Contains(err.Error(), "first account") {
		t.Fatalf("no organization: %v", err)
	}
	if entries, _ := os.ReadDir(s.Root); len(entries) != 0 {
		t.Fatalf("left %d entries for an upload it refused", len(entries))
	}
	if u, err := s.Start("o1", "local:setup-key", "Hello.apk", 10); err != nil || u.ID == "" {
		t.Fatalf("with an organization: %+v %v", u, err)
	}
}
