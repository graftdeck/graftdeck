package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBackupRoundTripLeavesOutDownloads(t *testing.T) {
	home := t.TempDir()
	write := func(p, s string) {
		os.MkdirAll(filepath.Dir(filepath.Join(home, p)), 0o700)
		os.WriteFile(filepath.Join(home, p), []byte(s), 0o600)
	}
	write("identity.json", `{"version":1}`)
	write("panel.token", "secret-setup-key")
	write("graftdeck.json", "{}")
	write("sessions/s1/session.json", "{}")
	write("sessions/s1/recordings/r.mp4", "video")
	write("xcodes/Xcode_27.2.xip", "big")
	write("uploads/o1/up_1/file", "big")
	write("identity.json.lock", "")
	var buf bytes.Buffer
	n, err := writeBackup(&buf, home, true)
	if err != nil || n != 4 {
		t.Fatalf("backup: %d files, %v", n, err)
	}
	dst := t.TempDir()
	m, err := readBackup(bytes.NewReader(buf.Bytes()), dst)
	if err != nil || m != 4 {
		t.Fatalf("restore: %d %v", m, err)
	}
	for p, want := range map[string]bool{"identity.json": true, "panel.token": true, "sessions/s1/session.json": true,
		"sessions/s1/recordings/r.mp4": false, "xcodes/Xcode_27.2.xip": false, "uploads/o1/up_1/file": false} {
		_, err := os.Stat(filepath.Join(dst, p))
		if (err == nil) != want {
			t.Errorf("%s restored=%v, want %v", p, err == nil, want)
		}
	}
	if fi, _ := os.Stat(filepath.Join(dst, "panel.token")); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
	if _, err := readBackup(strings.NewReader("not a backup"), dst); err == nil {
		t.Fatal("garbage restored")
	}
}
