package projects

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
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
	for name, off := range map[string]int{
		"string count": 16, "style count": 20, "strings start": 28, "styles start": 32, "string offset": 36,
	} {
		t.Run(name+" overflows signed 32 bits", func(t *testing.T) {
			bad := bytes.Clone(b)
			binary.LittleEndian.PutUint32(bad[off:], math.MaxUint32)
			if _, err := ParseAPKManifest(bad); !errors.Is(err, errBinaryXML) {
				t.Fatalf("expected a malformed manifest error, got %v", err)
			}
		})
	}
}

func TestAPKManifestRepeatedStringReferencesUseBudget(t *testing.T) {
	b, err := os.ReadFile("testdata/android-utf16.xmlbin")
	if err != nil {
		t.Fatal(err)
	}
	le := binary.LittleEndian
	_, poolHeader, poolSize, _ := xmlChunk(b[8:])
	pool := bytes.Clone(b[8 : 8+poolSize])
	const longStringIndex = 7
	le.PutUint32(pool[poolHeader+longStringIndex*4:], uint32(poolSize)-le.Uint32(pool[20:]))
	pool = le.AppendUint16(pool, maxXMLToken)
	pool = append(pool, bytes.Repeat([]byte{'x', 0}, maxXMLToken)...)
	pool = le.AppendUint16(pool, 0)
	le.PutUint32(pool[4:], uint32(len(pool)))

	rootStart := 8 + poolSize
	_, rootHeader, rootSize, _ := xmlChunk(b[rootStart:])
	attr := make([]byte, 20)
	le.PutUint32(attr, noXMLString)
	le.PutUint32(attr[4:], longStringIndex)
	le.PutUint16(attr[12:], 8)
	for _, repeats := range []int{1, 100} {
		root := bytes.Clone(b[rootStart : rootStart+rootSize])
		root = append(root, bytes.Repeat(attr, repeats)...)
		le.PutUint32(root[4:], uint32(len(root)))
		count := root[rootHeader+12:]
		le.PutUint16(count, le.Uint16(count)+uint16(repeats))
		manifest := bytes.Join([][]byte{b[:8], pool, root, b[rootStart+rootSize:]}, nil)
		le.PutUint32(manifest[4:], uint32(len(manifest)))
		info, err := ParseAPKManifest(manifest)
		if repeats == 1 && (err != nil || info.BundleID != "com.example.graftdeck") {
			t.Fatalf("manifest with a few references = %+v, %v", info, err)
		}
		if repeats == 100 && !errors.Is(err, errAPKStringBudget) {
			t.Fatalf("expected a string decoding budget error, got %v", err)
		}
	}
}

func TestAPKZIPDirectoryLimits(t *testing.T) {
	apk, err := os.ReadFile("testdata/android.apk")
	if err != nil {
		t.Fatal(err)
	}
	le := binary.LittleEndian
	endOffset := bytes.LastIndex(apk, []byte{'P', 'K', 5, 6})
	if endOffset < 0 {
		t.Fatal("fixture does not have a ZIP end record")
	}
	end := apk[endOffset:]
	record := make([]byte, 56+20)
	le.PutUint32(record, 0x06064b50)
	le.PutUint64(record[4:], 44)
	le.PutUint32(record[12:], 45|45<<16)
	le.PutUint64(record[24:], uint64(le.Uint16(end[8:])))
	le.PutUint64(record[32:], uint64(le.Uint16(end[10:])))
	le.PutUint64(record[40:], uint64(le.Uint32(end[12:])))
	le.PutUint64(record[48:], uint64(le.Uint32(end[16:])))
	le.PutUint32(record[56:], 0x07064b50)
	le.PutUint64(record[64:], uint64(endOffset))
	le.PutUint32(record[72:], 1)
	unmarkedZIP64 := bytes.Join([][]byte{apk[:endOffset], record, end}, nil)
	zip64 := bytes.Clone(unmarkedZIP64)
	le.PutUint32(zip64[endOffset+len(record)+8:], math.MaxUint32)
	le.PutUint64(zip64[endOffset+len(record)+12:], math.MaxUint64)

	for _, tc := range []struct {
		name string
		data []byte
		edit func([]byte)
		want string
	}{
		{"ordinary ZIP", apk, nil, ""},
		{"ordinary ZIP64", zip64, nil, ""},
		{"ZIP64 with classic fields", unmarkedZIP64, nil, ""},
		{"truncated ZIP end", apk[:len(apk)-1], nil, "not a valid zip"},
		{"truncated ZIP comment", apk, func(b []byte) { le.PutUint16(b[endOffset+20:], 1) }, "not a valid zip"},
		{"missing ZIP64 locator", zip64, func(b []byte) { b[endOffset+56] = 0 }, "not a valid zip"},
		{"impossible ZIP64 locator offset", zip64, func(b []byte) { le.PutUint64(b[endOffset+64:], math.MaxUint64) }, "not a valid zip"},
		{"impossible ZIP64 end size", zip64, func(b []byte) { le.PutUint64(b[endOffset+4:], math.MaxUint64) }, "not a valid zip"},
		{"understated entry count", apk, func(b []byte) { le.PutUint32(b[endOffset+8:], 0) }, "not a valid zip"},
		{"excessive ZIP entry count", apk, func(b []byte) {
			le.PutUint16(b[endOffset+8:], maxAPKEntries+1)
			le.PutUint16(b[endOffset+10:], maxAPKEntries+1)
		}, "inspection limit"},
		{"huge ZIP64 directory size", zip64, func(b []byte) { le.PutUint64(b[endOffset+40:], maxAPKDirectoryBytes+1) }, "inspection limit"},
		{"huge ZIP64 entry count", zip64, func(b []byte) {
			le.PutUint64(b[endOffset+24:], 143_000_000)
			le.PutUint64(b[endOffset+32:], 143_000_000)
		}, "inspection limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := bytes.Clone(tc.data)
			if tc.edit != nil {
				tc.edit(data)
			}
			p := filepath.Join(t.TempDir(), "test.apk")
			if err := os.WriteFile(p, data, 0o600); err != nil {
				t.Fatal(err)
			}
			f, err := os.Open(p)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if tc.name == "huge ZIP64 entry count" {
				var before, after runtime.MemStats
				runtime.ReadMemStats(&before)
				_, err = readAPK(f, 4096)
				runtime.ReadMemStats(&after)
				if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 1<<20 {
					t.Fatalf("rejecting ZIP64 entry count allocated %d bytes", allocated)
				}
			} else {
				var info AppInfo
				info, err = readAPK(f, 4096)
				if tc.want == "" && (err != nil || info.BundleID != "com.example.graftdeck") {
					t.Fatalf("APK = %+v, %v", info, err)
				}
			}
			if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("expected %q, got %v", tc.want, err)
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
