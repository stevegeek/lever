package identity

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// While the lock is held (as a running broker holds it), rotate, new and
// keep refuse and change nothing; once it is free they work.
func TestLockRefusesVerbs(t *testing.T) {
	dir := newDir(t)
	id, err := createLocked(dir, instA)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(Path(dir))
	held, err := Lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	unlock := held.Unlock
	if _, err := Lock(dir); !errors.Is(err, ErrBusy) {
		t.Fatalf("a second Lock = %v, want ErrBusy", err)
	}
	if _, err := Rotate(dir, instA); !errors.Is(err, ErrBusy) {
		t.Errorf("Rotate under the lock = %v, want ErrBusy", err)
	}
	if _, err := Replace(dir, instA, true); !errors.Is(err, ErrBusy) {
		t.Errorf("Replace under the lock = %v, want ErrBusy", err)
	}
	if _, err := Keep(dir, instB); !errors.Is(err, ErrBusy) {
		t.Errorf("Keep under the lock = %v, want ErrBusy", err)
	}
	if after, _ := os.ReadFile(Path(dir)); string(after) != string(before) {
		t.Fatal("a refused verb changed the identity file")
	}
	if ErrBusy.Error() != "identity: a broker is running: run `lever stop` first" {
		t.Errorf("ErrBusy text %q", ErrBusy)
	}
	unlock()
	rot, err := Rotate(dir, instA)
	if err != nil {
		t.Fatalf("Rotate after unlock: %v", err)
	}
	if rot.ID() != id.ID() {
		t.Fatal("Rotate changed the UUID")
	}
	// Each verb released the lock it took.
	held, err = Lock(dir)
	if err != nil {
		t.Fatalf("Lock after the verbs: %v", err)
	}
	held.Unlock()
}

// Lock makes a missing identity directory 0700, so new can take it before
// there is an identity.
func TestLockMakesDirectory(t *testing.T) {
	dir := newDir(t)
	held, err := Lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	held.Unlock()
	if m := mode(t, dir); m != 0o700 {
		t.Fatalf("directory mode %v, want 0700", m)
	}
}

// Rotate checks the instance id under the lock: an identity made for
// another state directory is ErrOtherInstance and keeps its key.
func TestRotateChecksBinding(t *testing.T) {
	dir := newDir(t)
	id, err := createLocked(dir, instA)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Rotate(dir, instB); !errors.Is(err, ErrOtherInstance) {
		t.Fatalf("Rotate for another instance id = %v, want ErrOtherInstance", err)
	}
	if got, err := Load(dir, instA); err != nil || !got.PublicKey().Equal(id.PublicKey()) {
		t.Fatalf("a refused Rotate changed the key (%v)", err)
	}
	if _, err := Rotate(dir, "xyz"); err == nil {
		t.Fatal("Rotate with an invalid instance id was accepted")
	}
}

// Replace without force keeps an identity that is already this instance's.
func TestReplaceRefusesOwn(t *testing.T) {
	dir := newDir(t)
	id, err := createLocked(dir, instA)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Replace(dir, instA, false); !errors.Is(err, ErrOwn) {
		t.Fatalf("Replace without force = %v, want ErrOwn", err)
	}
	if got, _ := Load(dir, instA); got.ID() != id.ID() {
		t.Fatal("a refused Replace changed the identity")
	}
	// A copy's identity (another instance id) and no identity are replaced.
	if r, err := Replace(dir, instB, false); err != nil || r.ID() == id.ID() {
		t.Fatalf("Replace over another instance's identity: %v", err)
	}
	empty := newDir(t)
	if _, err := Replace(empty, instA, false); err != nil {
		t.Fatalf("Replace where there is none: %v", err)
	}
}

// Lock removes the temporary files of a writer that died.
func TestLockSweepsTempFiles(t *testing.T) {
	dir := newDir(t)
	if _, err := createLocked(dir, instA); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(dir, tmpPrefix+"123456")
	if err := os.WriteFile(stale, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Rotate(dir, instA); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the leftover temporary file is still there (%v)", err)
	}
	if _, err := Load(dir, instA); err != nil {
		t.Fatal(err)
	}
}

func TestLoadOrCreate(t *testing.T) {
	dir := newDir(t)
	held, err := Lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Unlock()
	id, err := LoadOrCreate(held, instA)
	if err != nil {
		t.Fatal(err)
	}
	again, err := LoadOrCreate(held, instA)
	if err != nil || again.ID() != id.ID() || !again.PublicKey().Equal(id.PublicKey()) {
		t.Fatalf("a second LoadOrCreate made another identity (%v)", err)
	}
	// A moved or copied directory is never given a new identity here.
	if _, err := LoadOrCreate(held, instB); !errors.Is(err, ErrOtherInstance) {
		t.Fatalf("LoadOrCreate for another instance id = %v, want ErrOtherInstance", err)
	}
	if got, _ := Load(dir, instA); got.ID() != id.ID() {
		t.Fatal("LoadOrCreate replaced the identity")
	}
}

// Create and LoadOrCreate need the lock's handle: without it, or after it
// is released, they refuse and write nothing.
func TestCreateNeedsTheLock(t *testing.T) {
	dir := newDir(t)
	if _, err := Create(nil, instA); !errors.Is(err, ErrNotHeld) {
		t.Fatalf("Create without the lock = %v, want ErrNotHeld", err)
	}
	if _, err := LoadOrCreate(nil, instA); !errors.Is(err, ErrNotHeld) {
		t.Fatalf("LoadOrCreate without the lock = %v, want ErrNotHeld", err)
	}
	held, err := Lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	held.Unlock()
	held.Unlock() // a second release does nothing
	if _, err := Create(held, instA); !errors.Is(err, ErrNotHeld) {
		t.Fatalf("Create after Unlock = %v, want ErrNotHeld", err)
	}
	if _, err := LoadOrCreate(held, instA); !errors.Is(err, ErrNotHeld) {
		t.Fatalf("LoadOrCreate after Unlock = %v, want ErrNotHeld", err)
	}
	if _, err := os.Lstat(Path(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an identity was written without the lock (%v)", err)
	}
}

// createLocked is Create under the lock, released after.
func createLocked(dir, instanceID string) (*Identity, error) {
	held, err := Lock(dir)
	if err != nil {
		return nil, err
	}
	defer held.Unlock()
	return Create(held, instanceID)
}

func TestErrNoneText(t *testing.T) {
	if ErrNone.Error() != "identity: no identity file" {
		t.Fatalf("ErrNone text %q", ErrNone)
	}
}
