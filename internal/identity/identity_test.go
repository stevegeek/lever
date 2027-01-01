package identity

import (
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stevegeek/lever/v2/internal/hostledger"
	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/state"
)

const instA = "0123456789abcdef0123456789abcdef"
const instB = "fedcba9876543210fedcba9876543210"

func newDir(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), DirName)
}

func mode(t *testing.T, p string) os.FileMode {
	t.Helper()
	fi, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

func TestCreateLoad(t *testing.T) {
	dir := newDir(t)
	if _, err := Load(dir, instA); !errors.Is(err, ErrNone) {
		t.Fatalf("Load with no directory = %v, want ErrNone", err)
	}
	id, err := createLocked(dir, instA)
	if err != nil {
		t.Fatal(err)
	}
	if !ids.ValidInstance(id.ID()) {
		t.Fatalf("UUID %q", id.ID())
	}
	if m := mode(t, dir); m != 0o700 {
		t.Errorf("directory mode %v, want 0700", m)
	}
	if m := mode(t, Path(dir)); m != 0o600 {
		t.Errorf("key file mode %v, want 0600", m)
	}
	got, err := Load(dir, instA)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID() != id.ID() || !got.PublicKey().Equal(id.PublicKey()) {
		t.Fatal("Load gave another identity")
	}
	if _, err := createLocked(dir, instA); !errors.Is(err, ErrExists) {
		t.Fatalf("second Create = %v, want ErrExists", err)
	}
	if again, _ := Load(dir, instA); again.ID() != id.ID() {
		t.Fatal("a refused Create changed the identity")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		t.Fatalf("the directory holds %d entries, want only the identity file and the lock", len(entries))
	}
}

func TestLoadNoFile(t *testing.T) {
	dir := newDir(t)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir, instA); !errors.Is(err, ErrNone) {
		t.Fatalf("Load = %v, want ErrNone", err)
	}
	if _, err := Rotate(dir, instA); !errors.Is(err, ErrNone) {
		t.Fatalf("Rotate = %v, want ErrNone", err)
	}
	if _, err := Keep(dir, instA); !errors.Is(err, ErrNone) {
		t.Fatalf("Keep = %v, want ErrNone", err)
	}
}

func TestCreateRace(t *testing.T) {
	dir := newDir(t)
	var wg sync.WaitGroup
	var mu sync.Mutex
	won := 0
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := create(dir, instA)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				won++
			case !errors.Is(err, ErrExists):
				t.Errorf("Create: %v", err)
			}
		}()
	}
	wg.Wait()
	if won != 1 {
		t.Fatalf("%d creators won, want 1", won)
	}
}

func TestBadInstanceID(t *testing.T) {
	dir := newDir(t)
	for _, bad := range []string{"", "xyz", strings.ToUpper(instA), instA + "0"} {
		if _, err := createLocked(dir, bad); err == nil {
			t.Errorf("createLocked(%q) accepted", bad)
		}
		if _, err := Load(dir, bad); err == nil {
			t.Errorf("Load(%q) accepted", bad)
		}
	}
}

// A state directory copied to another path gets another instance id, so its
// identity answers ErrOtherInstance until the operator runs keep or new.
func TestCopiedStateDirectory(t *testing.T) {
	root := t.TempDir()
	orig := state.State{Dir: filepath.Join(root, "a", state.DirName)}
	instID, err := orig.EnsureInstanceID()
	if err != nil {
		t.Fatal(err)
	}
	id, err := createLocked(Dir(orig.Dir), instID)
	if err != nil {
		t.Fatal(err)
	}
	cp := state.State{Dir: filepath.Join(root, "b", state.DirName)}
	copyTree(t, orig.Dir, cp.Dir)
	if _, err := cp.ReadInstanceID(); !errors.Is(err, state.ErrNoInstanceID) {
		t.Fatalf("the copy's instance id: %v, want ErrNoInstanceID", err)
	}
	cpID, err := cp.EnsureInstanceID()
	if err != nil {
		t.Fatal(err)
	}
	if cpID == instID {
		t.Fatal("the copy kept the instance id")
	}
	if _, err := Load(Dir(cp.Dir), cpID); !errors.Is(err, ErrOtherInstance) {
		t.Fatalf("Load in the copy = %v, want ErrOtherInstance", err)
	}
	// The original is untouched.
	if got, err := Load(Dir(orig.Dir), instID); err != nil || got.ID() != id.ID() {
		t.Fatalf("the original: %v", err)
	}

	// keep: the same identity, bound to the copy's directory.
	kept, err := Keep(Dir(cp.Dir), cpID)
	if err != nil {
		t.Fatal(err)
	}
	if kept.ID() != id.ID() || !kept.PublicKey().Equal(id.PublicKey()) {
		t.Fatal("Keep changed the identity")
	}
	if _, err := Load(Dir(cp.Dir), cpID); err != nil {
		t.Fatalf("Load after Keep: %v", err)
	}

	// new: another UUID and key.
	fresh, err := Replace(Dir(cp.Dir), cpID, true)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.ID() == id.ID() || fresh.PublicKey().Equal(id.PublicKey()) {
		t.Fatal("Replace kept the UUID or the key")
	}
	if got, err := Load(Dir(cp.Dir), cpID); err != nil || got.ID() != fresh.ID() {
		t.Fatalf("Load after Replace: %v", err)
	}
	if m := mode(t, Path(Dir(cp.Dir))); m != 0o600 {
		t.Errorf("key file mode after Replace %v", m)
	}
}

func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.Walk(src, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		out := filepath.Join(dst, rel)
		if fi.IsDir() {
			return os.MkdirAll(out, fi.Mode().Perm())
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(out, b, fi.Mode().Perm())
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRotate(t *testing.T) {
	dir := newDir(t)
	id, err := createLocked(dir, instA)
	if err != nil {
		t.Fatal(err)
	}
	m := testMessage()
	oldSig := id.SignMessage(m)
	oldFile, _ := os.ReadFile(Path(dir))
	rot, err := Rotate(dir, instA)
	if err != nil {
		t.Fatal(err)
	}
	if rot.ID() != id.ID() {
		t.Fatal("Rotate changed the UUID")
	}
	if rot.PublicKey().Equal(id.PublicKey()) {
		t.Fatal("Rotate kept the key")
	}
	loaded, err := Load(dir, instA)
	if err != nil {
		t.Fatalf("Load after Rotate: %v", err)
	}
	if !loaded.PublicKey().Equal(rot.PublicKey()) {
		t.Fatal("Load does not give the rotated key")
	}
	if VerifyMessage(loaded.PublicKey(), m, oldSig) {
		t.Fatal("an old signature verifies after Rotate")
	}
	if !VerifyMessage(loaded.PublicKey(), m, loaded.SignMessage(m)) {
		t.Fatal("a new signature does not verify")
	}
	// The old key is kept nowhere in the directory.
	oldSeed := base64.StdEncoding.EncodeToString(id.priv.Seed())
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		b, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		if strings.Contains(string(b), oldSeed) {
			t.Fatalf("%s still holds the old key", e.Name())
		}
	}
	// The identity file, the lock file and retired.json (the old public
	// key), nothing else.
	if len(entries) != 3 || string(oldFile) == "" {
		t.Fatalf("the directory holds %d entries", len(entries))
	}
	if mm := mode(t, Path(dir)); mm != 0o600 {
		t.Errorf("key file mode after Rotate %v", mm)
	}
}

func TestUnsafeFiles(t *testing.T) {
	cases := map[string]func(t *testing.T, dir string){
		"file 0644": func(t *testing.T, dir string) { chmod(t, Path(dir), 0o644) },
		"file 0640": func(t *testing.T, dir string) { chmod(t, Path(dir), 0o640) },
		"file 0604": func(t *testing.T, dir string) { chmod(t, Path(dir), 0o604) },
		"file 0660": func(t *testing.T, dir string) { chmod(t, Path(dir), 0o660) },
		"dir 0750":  func(t *testing.T, dir string) { chmod(t, dir, 0o750) },
		"dir 0755":  func(t *testing.T, dir string) { chmod(t, dir, 0o755) },
		"dir 0701":  func(t *testing.T, dir string) { chmod(t, dir, 0o701) },
		"dir 0770":  func(t *testing.T, dir string) { chmod(t, dir, 0o770) },
		"file is a symlink": func(t *testing.T, dir string) {
			real := filepath.Join(t.TempDir(), "real.json")
			if err := os.Rename(Path(dir), real); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(real, Path(dir)); err != nil {
				t.Fatal(err)
			}
		},
		"file is a directory": func(t *testing.T, dir string) {
			if err := os.Remove(Path(dir)); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(Path(dir), 0o700); err != nil {
				t.Fatal(err)
			}
		},
	}
	for what, spoil := range cases {
		t.Run(what, func(t *testing.T) {
			dir := newDir(t)
			if _, err := createLocked(dir, instA); err != nil {
				t.Fatal(err)
			}
			spoil(t, dir)
			if _, err := Load(dir, instA); err == nil {
				t.Fatal("Load accepted it")
			}
			if _, err := Rotate(dir, instA); err == nil {
				t.Fatal("Rotate accepted it")
			}
			if _, err := Keep(dir, instB); err == nil {
				t.Fatal("Keep accepted it")
			}
		})
	}
}

func TestDirectoryIsSymlink(t *testing.T) {
	real := newDir(t)
	if _, err := createLocked(real, instA); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), DirName)
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(link, instA); !errors.Is(err, hostledger.ErrUnsafe) {
		t.Fatalf("Load through a symlinked directory = %v, want ErrUnsafe", err)
	}
	if _, err := createLocked(link, instB); err == nil {
		t.Fatal("Create through a symlinked directory was accepted")
	}
}

func TestCreateRefusesLooseDirectory(t *testing.T) {
	dir := newDir(t)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	chmod(t, dir, 0o755) // past the umask
	if _, err := createLocked(dir, instA); !errors.Is(err, hostledger.ErrUnsafe) {
		t.Fatalf("Create in a 0755 directory = %v, want ErrUnsafe", err)
	}
	if m := mode(t, dir); m != 0o755 {
		t.Fatal("Create changed an existing directory's mode")
	}
	if _, err := os.Lstat(Path(dir)); err == nil {
		t.Fatal("Create wrote a key into a loose directory")
	}
}

func chmod(t *testing.T, p string, m os.FileMode) {
	t.Helper()
	if err := os.Chmod(p, m); err != nil {
		t.Fatal(err)
	}
}

// A malformed file is refused, and its content never reaches the error.
func TestMalformedFile(t *testing.T) {
	seed := base64.StdEncoding.EncodeToString(make([]byte, 32))
	good := `{"v":1,"id":"` + testUUID + `","seed":"` + seed + `","instance_id":"` + instA + `"}`
	for what, body := range map[string]string{
		"unknown field":  strings.Replace(good, `"v":1`, `"v":1,"x":1`, 1),
		"version":        strings.Replace(good, `"v":1`, `"v":2`, 1),
		"short seed":     strings.Replace(good, seed, base64.StdEncoding.EncodeToString(make([]byte, 31)), 1),
		"loose seed":     strings.Replace(good, seed, strings.TrimRight(seed, "="), 1),
		"bad uuid":       strings.Replace(good, testUUID, strings.ToUpper(testUUID), 1),
		"bad instance":   strings.Replace(good, instA, "xyz", 1),
		"trailing data":  good + "{}",
		"not json":       "secret-ish " + seed,
		"empty":          "",
		"too large":      good + strings.Repeat(" ", maxFile),
		"missing seed":   `{"v":1,"id":"` + testUUID + `","instance_id":"` + instA + `"}`,
		"seed as number": strings.Replace(good, `"`+seed+`"`, "7", 1),
	} {
		t.Run(what, func(t *testing.T) {
			dir := newDir(t)
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(Path(dir), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := Load(dir, instA)
			if err == nil {
				t.Fatal("Load accepted it")
			}
			if strings.Contains(err.Error(), seed) || strings.Contains(err.Error(), "secret-ish") {
				t.Fatalf("the error holds the file's content: %v", err)
			}
		})
	}
	// The good form itself loads: the cases above fail for their reason.
	dir := newDir(t)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(Path(dir), []byte(good), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir, instA); err != nil {
		t.Fatalf("the good form: %v", err)
	}
}

func TestTLSCertificate(t *testing.T) {
	id := fixedIdentity(t, 1, testUUID)
	cert, err := id.TLSCertificate()
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	pub, ok := leaf.PublicKey.(ed25519.PublicKey)
	if !ok || !pub.Equal(id.PublicKey()) {
		t.Fatal("the certificate does not carry the identity's key")
	}
	if err := leaf.CheckSignature(leaf.SignatureAlgorithm, leaf.RawTBSCertificate, leaf.Signature); err != nil {
		t.Fatalf("not self-signed: %v", err)
	}
	if priv, ok := cert.PrivateKey.(ed25519.PrivateKey); !ok || !priv.Equal(id.priv) {
		t.Fatal("the certificate's private key is not the identity's")
	}
	var server, client bool
	for _, u := range leaf.ExtKeyUsage {
		server = server || u == x509.ExtKeyUsageServerAuth
		client = client || u == x509.ExtKeyUsageClientAuth
	}
	if !server || !client {
		t.Fatal("the certificate must serve both ends")
	}
	if strings.HasPrefix(string(cert.Certificate[0]), "lever-") {
		t.Fatal("a certificate's DER must not look like a lever signed string")
	}
}

// No format verb prints the private key.
func TestIdentityFormatHidesKey(t *testing.T) {
	id := fixedIdentity(t, 1, testUUID)
	seed := id.priv.Seed()
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%x", "%q", "%d"} {
		for _, v := range []any{id, *id, []any{id}} {
			got := fmt.Sprintf(verb, v)
			if strings.Contains(got, base64.StdEncoding.EncodeToString(seed)) || strings.Contains(got, fmt.Sprintf("%x", seed[:8])) ||
				strings.Contains(got, fmt.Sprint(seed[:8])) || strings.Contains(got, fmt.Sprintf("%v", []byte(id.priv)[:8])) {
				t.Errorf("%s of %T prints the key: %s", verb, v, got)
			}
		}
	}
	if s := id.String(); !strings.Contains(s, testUUID) || !strings.Contains(s, id.Fingerprint()) {
		t.Errorf("String() = %q", s)
	}
}
