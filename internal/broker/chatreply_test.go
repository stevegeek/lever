package broker

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/rooms"
	"github.com/stevegeek/lever/v2/internal/wire"
)

// replyAs is a chat_send with reply_to.
func replyAs(t *testing.T, b *Broker, cn, room, text, ref string) wire.ChatSendResponse {
	t.Helper()
	raw, _ := json.Marshal(wire.ChatSendRequest{Room: room, Text: text, ReplyTo: ref})
	rec := callWorker(t, b, wire.PathChatSend, string(raw), cn)
	var out wire.ChatSendResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("chat_send %s: %d %s", cn, rec.Code, rec.Body)
	}
	settle(b)
	return out
}

var pastedRefRE = regexp.MustCompile(`ref=([0-9a-f]{32})`)

// lastTo is the newest message pasted to slug, and its ref.
func (x mentionFx) lastTo(t *testing.T, slug string) (body, ref string) {
	t.Helper()
	s := x.af.rt.sends()
	for i := len(s) - 1; i >= 0; i-- {
		if s[i].To == "agent:"+slug {
			if m := pastedRefRE.FindStringSubmatch(s[i].Body); m != nil {
				return s[i].Body, m[1]
			}
		}
	}
	t.Fatalf("nothing pasted to %s", slug)
	return "", ""
}

// ask is the hub operator's post, delivered on A.
func (x mentionFx) ask(t *testing.T, room, text, key string) {
	t.Helper()
	if code, _, no := x.post(t, opLogin, room, text, key, false); code != http.StatusCreated {
		t.Fatalf("%q: %d %+v", text, code, no)
	}
	x.af.b.roomsFeedPass(context.Background())
	settle(x.af.b)
}

// An answer with reply_to goes to the sender of the message it answers and
// to no other agent: a person of another instance, and an agent here. What
// the text names besides gets it too.
func TestReplyGoesToTheSender(t *testing.T) {
	x := newMentionFx(t)
	b := x.af.b
	room := x.room(t, "joint", []string{"worker", "scratch"}, []string{"bot"})
	b.roomsFeedPass(context.Background())
	x.ask(t, room, "@worker how far is it?", "k1")
	body, ref := x.lastTo(t, "worker")
	if !strings.Contains(body, "answer in this room with chat_send, starting the text with @op.)\n") {
		t.Fatalf("the envelope names no form to answer with: %q", body)
	}
	op, op2 := userP(x.hub.ID(), opLogin).String(), userP(x.hub.ID(), op2Login).String()
	aw, as := agentP(x.a.ID(), "worker").String(), agentP(x.a.ID(), "scratch").String()
	zb := agentP(x.z.ID(), "bot").String()
	before := len(x.af.rt.sends())
	for _, tc := range []struct {
		text, stored string
		to           []string
		here         int
	}{
		{"half way", "@op half way", []string{op}, 0},
		{"@op named already", "@op named already", []string{op}, 0},
		{"as @op@relay says", "as @op@relay says", []string{op}, 0},
		{"@op2 too", "@op @op2 too", sorted(op, op2), 0},
		{"@bot should know", "@op @bot should know", sorted(op, zb), 0},
		{"```\n@bot in code\n```", "@op\n```\n@bot in code\n```", []string{op}, 0},
		{"@scratch look", "@op @scratch look", sorted(op, as), 1},
	} {
		res := replyAs(t, b, "worker", room, tc.text, "ref="+strings.ToUpper(ref))
		if !res.OK || !strings.Contains(res.Note, "op@relay") {
			t.Fatalf("%q: %+v", tc.text, res)
		}
		if got := x.to(t, room, tc.stored); !slices.Equal(got, tc.to) {
			t.Errorf("%q: addressed %v, want %v", tc.text, got, tc.to)
		}
		if n := len(x.af.rt.sends()) - before; n != tc.here {
			t.Errorf("%q: %d local deliveries, want %d", tc.text, n, tc.here)
		}
		before = len(x.af.rt.sends())
	}

	// The hub's page shows it as said to the reader.
	h, _ := (&chatFixture{b: x.hb}).history(t, opLogin, keyPage+strings.TrimPrefix(room, x.hub.ID()+".r"))
	i := slices.IndexFunc(h.Messages, func(m ChatMessage) bool { return m.Text == "@op half way" })
	if i < 0 || !slices.Equal(h.Messages[i].To, []string{"op"}) || len(h.Messages[i].States) != 0 {
		t.Fatalf("the hub's page %+v", h.Messages)
	}

	// An agent's message is answered to that agent alone.
	_, ref = x.lastTo(t, "scratch")
	if res := replyAs(t, b, "scratch", room, "looking", ref); !res.OK || !slices.Equal(res.DeliveredTo, []string{"worker"}) {
		t.Fatalf("an agent's answer %+v", res)
	}
	if got := x.to(t, room, "@worker looking"); !slices.Equal(got, []string{aw}) {
		t.Fatalf("an agent's answer reaches %v", got)
	}
}

// reply_to names a message lever delivered to the caller in that room, by
// the ledger's record: any other is refused and nothing is stored.
func TestReplyToIsTheCallersOwnRef(t *testing.T) {
	x := newMentionFx(t)
	b := x.af.b
	room := x.room(t, "joint", []string{"worker", "scratch"}, []string{"bot"})
	other := x.room(t, "second", []string{"worker", "scratch"}, []string{"bot"})
	b.roomsFeedPass(context.Background())
	x.ask(t, room, "@worker hi", "k1")
	_, ref := x.lastTo(t, "worker")
	for _, tc := range []struct{ cn, room, ref string }{
		{"scratch", room, ref}, {"worker", other, ref}, {"worker", room, strings.Repeat("0", 32)}, {"worker", room, "@op"},
	} {
		if res := replyAs(t, b, tc.cn, tc.room, "no", tc.ref); res.OK || res.Reason != refuseBadRef || res.Note == "" {
			t.Errorf("%+v: %+v", tc, res)
		}
	}
	msgs, _, err := x.ch.History(context.Background(), room, 0, 0, 0)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("stored %d rows, %v", len(msgs), err)
	}
}

// A person of another instance is named by the handle their login derives,
// never in place of a member here or of an agent, and only when one person
// of their instance has it.
func TestForeignPeopleNames(t *testing.T) {
	self, hub := newInstanceKey(t).ID(), newInstanceKey(t).ID()
	r := &recordRooms{cfg: rooms.StandingConfig{Self: self}}
	span := func(names ...string) []identity.PartySpan {
		var out []identity.PartySpan
		for _, n := range names {
			out = append(out, identity.PartySpan{Name: n})
		}
		return out
	}
	rec := &identity.Record{Members: []identity.Member{
		{Instance: self, People: span("me@x")},
		{Instance: hub, Agents: span("bot"), People: span("ann@x", "bot@x", "bob@x", "bob@y", "first.last@x.org", "carl", ".x@y")},
	}}
	var got []string
	for _, p := range r.foreignPeople(rec) {
		got = append(got, p.handle+"="+p.login)
	}
	if want := []string{"ann=ann@x", "carl=carl", "first-last=first.last@x.org"}; !slices.Equal(got, want) {
		t.Fatalf("names %v, want %v", got, want)
	}
	if n := foreignPersonName(".x@y"); n != ".x@y" {
		t.Fatalf("a login with no handle reads %q", n)
	}
	if p := (foreignPerson{hub, "ann@x", "ann"}).party(); p != (ids.Party{Kind: ids.KindUser, Instance: hub, Name: "ann@x"}).String() {
		t.Fatalf("party %s", p)
	}
}
