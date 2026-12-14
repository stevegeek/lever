package state

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestReadSecretTrims: a trailing newline (an operator-written file) is not
// part of the secret.
func TestReadSecretTrims(t *testing.T) {
	p := filepath.Join(t.TempDir(), "state", "secret")
	if err := WriteSecret(p, "secret", "  tok\n"); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode: %v %v", fi, err)
	}
	v, err := ReadSecret(p, "secret")
	if err != nil || v != "tok" {
		t.Fatalf("ReadSecret = (%q, %v), want (\"tok\", nil)", v, err)
	}
}

func TestReadRequiredSecretAbsentIsNotExist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing")
	if _, err := ReadRequiredSecret(path, "thing"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ReadRequiredSecret(absent) = %v, want fs.ErrNotExist", err)
	}
	if v, err := ReadSecret(path, "thing"); err != nil || v != "" {
		t.Fatalf("ReadSecret(absent) = %q, %v; want \"\", nil", v, err)
	}
}
