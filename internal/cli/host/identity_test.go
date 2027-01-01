package host

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/state"
	"github.com/stevegeek/lever/v2/internal/testutil"
	"gopkg.in/yaml.v3"
)

func runIdentity(t *testing.T, args ...string) (string, error) {
	t.Helper()
	root := NewRoot()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(append([]string{"identity"}, args...))
	err := root.Execute()
	return out.String(), err
}

// identityInstance writes an instance and, when withIdentity, gives it an
// instance id and an identity as the broker's first start would.
func identityInstance(t *testing.T, withIdentity bool) (cfg string, st state.State, id *identity.Identity) {
	t.Helper()
	dir := writeInstance(t, "description: \"Build agents\"\n")
	cfg = filepath.Join(dir, config.CanonicalName)
	st = state.ForConfig(dir)
	if !withIdentity {
		return cfg, st, nil
	}
	instID, err := st.EnsureInstanceID()
	if err != nil {
		t.Fatal(err)
	}
	held, err := identity.Lock(identity.Dir(st.Dir))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Unlock()
	id, err = identity.Create(held, instID)
	if err != nil {
		t.Fatal(err)
	}
	return cfg, st, id
}

// splitShow separates show's card from its fingerprint line.
func splitShow(t *testing.T, out string) (identity.Card, string) {
	t.Helper()
	i := strings.LastIndex(out, "fingerprint: ")
	if i < 0 {
		t.Fatalf("no fingerprint in %q", out)
	}
	c, err := identity.ParseCard([]byte(out[:i]))
	if err != nil {
		t.Fatalf("show printed a card ParseCard refuses: %v\n%s", err, out)
	}
	return c, strings.TrimSpace(strings.SplitN(out[i+len("fingerprint: "):], "\n", 2)[0])
}

// show --hub prints a block another instance pastes into its lever.yaml:
// it reads as a chat.instances entry with join, this instance's id and
// fingerprint, and has no column-0 fingerprint line (the e2e scripts cut
// show's card at one). show without the flag is unchanged.
func TestIdentityShowPrintsHubBlock(t *testing.T) {
	cfg, _, id := identityInstance(t, true)
	out, err := runIdentity(t, "show", "--hub", cfg)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Chat struct {
			Instances []config.ChatInstancePin `yaml:"instances"`
		} `yaml:"chat"`
	}
	dec := yaml.NewDecoder(strings.NewReader(out))
	dec.KnownFields(true)
	if err := dec.Decode(&got); err != nil {
		t.Fatalf("the block is not YAML: %v\n%s", err, out)
	}
	fp := id.Card(identity.KindInstance, "demo", "").Fingerprint()
	if len(got.Chat.Instances) != 1 || got.Chat.Instances[0].Instance != id.ID() || got.Chat.Instances[0].Fingerprint != fp ||
		got.Chat.Instances[0].Join == nil || got.Chat.Instances[0].Join.MaxRooms != config.DefaultJoinRooms ||
		len(got.Chat.Instances[0].Join.Agents) != 0 || got.Chat.Instances[0].Join.Wake {
		t.Fatalf("block %+v\n%s", got, out)
	}
	if !strings.Contains(out, "template:<name>") || !strings.Contains(out, `"*"`) {
		t.Fatalf("the block does not name the patterns:\n%s", out)
	}
	// With its agents filled in, the loader takes it.
	srv := newTestIdentity(t)
	card := srv.Card(identity.KindServer, "relay", "")
	server := "chat:\n  server:\n    url: https://relay.example.com:7443\n    card: relay.card.json\n    fingerprint: \"" + card.Fingerprint() + "\"\n"
	cdir := writeInstance(t, strings.Replace(strings.Replace(out, "agents: []", "agents: [demo]", 1), "chat:\n", server, 1))
	if err := os.WriteFile(filepath.Join(cdir, "relay.card.json"), card.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	app, err := config.LoadNoHostChecks(filepath.Join(cdir, config.CanonicalName))
	if err != nil {
		t.Fatal(err)
	}
	if len(app.Chat.Instances) != 1 || app.Chat.Instances[0].Join == nil || app.Chat.Instances[0].Join.Agents[0] != "demo" {
		t.Fatalf("loaded %+v", app.Chat.Instances)
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "fingerprint:") || strings.HasPrefix(l, "{") {
			t.Fatalf("a line a card reader would take: %q", l)
		}
	}
	plain, err := runIdentity(t, "show", cfg)
	if err != nil {
		t.Fatal(err)
	}
	var want bytes.Buffer
	printCard(&want, id.Card(identity.KindInstance, "demo", "Build agents"), true)
	if plain != want.String() {
		t.Fatalf("show changed:\n%s\nwant\n%s", plain, want.String())
	}
}

func TestIdentitySubcommands(t *testing.T) {
	wantSubcommands(t, "identity", "show", "card", "check", "rotate", "new", "keep", "records", "pins")
}

func TestIdentityShowAndCard(t *testing.T) {
	cfg, st, id := identityInstance(t, true)
	out, err := runIdentity(t, "show", cfg)
	if err != nil {
		t.Fatal(err)
	}
	c, fp := splitShow(t, out)
	if c.ID != id.ID() || c.Kind != identity.KindInstance || c.Name != "demo" || c.Description != "Build agents" {
		t.Fatalf("show card = %+v", c)
	}
	if fp != id.Fingerprint() {
		t.Fatalf("fingerprint %q, want %q", fp, id.Fingerprint())
	}
	raw, err := os.ReadFile(identity.Path(identity.Dir(st.Dir)))
	if err != nil {
		t.Fatal(err)
	}
	var rec struct{ Seed string }
	if err := json.Unmarshal(raw, &rec); err != nil || rec.Seed == "" {
		t.Fatalf("identity file: %v", err)
	}
	if strings.Contains(out, rec.Seed) {
		t.Fatal("show printed the private key")
	}

	out, err = runIdentity(t, "card", cfg)
	if err != nil {
		t.Fatal(err)
	}
	cc, err := identity.ParseCard([]byte(out))
	if err != nil {
		t.Fatalf("card output is not only a card: %v\n%s", err, out)
	}
	if cc != c {
		t.Fatal("card and show disagree")
	}

	// check reads the card file and prints its fingerprint.
	cardFile := filepath.Join(t.TempDir(), "demo.card.json")
	if err := os.WriteFile(cardFile, []byte(out), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err = runIdentity(t, "check", cardFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "fingerprint: "+id.Fingerprint()) || !strings.Contains(out, "id:          "+id.ID()) {
		t.Fatalf("check output %q", out)
	}
	tampered := strings.Replace(string(cc.Marshal()), `"name": "demo"`, `"name": "dem0"`, 1)
	if err := os.WriteFile(cardFile, []byte(tampered), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = runIdentity(t, "check", cardFile)
	testutil.WantErrContaining(t, err, "signature does not verify")
}

func TestIdentityNone(t *testing.T) {
	cfg, st, _ := identityInstance(t, false)
	for _, verb := range []string{"show", "card", "rotate"} {
		_, err := runIdentity(t, verb, cfg)
		testutil.WantErrContaining(t, err, "no identity yet")
		if strings.Contains(err.Error(), "broker makes") {
			t.Fatalf("%s: the error promises what the broker does not do yet: %v", verb, err)
		}
	}
	if _, err := st.EnsureInstanceID(); err != nil {
		t.Fatal(err)
	}
	_, err := runIdentity(t, "show", cfg)
	testutil.WantErrContaining(t, err, "no identity yet")
	_, err = runIdentity(t, "keep", cfg)
	testutil.WantErrContaining(t, err, "no identity to keep")
	// new makes one where there is none.
	out, err := runIdentity(t, "new", cfg)
	if err != nil {
		t.Fatal(err)
	}
	splitShow(t, out)
	if _, err := runIdentity(t, "show", cfg); err != nil {
		t.Fatal(err)
	}
}

// An identity whose instance-id.json is gone is not "none": keep or new.
func TestIdentityInstanceIDDeleted(t *testing.T) {
	cfg, st, _ := identityInstance(t, true)
	if err := os.Remove(st.InstanceIDFile()); err != nil {
		t.Fatal(err)
	}
	_, err := runIdentity(t, "show", cfg)
	testutil.WantErrContaining(t, err, "moved or copied")
}

func TestIdentityRotate(t *testing.T) {
	cfg, _, id := identityInstance(t, true)
	out, err := runIdentity(t, "rotate", cfg)
	if err != nil {
		t.Fatal(err)
	}
	c, fp := splitShow(t, out)
	if c.ID != id.ID() {
		t.Fatal("rotate changed the UUID")
	}
	if c.Key == id.Card(identity.KindInstance, "demo", "").Key || fp == id.Fingerprint() {
		t.Fatal("rotate kept the key")
	}
	if !strings.Contains(out, "lever stop") {
		t.Fatalf("rotate does not say a running broker keeps the old key: %q", out)
	}
	out, err = runIdentity(t, "show", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, fp2 := splitShow(t, out); fp2 != fp {
		t.Fatal("show does not give the rotated card")
	}
}

func TestIdentityNewRefusesOwnIdentity(t *testing.T) {
	cfg, _, id := identityInstance(t, true)
	_, err := runIdentity(t, "new", cfg)
	testutil.WantErrContaining(t, err, "already this state directory's own", "--force")
	out, err := runIdentity(t, "show", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if c, _ := splitShow(t, out); c.ID != id.ID() {
		t.Fatal("a refused new changed the identity")
	}
	out, err = runIdentity(t, "new", "--force", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if c, _ := splitShow(t, out); c.ID == id.ID() {
		t.Fatal("new --force kept the UUID")
	}
}

// A copied instance has chat off until keep or new, and says so.
func TestIdentityCopiedInstance(t *testing.T) {
	cfg, st, id := identityInstance(t, true)
	cpDir := filepath.Join(t.TempDir(), "copy")
	copyDir(t, filepath.Dir(cfg), cpDir)
	cpCfg := filepath.Join(cpDir, config.CanonicalName)

	for _, verb := range []string{"show", "card", "rotate"} {
		_, err := runIdentity(t, verb, cpCfg)
		testutil.WantErrContaining(t, err, "moved or copied", "lever identity keep", "lever identity new")
	}
	_, err := runIdentity(t, "show", cpCfg)
	testutil.WantErrContaining(t, err, "Chat and agent messages are off")

	// keep: the same identity, now this directory's.
	out, err := runIdentity(t, "keep", cpCfg)
	if err != nil {
		t.Fatal(err)
	}
	if c, _ := splitShow(t, out); c.ID != id.ID() {
		t.Fatal("keep changed the UUID")
	}
	if _, err := runIdentity(t, "show", cpCfg); err != nil {
		t.Fatalf("show after keep: %v", err)
	}
	// The original is untouched.
	if _, err := identity.Load(identity.Dir(st.Dir), mustInstanceID(t, st)); err != nil {
		t.Fatalf("the original: %v", err)
	}

	// A second copy takes new.
	cp2 := filepath.Join(t.TempDir(), "copy2")
	copyDir(t, filepath.Dir(cfg), cp2)
	out, err = runIdentity(t, "new", filepath.Join(cp2, config.CanonicalName))
	if err != nil {
		t.Fatal(err)
	}
	if c, _ := splitShow(t, out); c.ID == id.ID() {
		t.Fatal("new on a copy kept the UUID")
	}
}

func mustInstanceID(t *testing.T, st state.State) string {
	t.Helper()
	id, err := st.ReadInstanceID()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func copyDir(t *testing.T, src, dst string) {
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
		if !fi.Mode().IsRegular() {
			return nil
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

// While another process holds the identity lock (a running broker),
// rotate, new and keep refuse and say how to proceed.
func TestIdentityVerbsRefuseWhileLocked(t *testing.T) {
	cfg, st, id := identityInstance(t, true)
	held, err := identity.Lock(identity.Dir(st.Dir))
	if err != nil {
		t.Fatal(err)
	}
	unlock := held.Unlock
	for _, args := range [][]string{{"rotate", cfg}, {"new", "--force", cfg}, {"keep", cfg}} {
		_, err := runIdentity(t, args...)
		testutil.WantErrContaining(t, err, "a broker is running", "lever stop")
	}
	unlock()
	out, err := runIdentity(t, "show", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if c, fp := splitShow(t, out); c.ID != id.ID() || fp != id.Fingerprint() {
		t.Fatal("a refused verb changed the identity")
	}
}

// TestIdentityMovedWarning: `lever start` says why chat is off in a copied
// state directory, before and after the broker's first start there made it
// an instance id of its own, and says nothing for the original or for a
// directory with no identity.
func TestIdentityMovedWarning(t *testing.T) {
	cfg, st, _ := identityInstance(t, true)
	if w := identityMovedWarning(st); w != "" {
		t.Fatalf("the original: %q", w)
	}
	_, none, _ := identityInstance(t, false)
	if w := identityMovedWarning(none); w != "" {
		t.Fatalf("no identity: %q", w)
	}
	cpDir := filepath.Join(t.TempDir(), "copy")
	copyDir(t, filepath.Dir(cfg), cpDir)
	cp := state.ForConfig(cpDir)
	if w := identityMovedWarning(cp); !strings.Contains(w, "moved or copied") || !strings.Contains(w, "lever identity new") {
		t.Fatalf("the copy: %q", w)
	}
	// The broker's start there gives the copy an instance id of its own.
	if _, err := cp.EnsureInstanceID(); err != nil {
		t.Fatal(err)
	}
	if w := identityMovedWarning(cp); !strings.Contains(w, "moved or copied") {
		t.Fatalf("the copy, after its first start: %q", w)
	}
}
