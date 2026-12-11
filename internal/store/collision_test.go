package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCreateExclusive(t *testing.T) {
	st, _ := New(t.TempDir())
	const id = "20261211-000000-abcdef"
	if err := st.Create(&Session{ID: id, Owner: "first"}); err != nil {
		t.Fatal(err)
	}
	second := &Session{ID: id, Owner: "second"}
	if err := st.Create(second); err != nil {
		t.Fatal(err)
	}
	got, err := st.Get(id)
	if err != nil || got.Owner != "first" || id == second.ID || !ValidID(second.ID) || len(strings.Split(NewID(), "-")[2]) <= 6 {
		t.Fatal("session collision", second.ID, err)
	}
}

func TestPublishCompleteSessionsOnly(t *testing.T) {
	st, _ := New(t.TempDir())
	for _, name := range []string{".creating-interrupted", "other.files"} {
		if err := os.Mkdir(filepath.Join(st.Root, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Reserve(&Session{ID: "ok", State: Ready}, 1, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.Create(&Session{ID: "bad", Stats: map[string]any{"invalid": make(chan int)}}); err == nil {
		t.Fatal("wanted marshal error")
	}
	if all, err := st.LiveForAdmission(); err != nil || len(all) != 1 || all[0].ID != "ok" {
		t.Fatal(all, err)
	}
	if err := os.WriteFile(filepath.Join(st.Dir("ok"), "session.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LiveForAdmission(); err == nil || !strings.Contains(err.Error(), "ok") {
		t.Fatal("corrupt record ignored", err)
	}
}
