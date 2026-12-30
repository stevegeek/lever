package upgrade1x

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/hostledger"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
)

// convert-chat after an import: refused while a chat server runs, then
// every imported row is an ordinary message and the copy is kept; a run
// again changes nothing and leaves no empty copy.
func TestConvertChat(t *testing.T) {
	f := newFixture(t)
	f.export()
	if err := Import(context.Background(), f.env, ImportOpts{}); err != nil {
		t.Fatal(err)
	}
	if rows := f.chatRows(t); len(rows) != 2 {
		t.Fatalf("imported %+v", rows)
	}
	st := f.env.State
	id, err := identity.Load(identity.Dir(st.Dir), f.instance)
	if err != nil {
		t.Fatal(err)
	}
	refused := func(what, want string) {
		t.Helper()
		if err := ConvertChat(f.env); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: %v", what, err)
		}
		if rows := f.chatRows(t); len(rows) != 2 {
			t.Fatalf("%s: %+v", what, rows)
		}
	}
	sock, err := chatserver.BindSocket(st.ChatSock())
	if err != nil {
		t.Fatal(err)
	}
	refused("with a chat server", "lever stop")
	if err := sock.Close(); err != nil {
		t.Fatal(err)
	}
	unlock, err := hostledger.TryLockFile(st.ConversationLock())
	if err != nil {
		t.Fatal(err)
	}
	refused("during another command", "another lever command")
	unlock()
	held, err := identity.Lock(identity.Dir(st.Dir))
	if err != nil {
		t.Fatal(err)
	}
	if err := ConvertChat(f.env); err == nil || !strings.Contains(err.Error(), "is lever stopped?") {
		t.Fatalf("with a broker: %v", err)
	}
	held.Unlock()
	copies := func() []string {
		t.Helper()
		got, err := filepath.Glob(filepath.Join(st.Dir, "upgrade", "chat-before-convert-*"))
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	for i, want := range []string{"2 messages converted", "no imported message was"} {
		var out bytes.Buffer
		f.env.Out = &out
		if err := ConvertChat(f.env); err != nil || !strings.Contains(out.String(), want) {
			t.Fatalf("run %d: %v\n%s", i, err, out.String())
		}
		if got := copies(); len(got) != 1 || mode(t, got[0]) != 0o700 {
			t.Fatalf("run %d: copies %v", i, got)
		}
		store, err := msgstore.Open(st.ChatStore())
		if err != nil {
			t.Fatal(err)
		}
		rows, _, err := store.Page(ids.Room(id.ID(), ids.DirectSlot("w1", "op@example.com")), 0, 0, 100)
		if err != nil || len(rows) != 2 || rows[0].Text != "a question" || rows[1].Text != "an answer" {
			t.Fatalf("run %d: %+v %v", i, rows, err)
		}
		for _, m := range rows {
			if m.Imported || m.Kind != msgstore.KindMsg {
				t.Fatalf("run %d: %+v", i, m)
			}
		}
	}
}
