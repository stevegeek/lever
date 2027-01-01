package host

import (
	"bytes"
	"crypto/ed25519"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/state"
	"github.com/stevegeek/lever/v2/internal/testutil"
)

// ownRoomRecord signs a standing room record of id at rev, with agent dev
// and the given logins of id's instance.
func ownRoomRecord(t *testing.T, id *identity.Identity, rev uint64, at time.Time, logins ...string) (string, []byte) {
	t.Helper()
	at = at.UTC().Truncate(time.Millisecond)
	room := ids.Room(id.ID(), ids.DirectSlot("dev", "op@x"))
	m := identity.Member{Instance: id.ID(), Span: identity.Span{Since: at},
		Keys:   []identity.KeySpan{{Key: id.PublicKey(), Span: identity.Span{Since: at}}},
		Agents: []identity.PartySpan{{Name: "dev", Span: identity.Span{Since: at}}}}
	for _, l := range logins {
		m.People = append(m.People, identity.PartySpan{Name: l, Span: identity.Span{Since: at}})
	}
	b, err := id.SignRoom(identity.Record{ID: room, Rev: rev, Time: at, Cut: at, Members: []identity.Member{m}})
	if err != nil {
		t.Fatal(err)
	}
	return room, b
}

// putRecord writes b as room's file under dir/sub (0700 directories, a
// 0600 file).
func putRecord(t *testing.T, dir, sub, room string, b []byte) string {
	t.Helper()
	d := filepath.Join(dir, sub)
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(d, room+".json")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// recordsFixture is an instance whose local record of a room is at rev 1
// and whose local chat server holds rev 2 with one more login.
func recordsFixture(t *testing.T) (cfg string, st state.State, id *identity.Identity, room, local string, server []byte) {
	t.Helper()
	cfg, st, id = identityInstance(t, true)
	t0 := time.Now().Add(-time.Hour)
	room, lb := ownRoomRecord(t, id, 1, t0)
	_, server = ownRoomRecord(t, id, 2, t0.Add(time.Minute), "op@x")
	local = putRecord(t, st.ChatRecords(), "own", room, lb)
	putRecord(t, st.ChatStore(), "records", room, server)
	return cfg, st, id, room, local, server
}

func TestIdentityRecordsDiffAndKeepLocal(t *testing.T) {
	cfg, _, id, room, local, _ := recordsFixture(t)
	before, _ := os.ReadFile(local)
	for _, args := range [][]string{{"records", cfg}, {"records", "--diff", cfg}} {
		out, err := runIdentity(t, args...)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{
			room + ": local rev 1, chat server rev 2 (the server's rev is higher)",
			"  local:  a standing room",
			"taking the server's record adds:    login " + id.ID() + "/op@x",
			"taking the server's record removes: (none)",
			"1 room(s) differ.",
			"--accept-server", "--keep-local",
		} {
			if !strings.Contains(out, want) {
				t.Fatalf("%v: no %q in\n%s", args, want, out)
			}
		}
	}
	if after, _ := os.ReadFile(local); !bytes.Equal(before, after) {
		t.Fatal("the diff changed the local record")
	}
	_, err := runIdentity(t, "records", "--keep-local", cfg)
	testutil.WantErrContaining(t, err, "--room <id>", "--all")
	out, err := runIdentity(t, "records", "--keep-local", "--room", room, cfg)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	plan := strings.Index(out, "  "+room+": signs the local record above the server's rev")
	if !strings.Contains(out, "1 room(s) differ.") || plan < 0 || plan > strings.Index(out, room+": the local record is signed at rev 3") {
		t.Fatalf("keep-local printed\n%s", out)
	}
	out, err = runIdentity(t, "records", cfg)
	if err != nil || !strings.Contains(out, "No difference") {
		t.Fatalf("after keep-local: %v\n%s", err, out)
	}
}

func TestIdentityRecordsAcceptServer(t *testing.T) {
	cfg, _, _, room, local, server := recordsFixture(t)
	// --all asks; no answer (no terminal) writes nothing.
	out, err := runIdentity(t, "records", "--accept-server", "--all", cfg)
	testutil.WantErrContaining(t, err, "not confirmed", "--yes")
	if got, _ := os.ReadFile(local); bytes.Equal(got, server) || !strings.Contains(out, "[y/N]") {
		t.Fatalf("an unconfirmed --all wrote, or did not ask:\n%s", out)
	}
	out, err = runIdentity(t, "records", "--accept-server", "--all", "--yes", cfg)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "1 room(s) differ.") || !strings.Contains(out, room+": the local record is now the server's (rev 2)") {
		t.Fatalf("accept-server printed\n%s", out)
	}
	if got, _ := os.ReadFile(local); !bytes.Equal(got, server) {
		t.Fatal("the local record is not the server's")
	}
}

// A state directory restored from before the room was made: the server
// holds a live room with no local record. accept wants --force and says
// what comes back; --force without accept is a usage error.
func TestIdentityRecordsServerOnlyNeedsForce(t *testing.T) {
	cfg, _, _, room, local, server := recordsFixture(t)
	if err := os.Remove(local); err != nil {
		t.Fatal(err)
	}
	_, err := runIdentity(t, "records", "--force", cfg)
	testutil.WantErrContaining(t, err, "--force goes with --accept-server")
	// keep-local of a live room with no local record deletes it: --force only.
	out, err := runIdentity(t, "records", "--keep-local", "--room", room, cfg)
	if err == nil || !strings.Contains(out, "--keep-local:    nothing without --force: keep-local deletes this room and its messages on the server") ||
		!strings.Contains(out, room+": not done:") {
		t.Fatalf("keep-local without force: %v\n%s", err, out)
	}
	if _, err := os.Stat(local); err == nil {
		t.Fatal("a refused keep-local wrote the local record")
	}
	out, err = runIdentity(t, "records", "--accept-server", "--room", room, cfg)
	if err == nil || !strings.Contains(out, room+": not done:") || !strings.Contains(out, "--force takes it") {
		t.Fatalf("accept without force: %v\n%s", err, out)
	}
	if _, err := os.Stat(local); err == nil {
		t.Fatal("a refused accept wrote the local record")
	}
	out, err = runIdentity(t, "records", "--accept-server", "--force", "--room", room, cfg)
	if err != nil || !strings.Contains(out, room+": warning: a room the server held with no local record is back") {
		t.Fatalf("accept with force: %v\n%s", err, out)
	}
	if got, _ := os.ReadFile(local); !bytes.Equal(got, server) {
		t.Fatal("the local record is not the server's")
	}
}

func TestIdentityRecordsNoDifference(t *testing.T) {
	cfg, _, _ := identityInstance(t, true)
	out, err := runIdentity(t, "records", cfg)
	if err != nil || !strings.Contains(out, "No difference") {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestIdentityRecordsFlagsExclusive(t *testing.T) {
	cfg, _, _, _, local, _ := recordsFixture(t)
	before, _ := os.ReadFile(local)
	_, err := runIdentity(t, "records", "--accept-server", "--keep-local", cfg)
	testutil.WantErrContaining(t, err, "accept-server", "keep-local")
	if after, _ := os.ReadFile(local); !bytes.Equal(before, after) {
		t.Fatal("a refused call changed the local record")
	}
}

// records and pins --forget refuse while a broker holds the identity lock.
func TestIdentityRecordsAndPinsRefuseWhileLocked(t *testing.T) {
	cfg, st, _ := identityInstance(t, true)
	held, err := identity.Lock(identity.Dir(st.Dir))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Unlock()
	inst, _ := ids.NewInstance()
	for _, args := range [][]string{{"records", cfg}, {"records", "--keep-local", "--all", "--yes", cfg}, {"pins", "--forget", inst, cfg}} {
		_, err := runIdentity(t, args...)
		testutil.WantErrContaining(t, err, "a broker is running", "lever stop")
	}
}

func TestIdentityPins(t *testing.T) {
	cfg, st, _ := identityInstance(t, true)
	dir := identity.Dir(st.Dir)
	out, err := runIdentity(t, "pins", cfg)
	if err != nil || !strings.Contains(out, "No pins recorded") {
		t.Fatalf("%v\n%s", err, out)
	}
	inst, _ := ids.NewInstance()
	other, _ := ids.NewInstance()
	k1, _, _ := ed25519.GenerateKey(nil)
	k2, _, _ := ed25519.GenerateKey(nil)
	k3, _, _ := ed25519.GenerateKey(nil)
	t0 := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	h, err := identity.PinHistory{}.Observe(t0, []identity.Pin{{ID: inst, Key: k1}, {ID: other, Key: k3}})
	if err != nil {
		t.Fatal(err)
	}
	if h, err = h.Observe(t0.Add(time.Hour), []identity.Pin{{ID: inst, Key: k2}, {ID: other, Key: k3}}); err != nil {
		t.Fatal(err)
	}
	if err := identity.WritePins(dir, h); err != nil {
		t.Fatal(err)
	}
	out, err = runIdentity(t, "pins", cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		inst + "  " + identity.Fingerprint(inst, k1) + "  since " + identity.FormatSignedTime(t0) + "  until " + identity.FormatSignedTime(t0.Add(time.Hour)),
		inst + "  " + identity.Fingerprint(inst, k2) + "  since " + identity.FormatSignedTime(t0.Add(time.Hour)) + "  until current",
		other + "  " + identity.Fingerprint(other, k3) + "  since " + identity.FormatSignedTime(t0) + "  until current",
	} {
		if !strings.Contains(out, want+"\n") {
			t.Fatalf("no %q in\n%s", want, out)
		}
	}
	_, err = runIdentity(t, "pins", "--forget", "not-an-instance", cfg)
	testutil.WantErrContaining(t, err, "not an instance id")

	out, err = runIdentity(t, "pins", "--forget", inst, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Forgot 1 old key(s) of "+inst) || !strings.Contains(out, "current pin stays") || !strings.Contains(out, "shown as unverified") {
		t.Fatalf("forget printed\n%s", out)
	}
	got, err := identity.ReadPins(dir)
	if err != nil || len(got.Pins) != 2 || got.Known(inst, k1) || !got.Known(inst, k2) || !got.Known(other, k3) {
		t.Fatalf("pins.json after forget: %+v %v", got, err)
	}
	out, err = runIdentity(t, "pins", "--forget", inst, cfg)
	if err != nil || !strings.Contains(out, "Forgot 0 old key(s)") {
		t.Fatalf("a second forget: %v\n%s", err, out)
	}
}

func TestIdentityRecordsRoomFlags(t *testing.T) {
	cfg, _, _, room, local, _ := recordsFixture(t)
	before, _ := os.ReadFile(local)
	inst, _ := ids.NewInstance()
	other := ids.Room(inst, "x")
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--room", room}, "go with --accept-server or --keep-local"},
		{[]string{"--keep-local", "--room", room, "--all"}, "exclusive"},
		{[]string{"--keep-local", "--room", "nope"}, "not a room id"},
		{[]string{"--keep-local", "--room", other}, "does not differ"},
	} {
		_, err := runIdentity(t, append(append([]string{"records"}, c.args...), cfg)...)
		testutil.WantErrContaining(t, err, c.want)
	}
	if after, _ := os.ReadFile(local); !bytes.Equal(before, after) {
		t.Fatal("a refused call changed the local record")
	}
}
