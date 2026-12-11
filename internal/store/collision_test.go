package store

import (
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
