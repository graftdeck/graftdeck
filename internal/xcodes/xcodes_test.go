package xcodes

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestVersionFromName(t *testing.T) {
	cases := map[string]string{
		"Xcode_27.2.xip":        "27.2",
		"Xcode_27.2.1.xip":      "27.2.1",
		"Xcode_27.3_beta_2.xip": "27.3",
		"xcode-27.xip":          "27",
	}
	for in, want := range cases {
		got, ok := VersionFromName(in)
		if !ok || got != want {
			t.Errorf("%s: got %q,%v want %q", in, got, ok, want)
		}
	}
	for _, bad := range []string{"Xcode.app", "Xcode_27.2.zip", "notes.txt"} {
		if _, ok := VersionFromName(bad); ok {
			t.Errorf("%s: should not match", bad)
		}
	}
}

func TestCompareVersions(t *testing.T) {
	if compareVersions("27.10", "27.2") <= 0 || compareVersions("27.2", "27.2.0") != 0 || compareVersions("26.6", "27") >= 0 {
		t.Fatal("version ordering wrong")
	}
}

func TestScanStatusAndPick(t *testing.T) {
	dir, cache := t.TempDir(), t.TempDir()
	for _, f := range []string{"Xcode_27.2.xip", "Xcode_27.3.xip", "readme.txt"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	if err := WritePrepared(cache, &Prepared{Version: "27.2", SDKReady: true, RuntimeReady: true, Finished: &now}); err != nil {
		t.Fatal(err)
	}
	if err := WritePrepared(cache, &Prepared{Version: "27.3", RuntimeReady: true, Finished: &now}); err != nil {
		t.Fatal(err)
	}
	list, err := Scan(dir, cache)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].Version != "27.3" || list[0].Status != Partial || list[1].Status != Ready {
		t.Fatalf("unexpected scan: %+v", list)
	}
	x, err := Pick(list, "")
	if err != nil || x.Version != "27.2" {
		t.Fatalf("default pick should be newest ready (27.2), got %v %v", x.Version, err)
	}
	if _, err := Pick(list, "26.6"); err == nil {
		t.Fatal("missing version must error")
	}
}
