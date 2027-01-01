package broker

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/chatclient"
	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/mention"
	"github.com/stevegeek/lever/v2/internal/rooms"
)

// mentionFx is a hub ("relay") and two instances on its server, A ("lab" on
// the hub, whose broker runs worker and scratch) and Z ("far"), and rooms
// the hub makes with agents of both.
type mentionFx struct {
	hub, a, z *identity.Identity
	hb        *Broker
	af        *chatFixture
	ch, zc    *chatclient.Client // the hub's and Z's
}

func newMentionFx(t *testing.T) mentionFx {
	t.Helper()
	hub, a, z := newInstanceKey(t), newInstanceKey(t), newInstanceKey(t)
	ch, cls := realChatServing(t, hub, a, z)
	hb := quietHub(t, hub, ch, a.Pin(), z.Pin())
	af, halt := onServerIn(t, filepath.Join(t.TempDir(), "recs"), a, cls[0], func(c *Config) {
		c.Chat.Central = true
		c.Chat.Records.Pins = []identity.Pin{hub.Pin(), z.Pin()}
		c.Chat.Records.PinNames = map[string]string{hub.ID(): "relay", z.ID(): "far"}
		c.Chat.Records.Joins = map[string]JoinPolicy{hub.ID(): {Agents: []string{"worker", "scratch"}, Operators: []string{opLogin}, MaxRooms: 16}}
	})
	halt()
	return mentionFx{hub: hub, a: a, z: z, hb: hb, af: af, ch: ch, zc: cls[1]}
}

// room is a room of the hub's with these agents of A and of Z, joined by A.
func (x mentionFx) room(t *testing.T, name string, ofA, ofZ []string) string {
	t.Helper()
	offered(x.hb, x.a.ID(), ofA...)
	offered(x.hb, x.z.ID(), ofZ...)
	shared := []RoomInstance{{Instance: x.a.ID(), Agents: ofA}}
	if len(ofZ) > 0 {
		shared = append(shared, RoomInstance{Instance: x.z.ID(), Agents: ofZ})
	}
	raw, _ := json.Marshal(RoomCreateRequest{Login: opLogin, Name: name, People: []string{op2Login},
		Shared: shared})
	rec := callOperator(t, x.hb, http.MethodPost, PathOperatorRoomsCreate, string(raw))
	var cr ChatRoom
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &cr) != nil {
		t.Fatalf("create %s: %d %s", name, rec.Code, rec.Body)
	}
	x.af.b.recRooms.joinPass(context.Background())
	return cr.ID
}

// post is a person's post on the hub.
func (x mentionFx) post(t *testing.T, login, room, text, key string, whole bool) (int, ChatSendResponse, ChatRefusal) {
	t.Helper()
	raw, _ := json.Marshal(ChatSendRequest{Login: login, Room: room, Text: text, Key: key, WholeRoom: whole})
	rec := callOperator(t, x.hb, http.MethodPost, PathOperatorChatSend, string(raw))
	var ok ChatSendResponse
	var no ChatRefusal
	if rec.Code < 300 {
		_ = json.Unmarshal(rec.Body.Bytes(), &ok)
	} else {
		_ = json.Unmarshal(rec.Body.Bytes(), &no)
	}
	settle(x.hb)
	return rec.Code, ok, no
}

// to is the signed addressees of the room's row with text, sorted, and
// checks that the agents among them are exactly the ones with a state.
func (x mentionFx) to(t *testing.T, room, text string) []string {
	t.Helper()
	msgs, _, err := x.ch.History(context.Background(), room, 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		if m.Text != text {
			continue
		}
		var agents, states []string
		for _, p := range m.To {
			if strings.HasPrefix(p, "agent:") {
				agents = append(agents, p)
			}
		}
		for p := range m.States {
			states = append(states, p)
		}
		slices.Sort(agents)
		slices.Sort(states)
		if !slices.Equal(agents, states) {
			t.Fatalf("%q: addressed %v, states %v", text, agents, states)
		}
		return slices.Sorted(slices.Values(m.To))
	}
	t.Fatalf("no row %q", text)
	return nil
}

func sorted(s ...string) []string { return slices.Sorted(slices.Values(s)) }

// A hub has no agent of its own: a plain name reaches the one agent of that
// name, a name of two instances is refused with the forms that work, and a
// confirmed whole room reaches everyone.
func TestPlainMentionFromAHub(t *testing.T) {
	x := newMentionFx(t)
	room := x.room(t, "joint", []string{"worker", "scratch"}, []string{"bot", "worker"})
	aw, as := agentP(x.a.ID(), "worker").String(), agentP(x.a.ID(), "scratch").String()
	zb, zw := agentP(x.z.ID(), "bot").String(), agentP(x.z.ID(), "worker").String()
	for i, tc := range []struct {
		text string
		to   []string // the row's addressees
		view []string // as the page reads them
	}{
		{"@bot hi", sorted(zb), []string{"bot@far"}},
		{"@BOT hi", sorted(zb), []string{"bot@far"}},
		{"see what @bot, @scratch say", sorted(zb, as), []string{"bot@far", "scratch@lab"}},
		{"@worker@far hi", sorted(zw), []string{"worker@far"}},
		{"@bot and @bot@far", sorted(zb), []string{"bot@far"}},
		{"@bot and @worker@" + instanceDigits(x.a.ID()), sorted(zb, aw), []string{"bot@far", "worker@lab"}},
		{"the @property of it", sorted(aw, as, zb, zw), nil},
		{"`@bot` hi all", sorted(aw, as, zb, zw), nil},
	} {
		code, res, no := x.post(t, opLogin, room, tc.text, "k"+string(rune('a'+i)), false)
		if code != http.StatusCreated {
			t.Fatalf("%q: %d %+v", tc.text, code, no)
		}
		if got := x.to(t, room, tc.text); !slices.Equal(got, tc.to) {
			t.Errorf("%q: addressed %v, want %v", tc.text, got, tc.to)
		}
		if !slices.Equal(sorted(res.Message.To...), sorted(tc.view...)) {
			t.Errorf("%q: the answer's to %v, want %v", tc.text, res.Message.To, tc.view)
		}
	}
	// The history names them as the answer did.
	h, _ := (&chatFixture{b: x.hb}).history(t, opLogin, keyPage+strings.TrimPrefix(room, x.hub.ID()+".r"))
	if len(h.Messages) == 0 || !slices.Equal(h.Messages[0].To, []string{"bot@far"}) {
		t.Fatalf("history %+v", h.Messages)
	}

	// Refused: a name of two agents, wherever it stands, a name of nobody at
	// the start, a full form of nobody. The names that work are listed.
	handles := sorted("bot", "scratch", "worker@far", "worker@lab")
	for text, name := range map[string]string{
		"@worker hi":        "worker",
		"@bot ask @Worker":  "Worker",
		"@nobody hi":        "",
		"hi @bot@lab":       "bot@lab",
		"@bot@nowhere call": "bot@nowhere",
	} {
		code, _, no := x.post(t, opLogin, room, text, "kr", false)
		if code != http.StatusBadRequest || no.Reason != ReasonChatUnknownMention || no.Name != name || !slices.Equal(sorted(no.Handles...), handles) {
			t.Errorf("%q: %d %+v", text, code, no)
		}
		if name == "worker" && (!strings.Contains(no.Note, "@worker@far") || !strings.Contains(no.Note, "@worker@lab")) {
			t.Errorf("the note names no form that works: %q", no.Note)
		}
	}
	// The sender's own handle is not listed or held: op2 may name op.
	if code, _, no := x.post(t, op2Login, room, "@nobody", "kn", false); code != http.StatusBadRequest || !slices.Contains(no.Handles, "op") {
		t.Fatalf("op2's refusal %d %+v", code, no)
	}
	if code, _, _ := x.post(t, op2Login, room, "@op look", "ko", false); code != http.StatusCreated {
		t.Fatalf("a person's handle: %d", code)
	}
	if got := x.to(t, room, "@op look"); !slices.Equal(got, []string{userP(x.hub.ID(), opLogin).String()}) {
		t.Fatalf("a person mentioned reaches %v", got)
	}

	// Confirmed, each goes to every agent.
	for i, text := range []string{"@worker all of you", "@nobody all of you", "@nobody and @bot all"} {
		if code, _, no := x.post(t, opLogin, room, text, "kw"+string(rune('a'+i)), true); code != http.StatusCreated {
			t.Fatalf("confirmed %q: %d %+v", text, code, no)
		}
		if got := x.to(t, room, text); !slices.Equal(got, sorted(aw, as, zb, zw)) {
			t.Errorf("confirmed %q reaches %v", text, got)
		}
	}
}

// A confirmed whole-room post reaches every agent also when the name that
// was refused is the sender's own handle and the text names a member too.
func TestConfirmedWholeRoomOfTheSendersOwnName(t *testing.T) {
	x := newMentionFx(t)
	room := x.room(t, "joint", []string{"worker", "op"}, []string{"bot", "op"})
	text := "@bot look, @op is taken twice"
	if code, _, no := x.post(t, opLogin, room, text, "k1", false); code != http.StatusBadRequest || no.Name != "op" {
		t.Fatalf("not refused: %d %+v", code, no)
	}
	if code, _, no := x.post(t, opLogin, room, text, "k1", true); code != http.StatusCreated {
		t.Fatalf("confirmed: %d %+v", code, no)
	}
	want := sorted(agentP(x.a.ID(), "worker").String(), agentP(x.a.ID(), "op").String(), agentP(x.z.ID(), "bot").String(), agentP(x.z.ID(), "op").String())
	if got := x.to(t, room, text); !slices.Equal(got, want) {
		t.Fatalf("reaches %v, want %v", got, want)
	}
}

// An agent's post by the same rule. Another instance chooses its agents'
// names: one named as a local agent neither takes that agent's mentions nor
// has them refused.
func TestPlainMentionFromAnAgent(t *testing.T) {
	x := newMentionFx(t)
	room := x.room(t, "joint", []string{"worker", "scratch"}, []string{"bot", "worker", "scratch"})
	as := agentP(x.a.ID(), "scratch").String()
	zb, zs, zw := agentP(x.z.ID(), "bot").String(), agentP(x.z.ID(), "scratch").String(), agentP(x.z.ID(), "worker").String()
	for _, tc := range []struct {
		text string
		to   []string
		here int // pastes to local agents
	}{
		{"@scratch please", sorted(as), 1}, // the local one wins
		{"@scratch and @scratch@far", sorted(as, zs), 1},
		{"@bot please", sorted(zb), 0},
		{"@bot@far please", sorted(zb), 0},
		{"@bot, @scratch please", sorted(as, zb), 1},
		{"@worker over there", sorted(zw), 0}, // the sender is not its own candidate
	} {
		before := len(x.af.rt.sends())
		if res := chatSendAs(t, x.af.b, "worker", room, tc.text); !res.OK {
			t.Fatalf("%q: %+v", tc.text, res)
		}
		settle(x.af.b)
		if got := x.to(t, room, tc.text); !slices.Equal(got, tc.to) {
			t.Errorf("%q: addressed %v, want %v", tc.text, got, tc.to)
		}
		if n := len(x.af.rt.sends()) - before; n != tc.here {
			t.Errorf("%q: %d local deliveries, want %d", tc.text, n, tc.here)
		}
	}
	res := chatSendAs(t, x.af.b, "worker", room, "@nobody hi")
	for _, h := range []string{"scratch", "bot", "worker", "scratch@far"} {
		if !slices.Contains(res.Handles, h) {
			t.Errorf("handles %v lack %s", res.Handles, h)
		}
	}
	if res.Reason != ReasonChatUnknownMention || slices.Contains(res.Handles, "bot@far") {
		t.Fatalf("the refusal %+v", res)
	}
}

// While a room's record cannot be read, a text that names only members of
// this instance is resolved as before; one with a name only the record can
// decide is refused for now, when it is in full or at the start.
func TestPlainMentionWithoutTheRecord(t *testing.T) {
	b := newMentionFx(t).af.b
	r := b.recRooms
	// A standing room's members come from the config, not the record.
	key := rooms.DirectKey("scratch", opLogin)
	id := b.roomID(key)
	if err := os.WriteFile(r.rs.records.path(id), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	delete(r.cache, id)
	r.mu.Unlock()
	for text, status := range map[string]int{
		"hello": 0, "@scratch hello": 0, "hi @scratch": 0,
		"@bot hello": http.StatusServiceUnavailable, "hi @scratch and @bot": 0, "the @property of it": 0,
		"@bot@far hello": http.StatusServiceUnavailable,
	} {
		names, first := mention.Names(text)
		parties, rest, restFirst, ref := b.foreignMentions(key, rooms.User(opLogin), text, names, first)
		got := 0
		if ref != nil {
			got = ref.status
		}
		if got != status || len(parties) != 0 || !slices.Equal(rest, names) || restFirst != first {
			t.Errorf("%q: %d %v %v %q", text, got, parties, rest, restFirst)
		}
	}
}

// A word for a person or for everyone here names no agent of another
// instance, which chooses its agents' names; the answer's note names an
// addressee of another instance.
func TestPlainMentionOfAWordForSomeoneHere(t *testing.T) {
	x := newMentionFx(t)
	room := x.room(t, "joint", []string{"worker", "scratch"}, []string{"bot", "operator", "all"})
	for _, text := range []string{"@operator please approve", "@Operator please", "@all look"} {
		res := chatSendAs(t, x.af.b, "worker", room, text)
		if res.OK || res.Reason != ReasonChatUnknownMention || !slices.Contains(res.Handles, "operator@far") || slices.Contains(res.Handles, "operator") {
			t.Errorf("%q: %+v", text, res)
		}
	}
	for text, note := range map[string]string{
		"@operator@far please": "addressed to operator@far, of another instance",
		"@bot please":          "addressed to bot@far, of another instance",
		"@scratch please":      "",
		"hello all":            "",
	} {
		if res := chatSendAs(t, x.af.b, "worker", room, text); !res.OK || res.Note != note {
			t.Errorf("%q: %+v, want the note %q", text, res, note)
		}
		settle(x.af.b)
	}
	if got, want := x.to(t, room, "@operator@far please"), []string{agentP(x.z.ID(), "operator").String()}; !slices.Equal(got, want) {
		t.Errorf("the long form reaches %v", got)
	}
}
