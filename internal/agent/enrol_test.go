package agent

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/broker/brokertest"
	"github.com/stevegeek/lever/v2/internal/broker/registry"
	"github.com/stevegeek/lever/v2/internal/cap/ca"
)

// testBroker builds a broker that permits provisioning worker "worker".
func testBroker(t *testing.T) *brokertest.Env {
	t.Helper()
	return brokertest.NewTestBroker(t, brokertest.Config{})
}

func allowLLM(t *testing.T, env *brokertest.Env, agent string) {
	t.Helper()
	env.Rules.AllowObtain(agent, broker.ReservedLLMTool, broker.ReservedLLMOp)
	if err := env.Registry.Register(registry.Tool{
		Name:       broker.ReservedLLMTool,
		Backend:    "lever:llm-proxy",
		Operations: map[string]registry.Operation{broker.ReservedLLMOp: {Name: broker.ReservedLLMOp}},
		FirstParty: true,
	}); err != nil {
		t.Fatalf("allowLLM: register llm tool: %v", err)
	}
}

func enrolWorker(t *testing.T, env *brokertest.Env) Identity {
	t.Helper()
	ticket := env.WorkerTicket(t, "worker")
	id, err := Enrol(context.Background(), env.Server.URL, env.CA.CertPEM(), ticket, "worker")
	if err != nil {
		t.Fatalf("enrolWorker: %v", err)
	}
	return id
}

func csrWithKey(t *testing.T, cn string) (csrPEM, keyPEM []byte) {
	t.Helper()
	csr, key, err := GenerateCSR(cn)
	if err != nil {
		t.Fatal(err)
	}
	return csr, key
}

func parseLeaf(t *testing.T, certPEM []byte) *x509.Certificate {
	t.Helper()
	block, _ := pem.Decode(certPEM)
	if block == nil {
		t.Fatal("parseLeaf: invalid PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("parseLeaf: %v", err)
	}
	return cert
}

func assertMode(t *testing.T, path string, want uint32) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("assertMode: stat %s: %v", path, err)
	}
	got := uint32(info.Mode().Perm())
	if got != want {
		t.Fatalf("assertMode: %s mode = %04o, want %04o", path, got, want)
	}
}

func TestEnrolReturnsSignedIdentity(t *testing.T) {
	env := testBroker(t)
	ticket := env.WorkerTicket(t, "worker")
	id, err := Enrol(context.Background(), env.Server.URL, env.CA.CertPEM(), ticket, "worker")
	if err != nil {
		t.Fatal(err)
	}
	leaf := parseLeaf(t, id.CertPEM)
	if leaf.Subject.CommonName != "worker" {
		t.Fatalf("enrolled CN = %q, want worker", leaf.Subject.CommonName)
	}
	if !ValidCert(id.CertPEM, time.Now()) {
		t.Fatal("freshly enrolled cert must be valid now")
	}
}

func TestEnrolRejectsCNMismatch(t *testing.T) {
	env := testBroker(t)
	ticket := env.WorkerTicket(t, "worker")
	// A CSR CN that does not match the ticket's worker must be rejected.
	if _, err := Enrol(context.Background(), env.Server.URL, env.CA.CertPEM(), ticket, "evil"); err == nil {
		t.Fatal("enrol with CN != ticket worker must fail")
	}
}

func testIdentity(t *testing.T) Identity {
	t.Helper()
	caInst, err := ca.Generate()
	if err != nil {
		t.Fatal(err)
	}
	return enrolManager(t, caInst)
}

func TestWriteIdentityPermissions(t *testing.T) {
	id := testIdentity(t)
	dir := t.TempDir() + "/id"
	if err := id.Write(dir); err != nil {
		t.Fatal(err)
	}
	assertMode(t, dir, 0o700)
	assertMode(t, dir+"/agent.crt", 0o644)
	assertMode(t, dir+"/agent.key", 0o600)
	assertMode(t, dir+"/ca.crt", 0o644)
	got, ok := LoadIdentity(dir)
	if !ok || string(got.KeyPEM) != string(id.KeyPEM) {
		t.Fatalf("LoadIdentity round-trip failed: ok=%v", ok)
	}
	// A rewrite (the renew sidecar's) leaves only the three files: no
	// temporary file behind.
	id2 := testIdentity(t)
	if err := id2.Write(dir); err != nil {
		t.Fatal(err)
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	if strings.Join(names, ",") != "agent.crt,agent.key,ca.crt" {
		t.Fatalf("identity dir holds %v", names)
	}
	assertMode(t, dir+"/agent.key", 0o600)
	if got, ok := LoadIdentity(dir); !ok || string(got.CertPEM) != string(id2.CertPEM) {
		t.Fatalf("rewritten identity not loaded: ok=%v", ok)
	}
}

// A crash between Write's renames leaves a new key beside the old cert. That
// pair is no identity, so Boot enrols again instead of keeping a cert it
// cannot use.
func TestLoadIdentityRefusesMismatchedPair(t *testing.T) {
	a, b := testIdentity(t), testIdentity(t)
	dir := t.TempDir() + "/id"
	if err := a.Write(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir+"/agent.key", b.KeyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := LoadIdentity(dir); ok {
		t.Fatal("LoadIdentity accepted a key that does not match the cert")
	}
}

func TestLoadIdentityMissingReturnsFalse(t *testing.T) {
	// Boot's idempotency hinges on an empty dir reporting ok=false.
	if _, ok := LoadIdentity(t.TempDir()); ok {
		t.Fatal("LoadIdentity on an empty dir must return ok=false")
	}
}

func TestIdentityCN(t *testing.T) {
	env := testBroker(t)
	id := enrolWorker(t, env)
	cn, err := id.CN()
	if err != nil {
		t.Fatal(err)
	}
	if cn != "worker" {
		t.Fatalf("CN = %q, want worker", cn)
	}
	if _, err := (Identity{CertPEM: []byte("not pem")}).CN(); err == nil {
		t.Fatal("CN on invalid PEM must error")
	}
}

// The identity dir is agent-writable and boot may run as root, so a symlinked
// ~/.lever-id (or a file in it) would get root to chmod and write through the
// link. Write must refuse by name and leave the target untouched.
func TestWriteIdentityRefusesSymlinkedDir(t *testing.T) {
	id := Identity{CertPEM: []byte("c"), KeyPEM: []byte("k"), CAPEM: []byte("a")}
	home := t.TempDir()
	victim := filepath.Join(home, "victim")
	if err := os.Mkdir(victim, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(home, ".lever-id")
	if err := os.Symlink(victim, link); err != nil {
		t.Fatal(err)
	}
	err := id.Write(link)
	if !errors.Is(err, errRefusedPath) {
		t.Fatalf("Write through a symlinked id dir: err = %v, want errRefusedPath", err)
	}
	if _, serr := os.Lstat(filepath.Join(victim, "agent.crt")); !errors.Is(serr, fs.ErrNotExist) {
		t.Fatalf("agent.crt was written through the link into %s", victim)
	}
	assertMode(t, victim, 0o755) // not chmodded 0700 through the link
}

func TestWriteIdentityRefusesSymlinkedFile(t *testing.T) {
	id := Identity{CertPEM: []byte("c"), KeyPEM: []byte("k"), CAPEM: []byte("a")}
	home := t.TempDir()
	victim := filepath.Join(home, "victim.txt")
	if err := os.WriteFile(victim, []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, ".lever-id")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(dir, "agent.crt")); err != nil {
		t.Fatal(err)
	}
	err := id.Write(dir)
	if !errors.Is(err, errRefusedPath) {
		t.Fatalf("Write over a symlinked agent.crt: err = %v, want errRefusedPath", err)
	}
	if got, _ := os.ReadFile(victim); string(got) != "original" {
		t.Fatalf("victim rewritten through the link: %q", got)
	}
}
