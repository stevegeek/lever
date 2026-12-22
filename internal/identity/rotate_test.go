package identity

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Rotate records the old public key in retired.json (0600), from the key's
// first use to the rotation; the private key is in neither file.
func TestRotateWritesRetired(t *testing.T) {
	dir := newDir(t)
	id, err := createLocked(dir, instA)
	if err != nil {
		t.Fatal(err)
	}
	made := id.keySince
	if made.IsZero() {
		t.Fatal("a new key has no first use")
	}
	before := time.Now()
	rot, err := Rotate(dir, instA)
	if err != nil {
		t.Fatal(err)
	}
	r, err := ReadRetired(dir)
	if err != nil {
		t.Fatal(err)
	}
	k, ok := r.Lookup(id.PublicKey())
	if !ok || len(r.Keys) != 1 || k.Forgotten {
		t.Fatalf("retired %+v", r)
	}
	if !k.Since.Equal(made) || k.Until.Before(before) || k.Until.After(time.Now()) {
		t.Fatalf("span %v to %v, made %v", k.Since, k.Until, made)
	}
	if _, ok := r.Lookup(rot.PublicKey()); ok {
		t.Fatal("the new key is retired")
	}
	fi, err := os.Lstat(filepath.Join(dir, RetiredFile))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("retired.json: %v %v", fi, err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, RetiredFile))
	if strings.Contains(string(b), base64.StdEncoding.EncodeToString(id.Seed())) {
		t.Fatal("retired.json holds the private key")
	}
	// The new key's first use is in its file, and a second rotation retires
	// it from there.
	loaded, err := Load(dir, instA)
	if err != nil || !loaded.keySince.Equal(rot.keySince) || loaded.keySince.Before(k.Until.Truncate(time.Second)) {
		t.Fatalf("loaded first use %v, rotated %v: %v", loaded.keySince, rot.keySince, err)
	}
	if _, err := Rotate(dir, instA); err != nil {
		t.Fatal(err)
	}
	r, _ = ReadRetired(dir)
	if k2, ok := r.Lookup(rot.PublicKey()); !ok || !k2.Since.Equal(rot.keySince) || len(r.Keys) != 2 {
		t.Fatalf("second rotation: %+v", r)
	}
}

// rotate --forget records the old key forgotten.
func TestRotateForget(t *testing.T) {
	dir := newDir(t)
	id, err := createLocked(dir, instA)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RotateForget(dir, instA); err != nil {
		t.Fatal(err)
	}
	r, err := ReadRetired(dir)
	if err != nil {
		t.Fatal(err)
	}
	if k, ok := r.Lookup(id.PublicKey()); !ok || !k.Forgotten {
		t.Fatalf("retired %+v", r)
	}
}

// A rotation that stopped after retired.json was written and before the
// new key was: the next one keeps the entry, and --forget then marks it.
func TestRotateAgainAfterAStop(t *testing.T) {
	dir := newDir(t)
	id, err := createLocked(dir, instA)
	if err != nil {
		t.Fatal(err)
	}
	if err := retire(dir, id, time.Now(), false); err != nil {
		t.Fatal(err)
	}
	if _, err := Rotate(dir, instA); err != nil {
		t.Fatalf("a rotation after a stopped one: %v", err)
	}
	r, _ := ReadRetired(dir)
	if len(r.Keys) != 1 {
		t.Fatalf("retired %+v", r)
	}
	id2, _ := Load(dir, instA)
	if err := retire(dir, id2, time.Now(), false); err != nil {
		t.Fatal(err)
	}
	if _, err := RotateForget(dir, instA); err != nil {
		t.Fatal(err)
	}
	r, _ = ReadRetired(dir)
	if k, ok := r.Lookup(id2.PublicKey()); !ok || !k.Forgotten || len(r.Keys) != 2 {
		t.Fatalf("retired %+v", r)
	}
}

// A file older than key_since loads, and its key is retired from the start
// of time.
func TestRotateKeyWithoutFirstUse(t *testing.T) {
	dir := newDir(t)
	id, err := createLocked(dir, instA)
	if err != nil {
		t.Fatal(err)
	}
	var rec map[string]any
	b, _ := os.ReadFile(Path(dir))
	if err := json.Unmarshal(b, &rec); err != nil || rec["key_since"] == nil {
		t.Fatalf("no key_since in %v: %v", rec, err)
	}
	delete(rec, "key_since")
	b, _ = json.Marshal(rec)
	if err := os.WriteFile(Path(dir), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Rotate(dir, instA); err != nil {
		t.Fatal(err)
	}
	r, _ := ReadRetired(dir)
	if k, ok := r.Lookup(id.PublicKey()); !ok || !k.Since.Equal(unknownKeySince) {
		t.Fatalf("retired %+v", r)
	}
	// A key_since that is not in the signed form makes the file malformed.
	rec["key_since"] = "yesterday"
	b, _ = json.Marshal(rec)
	_ = os.WriteFile(Path(dir), b, 0o600)
	if _, err := Load(dir, instA); err == nil {
		t.Fatal("a bad key_since loaded")
	}
}

// The server key's directory is inside the identity directory, and Drop
// leaves an identity that no longer holds its key.
func TestServerDirAndDrop(t *testing.T) {
	if ServerDir("/s/identity") != "/s/identity/server" {
		t.Fatal(ServerDir("/s/identity"))
	}
	k, err := NewServerKey()
	if err != nil {
		t.Fatal(err)
	}
	k.Drop()
	for _, b := range k.priv {
		if b != 0 {
			t.Fatal("Drop left the key")
		}
	}
}
