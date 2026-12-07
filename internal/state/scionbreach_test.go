package state

import (
	"os"
	"testing"
	"time"
)

func TestScionConfigBreach(t *testing.T) {
	st := ForConfig(t.TempDir())
	if _, found, err := st.LoadScionConfigBreach(); found || err != nil {
		t.Fatalf("empty state: found=%v err=%v", found, err)
	}
	in := ScionConfigBreach{Worker: "w1", Mounts: []string{"/workspace"}, At: time.Date(2026, 12, 7, 1, 2, 3, 0, time.UTC)}
	if err := st.SaveScionConfigBreach(in); err != nil {
		t.Fatal(err)
	}
	got, found, err := st.LoadScionConfigBreach()
	if err != nil || !found || got.Worker != in.Worker || !got.At.Equal(in.At) || len(got.Mounts) != 1 {
		t.Fatalf("load: %+v found=%v err=%v", got, found, err)
	}
	if fi, err := os.Stat(st.ScionConfigBreachFile()); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode: %v %v", fi.Mode().Perm(), err)
	}
	// A record that cannot be parsed, or is not a file, still counts as set.
	if err := os.WriteFile(st.ScionConfigBreachFile(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, found, err := st.LoadScionConfigBreach(); !found || err == nil {
		t.Fatalf("garbled: found=%v err=%v", found, err)
	}
	if err := os.Remove(st.ScionConfigBreachFile()); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(st.ScionConfigBreachFile(), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := st.LoadScionConfigBreach(); !found {
		t.Fatal("a directory at the record's path must count as set")
	}
	if err := os.Remove(st.ScionConfigBreachFile()); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveScionConfigBreach(in); err != nil {
		t.Fatal(err)
	}
	if err := st.RemoveScionConfigBreach(); err != nil {
		t.Fatal(err)
	}
	if err := st.RemoveScionConfigBreach(); err != nil {
		t.Fatalf("removing an absent record: %v", err)
	}
	if _, found, _ := st.LoadScionConfigBreach(); found {
		t.Fatal("cleared record still set")
	}
}
