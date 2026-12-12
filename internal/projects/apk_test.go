package projects

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAPKUploadPreservesArchiveAndMetadata(t *testing.T) {
	b, err := os.ReadFile("testdata/android.apk")
	if err != nil {
		t.Fatal(err)
	}
	s := &Store{Root: t.TempDir(), Limits: DefaultLimits}
	u, err := s.Start("local", "local", "Demo App.APK", int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append("local", u.ID, 0, bytes.NewReader(b)); err != nil {
		t.Fatal(err)
	}
	// Older versions could store the bytes but flagged the extension as unsupported.
	if _, err := s.update("local", u.ID, u.Created, func(u *Upload) {
		u.Info = &Info{Error: u.Name + ": send a .zip, .ipa, .tar or .tar.gz"}
	}); err != nil {
		t.Fatal(err)
	}
	library, err := s.List("local")
	if err != nil || len(library) != 1 || library[0].Info == nil || library[0].Info.Platform != "android" {
		t.Fatalf("old APK library metadata was not refreshed: %+v, %v", library, err)
	}

	inspected, err := s.Inspect("local", u.ID)
	if err != nil || inspected.Info == nil || *inspected.Info != (Info{
		Kind: "app", Platform: "android", BundleID: "com.example.graftdeck", Title: "Graftdeck Test", Version: "1.2",
	}) {
		t.Fatalf("inspect = %+v, %v", inspected.Info, err)
	}
	dir, app, err := s.Resolve(context.Background(), "", "local", Source{Upload: u.ID}, nil)
	if err != nil || app.App != "Demo App.APK" || app.Dir != dir {
		t.Fatalf("resolve = %+v, %v", app, err)
	}
	got, err := os.ReadFile(filepath.Join(dir, app.App))
	if err != nil || !bytes.Equal(got, b) {
		t.Fatalf("APK changed while unpacking: %v", err)
	}
}

func TestAPKManifestRejectsMalformedInput(t *testing.T) {
	b, err := os.ReadFile("testdata/android-utf16.xmlbin")
	if err != nil {
		t.Fatal(err)
	}
	if info, err := ParseAPKManifest(b); err != nil || info.BundleID != "com.example.graftdeck" || info.Title != "Graftdeck Test" || info.Version != "1.2" {
		t.Fatalf("UTF-16 info = %+v, %v", info, err)
	}
	for n := range len(b) {
		if _, err := ParseAPKManifest(b[:n]); err == nil {
			t.Fatalf("accepted truncated manifest with %d bytes", n)
		}
	}
	for name, off := range map[string]int{"XML type": 0, "pool header": 10, "pool count": 16, "pool offset": 36, "unmatched end element": len(b) - 4} {
		t.Run(name, func(t *testing.T) {
			bad := bytes.Clone(b)
			bad[off] = 0xfe
			if _, err := ParseAPKManifest(bad); err == nil {
				t.Fatal("accepted damaged manifest")
			}
		})
	}

}

func TestAPKZIPManifestLimits(t *testing.T) {
	for _, tc := range []struct {
		name  string
		count int
		limit int64
		want  string
	}{
		{"missing", 0, 4096, "no regular"},
		{"duplicate", 2, 4096, "multiple"},
		{"oversized", 1, 7, "inspection limit"},
		{"invalid", 1, 4096, "malformed binary"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "broken.apk")
			f, err := os.Create(p)
			if err != nil {
				t.Fatal(err)
			}
			w := zip.NewWriter(f)
			for range tc.count {
				m, err := w.Create(androidManifest)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := io.WriteString(m, "not binary XML"); err != nil {
					t.Fatal(err)
				}
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			f.Close()
			_, err = ProjectAppInfo(filepath.Dir(p), filepath.Base(p), tc.limit)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q, got %v", tc.want, err)
			}
		})
	}
}

func TestRecognizeGradleWrapper(t *testing.T) {
	d := t.TempDir()
	if err := os.WriteFile(filepath.Join(d, "gradlew"), []byte("#!/bin/sh"), 0o700); err != nil {
		t.Fatal(err)
	}
	p, err := Recognize(d)
	if err != nil || p.Kind != "project" || p.Platform != "android" || p.Dir != d {
		t.Fatalf("recognize = %+v, %v", p, err)
	}
}
