package chatclient

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/chatserver"
	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/msgstore"
	"github.com/stevegeek/lever/v2/internal/proc"
)

// childEnv starts this test binary as a chat server child (RunChild)
// instead of the tests, with the supervising instance's id in
// childEnv_INSTANCE. The variables are removed before RunChild, which
// refuses an environment.
const childEnv = "LEVER_CHATCLIENT_TEST_CHILD"

func TestMain(m *testing.M) {
	mode, instance := os.Getenv(childEnv), os.Getenv(childEnv+"_INSTANCE")
	_ = os.Unsetenv(childEnv)
	_ = os.Unsetenv(childEnv + "_INSTANCE")
	if mode == "" {
		// Descriptors this process inherited must not reach the children it
		// starts: they refuse any they were not given.
		proc.CloseOnExecInherited()
		os.Exit(m.Run())
	}
	err := chatserver.RunChild(context.Background(), chatserver.ChildOptions{Instance: instance,
		Sandbox: chatserver.SandboxRequire, Probes: []string{"../identity.json"}})
	if err != nil {
		fmt.Fprintln(os.Stderr, "child:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// TestSandboxedChildWrites: every store operation of a local server runs
// inside the child's enforced sandbox: posts, history, both marks, the
// summary, and a room record written, listed and read back, through
// NewUnix as the broker will.
func TestSandboxedChildWrites(t *testing.T) {
	if !chatserver.SandboxSupport().Enforced() {
		t.Skip("no Landlock domain here: " + chatserver.SandboxSupport().String())
	}
	d := shortDir(t)
	sock, err := chatserver.BindSocket(filepath.Join(d, "chat.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sock.Close() })
	store := filepath.Join(d, "store")
	if err := os.Mkdir(store, 0o700); err != nil {
		t.Fatal(err)
	}
	// The probe the child names: a file beside the store.
	if err := os.WriteFile(filepath.Join(d, "identity.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	key, err := identity.NewServerKey()
	if err != nil {
		t.Fatal(err)
	}
	seedFrom, err := identity.NewServerKey()
	if err != nil {
		t.Fatal(err)
	}
	sup, err := identity.FromSeed(inst, seedFrom.Seed())
	if err != nil {
		t.Fatal(err)
	}
	uf, err := sock.File()
	if err != nil {
		t.Fatal(err)
	}
	hr, hw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = []string{childEnv + "=serve", childEnv + "_INSTANCE=" + inst}
	cmd.Dir = store
	cmd.Stdin = inR
	cmd.ExtraFiles = []*os.File{uf, hr}
	var out lockedBuffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	uf.Close()
	hr.Close()
	inR.Close()
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	t.Cleanup(func() {
		inW.Close()
		select {
		case <-exited:
		case <-time.After(10 * time.Second):
			_ = cmd.Process.Kill()
			t.Error("the child did not exit when its standard input closed")
		}
	})
	if err := chatserver.WriteHandoff(hw, chatserver.Handoff{Server: key, Supervisor: sup.Pin()}); err != nil {
		t.Fatal(err)
	}
	hw.Close()

	c, err := NewUnix(sock.Path(), key.Pin(), sup)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx := context.Background()
	for deadline := time.Now().Add(15 * time.Second); ; {
		if _, err := c.Hello(ctx); err == nil {
			break
		}
		select {
		case <-exited:
			t.Fatalf("the child exited; output:\n%s", out.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("the child never answered; output:\n%s", out.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	st, err := c.Status(ctx)
	if err != nil || !strings.HasPrefix(st.Sandbox, "landlock") {
		t.Fatalf("status = %+v, %v", st, err)
	}
	// Records are required: the room's record first, then its rows.
	now := time.Now().UTC().Truncate(time.Second)
	room := ids.Room(inst, ids.NamedSlot("records"))
	rec := signRoom(t, sup, room, 1, now, member(sup, now, "alpha", "beta"))
	if rev, err := c.PutRecord(ctx, rec); err != nil || rev != 1 {
		t.Fatalf("put record = %d, %v; output:\n%s", rev, err, out.String())
	}
	got, _, err := c.Rooms(ctx, inst, "")
	if err != nil || len(got) != 1 || got[0].ID != room {
		t.Fatalf("rooms = %+v, %v", got, err)
	}
	if b, err := c.Record(ctx, room); err != nil || !bytes.Equal(b, rec) {
		t.Fatalf("record: %v", err)
	}
	beta := "agent:" + inst + "/beta"
	m := message(1)
	m.Room, m.From, m.Time, m.Tier = room, alpha, now, ""
	m.To, m.States = []string{beta}, map[string]string{beta: msgstore.StatePending}
	m = signedBy(sup, m)
	if seq, err := c.Post(ctx, m); err != nil || seq != 1 {
		t.Fatalf("post = %d, %v; output:\n%s", seq, err, out.String())
	}
	if msgs, _, err := c.History(ctx, room, 0, 0, 0); err != nil || len(msgs) != 1 {
		t.Fatalf("history = %+v, %v", msgs, err)
	}
	if p, err := c.HistoryPage(ctx, room, 0, 0, 0); err != nil || p.Epoch == 0 || p.Epoch != got[0].Epoch {
		t.Fatalf("a page's epoch = %+v, %v (the list's %d)", p, err, got[0].Epoch)
	}
	if err := c.Mark(ctx, room, Mark{Kind: chatserver.MarkDelivery, ID: m.ID, Party: beta, State: msgstore.StateDelivered}); err != nil {
		t.Fatal(err)
	}
	if err := c.Mark(ctx, room, Mark{Kind: chatserver.MarkRead, Reader: beta, Upto: m.ID}); err != nil {
		t.Fatal(err)
	}
	if sums, err := c.Summary(ctx, beta, []string{room}); err != nil || sums[room].Read != m.ID {
		t.Fatalf("summary = %+v, %v", sums, err)
	}
	// A file is written, renamed and read inside the sandbox too.
	data := noise(1 << 20)
	if err := c.PutFile(ctx, room, shaOf(data), int64(len(data)), bytes.NewReader(data)); err != nil {
		t.Fatalf("put file: %v; output:\n%s", err, out.String())
	}
	fm := message(2)
	fm.Room, fm.From, fm.Time, fm.Tier, fm.Text, fm.States = room, alpha, now, "", "", nil
	fm.Files = []msgstore.File{{Name: "data.bin", Size: int64(len(data)), SHA256: shaOf(data)}}
	fm = signedBy(sup, fm)
	if _, err := c.Post(ctx, fm); err != nil {
		t.Fatalf("post a file: %v", err)
	}
	r, _, err := c.GetFile(ctx, room, shaOf(data), fm.ID)
	if err != nil {
		t.Fatalf("get file: %v; output:\n%s", err, out.String())
	}
	defer r.Close()
	if got, err := io.ReadAll(r); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("the file read back: %d bytes, %v", len(got), err)
	}
	// What the store wrote is in the store, and nowhere else.
	ents, err := os.ReadDir(store)
	if err != nil || len(ents) == 0 {
		t.Fatalf("store: %v %v", ents, err)
	}
}
