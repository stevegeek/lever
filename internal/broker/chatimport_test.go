package broker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/chatclient"
	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
)

// serverChat is the fake chat server answering refusals as chatserver
// does: a refused value is 400, an id held by another message 409.
type serverChat struct{ *fakeChat }

func (c serverChat) Post(ctx context.Context, m msgstore.Message) (uint64, error) {
	seq, err := c.fakeChat.Post(ctx, m)
	switch {
	case errors.Is(err, msgstore.ErrInvalid):
		return 0, &chatclient.Error{Status: http.StatusBadRequest, Word: chatserver.WordBadRequest}
	case errors.Is(err, msgstore.ErrConflict):
		return 0, &chatclient.Error{Status: http.StatusConflict, Word: chatserver.WordConflict}
	}
	return seq, err
}

// withServerChat wraps the fixture's fake chat server in serverChat before
// New, so the broker's sweeper never sees the chat change under it.
func withServerChat() configOpt {
	return func(c *Config) { c.Chat.Server = serverChat{c.Chat.Server.(*fakeChat)} }
}

func importChat(t *testing.T, b *Broker, req ChatImportRequest) (int, ChatImportResponse) {
	t.Helper()
	raw, _ := json.Marshal(req)
	rec := callOperator(t, b, http.MethodPost, PathOperatorChatImport, string(raw))
	var out ChatImportResponse
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode %s: %v", rec.Body, err)
		}
	}
	return rec.Code, out
}

var importT0 = time.Date(2026, 10, 6, 10, 0, 0, 0, time.UTC)

// The import keeps the rows of the room's two parties in time order,
// skips every bad row, signs each kept row in the import form (the
// message form does not verify), numbers it, and never delivers it, counts
// it as unread or puts it in the sent ledger. A second run stores nothing
// twice.
func TestChatImport(t *testing.T) {
	f := chatBroker(t, withServerChat())
	f.b.clock = func() time.Time { return importT0.Add(time.Hour) }
	key := rooms.DM("scratch", opLogin)
	live := f.post(t, opLogin, key, "a live message", "k1")
	if live.Code != http.StatusCreated {
		t.Fatalf("live post = %d %s", live.Code, live.Body)
	}
	settle(f.b)
	sends := len(f.rt.sends())
	req := ChatImportRequest{Login: opLogin, Agent: "scratch", Rows: []ChatImportRow{
		{Source: "a1", From: "agent", Text: "first answer", Time: importT0.Add(time.Minute)},
		{Source: "c1", From: "user", Text: "first question", Time: importT0},
		{Source: "x1", From: "other", Text: "a third party", Time: importT0},
		{Source: "e1", From: "user", Text: " ", Time: importT0},
		{Source: "b1", From: "user", Text: "bell\a", Time: importT0},
		{Source: "a b", From: "user", Text: "a bad id", Time: importT0},
		{Source: "", From: "user", Text: "no id", Time: importT0},
		{Source: "t0", From: "user", Text: "no time"},
		{Source: "c1", From: "user", Text: "the same id again", Time: importT0},
		{Source: "f1", From: "user", Text: "from the future", Time: importT0.Add(time.Hour + chatImportSkew + time.Second)},
	}}
	code, ans := importChat(t, f.b, req)
	if code != http.StatusOK || ans.Imported != 2 || ans.Skipped != 8 {
		t.Fatalf("import = %d %+v", code, ans)
	}
	settle(f.b)
	if n := len(f.rt.sends()); n != sends {
		t.Fatalf("the import delivered %d messages", n-sends)
	}
	stored := f.all(t, key)
	if len(stored) != 3 {
		t.Fatalf("stored %d rows", len(stored))
	}
	room := f.id(key)
	key0 := testID.PublicKey()
	for i, want := range []string{"first question", "first answer"} {
		m := stored[i+1]
		if !m.Imported || m.Text != want || m.Seq != uint64(i+2) || m.Kind != "" || m.Tier != "" || len(m.To) != 0 || len(m.States) != 0 {
			t.Fatalf("row %d = %+v", i, m)
		}
		if m.ID != ids.ImportedMessage(testID.ID(), room, []string{"c1", "a1"}[i]) {
			t.Fatalf("row %d id %s", i, m.ID)
		}
		if !identity.VerifyImport(key0, identity.ImportFields{ID: m.ID, Room: m.Room, From: m.From, Time: m.Time, Text: m.Text}, m.Sig) {
			t.Fatalf("row %d: the import form does not verify", i)
		}
		if identity.VerifyMessage(key0, identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, Time: m.Time, Text: m.Text}, m.Sig) {
			t.Fatalf("row %d verifies in the message form", i)
		}
	}
	if stored[1].From != "user:"+testID.ID()+"/"+opLogin || stored[2].From != "agent:"+testID.ID()+"/scratch" {
		t.Fatalf("senders %s, %s", stored[1].From, stored[2].From)
	}
	// The page shows them, marked imported; they are not unread.
	h, code := f.history(t, opLogin, key)
	if code != http.StatusOK || len(h.Messages) != 3 || !h.Messages[1].Imported || !h.Messages[1].Mine || h.Messages[2].From != "scratch" {
		t.Fatalf("history = %d %+v", code, h)
	}
	if h.Unread != 0 {
		t.Fatalf("unread %d", h.Unread)
	}
	// A second run stores nothing twice.
	if code, ans := importChat(t, f.b, req); code != http.StatusOK || ans.Imported != 2 {
		t.Fatalf("again = %d %+v", code, ans)
	}
	if n := len(f.all(t, key)); n != 3 {
		t.Fatalf("after a second run: %d rows", n)
	}
}

// Only a login allowed to post in its DM with the agent gets an import; a
// contact gets none while agent messages are on; nothing is stored for a
// refused room.
func TestChatImportRefused(t *testing.T) {
	row := []ChatImportRow{{Source: "c1", From: "user", Text: "hello", Time: importT0}}
	f := chatBroker(t)
	for name, req := range map[string]ChatImportRequest{
		"a contact's agent it does not list": {Login: otherContact, Agent: "scratch", Rows: row},
		"a login not in the config":          {Login: "nobody@example.com", Agent: "scratch", Rows: row},
		"no login":                           {Agent: "scratch", Rows: row},
		"not an agent name":                  {Login: opLogin, Agent: "../scratch", Rows: row},
		"an agent not configured":            {Login: opLogin, Agent: "gone", Rows: row},
	} {
		if code, _ := importChat(t, f.b, req); code != http.StatusForbidden {
			t.Errorf("%s = %d", name, code)
		}
	}
	if code, ans := importChat(t, f.b, ChatImportRequest{Login: contactLogin, Agent: "scratch", Rows: row}); code != http.StatusOK || ans.Imported != 1 {
		t.Fatalf("a contact with agent messages off = %d %+v", code, ans)
	}
	on := chatBroker(t, func(c *Config) { c.AgentMessages.Enabled = true })
	raw, _ := json.Marshal(ChatImportRequest{Login: contactLogin, Agent: "scratch", Rows: row})
	rec := callOperator(t, on.b, http.MethodPost, PathOperatorChatImport, string(raw))
	if rec.Code != http.StatusForbidden || rec.Header().Get(ReasonHeader) != ReasonChatImportOff {
		t.Fatalf("a contact with agent messages on = %d %s", rec.Code, rec.Header().Get(ReasonHeader))
	}
	if n := on.roomLen(t, rooms.DM("scratch", contactLogin)); n != 0 {
		t.Fatalf("a refused import stored %d rows", n)
	}
	if rec := callOperator(t, f.b, http.MethodPost, PathOperatorChatImport, "{"); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad body = %d", rec.Code)
	}
	off := chatBroker(t, withoutChat())
	if code, _ := importChat(t, off.b, ChatImportRequest{Login: opLogin, Agent: "scratch", Rows: row}); code != http.StatusServiceUnavailable {
		t.Fatalf("chat off = %d", code)
	}
}

// A chat server that fails mid-import fails the import (503), so the
// upgrade stops; the rows stored before stay, and a run again completes it
// with one copy of each.
func TestChatImportServerFails(t *testing.T) {
	f := chatBroker(t, withServerChat())
	key := rooms.DM("scratch", opLogin)
	req := ChatImportRequest{Login: opLogin, Agent: "scratch", Rows: []ChatImportRow{
		{Source: "c1", From: "user", Text: "one", Time: importT0},
		{Source: "c2", From: "user", Text: "two", Time: importT0.Add(time.Second)},
	}}
	f.chat.setFail(errors.New("down"))
	if code, _ := importChat(t, f.b, req); code != http.StatusServiceUnavailable {
		t.Fatalf("server down = %d", code)
	}
	// A refusal of a checked row is not one row's fault: it fails too.
	f.chat.setFail(&chatclient.Error{Status: http.StatusBadRequest, Word: chatserver.WordBadRequest})
	if code, _ := importChat(t, f.b, req); code != http.StatusServiceUnavailable {
		t.Fatalf("server refuses = %d", code)
	}
	f.chat.setFail(nil)
	if code, ans := importChat(t, f.b, req); code != http.StatusOK || ans.Imported != 2 {
		t.Fatalf("again = %d %+v", code, ans)
	}
	if n := f.roomLen(t, key); n != 2 {
		t.Fatalf("%d rows", n)
	}
}

// An imported row whose signature is in the message form, or whose
// fields a message would carry, is dropped on every read: only the import
// form verifies an imported row.
func TestImportedRowNeedsImportForm(t *testing.T) {
	f := chatBroker(t)
	key := rooms.DM("scratch", opLogin)
	room := f.id(key)
	from := f.b.fullParty(rooms.User(opLogin))
	good := msgstore.Message{ID: ids.ImportedMessage(testID.ID(), room, "g1"), Room: room, From: from, Text: "good", Time: importT0, Imported: true}
	good.Sig = testID.SignImport(identity.ImportFields{ID: good.ID, Room: room, From: from, Time: good.Time, Text: good.Text})
	bad := msgstore.Message{ID: ids.ImportedMessage(testID.ID(), room, "b1"), Room: room, From: from, Text: "message form", Time: importT0, Imported: true}
	bad.Sig = testID.SignMessage(identity.MessageFields{ID: bad.ID, Room: room, From: from, Time: bad.Time, Text: bad.Text})
	for _, m := range []msgstore.Message{good, bad} {
		if _, err := f.chat.Post(context.Background(), m); err != nil {
			t.Fatal(err)
		}
	}
	h, code := f.history(t, opLogin, key)
	if code != http.StatusOK || len(h.Messages) != 1 || h.Messages[0].Text != "good" || !h.Messages[0].Imported {
		t.Fatalf("history = %d %+v", code, h)
	}
	// A message signed in the import form is not a message.
	live := good
	live.ID, live.Imported, live.Kind = ids.ImportedMessage(testID.ID(), room, "l1"), false, msgstore.KindMsg
	live.Sig = testID.SignImport(identity.ImportFields{ID: live.ID, Room: room, From: from, Time: live.Time, Text: live.Text})
	if _, ok := f.b.acceptMessage(room, live); ok {
		t.Fatal("a message signed in the import form was accepted")
	}
	if !strings.Contains(good.ID, testID.ID()) {
		t.Fatal("the id does not carry the instance")
	}
}
